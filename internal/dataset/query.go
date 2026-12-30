package dataset

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func queryInt(values url.Values, key string, def int) (int, error) {
	raw := strings.TrimSpace(values.Get(key))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return n, nil
}

func QueryLimit(values url.Values, key string, def, maximum int) (int, error) {
	n, err := queryInt(values, key, def)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("%s must not be negative", key)
	}
	if n == 0 {
		n = def
	}
	if n > maximum {
		n = maximum
	}
	return n, nil
}

func QueryOffset(values url.Values, key string) (int, error) {
	n, err := queryInt(values, key, 0)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("%s must not be negative", key)
	}
	return n, nil
}

// NormalizePath validates a trace path and accepts one leading slash as
// the reference separator (matching `sandman fetch`). Traversal, absolute
// spellings, empty segments, backslashes, and NUL bytes are refused.
func NormalizePath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.ContainsAny(raw, "\x00\\") {
		return "", fmt.Errorf("invalid path %q: contains an unsupported character", raw)
	}
	p := strings.TrimPrefix(raw, "/")
	if p == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("invalid path %q: path must be relative", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path %q: %q segment is not allowed", raw, seg)
		}
	}
	return p, nil
}
