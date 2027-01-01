package contracts

// Strict owner of the DatasetContract v1 document grammar and semantic
// validation (ADR 0011). The JSON Schema in docs/dataset-contract.schema.json
// is a normative mirror; this parser is the source of truth. Unknown fields
// at any level, duplicate JSON keys, wrong scalar types, unknown formats or
// types, invalid durations/sizes, and unsafe paths are deterministic
// validation diagnostics.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
)

const (
	// MaxDocumentBytes bounds an uploaded contract document.
	MaxDocumentBytes = 2 << 20
	// MaxDiagnostics bounds validation diagnostics.
	MaxDiagnostics = 100
	// MaxContractName is the contract name length bound.
	MaxContractName = 64
	// MaxPathGlob is the binding/selection path glob length bound.
	MaxPathGlob = 512
	// MaxAIContextLength bounds field ai_context text.
	MaxAIContextLength = 1024
	// MaxSemanticItems bounds field ai_context synonyms/examples and group_labels.
	MaxSemanticItems = 32
	// MaxSemanticItemLength bounds one synonym/example/display_name string.
	MaxSemanticItemLength = 128
	// MaxGroupLabelLength bounds one group label string.
	MaxGroupLabelLength = 64
)

var (
	aggregationValues      = []string{"sum", "avg", "min", "max", "count", "count_distinct", "median", "stddev", "variance", "none"}
	timeGranularityValues  = []string{"day", "week", "month", "quarter", "year", "auto"}
	desiredDirectionValues = []string{"higher_is_better", "lower_is_better", "neutral"}
)

var (
	contractNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	safeNameRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	fieldNameRE    = regexp.MustCompile(`^[^\x00-\x1f\x7f]+$`)
	labelKeyRE     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._/-]{0,63}$`)
	extensionRE    = regexp.MustCompile(`^\.[A-Za-z0-9][A-Za-z0-9.+_-]{0,14}$`)
	mimeTypeRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,63}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,63}$`)
	durationRE     = regexp.MustCompile(`^(0|[0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`)
)

// ReportFileError constructs a validation report for a file I/O failure.
func ReportFileError(fileName, message string) *client.ContractValidationReport {
	return &client.ContractValidationReport{
		SchemaVersion: client.ContractSchemaVersion,
		Valid:         false,
		Diagnostics: []client.ContractDiagnostic{{
			Code: "io", Message: message,
		}},
	}
}

// ParseFile reads and validates a contract document from path.
func ParseFile(fileName, pathName string) (*client.DatasetContract, *client.ContractValidationReport) {
	info, err := os.Stat(pathName)
	if err != nil {
		return &client.DatasetContract{}, ReportFileError(fileName, fmt.Sprintf("cannot read contract file: %v", err))
	}
	if info.IsDir() {
		return &client.DatasetContract{}, ReportFileError(fileName, "contract path is a directory; pass a contract JSON document")
	}
	if info.Size() > MaxDocumentBytes {
		return &client.DatasetContract{}, ReportFileError(fileName, fmt.Sprintf("contract document is %d bytes; the limit is %d bytes", info.Size(), MaxDocumentBytes))
	}
	data, err := os.ReadFile(pathName)
	if err != nil {
		return &client.DatasetContract{}, ReportFileError(fileName, fmt.Sprintf("cannot read contract file: %v", err))
	}
	return Parse(fileName, data)
}

// Parse strictly parses and validates one DatasetContract document.
func Parse(fileName string, data []byte) (*client.DatasetContract, *client.ContractValidationReport) {
	rep := &client.ContractValidationReport{
		SchemaVersion: client.ContractSchemaVersion,
		Valid:         false,
		Diagnostics:   []client.ContractDiagnostic{},
	}
	if len(data) > MaxDocumentBytes {
		addDiag(rep, "file_too_large", "", fmt.Sprintf("contract document is %d bytes; the limit is %d bytes", len(data), MaxDocumentBytes))
		return &client.DatasetContract{}, rep
	}
	if len(bytes.TrimSpace(data)) == 0 {
		addDiag(rep, "syntax", "", "contract document is empty")
		return &client.DatasetContract{}, rep
	}
	value, parseDiags := decodeStrictJSON(data)
	rep.Diagnostics = append(rep.Diagnostics, parseDiags...)
	if value == nil {
		if len(rep.Diagnostics) == 0 {
			addDiag(rep, "syntax", "", "contract document is not a JSON object")
		}
		return &client.DatasetContract{}, rep
	}
	obj, ok := value.(map[string]any)
	if !ok {
		addDiag(rep, "invalid_type", "", "contract document must be a JSON object")
		return &client.DatasetContract{}, rep
	}
	v := &validator{data: data, rep: rep}
	v.validateRoot(obj)
	if len(rep.Diagnostics) > 0 {
		return &client.DatasetContract{}, rep
	}
	var doc client.DatasetContract
	if err := json.Unmarshal(data, &doc); err != nil {
		addDiag(rep, "invalid_value", "", "decode contract document: "+err.Error())
		return &client.DatasetContract{}, rep
	}
	canonical, err := canonicalJSON(value)
	if err != nil {
		addDiag(rep, "invalid_value", "", "canonicalize contract document: "+err.Error())
		return &client.DatasetContract{}, rep
	}
	sum := sha256.Sum256(canonical)
	rep.Hash = hex.EncodeToString(sum[:])
	rep.Name = doc.Name
	rep.APIVersion = doc.APIVersion
	rep.Kind = doc.Kind
	rep.Valid = true
	return &doc, rep
}

func addDiag(rep *client.ContractValidationReport, code, p, msg string) {
	if len(rep.Diagnostics) >= MaxDiagnostics {
		return
	}
	rep.Diagnostics = append(rep.Diagnostics, client.ContractDiagnostic{Code: code, Path: p, Message: msg})
}

type validator struct {
	data []byte
	rep  *client.ContractValidationReport
}

func (v *validator) add(code, p, msg string) {
	addDiag(v.rep, code, p, msg)
}

func (v *validator) object(pathName string, raw any, allowed []string, required []string) (map[string]any, bool) {
	obj, ok := raw.(map[string]any)
	if !ok {
		v.add("invalid_type", pathName, "must be a JSON object")
		return nil, false
	}
	if allowed != nil {
		set := make(map[string]bool, len(allowed))
		for _, k := range allowed {
			set[k] = true
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !set[k] {
				v.add("unknown_field", joinPath(pathName, k), fmt.Sprintf("unknown field %q", k))
			}
		}
	}
	for _, k := range required {
		if _, ok := obj[k]; !ok {
			v.add("missing_required", joinPath(pathName, k), fmt.Sprintf("missing required field %q", k))
		}
	}
	return obj, true
}

func (v *validator) stringField(obj map[string]any, pathName, key string, required bool) (string, bool) {
	raw, ok := obj[key]
	if !ok {
		if required {
			v.add("missing_required", joinPath(pathName, key), fmt.Sprintf("missing required field %q", key))
		}
		return "", false
	}
	s, ok := raw.(string)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be a string")
		return "", false
	}
	return s, true
}

func (v *validator) boolField(obj map[string]any, pathName, key string) (bool, bool) {
	raw, ok := obj[key]
	if !ok {
		return false, false
	}
	b, ok := raw.(bool)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be a boolean")
		return false, false
	}
	return b, true
}

func (v *validator) intField(obj map[string]any, pathName, key string) (int64, bool) {
	raw, ok := obj[key]
	if !ok {
		return 0, false
	}
	n, ok := jsonInt(raw)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be an integer")
		return 0, false
	}
	return n, true
}

func (v *validator) numField(obj map[string]any, pathName, key string) (float64, bool) {
	raw, ok := obj[key]
	if !ok {
		return 0, false
	}
	n, ok := jsonNumber(raw)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be a number")
		return 0, false
	}
	return n, true
}

func (v *validator) enumField(obj map[string]any, pathName, key string, allowed []string) (string, bool) {
	s, ok := v.stringField(obj, pathName, key, false)
	if !ok {
		return "", false
	}
	for _, a := range allowed {
		if s == a {
			return s, true
		}
	}
	v.add("invalid_value", joinPath(pathName, key), fmt.Sprintf("unsupported value %q", s))
	return "", false
}

