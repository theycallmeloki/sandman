package connectors

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	parquetfile "github.com/apache/arrow-go/v18/parquet/file"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
)

// DatasetFormatAuto detects the format from the file magic. DatasetFormatParquet
// and DatasetFormatArrow pin the expected container format.
const (
	DatasetFormatAuto    = "auto"
	DatasetFormatParquet = "parquet"
	DatasetFormatArrow   = "arrow"
)

// DatasetStreamOptions bounds reading one Parquet or Arrow file. BatchRows is
// the Parquet record-batch size; Arrow IPC batches follow the file's record
// batch boundaries. Allocator may be supplied to bound and observe Arrow
// memory (tests/diagnostics); nil uses a fresh Go allocator.
type DatasetStreamOptions struct {
	Format    string
	BatchRows int
	Allocator memory.Allocator
}

// DatasetStreamStats reports what was read from one dataset file.
type DatasetStreamStats struct {
	Format        string
	Schema        DatasetSchema
	Rows          int64
	Batches       int
	RowGroups     int
	RecordBatches int
}

// DetectDatasetFormat returns "parquet" or "arrow" from the container magic.
func DetectDatasetFormat(path string) (string, error) {
	format, known, err := datasetPeekFormat(path)
	if err != nil {
		return "", err
	}
	if !known {
		return "", datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is not a Parquet (PAR1) or Arrow IPC (ARROW1) file", path), false)
	}
	return format, nil
}

func datasetAdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func datasetContextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			if errors.Is(cerr, context.DeadlineExceeded) {
				return datasetAdapterError("source_timeout", "dataset extraction timed out", true)
			}
			return datasetAdapterError("cancelled", "dataset extraction cancelled", false)
		}
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return datasetAdapterError("source_inconsistent", err.Error(), false)
}

func resolveDatasetFormat(path, format string) (string, error) {
	switch format {
	case "", DatasetFormatAuto:
		return DetectDatasetFormat(path)
	case DatasetFormatParquet, DatasetFormatArrow:
		actual, err := DetectDatasetFormat(path)
		if err != nil {
			return "", err
		}
		if actual != format {
			return "", datasetAdapterError("source_inconsistent", fmt.Sprintf("dataset file %q is %s, expected %s", path, actual, format), false)
		}
		return actual, nil
	default:
		return "", datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("invalid dataset format %q; allowed: auto, parquet, arrow", format), false)
	}
}

type datasetFileReader struct {
	schema        *arrow.Schema
	rowGroups     int
	recordBatches int
	next          func() (arrow.RecordBatch, error)
	release       func(arrow.RecordBatch)
	close         func() error
}

