package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/apache/arrow-go/v18/arrow"
)

// DatasetSchema is the deterministic, format-neutral schema description for a
// Parquet or Arrow dataset materialized by the dataset connector adapter.
// It preserves nested column structure (struct fields, list elements, map
// key/value pairs, union branches) and the physical/logical type details that
// affect materialized row encoding.
type DatasetSchema struct {
	Fields []DatasetField `json:"fields"`
}

// DatasetField describes one top-level or nested dataset column.
type DatasetField struct {
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Nullable   bool           `json:"nullable"`
	Children   []DatasetField `json:"children,omitempty"`
	Dictionary bool           `json:"dictionary,omitempty"`
	Extension  string         `json:"extension,omitempty"`
	UnionMode  string         `json:"unionMode,omitempty"`
	TimeUnit   string         `json:"timeUnit,omitempty"`
	Timezone   string         `json:"timezone,omitempty"`
	Precision  int            `json:"precision,omitempty"`
	Scale      int            `json:"scale,omitempty"`
	FixedSize  int            `json:"fixedSize,omitempty"`
	ByteWidth  int            `json:"byteWidth,omitempty"`
}

func normalizeDatasetSchema(s DatasetSchema) DatasetSchema {
	if len(s.Fields) == 0 {
		s.Fields = []DatasetField{}
		return s
	}
	out := make([]DatasetField, len(s.Fields))
	for i, f := range s.Fields {
		out[i] = normalizeDatasetField(f)
	}
	s.Fields = out
	return s
}

func normalizeDatasetField(f DatasetField) DatasetField {
	if len(f.Children) == 0 {
		f.Children = nil
		return f
	}
	children := make([]DatasetField, len(f.Children))
	for i, c := range f.Children {
		children[i] = normalizeDatasetField(c)
	}
	f.Children = children
	return f
}

// Bytes returns deterministic canonical JSON for the schema.
func (s DatasetSchema) Bytes() ([]byte, error) {
	return json.Marshal(normalizeDatasetSchema(s))
}