func jsonInt(raw any) (int64, bool) {
	num, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	s := num.String()
	if strings.ContainsAny(s, ".eE") {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func jsonNumber(raw any) (float64, bool) {
	num, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(num.String(), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func (v *validator) stringArray(obj map[string]any, pathName, key string, maxItems int, unique bool, item func(string, string) bool) ([]string, bool) {
	raw, ok := obj[key]
	if !ok {
		return nil, false
	}
	arr, ok := raw.([]any)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be an array")
		return nil, false
	}
	if maxItems > 0 && len(arr) > maxItems {
		v.add("invalid_value", joinPath(pathName, key), fmt.Sprintf("declares %d items; the limit is %d", len(arr), maxItems))
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(arr))
	for i, itemRaw := range arr {
		itemPath := fmt.Sprintf("%s[%d]", joinPath(pathName, key), i)
		s, ok := itemRaw.(string)
		if !ok {
			v.add("invalid_type", itemPath, "must be a string")
			continue
		}
		if unique && seen[s] {
			v.add("duplicate_name", itemPath, fmt.Sprintf("duplicate item %q", s))
		}
		seen[s] = true
		if item != nil && !item(itemPath, s) {
			continue
		}
		out = append(out, s)
	}
	return out, true
}

func (v *validator) boolArray(obj map[string]any, pathName, key string, maxItems int, allowed []string) ([]string, bool) {
	raw, ok := obj[key]
	if !ok {
		return nil, false
	}
	arr, ok := raw.([]any)
	if !ok {
		v.add("invalid_type", joinPath(pathName, key), "must be an array")
		return nil, false
	}
	if len(arr) > maxItems {
		v.add("invalid_value", joinPath(pathName, key), fmt.Sprintf("declares %d items; the limit is %d", len(arr), maxItems))
	}
	allow := map[string]bool{}
	for _, a := range allowed {
		allow[a] = true
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(arr))
	for i, itemRaw := range arr {
		itemPath := fmt.Sprintf("%s[%d]", joinPath(pathName, key), i)
		s, ok := itemRaw.(string)
		if !ok {
			v.add("invalid_type", itemPath, "must be a string")
			continue
		}
		if !allow[s] {
			v.add("invalid_value", itemPath, fmt.Sprintf("unsupported value %q", s))
			continue
		}
		if seen[s] {
			v.add("duplicate_name", itemPath, fmt.Sprintf("duplicate value %q", s))
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, true
}

var (
	rootAllowed = []string{
		"apiVersion", "kind", "name", "description", "labels", "format",
		"schema", "compatibility", "expectations", "quality",
	}
	rootRequired = []string{"apiVersion", "kind", "name", "format", "compatibility", "expectations"}
)

func (v *validator) validateRoot(obj map[string]any) {
	if _, ok := v.object("", obj, rootAllowed, rootRequired); !ok {
		return
	}
	if s, ok := v.stringField(obj, "", "apiVersion", true); ok && s != client.ContractAPIVersion {
		v.add("invalid_value", "apiVersion", fmt.Sprintf("apiVersion must be %q", client.ContractAPIVersion))
	}
	if s, ok := v.stringField(obj, "", "kind", true); ok && s != client.ContractKind {
		v.add("invalid_value", "kind", fmt.Sprintf("kind must be %q", client.ContractKind))
	}
	if s, ok := v.stringField(obj, "", "name", true); ok {
		if len(s) > MaxContractName || !contractNameRE.MatchString(s) || strings.Contains(s, "..") {
			v.add("invalid_value", "name", "contract name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$ and must not contain '..'")
		}
	}
	if s, ok := v.stringField(obj, "", "description", false); ok && len(s) > 1024 {
		v.add("invalid_value", "description", "must be at most 1024 characters")
	}
	if raw, ok := obj["labels"]; ok {
		v.validateLabels("labels", raw)
	}
	if raw, ok := obj["format"]; ok {
		v.validateFormat("format", raw)
	}
	if raw, ok := obj["schema"]; ok {
		v.validateSchema("schema", raw)
	}
	if raw, ok := obj["compatibility"]; ok {
		v.validateCompatibility("compatibility", raw)
	}
	if raw, ok := obj["expectations"]; ok {
		v.validateExpectations("expectations", raw, obj)
	}
	if raw, ok := obj["quality"]; ok {
		v.validateQuality("quality", raw)
	}
	// Cross-field: structured formats require schema; CSV/TSV dialect fields
	// are only valid on compatible formats.
	formatObj, _ := obj["format"].(map[string]any)
	if formatObj != nil {
		formatType, _ := formatObj["type"].(string)
		_, hasSchema := obj["schema"]
		if isStructuredFormat(formatType) && !hasSchema {
			v.add("missing_required", "schema", fmt.Sprintf("format %q is structured and requires schema", formatType))
		}
		if !isDelimitedFormat(formatType) {
			for _, key := range []string{"delimiter", "header", "quote", "escape"} {
				if _, ok := formatObj[key]; ok {
					v.add("invalid_value", "format."+key, fmt.Sprintf("%s is only valid for csv/tsv formats", key))
				}
			}
		}
		if formatType != "image" && formatType != "binary" && formatType != "text" {
			if _, ok := formatObj["mimeTypes"]; ok {
				v.add("invalid_value", "format.mimeTypes", "mimeTypes is only valid for text, image, or binary formats")
			}
		}
	}
}

func (v *validator) validateLabels(pathName string, raw any) {
	obj, ok := raw.(map[string]any)
	if !ok {
		v.add("invalid_type", pathName, "must be a JSON object")
		return
	}
	if len(obj) > 64 {
		v.add("invalid_value", pathName, fmt.Sprintf("declares %d labels; the limit is 64", len(obj)))
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		kp := joinPath(pathName, k)
		if len(k) < 1 || len(k) > 64 || !labelKeyRE.MatchString(k) {
			v.add("invalid_value", kp, "label key must match ^[A-Za-z][A-Za-z0-9._/-]{0,63}$")
		}
		val, ok := obj[k].(string)
		if !ok {
			v.add("invalid_type", kp, "label value must be a string")
			continue
		}
		if len(val) > 256 {
			v.add("invalid_value", kp, "label value must be at most 256 characters")
		}
	}
}

var formatAllowed = []string{"type", "extensions", "encoding", "compression", "delimiter", "header", "quote", "escape", "mimeTypes"}

func isStructuredFormat(t string) bool {
	switch t {
	case "csv", "tsv", "json", "jsonl", "parquet", "arrow":
		return true
	}
	return false
}

func isDelimitedFormat(t string) bool { return t == "csv" || t == "tsv" }

func (v *validator) validateFormat(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, formatAllowed, []string{"type"})
	if !ok {
		return
	}
	ft, ok := v.stringField(obj, pathName, "type", true)
	if ok {
		switch ft {
		case "csv", "tsv", "json", "jsonl", "parquet", "arrow", "text", "image", "binary":
		default:
			v.add("invalid_value", pathName+".type", fmt.Sprintf("unsupported format type %q", ft))
		}
	}
	if _, ok := obj["extensions"]; ok {
		v.stringArray(obj, pathName, "extensions", 64, true, func(p, s string) bool {
			if len(s) < 2 || len(s) > 16 || !extensionRE.MatchString(s) {
				v.add("invalid_value", p, "extension must be dot-prefixed and match ^\\.[A-Za-z0-9][A-Za-z0-9.+_-]{0,14}$")
				return false
			}
			return true
		})
	}
	if s, ok := v.stringField(obj, pathName, "encoding", false); ok {
		switch s {
		case "utf-8", "utf-16le", "utf-16be", "iso-8859-1":
		default:
			v.add("invalid_value", pathName+".encoding", fmt.Sprintf("unsupported encoding %q", s))
		}
	}
	if s, ok := v.stringField(obj, pathName, "compression", false); ok {
		switch s {
		case "none", "gzip", "zstd", "snappy", "lz4":
		default:
			v.add("invalid_value", pathName+".compression", fmt.Sprintf("unsupported compression %q", s))
		}
	}
	for _, key := range []string{"delimiter", "quote", "escape"} {
		if s, ok := v.stringField(obj, pathName, key, false); ok {
			if utf8.RuneCountInString(s) != 1 {
				v.add("invalid_value", pathName+"."+key, "must be a single character")
			}
		}
	}
	v.boolField(obj, pathName, "header")
	if rawMime, ok := obj["mimeTypes"]; ok {
		arr, ok := rawMime.([]any)
		if !ok {
			v.add("invalid_type", pathName+".mimeTypes", "must be an array")
		} else {
			if len(arr) > 32 {
				v.add("invalid_value", pathName+".mimeTypes", fmt.Sprintf("declares %d mime types; the limit is 32", len(arr)))
			}
			seen := map[string]bool{}
			for i, item := range arr {
				ip := fmt.Sprintf("%s.mimeTypes[%d]", pathName, i)
				s, ok := item.(string)
				if !ok {
					v.add("invalid_type", ip, "must be a string")
					continue
				}
				if len(s) > 128 || !mimeTypeRE.MatchString(s) {
					v.add("invalid_value", ip, "invalid MIME type")
				}
				if seen[s] {
					v.add("duplicate_name", ip, fmt.Sprintf("duplicate MIME type %q", s))
				}
				seen[s] = true
			}
		}
	}
}

var schemaAllowed = []string{"fields", "primaryKey", "partitionBy", "uniqueKeys", "foreignKeys", "allowExtraFields"}

type schemaFieldMeta struct {
	rawType any
	unique  bool
}

func (v *validator) validateSchema(pathName string, raw any) *client.ContractSchema {
	obj, ok := v.object(pathName, raw, schemaAllowed, []string{"fields"})
	if !ok {
		return nil
	}
	fieldNames := map[string]bool{}
	fieldMeta := map[string]schemaFieldMeta{}
	if fieldsRaw, ok := obj["fields"]; ok {
		arr, ok := fieldsRaw.([]any)
		if !ok {
			v.add("invalid_type", pathName+".fields", "must be an array")
		} else {
			if len(arr) < 1 {
				v.add("invalid_value", pathName+".fields", "must declare at least one field")
			}
			if len(arr) > 2048 {
				v.add("invalid_value", pathName+".fields", fmt.Sprintf("declares %d fields; the limit is 2048", len(arr)))
			}
			seen := map[string]bool{}
			for i, f := range arr {
				fp := fmt.Sprintf("%s.fields[%d]", pathName, i)
				name := v.validateField(fp, f, map[string]bool{})
				if name != "" {
					if seen[name] {
						v.add("duplicate_name", fp+".name", fmt.Sprintf("duplicate field name %q", name))
					}
					seen[name] = true
					fieldNames[name] = true
					if fm, ok := f.(map[string]any); ok {
						meta := schemaFieldMeta{rawType: fm["type"]}
						if c, ok := fm["constraints"].(map[string]any); ok {
							if u, ok := c["unique"].(bool); ok {
								meta.unique = u
							}
						}
						fieldMeta[name] = meta
					}
				}
			}
		}
	}
	var primaryKey []string
	for _, key := range []string{"primaryKey", "partitionBy"} {
		if _, ok := obj[key]; ok {
			names, _ := v.stringArray(obj, pathName, key, 16, true, func(p, s string) bool {
				if !validFieldName(s) {
					v.add("invalid_value", p, "invalid field name")
					return false
				}
				if !fieldNames[s] {
					v.add("invalid_value", p, fmt.Sprintf("%s references undeclared field %q", key, s))
					return false
				}
				return true
			})
			if key == "primaryKey" {
				primaryKey = names
			}
		}
	}
	uniqueKeySets := v.validateUniqueKeys(pathName, obj, fieldNames)
	v.validateForeignKeys(pathName, obj, fieldNames, fieldMeta, primaryKey, uniqueKeySets)
	v.boolField(obj, pathName, "allowExtraFields")
	return &client.ContractSchema{}
}

func (v *validator) validateUniqueKeys(pathName string, obj map[string]any, fieldNames map[string]bool) [][]string {
	rawKeys, ok := obj["uniqueKeys"]
	if !ok {
		return nil
	}
	arr, ok := rawKeys.([]any)
	if !ok {
		v.add("invalid_type", joinPath(pathName, "uniqueKeys"), "must be an array")
		return nil
	}
	if len(arr) > 64 {
		v.add("invalid_value", joinPath(pathName, "uniqueKeys"), fmt.Sprintf("declares %d unique keys; the limit is 64", len(arr)))
	}
	var sets [][]string
	names := map[string]bool{}
	sigs := map[string]bool{}
	for i, rawKey := range arr {
		kp := fmt.Sprintf("%s.uniqueKeys[%d]", pathName, i)
		keyObj, ok := v.object(kp, rawKey, []string{"name", "fields"}, []string{"fields"})
		if !ok {
			continue
		}
		if name, ok := v.stringField(keyObj, kp, "name", false); ok {
			if len(name) < 1 || len(name) > 128 || !safeNameRE.MatchString(name) {
				v.add("invalid_value", kp+".name", "unique key name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
			} else if names[name] {
				v.add("duplicate_name", kp+".name", fmt.Sprintf("duplicate unique key name %q", name))
			}
			names[name] = true
		}
		fields, _ := v.stringArray(keyObj, kp, "fields", 16, true, func(p, s string) bool {
			if !validFieldName(s) {
				v.add("invalid_value", p, "invalid field name")
				return false
			}
			if !fieldNames[s] {
				v.add("invalid_value", p, fmt.Sprintf("uniqueKeys references undeclared field %q", s))
				return false
			}
			return true
		})
		if len(fields) == 0 {
			v.add("invalid_value", kp+".fields", "unique key must reference at least one field")
			continue
		}
		sig := strings.Join(sortedStrings(fields), "\x1f")
		if sigs[sig] {
			v.add("duplicate_name", kp+".fields", fmt.Sprintf("duplicate unique key over fields %s", strings.Join(fields, ",")))
		}
		sigs[sig] = true
		sets = append(sets, fields)
	}
	return sets
}

func (v *validator) validateForeignKeys(pathName string, obj map[string]any, fieldNames map[string]bool, meta map[string]schemaFieldMeta, primaryKey []string, uniqueKeySets [][]string) {
	rawFKs, ok := obj["foreignKeys"]
	if !ok {
		return
	}
	arr, ok := rawFKs.([]any)
	if !ok {
		v.add("invalid_type", joinPath(pathName, "foreignKeys"), "must be an array")
		return
	}
	if len(arr) > 64 {
		v.add("invalid_value", joinPath(pathName, "foreignKeys"), fmt.Sprintf("declares %d foreign keys; the limit is 64", len(arr)))
	}
	names := map[string]bool{}
	for i, rawFK := range arr {
		fp := fmt.Sprintf("%s.foreignKeys[%d]", pathName, i)
		fk, ok := v.object(fp, rawFK, []string{"name", "fields", "references"}, []string{"fields", "references"})
		if !ok {
			continue
		}
		if name, ok := v.stringField(fk, fp, "name", false); ok {
			if len(name) < 1 || len(name) > 128 || !safeNameRE.MatchString(name) {
				v.add("invalid_value", fp+".name", "foreign key name must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")
			} else if names[name] {
				v.add("duplicate_name", fp+".name", fmt.Sprintf("duplicate foreign key name %q", name))
			}
			names[name] = true
		}
		checkFields := func(key string) []string {
			fields, _ := v.stringArray(fk, fp, key, 16, true, func(p, s string) bool {
				if !validFieldName(s) {
					v.add("invalid_value", p, "invalid field name")
					return false
				}
				if !fieldNames[s] {
					v.add("invalid_value", p, fmt.Sprintf("foreignKeys %s references undeclared field %q", key, s))
					return false
				}
				return true
			})
			if len(fields) == 0 {
				v.add("invalid_value", fp+"."+key, "foreign key must reference at least one field")
			}
			return fields
		}
		local := checkFields("fields")
		refs := checkFields("references")
		if len(local) > 0 && len(refs) > 0 {
			if len(local) != len(refs) {
				v.add("invalid_value", fp+".references", fmt.Sprintf("foreign key declares %d local fields and %d referenced fields; they must match", len(local), len(refs)))
			} else {
				for j := range local {
					if !schemaFieldTypesCompatible(meta[local[j]].rawType, meta[refs[j]].rawType) {
						v.add("invalid_value", fp+".references",
							fmt.Sprintf("referenced field %q type is not compatible with local field %q", refs[j], local[j]))
					}
				}
				if !schemaUniqueTarget(refs, primaryKey, uniqueKeySets, meta) {
					v.add("invalid_value", fp+".references", "foreign key references must form a primaryKey, uniqueKeys entry, or fields with constraints.unique=true")
				}
			}
		}
	}
}

func sortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func schemaUniqueTarget(refs, primaryKey []string, uniqueKeySets [][]string, meta map[string]schemaFieldMeta) bool {
	key := strings.Join(sortedStrings(refs), "\x1f")
	if len(primaryKey) > 0 && key == strings.Join(sortedStrings(primaryKey), "\x1f") {
		return true
	}
	for _, uk := range uniqueKeySets {
		if key == strings.Join(sortedStrings(uk), "\x1f") {
			return true
		}
	}
	for _, r := range refs {
		if !meta[r].unique {
			return false
		}
	}
	return len(refs) > 0
}

func schemaFieldTypesCompatible(a, b any) bool {
	ca, cb := schemaFieldTypeClass(a), schemaFieldTypeClass(b)
	return ca != "" && ca == cb
}

func schemaFieldTypeClass(raw any) string {
	name := ""
	switch t := raw.(type) {
	case string:
		name = t
	case map[string]any:
		name, _ = t["type"].(string)
	}
	switch name {
	case "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "decimal":
		return "numeric"
	}
	return name
}

func validFieldName(s string) bool {
	return len(s) >= 1 && len(s) <= 256 && fieldNameRE.MatchString(s)
}

var fieldAllowed = []string{"name", "type", "required", "nullable", "description", "constraints", "ai_context", "extended_metadata"}

func (v *validator) validateField(pathName string, raw any, siblingNames map[string]bool) string {
	obj, ok := v.object(pathName, raw, fieldAllowed, []string{"name", "type"})
	if !ok {
		return ""
	}
	name, ok := v.stringField(obj, pathName, "name", true)
	if ok {
		if !validFieldName(name) {
			v.add("invalid_value", pathName+".name", "field name must be 1-256 characters without control characters")
			name = ""
		} else if siblingNames[name] {
			v.add("duplicate_name", pathName+".name", fmt.Sprintf("duplicate field name %q", name))
		} else {
			siblingNames[name] = true
		}
	}
	if rawType, ok := obj["type"]; ok {
		v.validateFieldType(pathName+".type", rawType)
	}
	v.boolField(obj, pathName, "required")
	v.boolField(obj, pathName, "nullable")
	if s, ok := v.stringField(obj, pathName, "description", false); ok && len(s) > 512 {
		v.add("invalid_value", pathName+".description", "must be at most 512 characters")
	}
	if rawC, ok := obj["constraints"]; ok {
		v.validateConstraints(pathName+".constraints", rawC)
	}
	if rawAI, ok := obj["ai_context"]; ok {
		v.validateAIContext(pathName+".ai_context", rawAI)
	}
	if rawEM, ok := obj["extended_metadata"]; ok {
		v.validateExtendedMetadata(pathName+".extended_metadata", rawEM)
	}
	return name
}

var aiContextAllowed = []string{"instructions", "synonyms", "examples"}

func (v *validator) validateAIContext(pathName string, raw any) {
	switch t := raw.(type) {
	case string:
		if len(t) > MaxAIContextLength {
			v.add("invalid_value", pathName, fmt.Sprintf("must be at most %d characters", MaxAIContextLength))
		}
	case map[string]any:
		obj, ok := v.object(pathName, t, aiContextAllowed, nil)
		if !ok {
			return
		}
		if s, ok := v.stringField(obj, pathName, "instructions", false); ok && len(s) > MaxAIContextLength {
			v.add("invalid_value", pathName+".instructions", fmt.Sprintf("must be at most %d characters", MaxAIContextLength))
		}
		for _, key := range []string{"synonyms", "examples"} {
			if _, ok := obj[key]; !ok {
				continue
			}
			v.stringArray(obj, pathName, key, MaxSemanticItems, true, func(p, s string) bool {
				if len(s) < 1 || len(s) > MaxSemanticItemLength || !fieldNameRE.MatchString(s) {
					v.add("invalid_value", p, fmt.Sprintf("must be 1-%d characters without control characters", MaxSemanticItemLength))
					return false
				}
				return true
			})
		}
	default:
		v.add("invalid_type", pathName, "must be a string or JSON object")
	}
}

var extendedMetadataAllowed = []string{
	"display_name", "group_labels", "hidden", "default_aggregation",
	"default_time_granularity", "desired_direction",
}

func (v *validator) validateExtendedMetadata(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, extendedMetadataAllowed, nil)
	if !ok {
		return
	}
	if s, ok := v.stringField(obj, pathName, "display_name", false); ok {
		if len(s) < 1 || len(s) > MaxSemanticItemLength || !fieldNameRE.MatchString(s) {
			v.add("invalid_value", pathName+".display_name", fmt.Sprintf("must be 1-%d characters without control characters", MaxSemanticItemLength))
		}
	}
	if _, ok := obj["group_labels"]; ok {
		v.stringArray(obj, pathName, "group_labels", MaxSemanticItems, true, func(p, s string) bool {
			if len(s) < 1 || len(s) > MaxGroupLabelLength || !fieldNameRE.MatchString(s) {
				v.add("invalid_value", p, fmt.Sprintf("must be 1-%d characters without control characters", MaxGroupLabelLength))
				return false
			}
			return true
		})
	}
	v.boolField(obj, pathName, "hidden")
	v.enumField(obj, pathName, "default_aggregation", aggregationValues)
	v.enumField(obj, pathName, "default_time_granularity", timeGranularityValues)
	v.enumField(obj, pathName, "desired_direction", desiredDirectionValues)
}

var scalarTypes = map[string]bool{
	"boolean": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"float32": true, "float64": true, "string": true, "binary": true,
	"date": true, "time": true, "json": true, "uuid": true,
}

func (v *validator) validateFieldType(pathName string, raw any) {
	switch t := raw.(type) {
	case string:
		if !scalarTypes[t] {
			v.add("invalid_value", pathName, fmt.Sprintf("unsupported scalar type %q", t))
		}
	case map[string]any:
		typeName, ok := t["type"].(string)
		if !ok {
			v.add("invalid_type", pathName+".type", "field type object requires string type")
			return
		}
		switch typeName {
		case "decimal":
			v.object(pathName, t, []string{"type", "precision", "scale"}, []string{"type", "precision", "scale"})
			prec, pok := v.intField(t, pathName, "precision")
			scale, sok := v.intField(t, pathName, "scale")
			if pok && (prec < 1 || prec > 38) {
				v.add("invalid_value", pathName+".precision", "precision must be between 1 and 38")
			}
			if sok && (scale < 0 || scale > 38) {
				v.add("invalid_value", pathName+".scale", "scale must be between 0 and 38")
			}
			if pok && sok && scale > prec {
				v.add("invalid_value", pathName+".scale", "scale must not exceed precision")
			}
		case "timestamp":
			v.object(pathName, t, []string{"type", "unit", "timezone"}, []string{"type"})
			if unit, ok := v.stringField(t, pathName, "unit", false); ok {
				switch unit {
				case "seconds", "millis", "micros", "nanos":
				default:
					v.add("invalid_value", pathName+".unit", fmt.Sprintf("unsupported timestamp unit %q", unit))
				}
			}
			if tz, ok := v.stringField(t, pathName, "timezone", false); ok {
				if len(tz) > 64 {
					v.add("invalid_value", pathName+".timezone", "must be at most 64 characters")
				} else if tz != "UTC" {
					v.add("invalid_value", pathName+".timezone", "only UTC timezone is accepted; local timezone names are rejected")
				}
			}
		case "struct":
			v.object(pathName, t, []string{"type", "fields"}, []string{"type", "fields"})
			if fieldsRaw, ok := t["fields"]; ok {
				arr, ok := fieldsRaw.([]any)
				if !ok {
					v.add("invalid_type", pathName+".fields", "must be an array")
				} else {
					if len(arr) < 1 {
						v.add("invalid_value", pathName+".fields", "must declare at least one field")
					}
					if len(arr) > 2048 {
						v.add("invalid_value", pathName+".fields", fmt.Sprintf("declares %d fields; the limit is 2048", len(arr)))
					}
					sibling := map[string]bool{}
					for i, f := range arr {
						v.validateField(fmt.Sprintf("%s.fields[%d]", pathName, i), f, sibling)
					}
				}
			}
		case "list":
			v.object(pathName, t, []string{"type", "element"}, []string{"type", "element"})
			if elem, ok := t["element"]; ok {
				v.validateFieldType(pathName+".element", elem)
			}
		case "map":
			v.object(pathName, t, []string{"type", "value"}, []string{"type", "value"})
			if val, ok := t["value"]; ok {
				v.validateFieldType(pathName+".value", val)
			}
		default:
			v.add("invalid_value", pathName+".type", fmt.Sprintf("unsupported field type %q", typeName))
		}
	default:
		v.add("invalid_type", pathName, "field type must be a string or object")
	}
}

var constraintsAllowed = []string{"enum", "minimum", "maximum", "minLength", "maxLength", "pattern", "format", "unique", "minItems", "maxItems"}

func (v *validator) validateConstraints(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, constraintsAllowed, nil)
	if !ok {
		return
	}
	if rawEnum, ok := obj["enum"]; ok {
		arr, ok := rawEnum.([]any)
		if !ok {
			v.add("invalid_type", pathName+".enum", "must be an array")
		} else {
			if len(arr) < 1 || len(arr) > 256 {
				v.add("invalid_value", pathName+".enum", "enum must contain between 1 and 256 values")
			}
			for i, item := range arr {
				switch item.(type) {
				case string, json.Number, bool, nil:
				default:
					v.add("invalid_type", fmt.Sprintf("%s.enum[%d]", pathName, i), "enum values must be scalar")
				}
			}
		}
	}
	for _, key := range []string{"minimum", "maximum"} {
		v.numField(obj, pathName, key)
	}
	for _, key := range []string{"minLength", "maxLength"} {
		if n, ok := v.intField(obj, pathName, key); ok && (n < 0 || n > 1048576) {
			v.add("invalid_value", pathName+"."+key, "must be between 0 and 1048576")
		}
	}
	if minRaw, minOK := obj["minLength"]; minOK {
		if maxRaw, maxOK := obj["maxLength"]; maxOK {
			minV, _ := jsonInt(minRaw)
			maxV, _ := jsonInt(maxRaw)
			if minV > maxV {
				v.add("invalid_value", pathName+".minLength", "minLength must not exceed maxLength")
			}
		}
	}
	if p, ok := v.stringField(obj, pathName, "pattern", false); ok {
		if len(p) < 1 || len(p) > 512 {
			v.add("invalid_value", pathName+".pattern", "pattern must be 1-512 characters")
		} else if _, err := regexp.Compile(p); err != nil {
			v.add("invalid_value", pathName+".pattern", "pattern is not a valid regular expression: "+err.Error())
		}
	}
	if f, ok := v.stringField(obj, pathName, "format", false); ok {
		switch f {
		case "date-time", "date", "time", "email", "uri", "uuid":
		default:
			v.add("invalid_value", pathName+".format", fmt.Sprintf("unsupported format %q", f))
		}
	}
	v.boolField(obj, pathName, "unique")
	for _, key := range []string{"minItems", "maxItems"} {
		if n, ok := v.intField(obj, pathName, key); ok && n < 0 {
			v.add("invalid_value", pathName+"."+key, "must be non-negative")
		}
	}
	if minRaw, minOK := obj["minItems"]; minOK {
		if maxRaw, maxOK := obj["maxItems"]; maxOK {
			minV, _ := jsonInt(minRaw)
			maxV, _ := jsonInt(maxRaw)
			if minV > maxV {
				v.add("invalid_value", pathName+".minItems", "minItems must not exceed maxItems")
			}
		}
	}
	if minRaw, minOK := obj["minimum"]; minOK {
		if maxRaw, maxOK := obj["maximum"]; maxOK {
			minV, _ := jsonNumber(minRaw)
			maxV, _ := jsonNumber(maxRaw)
			if minV > maxV {
				v.add("invalid_value", pathName+".minimum", "minimum must not exceed maximum")
			}
		}
	}
}

var compatAllowed = []string{"mode", "baseline", "onViolation", "rules"}
var compatRuleKeys = []string{
	"allowAddOptionalField", "allowAddRequiredField", "allowRemoveField",
	"allowTypeWiden", "allowTypeNarrow", "allowRequiredToNullable",
	"allowNullableToRequired", "allowConstraintRelax", "allowConstraintTighten",
	"allowReorderFields", "allowFormatOptionChange",
}

func (v *validator) validateCompatibility(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, compatAllowed, []string{"mode"})
	if !ok {
		return
	}
	if mode, ok := v.stringField(obj, pathName, "mode", true); ok {
		switch mode {
		case "backward", "forward", "full", "none":
		default:
			v.add("invalid_value", pathName+".mode", fmt.Sprintf("unsupported compatibility mode %q", mode))
		}
	}
	if b, ok := v.stringField(obj, pathName, "baseline", false); ok {
		if len(b) < 1 || len(b) > 128 {
			v.add("invalid_value", pathName+".baseline", "must be 1-128 characters")
		} else if b != "previous" {
			if _, _, _, err := ParseContractRef(b); err != nil {
				v.add("invalid_value", pathName+".baseline", err.Error())
			}
		}
	}
	if ov, ok := v.stringField(obj, pathName, "onViolation", false); ok {
		switch ov {
		case "fail", "warn":
		default:
			v.add("invalid_value", pathName+".onViolation", fmt.Sprintf("unsupported onViolation %q", ov))
		}
	}
	if rulesRaw, ok := obj["rules"]; ok {
		if rules, ok := v.object(pathName+".rules", rulesRaw, compatRuleKeys, nil); ok {
			for _, k := range compatRuleKeys {
				if _, exists := rules[k]; exists {
					v.boolField(rules, pathName+".rules", k)
				}
			}
		}
	}
}

var expectationsAllowed = []string{"fileCount", "recordCount", "bytes", "fileSizeBytes", "maxNullRatio", "maxRowReduction", "maxDuplicateRatio", "fieldExpectations", "distribution", "freshness", "embedding", "modelEvaluation", "drift"}

func (v *validator) validateExpectations(pathName string, raw any, root map[string]any) {
	obj, ok := v.object(pathName, raw, expectationsAllowed, nil)
	if !ok {
		return
	}
	for _, key := range []string{"fileCount", "recordCount", "bytes", "fileSizeBytes"} {
		if r, ok := obj[key]; ok {
			v.validateIntRange(pathName+"."+key, r)
		}
	}
	for _, key := range []string{"maxNullRatio", "maxRowReduction", "maxDuplicateRatio"} {
		if r, ok := v.numField(obj, pathName, key); ok && (r < 0 || r > 1) {
			v.add("invalid_value", pathName+"."+key, "must be between 0 and 1")
		}
	}
	fieldNames := map[string]bool{}
	if schemaObj, ok := root["schema"].(map[string]any); ok {
		if fields, ok := schemaObj["fields"].([]any); ok {
			for _, fr := range fields {
				if fm, ok := fr.(map[string]any); ok {
					if n, ok := fm["name"].(string); ok {
						fieldNames[n] = true
					}
				}
			}
		}
	}
	if rawFE, ok := obj["fieldExpectations"]; ok {
		fe, ok := rawFE.(map[string]any)
		if !ok {
			v.add("invalid_type", pathName+".fieldExpectations", "must be a JSON object")
		} else {
			if len(fe) > 2048 {
				v.add("invalid_value", pathName+".fieldExpectations", fmt.Sprintf("declares %d fields; the limit is 2048", len(fe)))
			}
			keys := make([]string, 0, len(fe))
			for k := range fe {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				kp := joinPath(pathName+".fieldExpectations", k)
				if !validFieldName(k) {
					v.add("invalid_value", kp, "invalid field name")
				} else if len(fieldNames) > 0 && !fieldNames[k] {
					v.add("invalid_value", kp, fmt.Sprintf("fieldExpectations references undeclared field %q", k))
				}
				v.validateFieldExpectation(kp, fe[k])
			}
		}
	}
	if rawD, ok := obj["distribution"]; ok {
		v.validateDistributionExpectation(pathName+".distribution", rawD, fieldNames)
	}
	if rawE, ok := obj["embedding"]; ok {
		v.validateEmbeddingExpectation(pathName+".embedding", rawE, fieldNames)
	}
	if rawM, ok := obj["modelEvaluation"]; ok {
		v.validateModelEvaluationExpectation(pathName+".modelEvaluation", rawM, fieldNames)
	}
	if rawF, ok := obj["freshness"]; ok {
		if f, ok := v.object(pathName+".freshness", rawF, []string{"field", "maxAge", "relativeTo", "maxFutureSkew"}, []string{"maxAge"}); ok {
			if field, ok := v.stringField(f, pathName+".freshness", "field", false); ok {
				if !validFieldName(field) {
					v.add("invalid_value", pathName+".freshness.field", "invalid field name")
				} else if len(fieldNames) > 0 && !fieldNames[field] {
					v.add("invalid_value", pathName+".freshness.field", fmt.Sprintf("freshness references undeclared field %q", field))
				}
			}
			if age, ok := v.stringField(f, pathName+".freshness", "maxAge", true); ok {
				v.validateDuration(pathName+".freshness.maxAge", age)
			}
			if rel, ok := v.stringField(f, pathName+".freshness", "relativeTo", false); ok {
				switch rel {
				case "commitTime", "evaluationTime":
				default:
					v.add("invalid_value", pathName+".freshness.relativeTo", fmt.Sprintf("unsupported relativeTo %q", rel))
				}
			}
			if skew, ok := v.stringField(f, pathName+".freshness", "maxFutureSkew", false); ok {
				v.validateDuration(pathName+".freshness.maxFutureSkew", skew)
			}
		}
	}
	if rawD, ok := obj["drift"]; ok {
		v.validateDriftPolicy(pathName+".drift", rawD, fieldNames)
	}
}

func (v *validator) validateIntRange(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, []string{"min", "max"}, nil)
	if !ok {
		return
	}
	if len(obj) == 0 {
		v.add("invalid_value", pathName, "range must declare min and/or max")
	}
	min, minOK := v.intField(obj, pathName, "min")
	if minOK && min < 0 {
		v.add("invalid_value", pathName+".min", "must be non-negative")
	}
	max, maxOK := v.intField(obj, pathName, "max")
	if maxOK && max < 0 {
		v.add("invalid_value", pathName+".max", "must be non-negative")
	}
	if minOK && maxOK && min > max {
		v.add("invalid_value", pathName+".min", "min must not exceed max")
	}
}

var fieldExpectationAllowed = []string{"maxNullRatio", "maxDuplicateRatio", "unique", "minimum", "maximum", "allowedValues", "maxDistinctValues"}

func (v *validator) validateFieldExpectation(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, fieldExpectationAllowed, nil)
	if !ok {
		return
	}
	for _, key := range []string{"maxNullRatio", "maxDuplicateRatio"} {
		if r, ok := v.numField(obj, pathName, key); ok && (r < 0 || r > 1) {
			v.add("invalid_value", pathName+"."+key, "must be between 0 and 1")
		}
	}
	v.boolField(obj, pathName, "unique")
	min, minOK := v.numField(obj, pathName, "minimum")
	max, maxOK := v.numField(obj, pathName, "maximum")
	if minOK && maxOK && min > max {
		v.add("invalid_value", pathName+".minimum", "minimum must not exceed maximum")
	}
	if rawAV, ok := obj["allowedValues"]; ok {
		arr, ok := rawAV.([]any)
		if !ok {
			v.add("invalid_type", pathName+".allowedValues", "must be an array")
		} else {
			if len(arr) < 1 || len(arr) > 256 {
				v.add("invalid_value", pathName+".allowedValues", "allowedValues must contain between 1 and 256 values")
			}
			for i, item := range arr {
				switch item.(type) {
				case string, json.Number, bool, nil:
				default:
					v.add("invalid_type", fmt.Sprintf("%s.allowedValues[%d]", pathName, i), "allowedValues must be scalar")
				}
			}
		}
	}
	if n, ok := v.intField(obj, pathName, "maxDistinctValues"); ok && n < 0 {
		v.add("invalid_value", pathName+".maxDistinctValues", "must be non-negative")
	}
}