func openDatasetFileReader(ctx context.Context, path, format string, batchRows int, alloc memory.Allocator) (*datasetFileReader, error) {
	if batchRows <= 0 {
		batchRows = 1024
	}
	if alloc == nil {
		alloc = memory.NewGoAllocator()
	}
	switch format {
	case DatasetFormatParquet:
		f, err := os.Open(path)
		if err != nil {
			return nil, datasetAdapterError("source_unreachable", "open Parquet file: "+err.Error(), true)
		}
		props := parquet.NewReaderProperties(alloc)
		pf, err := parquetfile.NewParquetReader(f, parquetfile.WithReadProps(props))
		if err != nil {
			_ = f.Close()
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet file %q: %v", path, err), false)
		}
		fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{BatchSize: int64(batchRows)}, alloc)
		if err != nil {
			_ = pf.Close()
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet schema in %q: %v", path, err), false)
		}
		schema, err := fr.Schema()
		if err != nil {
			_ = pf.Close()
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet schema in %q: %v", path, err), false)
		}
		rr, err := fr.GetRecordReader(ctx, nil, nil)
		if err != nil {
			_ = pf.Close()
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("cannot read Parquet file %q: %v", path, err), false)
		}
		rowGroups := pf.NumRowGroups()
		closed := false
		closeFn := func() error {
			if closed {
				return nil
			}
			closed = true
			rr.Release()
			return pf.Close()
		}
		return &datasetFileReader{
			schema:    schema,
			rowGroups: rowGroups,
			next: func() (arrow.RecordBatch, error) {
				rec, err := rr.Read()
				if errors.Is(err, io.EOF) {
					return nil, io.EOF
				}
				if err != nil {
					return nil, err
				}
				return rec, nil
			},
			// pqarrow's recordReader releases the previous batch on the next
			// Read and releases the current batch on Release.
			release: func(arrow.RecordBatch) {},
			close:   closeFn,
		}, nil
	case DatasetFormatArrow:
		f, err := os.Open(path)
		if err != nil {
			return nil, datasetAdapterError("source_unreachable", "open Arrow file: "+err.Error(), true)
		}
		reader, err := ipc.NewFileReader(f, ipc.WithAllocator(alloc))
		if err != nil {
			_ = f.Close()
			return nil, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Arrow IPC file %q: %v", path, err), false)
		}
		idx := 0
		numRecords := reader.NumRecords()
		closeFn := func() error {
			err := reader.Close()
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			return err
		}
		return &datasetFileReader{
			schema:        reader.Schema(),
			recordBatches: numRecords,
			next: func() (arrow.RecordBatch, error) {
				if idx >= numRecords {
					return nil, io.EOF
				}
				rec, err := reader.RecordBatchAt(idx)
				idx++
				if err != nil {
					return nil, err
				}
				return rec, nil
			},
			release: func(rec arrow.RecordBatch) {
				if rec != nil {
					rec.Release()
				}
			},
			close: closeFn,
		}, nil
	default:
		return nil, datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("unsupported dataset format %q", format), false)
	}
}

