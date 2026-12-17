package quality

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// schemaError is one JSON Schema validation failure with a stable instance
// path and message. Errors are sorted before being reported.
type schemaError struct {
	path    string
	message string
}

// validateJSONSchema validates a decoded JSON value against a decoded JSON
// Schema document (draft 2020-12 subset used by pipeline schema files).
// It returns deterministic, path-qualified errors and never echoes secret
// document contents.
func validateJSONSchema(schema, value any, path string) []schemaError {
	var errs []schemaError
	validateSchemaNode(schema, schema, value, path, 0, &errs)
	sort.Slice(errs, func(i, j int) bool {
		if errs[i].path != errs[j].path {
			return errs[i].path < errs[j].path
		}
		return errs[i].message < errs[j].message
	})
	return errs
}

func validateSchemaNode(root, schema, value any, path string, depth int, errs *[]schemaError) {
	if depth > 128 {
		*errs = append(*errs, schemaError{path: path, message: path + ": schema recursion limit exceeded"})
		return
	}
	switch s := schema.(type) {
	case bool:
		if !s {
			*errs = append(*errs, schemaError{path: path, message: path + ": value is not allowed by schema"})
		}
		return
	case map[string]any:
		validateSchemaObject(root, s, value, path, depth, errs)
		return
	default:
		// Boolean schemas and objects are the only valid schema values.
		*errs = append(*errs, schemaError{path: path, message: path + ": schema must be an object or boolean"})
	}
}

func validateSchemaObject(root any, s map[string]any, value any, path string, depth int, errs *[]schemaError) {
	if ref, ok := s["$ref"].(string); ok {
		target, err := resolveSchemaRef(root, ref)
		if err != nil {
			*errs = append(*errs, schemaError{path: path, message: path + ": " + err.Error()})
		} else {
			validateSchemaNode(root, target, value, path, depth+1, errs)
		}
	}
	if typ, ok := s["type"]; ok {
		if !matchesSchemaType(typ, value) {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: expected type %s", path, describeType(typ))})
		}
	}
	if c, ok := s["const"]; ok {
		if !jsonEqual(c, value) {
			*errs = append(*errs, schemaError{path: path, message: path + ": value does not match const"})
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if jsonEqual(e, value) {
				found = true
				break
			}
		}
		if !found {
			*errs = append(*errs, schemaError{path: path, message: path + ": value is not one of the allowed enum values"})
		}
	}
	validateSchemaCombinators(root, s, value, path, depth, errs)

	if num, ok := asJSONNumber(value); ok {
		validateSchemaNumber(s, num, path, errs)
	}
	if str, ok := value.(string); ok {
		validateSchemaString(s, str, path, errs)
	}
	if arr, ok := value.([]any); ok {
		validateSchemaArray(root, s, arr, path, depth, errs)
	}
	if obj, ok := value.(map[string]any); ok {
		validateSchemaMap(root, s, obj, path, depth, errs)
	}
	validateSchemaConditionals(root, s, value, path, depth, errs)
}

func validateSchemaCombinators(root any, s map[string]any, value any, path string, depth int, errs *[]schemaError) {
	if all, ok := s["allOf"].([]any); ok {
		for _, sub := range all {
			validateSchemaNode(root, sub, value, path, depth+1, errs)
		}
	}
	if anyOf, ok := s["anyOf"].([]any); ok {
		matched := false
		for _, sub := range anyOf {
			var tmp []schemaError
			validateSchemaNode(root, sub, value, path, depth+1, &tmp)
			if len(tmp) == 0 {
				matched = true
				break
			}
		}
		if !matched {
			*errs = append(*errs, schemaError{path: path, message: path + ": value does not match anyOf"})
		}
	}
	if oneOf, ok := s["oneOf"].([]any); ok {
		count := 0
		for _, sub := range oneOf {
			var tmp []schemaError
			validateSchemaNode(root, sub, value, path, depth+1, &tmp)
			if len(tmp) == 0 {
				count++
			}
		}
		if count != 1 {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: value matches %d schemas in oneOf (expected exactly 1)", path, count)})
		}
	}
	if not, ok := s["not"]; ok {
		var tmp []schemaError
		validateSchemaNode(root, not, value, path, depth+1, &tmp)
		if len(tmp) == 0 {
			*errs = append(*errs, schemaError{path: path, message: path + ": value matches disallowed schema (not)"})
		}
	}
}