var distributionExpectationAllowed = []string{
	"enabled", "sampleSize", "maxNullRatioDelta", "maxDistinctRatioDelta",
	"maxMeanShiftRatio", "maxPSI", "maxAddedCategories", "maxRemovedCategories",
	"maxCategoryShareDelta", "numericFields", "categoricalFields",
}

func (v *validator) validateDistributionExpectation(pathName string, raw any, fieldNames map[string]bool) {
	obj, ok := v.object(pathName, raw, distributionExpectationAllowed, nil)
	if !ok {
		return
	}
	v.boolField(obj, pathName, "enabled")
	if n, ok := v.intField(obj, pathName, "sampleSize"); ok && (n < 1 || n > 1000000) {
		v.add("invalid_value", pathName+".sampleSize", "must be between 1 and 1000000")
	}
	for _, key := range []string{"maxNullRatioDelta", "maxDistinctRatioDelta", "maxCategoryShareDelta"} {
		if f, ok := v.numField(obj, pathName, key); ok && (f < 0 || f > 1) {
			v.add("invalid_value", pathName+"."+key, "must be between 0 and 1")
		}
	}
	for _, key := range []string{"maxMeanShiftRatio", "maxPSI"} {
		if f, ok := v.numField(obj, pathName, key); ok && f < 0 {
			v.add("invalid_value", pathName+"."+key, "must be non-negative")
		}
	}
	for _, key := range []string{"maxAddedCategories", "maxRemovedCategories"} {
		if n, ok := v.intField(obj, pathName, key); ok && n < 0 {
			v.add("invalid_value", pathName+"."+key, "must be non-negative")
		}
	}
	for _, key := range []string{"numericFields", "categoricalFields"} {
		if _, ok := obj[key]; ok {
			v.stringArray(obj, pathName, key, 64, true, func(p, s string) bool {
				if !validFieldName(s) {
					v.add("invalid_value", p, "invalid field name")
					return false
				}
				if len(fieldNames) > 0 && !fieldNames[s] {
					v.add("invalid_value", p, fmt.Sprintf("%s references undeclared field %q", key, s))
					return false
				}
				return true
			})
		}
	}
}