// InspectDatasetSchema reads only the container schema/footer of one Parquet or
// Arrow file, including nested columns, without scanning rows.
func InspectDatasetSchema(path, format string) (DatasetSchema, error) {
	resolved, err := resolveDatasetFormat(path, format)
	if err != nil {
		return DatasetSchema{}, err
	}
	alloc := memory.NewGoAllocator()
	var schema *arrow.Schema
	switch resolved {
	case DatasetFormatParquet:
		f, err := os.Open(path)
		if err != nil {
			return DatasetSchema{}, datasetAdapterError("source_unreachable", "open Parquet file: "+err.Error(), true)
		}
		props := parquet.NewReaderProperties(alloc)
		pf, err := parquetfile.NewParquetReader(f, parquetfile.WithReadProps(props))
		if err != nil {
			_ = f.Close()
			return DatasetSchema{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet file %q: %v", path, err), false)
		}
		fr, err := pqarrow.NewFileReader(pf, pqarrow.ArrowReadProperties{}, alloc)
		if err != nil {
			_ = pf.Close()
			return DatasetSchema{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet schema in %q: %v", path, err), false)
		}
		schema, err = fr.Schema()
		_ = pf.Close()
		if err != nil {
			return DatasetSchema{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Parquet schema in %q: %v", path, err), false)
		}
	case DatasetFormatArrow:
		f, err := os.Open(path)
		if err != nil {
			return DatasetSchema{}, datasetAdapterError("source_unreachable", "open Arrow file: "+err.Error(), true)
		}
		reader, err := ipc.NewFileReader(f, ipc.WithAllocator(alloc))
		if err != nil {
			_ = f.Close()
			return DatasetSchema{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid Arrow IPC file %q: %v", path, err), false)
		}
		schema = reader.Schema()
		_ = reader.Close()
		_ = f.Close()
	default:
		return DatasetSchema{}, datasetAdapterError(DiagInvalidConnector, fmt.Sprintf("unsupported dataset format %q", resolved), false)
	}
	ds, err := DatasetSchemaFromArrow(schema)
	if err != nil {
		return DatasetSchema{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid dataset schema in %q: %v", path, err), false)
	}
	return ds, nil
}

// StreamDatasetFile streams record batches from one Parquet or Arrow IPC file
// with bounded memory. fn must not retain rec after returning; the reader
// releases batches as it advances.
func StreamDatasetFile(ctx context.Context, path string, opts DatasetStreamOptions, fn func(rec arrow.RecordBatch) error) (DatasetStreamStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		return DatasetStreamStats{}, datasetAdapterError(DiagInvalidConnector, "dataset stream callback is required", false)
	}
	resolved, err := resolveDatasetFormat(path, opts.Format)
	if err != nil {
		return DatasetStreamStats{}, err
	}
	batchRows := opts.BatchRows
	if batchRows <= 0 {
		batchRows = 1024
	}
	r, err := openDatasetFileReader(ctx, path, resolved, batchRows, opts.Allocator)
	if err != nil {
		return DatasetStreamStats{}, err
	}
	defer func() { _ = r.close() }()
	schema, err := DatasetSchemaFromArrow(r.schema)
	if err != nil {
		return DatasetStreamStats{}, datasetAdapterError("source_inconsistent", fmt.Sprintf("invalid dataset schema in %q: %v", path, err), false)
	}
	stats := DatasetStreamStats{
		Format:        resolved,
		Schema:        schema,
		RowGroups:     r.rowGroups,
		RecordBatches: r.recordBatches,
	}
	for {
		if err := ctx.Err(); err != nil {
			return stats, datasetContextError(ctx, err)
		}
		rec, rerr := r.next()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return stats, datasetContextError(ctx, datasetAdapterError("source_inconsistent", fmt.Sprintf("read dataset file %q: %v", path, rerr), true))
		}
		if rec == nil {
			break
		}
		stats.Rows += rec.NumRows()
		stats.Batches++
		if err := fn(rec); err != nil {
			r.release(rec)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return stats, datasetContextError(ctx, err)
			}
			return stats, err
		}
		r.release(rec)
	}
	return stats, nil
}

// MaterializeDatasetFile streams one Parquet or Arrow file into canonical
// NDJSON rows (sorted JSON object keys, trailing LF per row) without buffering
// the file in memory.
func MaterializeDatasetFile(ctx context.Context, path string, opts DatasetStreamOptions, w io.Writer) (DatasetStreamStats, error) {
	if w == nil {
		return DatasetStreamStats{}, datasetAdapterError(DiagInvalidConnector, "dataset materialization writer is required", false)
	}
	bw := bufio.NewWriterSize(w, 64*1024)
	var plan *datasetEncodePlan
	var line bytes.Buffer
	stats, err := StreamDatasetFile(ctx, path, opts, func(rec arrow.RecordBatch) error {
		if plan == nil {
			p, perr := buildDatasetEncodePlan(rec.Schema())
			if perr != nil {
				return datasetAdapterError("source_inconsistent", "invalid dataset schema: "+perr.Error(), false)
			}
			plan = p
		}
		rows := int(rec.NumRows())
		for row := range rows {
			line.Reset()
			if err := encodeDatasetRow(&line, plan, rec, row); err != nil {
				return datasetAdapterError("source_inconsistent", "cannot encode dataset row: "+err.Error(), false)
			}
			if _, err := bw.Write(line.Bytes()); err != nil {
				return err
			}
			if err := bw.WriteByte('\n'); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	if err := bw.Flush(); err != nil {
		return stats, datasetAdapterError("persistence_failed", "write dataset rows: "+err.Error(), true)
	}
	return stats, nil
}

// ---- canonical row encoding ----

type datasetStructField struct {
	index int
	name  string
	plan  *datasetValuePlan
}

type datasetEncodePlan struct {
	fields []datasetStructField
}

type datasetValuePlan struct {
	field        arrow.Field
	fields       []datasetStructField // struct fields sorted by name
	children     []datasetStructField // union children in field-index order
	elem         *datasetValuePlan    // list element
	dictValue    *datasetValuePlan    // dictionary value
	storage      *datasetValuePlan    // extension storage type
	mapKey       *datasetValuePlan
	mapValue     *datasetValuePlan
	mapKeyString bool
}

func buildDatasetEncodePlan(schema *arrow.Schema) (*datasetEncodePlan, error) {
	if schema == nil {
		return nil, fmt.Errorf("schema is nil")
	}
	p := &datasetEncodePlan{fields: make([]datasetStructField, 0, schema.NumFields())}
	for i := range schema.NumFields() {
		f := schema.Field(i)
		vp, err := buildDatasetValuePlan(f)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", f.Name, err)
		}
		p.fields = append(p.fields, datasetStructField{index: i, name: f.Name, plan: vp})
	}
	sort.Slice(p.fields, func(i, j int) bool { return p.fields[i].name < p.fields[j].name })
	return p, nil
}

func buildDatasetValuePlan(f arrow.Field) (*datasetValuePlan, error) {
	vp := &datasetValuePlan{field: f}
	t := f.Type
	if t == nil {
		return nil, fmt.Errorf("nil type")
	}
	if ext, ok := t.(arrow.ExtensionType); ok {
		storage, err := buildDatasetValuePlan(arrow.Field{Name: f.Name, Type: ext.StorageType(), Nullable: f.Nullable})
		if err != nil {
			return nil, err
		}
		vp.storage = storage
		return vp, nil
	}
	if dict, ok := t.(*arrow.DictionaryType); ok {
		value, err := buildDatasetValuePlan(arrow.Field{Name: "value", Type: dict.ValueType, Nullable: true})
		if err != nil {
			return nil, err
		}
		vp.dictValue = value
		return vp, nil
	}
	switch typ := t.(type) {
	case *arrow.StructType:
		fields := make([]datasetStructField, 0, typ.NumFields())
		for i := range typ.NumFields() {
			child := typ.Field(i)
			cp, err := buildDatasetValuePlan(child)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", child.Name, err)
			}
			fields = append(fields, datasetStructField{index: i, name: child.Name, plan: cp})
		}
		sort.Slice(fields, func(i, j int) bool { return fields[i].name < fields[j].name })
		vp.fields = fields
	case *arrow.MapType:
		keyPlan, err := buildDatasetValuePlan(typ.KeyField())
		if err != nil {
			return nil, fmt.Errorf("map key: %w", err)
		}
		valuePlan, err := buildDatasetValuePlan(typ.ItemField())
		if err != nil {
			return nil, fmt.Errorf("map value: %w", err)
		}
		vp.mapKey = keyPlan
		vp.mapValue = valuePlan
		vp.mapKeyString = datasetTypeIsString(typ.KeyType())
	case *arrow.ListType:
		cp, err := buildDatasetValuePlan(typ.ElemField())
		if err != nil {
			return nil, err
		}
		vp.elem = cp
	case *arrow.LargeListType:
		cp, err := buildDatasetValuePlan(typ.ElemField())
		if err != nil {
			return nil, err
		}
		vp.elem = cp
	case *arrow.ListViewType:
		cp, err := buildDatasetValuePlan(typ.ElemField())
		if err != nil {
			return nil, err
		}
		vp.elem = cp
	case *arrow.LargeListViewType:
		cp, err := buildDatasetValuePlan(typ.ElemField())
		if err != nil {
			return nil, err
		}
		vp.elem = cp
	case *arrow.FixedSizeListType:
		cp, err := buildDatasetValuePlan(typ.ElemField())
		if err != nil {
			return nil, err
		}
		vp.elem = cp
	case arrow.UnionType:
		fields := typ.Fields()
		vp.children = make([]datasetStructField, 0, len(fields))
		for i := range fields {
			cp, err := buildDatasetValuePlan(fields[i])
			if err != nil {
				return nil, fmt.Errorf("union field %q: %w", fields[i].Name, err)
			}
			vp.children = append(vp.children, datasetStructField{index: i, name: fields[i].Name, plan: cp})
		}
	case *arrow.RunEndEncodedType:
		return nil, fmt.Errorf("run-end encoded arrays are not supported for row materialization")
	}
	return vp, nil
}

func datasetTypeIsString(t arrow.DataType) bool {
	switch t.(type) {
	case *arrow.StringType, *arrow.LargeStringType, *arrow.StringViewType:
		return true
	}
	return false
}

func encodeDatasetRow(buf *bytes.Buffer, plan *datasetEncodePlan, rec arrow.RecordBatch, row int) error {
	if plan == nil || rec == nil {
		return fmt.Errorf("missing encode plan or record")
	}
	if row < 0 || int64(row) >= rec.NumRows() {
		return fmt.Errorf("row %d out of range", row)
	}
	buf.WriteByte('{')
	for i, sf := range plan.fields {
		if i > 0 {
			buf.WriteByte(',')
		}
		writeDatasetJSONString(buf, sf.name)
		buf.WriteByte(':')
		if err := encodeDatasetValue(buf, sf.plan, rec.Column(sf.index), row); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}

func encodeDatasetValue(buf *bytes.Buffer, plan *datasetValuePlan, arr arrow.Array, row int) error {
	if plan == nil || arr == nil {
		return fmt.Errorf("missing value plan or array")
	}
	if row < 0 || row >= arr.Len() {
		return fmt.Errorf("row %d out of range for %s array", row, arr.DataType().Name())
	}
	if _, ok := arr.(*array.Null); ok {
		buf.WriteString("null")
		return nil
	}
	if ext, ok := arr.(array.ExtensionArray); ok {
		if arr.IsNull(row) {
			buf.WriteString("null")
			return nil
		}
		if plan.storage == nil {
			return fmt.Errorf("extension array has no storage plan")
		}
		return encodeDatasetValue(buf, plan.storage, ext.Storage(), row)
	}
	if arr.IsNull(row) {
		buf.WriteString("null")
		return nil
	}
	switch a := arr.(type) {
	case *array.Dictionary:
		idx := a.GetValueIndex(row)
		dict := a.Dictionary()
		if plan.dictValue == nil || idx < 0 || idx >= dict.Len() {
			return fmt.Errorf("dictionary value index %d is out of range", idx)
		}
		return encodeDatasetValue(buf, plan.dictValue, dict, idx)
	case *array.Struct:
		buf.WriteByte('{')
		for i, sf := range plan.fields {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeDatasetJSONString(buf, sf.name)
			buf.WriteByte(':')
			if err := encodeDatasetValue(buf, sf.plan, a.Field(sf.index), row); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case *array.Map:
		return encodeDatasetMap(buf, plan, a, row)
	case *array.List:
		return encodeDatasetListRange(buf, plan, a.ListValues(), row, a.ValueOffsets)
	case *array.LargeList:
		return encodeDatasetListRange(buf, plan, a.ListValues(), row, a.ValueOffsets)
	case *array.ListView:
		return encodeDatasetListRange(buf, plan, a.ListValues(), row, a.ValueOffsets)
	case *array.LargeListView:
		return encodeDatasetListRange(buf, plan, a.ListValues(), row, a.ValueOffsets)
	case *array.FixedSizeList:
		return encodeDatasetListRange(buf, plan, a.ListValues(), row, a.ValueOffsets)
	case *array.SparseUnion:
		return encodeDatasetUnion(buf, plan, a, row, row)
	case *array.DenseUnion:
		return encodeDatasetUnion(buf, plan, a, row, int(a.ValueOffset(row)))
	case *array.Boolean:
		if a.Value(row) {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case *array.Int8:
		writeDatasetInt(buf, int64(a.Value(row)))
	case *array.Int16:
		writeDatasetInt(buf, int64(a.Value(row)))
	case *array.Int32:
		writeDatasetInt(buf, int64(a.Value(row)))
	case *array.Int64:
		writeDatasetInt(buf, a.Value(row))
	case *array.Uint8:
		writeDatasetUint(buf, uint64(a.Value(row)))
	case *array.Uint16:
		writeDatasetUint(buf, uint64(a.Value(row)))
	case *array.Uint32:
		writeDatasetUint(buf, uint64(a.Value(row)))
	case *array.Uint64:
		writeDatasetUint(buf, a.Value(row))
	case *array.Float16:
		writeDatasetFloat(buf, float64(a.Value(row).Float32()), 32)
	case *array.Float32:
		writeDatasetFloat(buf, float64(a.Value(row)), 32)
	case *array.Float64:
		writeDatasetFloat(buf, a.Value(row), 64)
	case *array.String:
		writeDatasetJSONString(buf, a.Value(row))
	case *array.LargeString:
		writeDatasetJSONString(buf, a.Value(row))
	case *array.StringView:
		writeDatasetJSONString(buf, a.Value(row))
	case *array.Binary:
		writeDatasetBinary(buf, a.Value(row))
	case *array.LargeBinary:
		writeDatasetBinary(buf, a.Value(row))
	case *array.BinaryView:
		writeDatasetBinary(buf, a.Value(row))
	case *array.FixedSizeBinary:
		writeDatasetBinary(buf, a.Value(row))
	case *array.Date32:
		writeDatasetJSONString(buf, a.Value(row).ToTime().Format("2006-01-02"))
	case *array.Date64:
		writeDatasetJSONString(buf, a.Value(row).ToTime().Format("2006-01-02"))
	case *array.Time32:
		unit := a.DataType().(*arrow.Time32Type).Unit
		writeDatasetJSONString(buf, a.Value(row).ToTime(unit).Format("15:04:05.999999999"))
	case *array.Time64:
		unit := a.DataType().(*arrow.Time64Type).Unit
		writeDatasetJSONString(buf, a.Value(row).ToTime(unit).Format("15:04:05.999999999"))
	case *array.Timestamp:
		unit := a.DataType().(*arrow.TimestampType).Unit
		writeDatasetJSONString(buf, a.Value(row).ToTime(unit).UTC().Format(time.RFC3339Nano))
	case *array.Duration:
		writeDatasetInt(buf, int64(a.Value(row)))
	case *array.MonthInterval:
		writeDatasetJSONString(buf, a.ValueStr(row))
	case *array.DayTimeInterval:
		writeDatasetJSONString(buf, a.ValueStr(row))
	case *array.MonthDayNanoInterval:
		writeDatasetJSONString(buf, a.ValueStr(row))
	case *array.Decimal32:
		scale := a.DataType().(arrow.DecimalType).GetScale()
		writeDatasetDecimal(buf, a.Value(row).ToString(scale))
	case *array.Decimal64:
		scale := a.DataType().(arrow.DecimalType).GetScale()
		writeDatasetDecimal(buf, a.Value(row).ToString(scale))
	case *array.Decimal128:
		scale := a.DataType().(arrow.DecimalType).GetScale()
		writeDatasetDecimal(buf, a.Value(row).ToString(scale))
	case *array.Decimal256:
		scale := a.DataType().(arrow.DecimalType).GetScale()
		writeDatasetDecimal(buf, a.Value(row).ToString(scale))
	default:
		return fmt.Errorf("unsupported Arrow array type %s", arr.DataType().Name())
	}
	return nil
}

func encodeDatasetMap(buf *bytes.Buffer, plan *datasetValuePlan, a *array.Map, row int) error {
	start, end := a.ValueOffsets(row)
	keys := a.Keys()
	items := a.Items()
	if plan.mapKeyString {
		buf.WriteByte('{')
		for idx := start; idx < end; idx++ {
			if idx > start {
				buf.WriteByte(',')
			}
			key, err := datasetStringAt(keys, int(idx))
			if err != nil {
				return err
			}
			writeDatasetJSONString(buf, key)
			buf.WriteByte(':')
			if err := encodeDatasetValue(buf, plan.mapValue, items, int(idx)); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	}
	buf.WriteByte('[')
	for idx := start; idx < end; idx++ {
		if idx > start {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"key":`)
		if err := encodeDatasetValue(buf, plan.mapKey, keys, int(idx)); err != nil {
			return err
		}
		buf.WriteString(`,"value":`)
		if err := encodeDatasetValue(buf, plan.mapValue, items, int(idx)); err != nil {
			return err
		}
		buf.WriteByte('}')
	}
	buf.WriteByte(']')
	return nil
}

func encodeDatasetListRange(buf *bytes.Buffer, plan *datasetValuePlan, values arrow.Array, row int, offsets func(int) (int64, int64)) error {
	if plan.elem == nil {
		return fmt.Errorf("list array has no element plan")
	}
	start, end := offsets(row)
	buf.WriteByte('[')
	for idx := start; idx < end; idx++ {
		if idx > start {
			buf.WriteByte(',')
		}
		if err := encodeDatasetValue(buf, plan.elem, values, int(idx)); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

type datasetUnionArray interface {
	arrow.Array
	ChildID(i int) int
	Field(pos int) arrow.Array
}

func encodeDatasetUnion(buf *bytes.Buffer, plan *datasetValuePlan, u datasetUnionArray, row, childRow int) error {
	childIdx := u.ChildID(row)
	if childIdx < 0 || childIdx >= len(plan.children) {
		return fmt.Errorf("union child id %d is out of range", childIdx)
	}
	child := plan.children[childIdx]
	childArr := u.Field(childIdx)
	if childArr == nil {
		return fmt.Errorf("union child %d is nil", childIdx)
	}
	buf.WriteByte('{')
	writeDatasetJSONString(buf, child.name)
	buf.WriteByte(':')
	if err := encodeDatasetValue(buf, child.plan, childArr, childRow); err != nil {
		return err
	}
	buf.WriteByte('}')
	return nil
}

func datasetStringAt(arr arrow.Array, row int) (string, error) {
	if row < 0 || row >= arr.Len() {
		return "", fmt.Errorf("map key row %d out of range", row)
	}
	if arr.IsNull(row) {
		return "", fmt.Errorf("map key is null")
	}
	switch a := arr.(type) {
	case *array.String:
		return a.Value(row), nil
	case *array.LargeString:
		return a.Value(row), nil
	case *array.StringView:
		return a.Value(row), nil
	case *array.Dictionary:
		idx := a.GetValueIndex(row)
		return datasetStringAt(a.Dictionary(), idx)
	default:
		return "", fmt.Errorf("map key type %s cannot be encoded as a JSON object key", arr.DataType().Name())
	}
}

func writeDatasetInt(buf *bytes.Buffer, v int64) {
	var tmp [24]byte
	buf.Write(strconv.AppendInt(tmp[:0], v, 10))
}

func writeDatasetUint(buf *bytes.Buffer, v uint64) {
	var tmp [24]byte
	buf.Write(strconv.AppendUint(tmp[:0], v, 10))
}

func writeDatasetFloat(buf *bytes.Buffer, v float64, bits int) {
	switch {
	case math.IsNaN(v):
		writeDatasetJSONString(buf, "NaN")
	case math.IsInf(v, 1):
		writeDatasetJSONString(buf, "Infinity")
	case math.IsInf(v, -1):
		writeDatasetJSONString(buf, "-Infinity")
	default:
		buf.WriteString(strconv.FormatFloat(v, 'g', -1, bits))
	}
}

func writeDatasetDecimal(buf *bytes.Buffer, s string) {
	if isCanonicalJSONNumber(s) {
		buf.WriteString(s)
	} else {
		writeDatasetJSONString(buf, s)
	}
}

func writeDatasetBinary(buf *bytes.Buffer, data []byte) {
	writeDatasetJSONString(buf, base64.StdEncoding.EncodeToString(data))
}

func writeDatasetJSONString(buf *bytes.Buffer, s string) {
	const hexdigits = "0123456789abcdef"
	buf.WriteByte('"')
	start := 0
	for i := range len(s) {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			buf.WriteString(s[start:i])
		}
		switch c {
		case '"':
			buf.WriteString(`\"`)
		case '\\':
			buf.WriteString(`\\`)
		case '\b':
			buf.WriteString(`\b`)
		case '\f':
			buf.WriteString(`\f`)
		case '\n':
			buf.WriteString(`\n`)
		case '\r':
			buf.WriteString(`\r`)
		case '\t':
			buf.WriteString(`\t`)
		default:
			buf.WriteString(`\u00`)
			buf.WriteByte(hexdigits[c>>4])
			buf.WriteByte(hexdigits[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		buf.WriteString(s[start:])
	}
	buf.WriteByte('"')
}