func validateSchemaConditionals(root any, s map[string]any, value any, path string, depth int, errs *[]schemaError) {
	ifSchema, ok := s["if"]
	if !ok {
		return
	}
	var tmp []schemaError
	validateSchemaNode(root, ifSchema, value, path, depth+1, &tmp)
	if len(tmp) == 0 {
		if thenSchema, ok := s["then"]; ok {
			validateSchemaNode(root, thenSchema, value, path, depth+1, errs)
		}
	} else if elseSchema, ok := s["else"]; ok {
		validateSchemaNode(root, elseSchema, value, path, depth+1, errs)
	}
}

func validateSchemaNumber(s map[string]any, num json.Number, path string, errs *[]schemaError) {
	v, err := num.Float64()
	if err != nil {
		*errs = append(*errs, schemaError{path: path, message: path + ": invalid JSON number"})
		return
	}
	check := func(key string, fail func(limit float64) bool, describe string) {
		raw, ok := s[key]
		if !ok {
			return
		}
		limit, ok := asJSONNumber(raw)
		if !ok {
			return
		}
		lf, err := limit.Float64()
		if err != nil {
			return
		}
		if fail(lf) {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: %s %s", path, describe, limit.String())})
		}
	}
	check("minimum", func(l float64) bool { return v < l }, "value is less than minimum")
	check("maximum", func(l float64) bool { return v > l }, "value is greater than maximum")
	check("exclusiveMinimum", func(l float64) bool { return v <= l }, "value is not greater than exclusiveMinimum")
	check("exclusiveMaximum", func(l float64) bool { return v >= l }, "value is not less than exclusiveMaximum")
	if raw, ok := s["multipleOf"]; ok {
		if m, ok := asJSONNumber(raw); ok {
			if mf, err := m.Float64(); err == nil && mf > 0 {
				q := v / mf
				if math.Abs(q-math.Round(q)) > 1e-9 {
					*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: value is not a multiple of %s", path, m.String())})
				}
			}
		}
	}
}

func validateSchemaString(s map[string]any, str, path string, errs *[]schemaError) {
	n := len([]rune(str))
	if raw, ok := s["minLength"]; ok {
		if l, ok := asNonNegInt(raw); ok && n < l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: string length %d is less than minLength %d", path, n, l)})
		}
	}
	if raw, ok := s["maxLength"]; ok {
		if l, ok := asNonNegInt(raw); ok && n > l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: string length %d exceeds maxLength %d", path, n, l)})
		}
	}
	if raw, ok := s["pattern"].(string); ok {
		re, err := regexp.Compile(raw)
		if err != nil {
			*errs = append(*errs, schemaError{path: path, message: path + ": invalid schema pattern"})
		} else if !re.MatchString(str) {
			*errs = append(*errs, schemaError{path: path, message: path + ": string does not match pattern"})
		}
	}
}

func validateSchemaArray(root any, s map[string]any, arr []any, path string, depth int, errs *[]schemaError) {
	if raw, ok := s["minItems"]; ok {
		if l, ok := asNonNegInt(raw); ok && len(arr) < l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: array has %d item(s); minItems is %d", path, len(arr), l)})
		}
	}
	if raw, ok := s["maxItems"]; ok {
		if l, ok := asNonNegInt(raw); ok && len(arr) > l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: array has %d item(s); maxItems is %d", path, len(arr), l)})
		}
	}
	if unique, ok := s["uniqueItems"].(bool); ok && unique {
	outer:
		for i := range arr {
			for j := i + 1; j < len(arr); j++ {
				if jsonEqual(arr[i], arr[j]) {
					*errs = append(*errs, schemaError{path: fmt.Sprintf("%s[%d]", path, j), message: fmt.Sprintf("%s[%d]: duplicate array item", path, j)})
					break outer
				}
			}
		}
	}
	prefix, hasPrefix := s["prefixItems"].([]any)
	if items, ok := s["items"]; ok {
		switch it := items.(type) {
		case []any:
			// Draft-07 tuple form: positional schemas followed by optional
			// additionalItems.
			for i, item := range arr {
				if i < len(it) {
					validateSchemaNode(root, it[i], item, fmt.Sprintf("%s[%d]", path, i), depth+1, errs)
				} else if extra, ok := s["additionalItems"]; ok {
					validateSchemaNode(root, extra, item, fmt.Sprintf("%s[%d]", path, i), depth+1, errs)
				}
			}
		default:
			for i, item := range arr {
				if hasPrefix && i < len(prefix) {
					validateSchemaNode(root, prefix[i], item, fmt.Sprintf("%s[%d]", path, i), depth+1, errs)
					continue
				}
				validateSchemaNode(root, it, item, fmt.Sprintf("%s[%d]", path, i), depth+1, errs)
			}
		}
	} else if hasPrefix {
		for i, sub := range prefix {
			if i >= len(arr) {
				break
			}
			validateSchemaNode(root, sub, arr[i], fmt.Sprintf("%s[%d]", path, i), depth+1, errs)
		}
	}
}