var embeddingExpectationAllowed = []string{"field", "dimensionality", "minDimensionality", "maxDimensionality"}

func (v *validator) validateEmbeddingExpectation(pathName string, raw any, fieldNames map[string]bool) {
	obj, ok := v.object(pathName, raw, embeddingExpectationAllowed, []string{"field"})
	if !ok {
		return
	}
	if field, ok := v.stringField(obj, pathName, "field", true); ok {
		if !validFieldName(field) {
			v.add("invalid_value", pathName+".field", "invalid field name")
		} else if len(fieldNames) > 0 && !fieldNames[field] {
			v.add("invalid_value", pathName+".field", fmt.Sprintf("embedding references undeclared field %q", field))
		}
	}
	var exact, minDim, maxDim int64
	var hasExact, hasMin, hasMax bool
	if n, ok := v.intField(obj, pathName, "dimensionality"); ok {
		hasExact = true
		exact = n
		if n < 1 || n > 65536 {
			v.add("invalid_value", pathName+".dimensionality", "must be between 1 and 65536")
		}
	}
	if n, ok := v.intField(obj, pathName, "minDimensionality"); ok {
		hasMin = true
		minDim = n
		if n < 1 || n > 65536 {
			v.add("invalid_value", pathName+".minDimensionality", "must be between 1 and 65536")
		}
	}
	if n, ok := v.intField(obj, pathName, "maxDimensionality"); ok {
		hasMax = true
		maxDim = n
		if n < 1 || n > 65536 {
			v.add("invalid_value", pathName+".maxDimensionality", "must be between 1 and 65536")
		}
	}
	if !hasExact && !hasMin && !hasMax {
		v.add("invalid_value", pathName+".dimensionality", "embedding must declare dimensionality, minDimensionality, or maxDimensionality")
	}
	if hasMin && hasMax && minDim > maxDim {
		v.add("invalid_value", pathName+".minDimensionality", "minDimensionality must not exceed maxDimensionality")
	}
	if hasExact && hasMin && exact < minDim {
		v.add("invalid_value", pathName+".dimensionality", "dimensionality must not be below minDimensionality")
	}
	if hasExact && hasMax && exact > maxDim {
		v.add("invalid_value", pathName+".dimensionality", "dimensionality must not exceed maxDimensionality")
	}
}

