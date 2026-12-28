package contracts

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"sandman/client"
)

func readSource(f FileSource, limit int64) ([]byte, error) {
	if f.Read == nil {
		return nil, fmt.Errorf("file is unreadable")
	}
	data, err := f.Read()
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds read limit")
	}
	return data, nil
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func formatExtensions(f client.ContractFormat) []string {
	if len(f.Extensions) > 0 {
		out := make([]string, 0, len(f.Extensions))
		for _, e := range f.Extensions {
			out = append(out, strings.ToLower(e))
		}
		return out
	}
	switch f.Type {
	case "csv":
		return []string{".csv"}
	case "tsv":
		return []string{".tsv"}
	case "json":
		return []string{".json"}
	case "jsonl":
		return []string{".jsonl", ".ndjson"}
	case "parquet":
		return []string{".parquet"}
	case "arrow":
		return []string{".arrow", ".ipc"}
	case "text":
		return []string{".txt"}
	case "image":
		return []string{".png", ".jpg", ".jpeg", ".gif", ".webp"}
	case "binary":
		return nil
	}
	return nil
}

type compressionError struct {
	unsupported bool
	mismatch    bool
	msg         string
}

func (c *compressionError) Error() string { return c.msg }

func applyCompression(comp string, data []byte) ([]byte, *compressionError) {
	if comp == "" {
		comp = "none"
	}
	hasGzip := len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
	switch comp {
	case "none":
		if hasGzip {
			return nil, &compressionError{mismatch: true, msg: "file has gzip magic but contract declares compression none"}
		}
		return data, nil
	case "gzip":
		if !hasGzip {
			return nil, &compressionError{mismatch: true, msg: "contract declares gzip but file magic is not gzip"}
		}
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, &compressionError{msg: "gzip decode failed: " + err.Error()}
		}
		defer func() { _ = zr.Close() }()
		out, err := io.ReadAll(io.LimitReader(zr, defaultMaxBytes+1))
		if err != nil {
			return nil, &compressionError{msg: "gzip decode failed: " + err.Error()}
		}
		return out, nil
	case "zstd":
		if !bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			return nil, &compressionError{mismatch: true, msg: "contract declares zstd but file magic is not zstd"}
		}
		return nil, &compressionError{unsupported: true, msg: "zstd decoder is unavailable in this evaluator"}
	case "snappy":
		return nil, &compressionError{unsupported: true, msg: "snappy decoder is unavailable in this evaluator"}
	case "lz4":
		if !bytes.HasPrefix(data, []byte{0x04, 0x22, 0x4d, 0x18}) {
			return nil, &compressionError{mismatch: true, msg: "contract declares lz4 but file magic is not lz4"}
		}
		return nil, &compressionError{unsupported: true, msg: "lz4 decoder is unavailable in this evaluator"}
	default:
		return nil, &compressionError{unsupported: true, msg: fmt.Sprintf("unsupported compression %q", comp)}
	}
}

func decodeText(data []byte, encoding string) ([]byte, error) {
	switch encoding {
	case "", "utf-8":
		if !utf8.Valid(data) {
			return nil, fmt.Errorf("content is not valid utf-8")
		}
		return data, nil
	case "utf-16le", "utf-16be":
		if len(data)%2 != 0 {
			return nil, fmt.Errorf("utf-16 content has odd byte length")
		}
		u := make([]uint16, 0, len(data)/2)
		for i := 0; i < len(data); i += 2 {
			if encoding == "utf-16le" {
				u = append(u, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				u = append(u, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return []byte(string(utf16.Decode(u))), nil
	case "iso-8859-1":
		var b strings.Builder
		for _, c := range data {
			b.WriteRune(rune(c))
		}
		return []byte(b.String()), nil
	default:
		return nil, fmt.Errorf("unsupported encoding %q", encoding)
	}
}

func sniffImageType(data []byte) string {
	switch {
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}):
		return "image/png"
	case bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg"
	case bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif"
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	}
	return ""
}

func parseDelimited(format client.ContractFormat, schema *client.ContractSchema, file string, data []byte, remaining int) ([]rawRecord, []string, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = 0
	switch format.Type {
	case "tsv":
		r.Comma = '\t'
	default:
		r.Comma = ','
	}
	if format.Delimiter != "" {
		ch, _ := utf8.DecodeRuneInString(format.Delimiter)
		r.Comma = ch
	}
	header := true
	if format.Header != nil {
		header = *format.Header
	}
	var headers []string
	var recs []rawRecord
	rowIndex := 0
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s record: %v", format.Type, err)
		}
		if header && headers == nil {
			headers = append([]string(nil), row...)
			seen := map[string]bool{}
			for _, h := range headers {
				if strings.TrimSpace(h) == "" {
					return nil, nil, fmt.Errorf("header contains an empty column name")
				}
				if seen[h] {
					return nil, nil, fmt.Errorf("header contains duplicate column %q", h)
				}
				seen[h] = true
			}
			continue
		}
		if headers == nil {
			if schema != nil {
				for _, f := range schema.Fields {
					headers = append(headers, f.Name)
				}
			}
			if len(headers) < len(row) {
				for i := len(headers); i < len(row); i++ {
					headers = append(headers, fmt.Sprintf("column%d", i+1))
				}
			}
		}
		if len(row) != len(headers) {
			return nil, nil, fmt.Errorf("record has %d fields; header declares %d", len(row), len(headers))
		}
		if remaining >= 0 && len(recs) > remaining {
			break
		}
		raw := make(map[string]any, len(headers))
		for i, h := range headers {
			raw[h] = row[i]
		}
		recs = append(recs, rawRecord{File: file, Index: rowIndex, FromCSV: true, Raw: raw, Coerced: map[string]any{}, Order: append([]string(nil), headers...)})
		rowIndex++
	}
	if headers == nil {
		headers = []string{}
		if schema != nil {
			for _, f := range schema.Fields {
				headers = append(headers, f.Name)
			}
		}
	}
	return recs, headers, nil
}

func decodeJSONValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing JSON data")
	}
	return v, nil
}

func parseJSONRecords(formatType, file string, data []byte, remaining int) ([]rawRecord, []string, error) {
	var values []any
	if formatType == "jsonl" {
		lines := bytes.Split(data, []byte("\n"))
		for i, line := range lines {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			v, err := decodeJSONValue(line)
			if err != nil {
				return nil, nil, fmt.Errorf("jsonl line %d: %v", i+1, err)
			}
			values = append(values, v)
		}
	} else {
		v, err := decodeJSONValue(data)
		if err != nil {
			return nil, nil, fmt.Errorf("json parse: %v", err)
		}
		switch x := v.(type) {
		case []any:
			values = x
		case map[string]any:
			values = []any{x}
		default:
			return nil, nil, fmt.Errorf("json dataset must be an object or array of objects")
		}
	}
	var recs []rawRecord
	order := []string{}
	for i, v := range values {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("record %d is not a JSON object", i)
		}
		if remaining >= 0 && len(recs) > remaining {
			break
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if !containsString(order, k) {
				order = append(order, k)
			}
		}
		coerced := make(map[string]any, len(obj))
		for k, val := range obj {
			coerced[k] = val
		}
		recs = append(recs, rawRecord{File: file, Index: i, Raw: obj, Coerced: coerced, Order: keys})
	}
	return recs, order, nil
}
