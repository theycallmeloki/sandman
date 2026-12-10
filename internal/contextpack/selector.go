package contextpack

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type segmentKind int

const (
	segKey segmentKind = iota
	segIndex
	segFilter
)

type segment struct {
	key string

	kind  segmentKind
	index int

	field    string
	value    string
	quoted   bool
	isNumber bool
	number   float64
}

// Resolve walks a JSON-shaped value using a dot-separated selector.
//
// Tokens are map keys, key[n] array indexes, or key[field=value] filters over
// arrays of objects. Filter values may be bare string/number literals or
// single/double quoted strings; a quoted value matches string fields only,
// while a bare numeric literal also matches numeric fields. A filter returns
// the first matching element; a missing key, out-of-range index, or filter
// with no match reports found as false.
func Resolve(root any, selector string) (any, bool, error) {
	segs, err := parseSelector(selector)
	if err != nil {
		return nil, false, err
	}
	cur := root
	for _, seg := range segs {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		v, ok := obj[seg.key]
		if !ok {
			return nil, false, nil
		}
		switch seg.kind {
		case segKey:
			cur = v
		case segIndex:
			arr, ok := v.([]any)
			if !ok || seg.index >= len(arr) {
				return nil, false, nil
			}
			cur = arr[seg.index]
		case segFilter:
			arr, ok := v.([]any)
			if !ok {
				return nil, false, nil
			}
			matched := false
			for _, el := range arr {
				em, ok := el.(map[string]any)
				if !ok {
					continue
				}
				fv, ok := em[seg.field]
				if !ok || !seg.matches(fv) {
					continue
				}
				cur = el
				matched = true
				break
			}
			if !matched {
				return nil, false, nil
			}
		}
	}
	return cur, true, nil
}

func (s segment) matches(v any) bool {
	if s.quoted {
		str, ok := v.(string)
		return ok && str == s.value
	}
	if s.isNumber {
		if n, ok := numericValue(v); ok {
			return n == s.number
		}
	}
	return scalarString(v) == s.value
}

func numericValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func parseSelector(sel string) ([]segment, error) {
	if strings.TrimSpace(sel) == "" {
		return nil, fmt.Errorf("selector: empty")
	}
	var segs []segment
	n := len(sel)
	for i := 0; i < n; {
		switch sel[i] {
		case '.':
			return nil, fmt.Errorf("selector %q: empty token", sel)
		case '[', ']':
			return nil, fmt.Errorf("selector %q: unexpected %q", sel, sel[i])
		}
		start := i
		for i < n && sel[i] != '.' && sel[i] != '[' && sel[i] != ']' {
			i++
		}
		key := sel[start:i]
		if key == "" {
			return nil, fmt.Errorf("selector %q: empty token", sel)
		}
		seg := segment{key: key, kind: segKey}
		if i < n && sel[i] == ']' {
			return nil, fmt.Errorf("selector %q: unexpected ']'", sel)
		}
		if i < n && sel[i] == '[' {
			end, err := bracketEnd(sel, i)
			if err != nil {
				return nil, err
			}
			seg, err = parseBracket(sel, key, sel[i+1:end])
			if err != nil {
				return nil, err
			}
			i = end + 1
		}
		segs = append(segs, seg)
		if i < n {
			if sel[i] != '.' {
				return nil, fmt.Errorf("selector %q: unexpected %q after token", sel, sel[i])
			}
			i++
			if i == n {
				return nil, fmt.Errorf("selector %q: trailing empty token", sel)
			}
		}
	}
	return segs, nil
}

// bracketEnd finds the closing ']' for the bracket opened at open, ignoring
// brackets inside quoted values. Quotes only open a value after '=' or at the
// start of the bracket content, so apostrophes in bare values stay literal.
func bracketEnd(s string, open int) (int, error) {
	var quote byte
	var lastSignificant byte
	for j := open + 1; j < len(s); j++ {
		c := s[j]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			if lastSignificant == 0 || lastSignificant == '=' {
				quote = c
			}
		case ']':
			return j, nil
		case '[':
			return 0, fmt.Errorf("selector %q: nested '['", s)
		}
		if c != ' ' && c != '\t' {
			lastSignificant = c
		}
	}
	if quote != 0 {
		return 0, fmt.Errorf("selector %q: unmatched quote", s)
	}
	return 0, fmt.Errorf("selector %q: unterminated '['", s)
}

func parseBracket(sel, key, content string) (segment, error) {
	c := strings.TrimSpace(content)
	if c == "" {
		return segment{}, fmt.Errorf("selector %q: empty brackets", sel)
	}
	if allDigits(c) {
		idx, err := strconv.Atoi(c)
		if err != nil {
			return segment{}, fmt.Errorf("selector %q: invalid index %q", sel, c)
		}
		return segment{key: key, kind: segIndex, index: idx}, nil
	}
	if len(c) > 1 && c[0] == '-' && allDigits(c[1:]) {
		return segment{}, fmt.Errorf("selector %q: negative index %q is not allowed", sel, c)
	}
	eq := strings.IndexByte(c, '=')
	if eq < 0 {
		return segment{}, fmt.Errorf("selector %q: malformed bracket %q", sel, c)
	}
	field := strings.TrimSpace(c[:eq])
	raw := strings.TrimSpace(c[eq+1:])
	if field == "" {
		return segment{}, fmt.Errorf("selector %q: empty filter field", sel)
	}
	if strings.ContainsAny(field, `[]="'`) {
		return segment{}, fmt.Errorf("selector %q: malformed filter field %q", sel, field)
	}
	if raw == "" {
		return segment{}, fmt.Errorf("selector %q: empty filter value", sel)
	}

	seg := segment{key: key, kind: segFilter, field: field}
	if raw[0] == '\'' || raw[0] == '"' {
		q := raw[0]
		if len(raw) < 2 || raw[len(raw)-1] != q {
			return segment{}, fmt.Errorf("selector %q: unmatched quote in filter value", sel)
		}
		inner := raw[1 : len(raw)-1]
		if strings.IndexByte(inner, q) >= 0 {
			return segment{}, fmt.Errorf("selector %q: unmatched quote in filter value", sel)
		}
		seg.value = inner
		seg.quoted = true
		return seg, nil
	}
	if strings.ContainsAny(raw, `"'`) {
		return segment{}, fmt.Errorf("selector %q: unmatched quote in filter value", sel)
	}
	seg.value = raw
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		seg.isNumber = true
		seg.number = f
	}
	return seg, nil
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