var modelEvaluationAllowed = []string{"expectedField", "predictedField", "minAccuracy", "minPrecision", "minRecall", "minF1", "maxRegression"}

func (v *validator) validateModelEvaluationExpectation(pathName string, raw any, fieldNames map[string]bool) {
	obj, ok := v.object(pathName, raw, modelEvaluationAllowed, []string{"expectedField", "predictedField"})
	if !ok {
		return
	}
	var expectedField, predictedField string
	var hasExpected, hasPredicted bool
	if s, ok := v.stringField(obj, pathName, "expectedField", true); ok {
		hasExpected = true
		expectedField = s
		if !validFieldName(s) {
			v.add("invalid_value", pathName+".expectedField", "invalid field name")
		} else if len(fieldNames) > 0 && !fieldNames[s] {
			v.add("invalid_value", pathName+".expectedField", fmt.Sprintf("modelEvaluation references undeclared field %q", s))
		}
	}
	if s, ok := v.stringField(obj, pathName, "predictedField", true); ok {
		hasPredicted = true
		predictedField = s
		if !validFieldName(s) {
			v.add("invalid_value", pathName+".predictedField", "invalid field name")
		} else if len(fieldNames) > 0 && !fieldNames[s] {
			v.add("invalid_value", pathName+".predictedField", fmt.Sprintf("modelEvaluation references undeclared field %q", s))
		}
	}
	if hasExpected && hasPredicted && expectedField == predictedField {
		v.add("invalid_value", pathName+".predictedField", "predictedField must differ from expectedField")
	}
	for _, key := range []string{"minAccuracy", "minPrecision", "minRecall", "minF1"} {
		if f, ok := v.numField(obj, pathName, key); ok && (f < 0 || f > 1) {
			v.add("invalid_value", pathName+"."+key, "must be between 0 and 1")
		}
	}
	if f, ok := v.numField(obj, pathName, "maxRegression"); ok && (f < 0 || f > 1) {
		v.add("invalid_value", pathName+".maxRegression", "must be between 0 and 1")
	}
	thresholdSet := false
	for _, key := range []string{"minAccuracy", "minPrecision", "minRecall", "minF1", "maxRegression"} {
		if _, exists := obj[key]; exists {
			thresholdSet = true
		}
	}
	if !thresholdSet {
		v.add("invalid_value", pathName, "modelEvaluation must declare at least one threshold or maxRegression")
	}
}