// Fingerprint returns the lowercase SHA-256 of the canonical schema bytes.
func (s DatasetSchema) Fingerprint() (string, error) {
	b, err := s.Bytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// DatasetSchemaFromArrow converts an Arrow schema into the deterministic
// dataset schema representation. Metadata is intentionally excluded so two
// files with the same logical schema fingerprint identically.
func DatasetSchemaFromArrow(schema *arrow.Schema) (DatasetSchema, error) {
	if schema == nil {
		return DatasetSchema{}, fmt.Errorf("dataset schema is nil")
	}
	out := DatasetSchema{Fields: make([]DatasetField, 0, schema.NumFields())}
	seen := make(map[string]bool, schema.NumFields())
	for i := range schema.NumFields() {
		f := schema.Field(i)
		if f.Name == "" {
			return DatasetSchema{}, fmt.Errorf("dataset schema field %d has an empty name", i)
		}
		if seen[f.Name] {
			return DatasetSchema{}, fmt.Errorf("dataset schema has duplicate field %q", f.Name)
		}
		seen[f.Name] = true
		df, err := datasetFieldFromArrow(f)
		if err != nil {
			return DatasetSchema{}, err
		}
		out.Fields = append(out.Fields, df)
	}
	return normalizeDatasetSchema(out), nil
}

func datasetFieldFromArrow(f arrow.Field) (DatasetField, error) {
	df := DatasetField{Name: f.Name, Nullable: f.Nullable}
	if err := applyArrowType(&df, f.Type); err != nil {
		return DatasetField{}, fmt.Errorf("field %q: %w", f.Name, err)
	}
	return normalizeDatasetField(df), nil
}

func applyArrowType(df *DatasetField, typ arrow.DataType) error {
	if typ == nil {
		return fmt.Errorf("nil Arrow type")
	}
	if ext, ok := typ.(arrow.ExtensionType); ok {
		df.Extension = ext.ExtensionName()
		return applyArrowType(df, ext.StorageType())
	}
	if dict, ok := typ.(*arrow.DictionaryType); ok {
		df.Dictionary = true
		if err := applyArrowType(df, dict.ValueType); err != nil {
			return err
		}
		if df.Type == "struct" || df.Type == "list" || df.Type == "map" || df.Type == "union" || len(df.Children) > 0 {
			return fmt.Errorf("nested dictionary value types are not supported")
		}
		return nil
	}
	switch t := typ.(type) {
	case *arrow.NullType:
		df.Type = "null"
	case *arrow.BooleanType:
		df.Type = "bool"
	case *arrow.Int8Type:
		df.Type = "int8"
	case *arrow.Int16Type:
		df.Type = "int16"
	case *arrow.Int32Type:
		df.Type = "int32"
	case *arrow.Int64Type:
		df.Type = "int64"
	case *arrow.Uint8Type:
		df.Type = "uint8"
	case *arrow.Uint16Type:
		df.Type = "uint16"
	case *arrow.Uint32Type:
		df.Type = "uint32"
	case *arrow.Uint64Type:
		df.Type = "uint64"
	case *arrow.Float16Type:
		df.Type = "float16"
	case *arrow.Float32Type:
		df.Type = "float32"
	case *arrow.Float64Type:
		df.Type = "float64"
	case *arrow.StringType, *arrow.LargeStringType, *arrow.StringViewType:
		df.Type = "string"
	case *arrow.BinaryType, *arrow.LargeBinaryType, *arrow.BinaryViewType:
		df.Type = "binary"
	case *arrow.FixedSizeBinaryType:
		df.Type = "binary"
		df.ByteWidth = t.ByteWidth
	case *arrow.Date32Type:
		df.Type = "date32"
	case *arrow.Date64Type:
		df.Type = "date64"
	case *arrow.Time32Type:
		df.Type = "time32"
		df.TimeUnit = t.Unit.String()
	case *arrow.Time64Type:
		df.Type = "time64"
		df.TimeUnit = t.Unit.String()
	case *arrow.TimestampType:
		df.Type = "timestamp"
		df.TimeUnit = t.Unit.String()
		df.Timezone = t.TimeZone
	case *arrow.DurationType:
		df.Type = "duration"
		df.TimeUnit = t.Unit.String()
	case *arrow.MonthIntervalType:
		df.Type = "interval_months"
	case *arrow.DayTimeIntervalType:
		df.Type = "interval_day_time"
	case *arrow.MonthDayNanoIntervalType:
		df.Type = "interval_month_day_nano"
	case *arrow.Decimal32Type:
		df.Type = "decimal32"
		df.Precision = int(t.Precision)
		df.Scale = int(t.Scale)
	case *arrow.Decimal64Type:
		df.Type = "decimal64"
		df.Precision = int(t.Precision)
		df.Scale = int(t.Scale)
	case *arrow.Decimal128Type:
		df.Type = "decimal128"
		df.Precision = int(t.Precision)
		df.Scale = int(t.Scale)
	case *arrow.Decimal256Type:
		df.Type = "decimal256"
		df.Precision = int(t.Precision)
		df.Scale = int(t.Scale)
	case *arrow.FixedSizeListType:
		df.Type = "fixed_size_list"
		df.FixedSize = int(t.Len())
		child, err := datasetFieldFromArrow(t.ElemField())
		if err != nil {
			return err
		}
		child.Name = "item"
		df.Children = []DatasetField{child}
	case *arrow.ListType:
		df.Type = "list"
		child, err := datasetFieldFromArrow(t.ElemField())
		if err != nil {
			return err
		}
		child.Name = "item"
		df.Children = []DatasetField{child}
	case *arrow.LargeListType:
		df.Type = "list"
		child, err := datasetFieldFromArrow(t.ElemField())
		if err != nil {
			return err
		}
		child.Name = "item"
		df.Children = []DatasetField{child}
	case *arrow.ListViewType:
		df.Type = "list"
		child, err := datasetFieldFromArrow(t.ElemField())
		if err != nil {
			return err
		}
		child.Name = "item"
		df.Children = []DatasetField{child}
	case *arrow.LargeListViewType:
		df.Type = "list"
		child, err := datasetFieldFromArrow(t.ElemField())
		if err != nil {
			return err
		}
		child.Name = "item"
		df.Children = []DatasetField{child}
	case *arrow.StructType:
		df.Type = "struct"
		children := make([]DatasetField, 0, t.NumFields())
		for i := range t.NumFields() {
			child, err := datasetFieldFromArrow(t.Field(i))
			if err != nil {
				return err
			}
			children = append(children, child)
		}
		df.Children = children
	case *arrow.MapType:
		df.Type = "map"
		key, err := datasetFieldFromArrow(t.KeyField())
		if err != nil {
			return err
		}
		value, err := datasetFieldFromArrow(t.ItemField())
		if err != nil {
			return err
		}
		df.Children = []DatasetField{key, value}
	case *arrow.SparseUnionType:
		df.Type = "union"
		df.UnionMode = "sparse"
		children, err := datasetNestedChildren(t.Fields())
		if err != nil {
			return err
		}
		df.Children = children
	case *arrow.DenseUnionType:
		df.Type = "union"
		df.UnionMode = "dense"
		children, err := datasetNestedChildren(t.Fields())
		if err != nil {
			return err
		}
		df.Children = children
	case *arrow.RunEndEncodedType:
		df.Type = "run_end_encoded"
		runEnds, err := datasetFieldFromArrow(arrow.Field{Name: "run_ends", Type: t.RunEnds()})
		if err != nil {
			return err
		}
		values, err := datasetFieldFromArrow(arrow.Field{Name: "values", Type: t.Encoded(), Nullable: t.ValueNullable})
		if err != nil {
			return err
		}
		df.Children = []DatasetField{runEnds, values}
	default:
		if nested, ok := typ.(arrow.NestedType); ok {
			df.Type = typ.Name()
			children, err := datasetNestedChildren(nested.Fields())
			if err != nil {
				return err
			}
			df.Children = children
			return nil
		}
		name := typ.Name()
		if name == "" {
			return fmt.Errorf("unsupported Arrow type %T", typ)
		}
		df.Type = name
	}
	return nil
}

func datasetNestedChildren(fields []arrow.Field) ([]DatasetField, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	out := make([]DatasetField, 0, len(fields))
	for _, f := range fields {
		child, err := datasetFieldFromArrow(f)
		if err != nil {
			return nil, fmt.Errorf("nested field %q: %w", f.Name, err)
		}
		out = append(out, child)
	}
	return out, nil
}
