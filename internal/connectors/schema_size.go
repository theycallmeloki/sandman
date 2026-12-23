package connectors

// Connector declaration byte-size field parsing and conversion.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type sizeFieldError struct {
	path string
	msg  string
}

func (e *sizeFieldError) Error() string { return e.msg }

func convertSizeFields(raw map[string]any) *sizeFieldError {
	limits, _ := raw["limits"].(map[string]any)
	if limits != nil {
		if err := convertSizeAt(limits, "maxBytes", "limits.maxBytes"); err != nil {
			return err
		}
	}
	source, _ := raw["source"].(map[string]any)
	if source != nil {
		if err := convertSizeAt(source, "maxObjectBytes", "source.maxObjectBytes"); err != nil {
			return err
		}
		if err := convertSizeAt(source, "maxBytesPerBatch", "source.maxBytesPerBatch"); err != nil {
			return err
		}
		if ext, ok := source["extraction"].(map[string]any); ok {
			if err := convertSizeAt(ext, "maxBytesPerCommit", "source.extraction.maxBytesPerCommit"); err != nil {
				return err
			}
		}
		if err := convertSizeAt(source, "maxResponseBytes", "source.maxResponseBytes"); err != nil {
			return err
		}
	}
	return nil
}

func convertSizeAt(m map[string]any, key, full string) *sizeFieldError {
	v, ok := m[key]
	if !ok {
		return nil
	}
	switch t := v.(type) {
	case string:
		n, err := ParseSize(t)
		if err != nil {
			return &sizeFieldError{path: full, msg: fmt.Sprintf("invalid size %q at %s: %v", t, full, err)}
		}
		m[key] = json.Number(strconv.FormatInt(n, 10))
	}
	return nil
}

// ParseSize parses a byte count: an integer or a human size such as 10GiB.
func ParseSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("size is empty")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	units := []struct {
		suffix string
		mult   int64
	}{
		{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"TB", 1000 * 1000 * 1000 * 1000},
		{"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"T", 1 << 40},
		{"B", 1}, {"b", 1},
	}
	upper := strings.TrimSpace(s)
	for _, u := range units {
		if strings.HasSuffix(upper, u.suffix) {
			num := strings.TrimSpace(strings.TrimSuffix(upper, u.suffix))
			if num == "" {
				return 0, fmt.Errorf("missing number")
			}
			f, err := strconv.ParseFloat(num, 64)
			if err != nil || f < 0 {
				return 0, fmt.Errorf("invalid size %q", s)
			}
			return int64(f * float64(u.mult)), nil
		}
	}
	return 0, fmt.Errorf("invalid size %q (use bytes or KiB/MiB/GiB/TiB)", s)
}