func (v *validator) validateDuration(pathName, s string) {
	if !durationRE.MatchString(s) {
		v.add("invalid_value", pathName, "must be a non-negative Go duration")
		return
	}
	if s == "0" {
		return
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		v.add("invalid_value", pathName, "must be a non-negative Go duration")
	}
}

var driftAllowed = []string{"enabled", "baseline", "baselineRef", "schema", "distribution"}

func (v *validator) validateDriftPolicy(pathName string, raw any, fieldNames map[string]bool) {
	obj, ok := v.object(pathName, raw, driftAllowed, nil)
	if !ok {
		return
	}
	v.boolField(obj, pathName, "enabled")
	if b, ok := v.stringField(obj, pathName, "baseline", false); ok {
		switch b {
		case "previous-revision", "pinned", "none":
		default:
			v.add("invalid_value", pathName+".baseline", fmt.Sprintf("unsupported drift baseline %q", b))
		}
	}
	if ref, ok := v.stringField(obj, pathName, "baselineRef", false); ok {
		if len(ref) < 1 || len(ref) > 256 {
			v.add("invalid_value", pathName+".baselineRef", "must be 1-256 characters")
		} else if _, _, err := SplitRevisionRef(ref); err != nil {
			v.add("invalid_value", pathName+".baselineRef", err.Error())
		}
	}
	if rawS, ok := obj["schema"]; ok {
		if s, ok := v.object(pathName+".schema", rawS, []string{"enabled", "maxSeverity", "allowAddedFields", "allowRemovedFields", "allowTypeChanges"}, nil); ok {
			v.boolField(s, pathName+".schema", "enabled")
			if sev, ok := v.stringField(s, pathName+".schema", "maxSeverity", false); ok {
				switch sev {
				case "info", "warning", "breaking":
				default:
					v.add("invalid_value", pathName+".schema.maxSeverity", fmt.Sprintf("unsupported severity %q", sev))
				}
			}
			v.boolField(s, pathName+".schema", "allowAddedFields")
			v.boolField(s, pathName+".schema", "allowRemovedFields")
			v.boolField(s, pathName+".schema", "allowTypeChanges")
		}
	}
	if rawD, ok := obj["distribution"]; ok {
		if d, ok := v.object(pathName+".distribution", rawD, []string{"enabled", "sampleSize", "maxNullRatioDelta", "maxDistinctRatioDelta", "maxMeanShiftRatio", "maxPSI", "numericFields", "categoricalFields"}, nil); ok {
			v.boolField(d, pathName+".distribution", "enabled")
			if n, ok := v.intField(d, pathName+".distribution", "sampleSize"); ok && (n < 1 || n > 1000000) {
				v.add("invalid_value", pathName+".distribution.sampleSize", "must be between 1 and 1000000")
			}
			for _, key := range []string{"maxNullRatioDelta", "maxDistinctRatioDelta"} {
				if f, ok := v.numField(d, pathName+".distribution", key); ok && (f < 0 || f > 1) {
					v.add("invalid_value", pathName+".distribution."+key, "must be between 0 and 1")
				}
			}
			for _, key := range []string{"maxMeanShiftRatio", "maxPSI"} {
				if f, ok := v.numField(d, pathName+".distribution", key); ok && f < 0 {
					v.add("invalid_value", pathName+".distribution."+key, "must be non-negative")
				}
			}
			for _, key := range []string{"numericFields", "categoricalFields"} {
				if _, ok := d[key]; ok {
					v.stringArray(d, pathName+".distribution", key, 64, true, func(p, s string) bool {
						if !validFieldName(s) {
							v.add("invalid_value", p, "invalid field name")
							return false
						}
						if len(fieldNames) > 0 && !fieldNames[s] {
							v.add("invalid_value", p, fmt.Sprintf("%s references undeclared field %q", key, s))
							return false
						}
						return true
					})
				}
			}
		}
	}
}

