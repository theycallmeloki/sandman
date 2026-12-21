package connectors

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/arrow-go/v18/parquet"
	"github.com/apache/arrow-go/v18/parquet/compress"
	"github.com/apache/arrow-go/v18/parquet/pqarrow"
)

// datasetFixtureSchema exercises scalar, nullable, and nested columns
// (struct, list, map).
func datasetFixtureSchema() *arrow.Schema {
	return arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64, Nullable: false},
		{Name: "name", Type: arrow.BinaryTypes.String, Nullable: true},
		{Name: "active", Type: arrow.FixedWidthTypes.Boolean, Nullable: false},
		{Name: "score", Type: arrow.PrimitiveTypes.Float64, Nullable: true},
		{Name: "tags", Type: arrow.ListOfField(arrow.Field{Name: "item", Type: arrow.BinaryTypes.String, Nullable: true}), Nullable: true},
		{Name: "meta", Type: arrow.StructOf(
			arrow.Field{Name: "source", Type: arrow.BinaryTypes.String, Nullable: false},
			arrow.Field{Name: "count", Type: arrow.PrimitiveTypes.Int32, Nullable: true},
		), Nullable: true},
		{Name: "attrs", Type: arrow.MapOf(arrow.BinaryTypes.String, arrow.PrimitiveTypes.Int64), Nullable: true},
	}, nil)
}

func datasetLargeSchema() *arrow.Schema {
	return arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64, Nullable: false},
		{Name: "payload", Type: arrow.BinaryTypes.String, Nullable: false},
	}, nil)
}

func datasetIntLabelSchema() *arrow.Schema {
	return arrow.NewSchema([]arrow.Field{
		{Name: "id", Type: arrow.PrimitiveTypes.Int64, Nullable: false},
		{Name: "label", Type: arrow.BinaryTypes.String, Nullable: true},
	}, nil)
}

func datasetIntLabelRecordBatch(mem memory.Allocator, schema *arrow.Schema, ids []int64) arrow.RecordBatch {
	idB := array.NewInt64Builder(mem)
	defer idB.Release()
	labelB := array.NewStringBuilder(mem)
	defer labelB.Release()
	for _, id := range ids {
		idB.Append(id)
		if id%2 == 0 {
			labelB.AppendNull()
		} else {
			labelB.Append(fmt.Sprintf("label-%d", id))
		}
	}
	cols := []arrow.Array{idB.NewArray(), labelB.NewArray()}
	defer func() {
		for _, c := range cols {
			c.Release()
		}
	}()
	return array.NewRecordBatch(schema, cols, int64(len(ids)))
}

func writeDatasetIntLabelParquet(t *testing.T, path string, ids []int64) {
	t.Helper()
	schema := datasetIntLabelSchema()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create simple parquet fixture: %v", err)
	}
	w, err := pqarrow.NewFileWriter(schema, f,
		parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Snappy)),
		pqarrow.NewArrowWriterProperties(pqarrow.WithStoreSchema()))
	if err != nil {
		_ = f.Close()
		t.Fatalf("simple parquet writer: %v", err)
	}
	rec := datasetIntLabelRecordBatch(memory.NewGoAllocator(), schema, ids)
	err = w.Write(rec)
	rec.Release()
	if err != nil {
		_ = w.Close()
		_ = f.Close()
		t.Fatalf("write simple parquet: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close simple parquet writer: %v", err)
	}
}

func writeDatasetIntLabelArrow(t *testing.T, path string, ids []int64) {
	t.Helper()
	schema := datasetIntLabelSchema()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create simple arrow fixture: %v", err)
	}
	w, err := ipc.NewFileWriter(f, ipc.WithSchema(schema))
	if err != nil {
		_ = f.Close()
		t.Fatalf("simple arrow writer: %v", err)
	}
	rec := datasetIntLabelRecordBatch(memory.NewGoAllocator(), schema, ids)
	err = w.Write(rec)
	rec.Release()
	if err != nil {
		_ = w.Close()
		_ = f.Close()
		t.Fatalf("write simple arrow: %v", err)
	}
	if err := w.Close(); err != nil {
		_ = f.Close()
		t.Fatalf("close simple arrow writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close simple arrow: %v", err)
	}
}