func validateSchemaMap(root any, s map[string]any, obj map[string]any, path string, depth int, errs *[]schemaError) {
	if raw, ok := s["minProperties"]; ok {
		if l, ok := asNonNegInt(raw); ok && len(obj) < l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: object has %d property/properties; minProperties is %d", path, len(obj), l)})
		}
	}
	if raw, ok := s["maxProperties"]; ok {
		if l, ok := asNonNegInt(raw); ok && len(obj) > l {
			*errs = append(*errs, schemaError{path: path, message: fmt.Sprintf("%s: object has %d property/properties; maxProperties is %d", path, len(obj), l)})
		}
	}
	if required, ok := s["required"].([]any); ok {
		for _, r := range required {
			name, ok := r.(string)
			if !ok {
				continue
			}
			if _, present := obj[name]; !present {
				*errs = append(*errs, schemaError{path: joinPath(path, name), message: fmt.Sprintf("%s: required property %q is missing", path, name)})
			}
		}
	}
	props, _ := s["properties"].(map[string]any)
	patProps, _ := s["patternProperties"].(map[string]any)
	additional, hasAdditional := s["additionalProperties"]

	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := obj[k]
		child := joinPath(path, k)
		matched := false
		if props != nil {
			if sub, ok := props[k]; ok {
				matched = true
				validateSchemaNode(root, sub, val, child, depth+1, errs)
			}
		}
		if patProps != nil {
			pats := make([]string, 0, len(patProps))
			for pat := range patProps {
				pats = append(pats, pat)
			}
			sort.Strings(pats)
			for _, pat := range pats {
				re, err := regexp.Compile(pat)
				if err != nil {
					*errs = append(*errs, schemaError{path: child, message: path + ": invalid schema patternProperties pattern"})
					continue
				}
				if re.MatchString(k) {
					matched = true
					validateSchemaNode(root, patProps[pat], val, child, depth+1, errs)
				}
			}
		}
		if !matched && hasAdditional {
			switch ap := additional.(type) {
			case bool:
				if !ap {
					*errs = append(*errs, schemaError{path: child, message: fmt.Sprintf("%s: additional property %q is not allowed", path, k)})
				}
			default:
				validateSchemaNode(root, ap, val, child, depth+1, errs)
			}
		}
	}
}

func resolveSchemaRef(root any, ref string) (any, error) {
	if ref == "#" {
		return root, nil
	}
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("unsupported $ref %q", ref)
	}
	cur := root
	for _, raw := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		seg := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		next, ok := m[seg]
		if !ok {
			return nil, fmt.Errorf("$ref %q not found", ref)
		}
		cur = next
	}
	return cur, nil
}

func matchesSchemaType(typ any, value any) bool {
	switch t := typ.(type) {
	case string:
		return matchesOneType(t, value)
	case []any:
		for _, item := range t {
			if name, ok := item.(string); ok && matchesOneType(name, value) {
				return true
			}
		}
		return false
	default:
		return true
	}
}

func matchesOneType(name string, value any) bool {
	switch name {
	case "null":
		return value == nil
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "number":
		_, ok := asJSONNumber(value)
		return ok
	case "integer":
		n, ok := value.(json.Number)
		if !ok {
			return false
		}
		if _, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
			return true
		}
		f, err := n.Float64()
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f
	default:
		return true
	}
}

func describeType(typ any) string {
	switch t := typ.(type) {
	case string:
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "|")
	default:
		return "valid JSON"
	}
}

func asJSONNumber(v any) (json.Number, bool) {
	switch n := v.(type) {
	case json.Number:
		return n, true
	case float64:
		return json.Number(strconv.FormatFloat(n, 'g', -1, 64)), true
	case int:
		return json.Number(strconv.Itoa(n)), true
	case int64:
		return json.Number(strconv.FormatInt(n, 10)), true
	default:
		return "", false
	}
}

func asNonNegInt(v any) (int, bool) {
	n, ok := asJSONNumber(v)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(n.String())
	if err != nil {
		f, ferr := n.Float64()
		if ferr != nil || math.Trunc(f) != f {
			return 0, false
		}
		i = int(f)
	}
	if i < 0 {
		return 0, false
	}
	return i, true
}

func jsonEqual(a, b any) bool {
	if na, ok := asJSONNumber(a); ok {
		nb, ok := asJSONNumber(b)
		if !ok {
			return false
		}
		fa, errA := na.Float64()
		fb, errB := nb.Float64()
		if errA == nil && errB == nil {
			return fa == fb
		}
		return na.String() == nb.String()
	}
	return reflect.DeepEqual(a, b)
}

func joinPath(base, key string) string {
	return base + "." + key
}