var qualityAllowed = []string{"enforcement", "required", "driftEnforcement", "requireForPromotion", "quarantineOnFailure"}

func (v *validator) validateQuality(pathName string, raw any) {
	obj, ok := v.object(pathName, raw, qualityAllowed, nil)
	if !ok {
		return
	}
	if e, ok := v.stringField(obj, pathName, "enforcement", false); ok {
		switch e {
		case "enforce", "advisory":
		default:
			v.add("invalid_value", pathName+".enforcement", fmt.Sprintf("unsupported enforcement %q", e))
		}
	}
	if e, ok := v.stringField(obj, pathName, "driftEnforcement", false); ok {
		switch e {
		case "enforce", "advisory":
		default:
			v.add("invalid_value", pathName+".driftEnforcement", fmt.Sprintf("unsupported driftEnforcement %q", e))
		}
	}
	if _, ok := obj["required"]; ok {
		v.boolArray(obj, pathName, "required", 8, []string{"format", "schema", "compatibility", "expectations", "drift"})
	}
	v.boolField(obj, pathName, "requireForPromotion")
	v.boolField(obj, pathName, "quarantineOnFailure")
}

// SplitRevisionRef splits repo@ref for binding baseline/target references.
func SplitRevisionRef(raw string) (repo, ref string, err error) {
	s := strings.TrimSpace(raw)
	at := strings.IndexByte(s, '@')
	if at <= 0 || at == len(s)-1 {
		return "", "", fmt.Errorf("revision reference %q must be repo@ref", raw)
	}
	repo = strings.TrimSpace(s[:at])
	ref = strings.TrimSpace(s[at+1:])
	if repo == "" || ref == "" || strings.Contains(ref, "@") {
		return "", "", fmt.Errorf("revision reference %q must name exactly one repo@ref", raw)
	}
	if !safeNameRE.MatchString(repo) {
		return "", "", fmt.Errorf("invalid repository name %q", repo)
	}
	return repo, ref, nil
}