func datasetFixtureRecordBatch(mem memory.Allocator, schema *arrow.Schema, ids []int64, payloadLen int) arrow.RecordBatch {
	listField := schema.Field(4)
	listType := listField.Type.(*arrow.ListType)
	structType := schema.Field(5).Type.(*arrow.StructType)

	idB := array.NewInt64Builder(mem)
	defer idB.Release()
	nameB := array.NewStringBuilder(mem)
	defer nameB.Release()
	activeB := array.NewBooleanBuilder(mem)
	defer activeB.Release()
	scoreB := array.NewFloat64Builder(mem)
	defer scoreB.Release()
	tagsB := array.NewListBuilderWithField(mem, listType.ElemField())
	defer tagsB.Release()
	tagValues := tagsB.ValueBuilder().(*array.StringBuilder)
	metaB := array.NewStructBuilder(mem, structType)
	defer metaB.Release()
	metaSource := metaB.FieldBuilder(0).(*array.StringBuilder)
	metaCount := metaB.FieldBuilder(1).(*array.Int32Builder)
	attrsB := array.NewMapBuilder(mem, arrow.BinaryTypes.String, arrow.PrimitiveTypes.Int64, false)
	defer attrsB.Release()
	attrKeys := attrsB.KeyBuilder().(*array.StringBuilder)
	attrValues := attrsB.ItemBuilder().(*array.Int64Builder)

	pad := strings.Repeat("x", boundedPayloadLen(payloadLen))
	for _, id := range ids {
		idB.Append(id)
		if id%17 == 0 {
			nameB.AppendNull()
		} else {
			nameB.Append(fmt.Sprintf("name-%06d-%s", id, pad))
		}
		activeB.Append(id%2 == 0)
		if id%11 == 0 {
			scoreB.AppendNull()
		} else {
			scoreB.Append(float64(id) / 2.0)
		}
		tagsValid := id%5 != 0
		tagsB.Append(tagsValid)
		if tagsValid {
			tagValues.Append(fmt.Sprintf("t%d", id%3))
			tagValues.Append("common")
		}
		metaValid := id%7 != 0
		metaB.Append(metaValid)
		metaSource.Append(fmt.Sprintf("src-%06d", id))
		if id%4 == 0 {
			metaCount.AppendNull()
		} else {
			metaCount.Append(int32(id % 100))
		}
		attrsValid := id%13 != 0
		attrsB.Append(attrsValid)
		if attrsValid {
			attrKeys.Append("a")
			attrValues.Append(id)
			attrKeys.Append("b")
			attrValues.Append(id * 2)
		}
	}
	cols := []arrow.Array{
		idB.NewArray(),
		nameB.NewArray(),
		activeB.NewArray(),
		scoreB.NewArray(),
		tagsB.NewArray(),
		metaB.NewArray(),
		attrsB.NewArray(),
	}
	defer func() {
		for _, c := range cols {
			c.Release()
		}
	}()
	return array.NewRecordBatch(schema, cols, int64(len(ids)))
}

func boundedPayloadLen(n int) int {
	if n < 1 {
		return 1
	}
	return n
}

func datasetLargeRecordBatch(mem memory.Allocator, schema *arrow.Schema, ids []int64, payloadLen int) arrow.RecordBatch {
	idB := array.NewInt64Builder(mem)
	defer idB.Release()
	payloadB := array.NewStringBuilder(mem)
	defer payloadB.Release()
	pad := strings.Repeat("z", boundedPayloadLen(payloadLen))
	for _, id := range ids {
		idB.Append(id)
		payloadB.Append(fmt.Sprintf("row-%08d-%s", id, pad))
	}
	cols := []arrow.Array{idB.NewArray(), payloadB.NewArray()}
	defer func() {
		for _, c := range cols {
			c.Release()
		}
	}()
	return array.NewRecordBatch(schema, cols, int64(len(ids)))
}

func writeDatasetParquetFixture(t *testing.T, path string, schema *arrow.Schema, ids []int64, batchRows, payloadLen int, large bool) {
	t.Helper()
	if batchRows <= 0 {
		batchRows = 1024
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create parquet fixture: %v", err)
	}
	w, err := pqarrow.NewFileWriter(schema, f,
		parquet.NewWriterProperties(parquet.WithCompression(compress.Codecs.Snappy)),
		pqarrow.NewArrowWriterProperties(pqarrow.WithStoreSchema()))
	if err != nil {
		_ = f.Close()
		t.Fatalf("parquet writer: %v", err)
	}
	mem := memory.NewGoAllocator()
	for start := 0; start < len(ids); start += batchRows {
		end := start + batchRows
		if end > len(ids) {
			end = len(ids)
		}
		var rec arrow.RecordBatch
		if large {
			rec = datasetLargeRecordBatch(mem, schema, ids[start:end], payloadLen)
		} else {
			rec = datasetFixtureRecordBatch(mem, schema, ids[start:end], payloadLen)
		}
		err := w.Write(rec)
		rec.Release()
		if err != nil {
			_ = w.Close()
			_ = f.Close()
			t.Fatalf("write parquet rows: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close parquet writer: %v", err)
	}
}

func writeDatasetArrowFixture(t *testing.T, path string, schema *arrow.Schema, ids []int64, batchRows, payloadLen int, large bool) {
	t.Helper()
	if batchRows <= 0 {
		batchRows = 1024
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create arrow fixture: %v", err)
	}
	w, err := ipc.NewFileWriter(f, ipc.WithSchema(schema))
	if err != nil {
		_ = f.Close()
		t.Fatalf("arrow writer: %v", err)
	}
	mem := memory.NewGoAllocator()
	for start := 0; start < len(ids); start += batchRows {
		end := start + batchRows
		if end > len(ids) {
			end = len(ids)
		}
		var rec arrow.RecordBatch
		if large {
			rec = datasetLargeRecordBatch(mem, schema, ids[start:end], payloadLen)
		} else {
			rec = datasetFixtureRecordBatch(mem, schema, ids[start:end], payloadLen)
		}
		err := w.Write(rec)
		rec.Release()
		if err != nil {
			_ = w.Close()
			_ = f.Close()
			t.Fatalf("write arrow rows: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		_ = f.Close()
		t.Fatalf("close arrow writer: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close arrow file: %v", err)
	}
}

// datasetPeakAllocator tracks live Arrow allocations and the peak live bytes.
type datasetPeakAllocator struct {
	base  memory.Allocator
	cur   int64
	peak  int64
	total int64
}

func newDatasetPeakAllocator() *datasetPeakAllocator {
	return &datasetPeakAllocator{base: memory.NewGoAllocator()}
}

func (a *datasetPeakAllocator) Allocate(size int) []byte {
	a.cur += int64(size)
	a.total += int64(size)
	if a.cur > a.peak {
		a.peak = a.cur
	}
	return a.base.Allocate(size)
}

func (a *datasetPeakAllocator) Reallocate(size int, b []byte) []byte {
	a.cur += int64(size - len(b))
	a.total += int64(size)
	if a.cur > a.peak {
		a.peak = a.cur
	}
	return a.base.Reallocate(size, b)
}

func (a *datasetPeakAllocator) Free(b []byte) {
	a.cur -= int64(len(b))
	a.base.Free(b)
}

type datasetCountingWriter struct {
	n int64
}

func (w *datasetCountingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

var _ io.Writer = (*datasetCountingWriter)(nil)