// ParseContractRef parses `name`, `name@version`, or `name@<64-hex>`.
func ParseContractRef(ref string) (name string, version int, hash string, err error) {
	s := strings.TrimSpace(ref)
	if s == "" {
		return "", 0, "", fmt.Errorf("contract reference is empty")
	}
	at := strings.IndexByte(s, '@')
	if at < 0 {
		if !contractNameRE.MatchString(s) || strings.Contains(s, "..") {
			return "", 0, "", fmt.Errorf("invalid contract reference %q", ref)
		}
		return s, 0, "", nil
	}
	name = s[:at]
	spec := s[at+1:]
	if !contractNameRE.MatchString(name) || strings.Contains(name, "..") || spec == "" {
		return "", 0, "", fmt.Errorf("invalid contract reference %q", ref)
	}
	if len(spec) == 64 && isLowerHex(spec) {
		return name, 0, spec, nil
	}
	n, convErr := strconv.Atoi(spec)
	if convErr != nil || n < 1 {
		return "", 0, "", fmt.Errorf("contract reference %q must be name, name@version, or name@<64-hex>", ref)
	}
	return name, n, "", nil
}

func isLowerHex(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return len(s) > 0
}

// ValidatePathGlob validates and normalizes a relative dataset path glob.
// "/" and "/*" mean the whole view. Traversal and absolute host paths are
// rejected.
func ValidatePathGlob(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("pathGlob is required")
	}
	if len(s) > MaxPathGlob {
		return "", fmt.Errorf("pathGlob exceeds %d characters", MaxPathGlob)
	}
	if strings.ContainsAny(s, "\x00\\") {
		return "", fmt.Errorf("pathGlob contains an unsafe character")
	}
	if strings.HasPrefix(s, "//") || strings.Contains(s, "/../") || s == ".." || strings.HasPrefix(s, "../") || strings.HasSuffix(s, "/..") {
		return "", fmt.Errorf("pathGlob must be a safe relative pattern")
	}
	if s == "/" || s == "/*" || s == "*" {
		return "/*", nil
	}
	trimmed := strings.TrimPrefix(s, "/")
	if trimmed == "" {
		return "/*", nil
	}
	if strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("pathGlob must be a safe relative pattern")
	}
	// Reject malformed glob syntax eagerly.
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" {
			return "", fmt.Errorf("pathGlob must not contain empty path segments")
		}
		if _, err := path.Match(seg, "x"); err != nil {
			return "", fmt.Errorf("pathGlob is not a valid glob: %v", err)
		}
	}
	return trimmed, nil
}

// MatchPathGlob reports whether a dataset-relative path matches a validated
// pathGlob with exact segment semantics (a root glob does not silently match
// nested paths, except the explicit whole-view glob).
func MatchPathGlob(glob, p string) bool {
	if glob == "/*" || glob == "/" || glob == "*" || glob == "" {
		return true
	}
	g := strings.TrimPrefix(glob, "/")
	p = strings.TrimPrefix(p, "/")
	gp := strings.Split(g, "/")
	pp := strings.Split(p, "/")
	if len(gp) != len(pp) {
		return false
	}
	for i := range gp {
		ok, err := path.Match(gp[i], pp[i])
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

// ---- strict JSON decoding with duplicate-key detection ----

func decodeStrictJSON(data []byte) (any, []client.ContractDiagnostic) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	p := &strictJSONParser{dec: dec, data: data}
	value, err := p.value("")
	var diags []client.ContractDiagnostic
	if err != nil {
		code := "syntax"
		if err == errDuplicateKey {
			code = "duplicate_key"
		}
		diags = append(diags, client.ContractDiagnostic{
			Code: code, Path: p.dupPath, Line: p.lineAt(p.dec.InputOffset()),
			Message: p.errMsg,
		})
	}
	// Decoder errors after the value (trailing data).
	if err == nil {
		if _, terr := dec.Token(); terr != io.EOF {
			diags = append(diags, client.ContractDiagnostic{
				Code: "syntax", Line: p.lineAt(dec.InputOffset()),
				Message: "unexpected trailing data after JSON document",
			})
		}
	}
	if len(p.dups) > 0 {
		for _, d := range p.dups {
			if len(diags) >= MaxDiagnostics {
				break
			}
			diags = append(diags, client.ContractDiagnostic{
				Code: "duplicate_key", Path: d.path, Line: p.lineAt(d.offset),
				Message: fmt.Sprintf("duplicate JSON key %q", d.key),
			})
		}
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return value, diags
}

var errDuplicateKey = fmt.Errorf("duplicate key")

type dupRecord struct {
	path   string
	key    string
	offset int64
}

type strictJSONParser struct {
	dec     *json.Decoder
	data    []byte
	dups    []dupRecord
	dupPath string
	errMsg  string
}

func (p *strictJSONParser) lineAt(offset int64) int {
	if offset <= 0 {
		return 0
	}
	if offset > int64(len(p.data)) {
		offset = int64(len(p.data))
	}
	return bytes.Count(p.data[:offset], []byte("\n")) + 1
}

func (p *strictJSONParser) value(pathName string) (any, error) {
	tok, err := p.dec.Token()
	if err != nil {
		if err == io.EOF {
			p.errMsg = "unexpected end of JSON document"
		} else {
			p.errMsg = "invalid JSON: " + err.Error()
		}
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		seen := map[string]bool{}
		for p.dec.More() {
			keyTok, err := p.dec.Token()
			if err != nil {
				p.errMsg = "invalid JSON object key: " + err.Error()
				return nil, err
			}
			key, _ := keyTok.(string)
			kp := joinPath(pathName, key)
			if seen[key] {
				p.dups = append(p.dups, dupRecord{path: kp, key: key, offset: p.dec.InputOffset()})
			}
			seen[key] = true
			v, err := p.value(kp)
			if err != nil {
				return nil, err
			}
			obj[key] = v
		}
		if _, err := p.dec.Token(); err != nil {
			p.errMsg = "invalid JSON object: " + err.Error()
			return nil, err
		}
		return obj, nil
	case '[':
		arr := []any{}
		idx := 0
		for p.dec.More() {
			ip := fmt.Sprintf("%s[%d]", pathName, idx)
			v, err := p.value(ip)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
			idx++
		}
		if _, err := p.dec.Token(); err != nil {
			p.errMsg = "invalid JSON array: " + err.Error()
			return nil, err
		}
		return arr, nil
	default:
		p.errMsg = "unexpected JSON delimiter"
		return nil, fmt.Errorf("unexpected delimiter %q", delim)
	}
}

// canonicalJSON writes a deterministic representation with sorted object
// keys and no incidental whitespace. json.Number values keep their original
// lexical form so the hash covers the validated document value exactly.
func canonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeCanonical(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeCanonical(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(x.String())
	case string:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonical(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonical(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
	}
	return nil
}

// CanonicalDocument returns canonical JSON for an already-decoded document
// value. Callers use Parse for validation; this is retained for tests and
// canonical hashing helpers.
func CanonicalDocument(v any) ([]byte, error) { return canonicalJSON(v) }
