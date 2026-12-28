package contracts

import (
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
)

// ---- schema validation ----

func (e *evaluator) validateSchemaRecords(schema *client.ContractSchema, records []rawRecord) {
	fieldByName := map[string]client.ContractField{}
	for _, f := range schema.Fields {
		fieldByName[f.Name] = f
	}
	allowExtra := schema.EffectiveAllowExtraFields()
	uniqueSeen := map[string]map[string]bool{}
	for _, f := range schema.Fields {
		if f.Constraints != nil && f.Constraints.Unique != nil && *f.Constraints.Unique {
			uniqueSeen[f.Name] = map[string]bool{}
		}
	}
	uniqueKeySeen := make([]map[string]bool, len(schema.UniqueKeys))
	for i := range uniqueKeySeen {
		uniqueKeySeen[i] = map[string]bool{}
	}
	pkSeen := map[string]bool{}
	for _, rec := range records {
		// Missing, present, and extra fields.
		keys := make([]string, 0, len(rec.Raw))
		for k := range rec.Raw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, f := range schema.Fields {
			rawVal, present := rec.Raw[f.Name]
			if !present {
				if f.EffectiveRequired() {
					e.addFinding("schema_missing_field", "schema", "breaking", f.Name, f.Name, rec.File,
						fmt.Sprintf("required field %q is missing", f.Name), f.Name, nil, nil)
				}
				continue
			}
			fromCSV := rec.FromCSV
			if fromCSV {
				if s, ok := rawVal.(string); ok && s == "" && f.Type.Type != "string" {
					if f.EffectiveNullable() {
						rec.Coerced[f.Name] = nil
						continue
					}
					e.addFinding("schema_null_violation", "schema", "breaking", f.Name, f.Name, rec.File,
						fmt.Sprintf("field %q is null but nullable=false", f.Name), false, nil, nil)
					continue
				}
			}
			if rawVal == nil {
				if f.EffectiveNullable() {
					rec.Coerced[f.Name] = nil
					continue
				}
				e.addFinding("schema_null_violation", "schema", "breaking", f.Name, f.Name, rec.File,
					fmt.Sprintf("field %q is null but nullable=false", f.Name), false, nil, nil)
				continue
			}
			coerced, code, msg := validateValue(f.Type, f.Constraints, rawVal, fromCSV, f.Name)
			if code != "" {
				e.addFinding(code, "schema", "breaking", f.Name, f.Name, rec.File, msg, nil, rawVal, nil)
				continue
			}
			rec.Coerced[f.Name] = coerced
			if f.Constraints != nil && f.Constraints.Unique != nil && *f.Constraints.Unique {
				key := valueKey(coerced)
				if uniqueSeen[f.Name] != nil {
					if uniqueSeen[f.Name][key] {
						e.addFinding("schema_constraint_violation", "schema", "breaking", f.Name, f.Name, rec.File,
							fmt.Sprintf("field %q violates unique constraint", f.Name), "unique", coerced, nil)
					}
					uniqueSeen[f.Name][key] = true
				}
			}
		}
		for _, k := range keys {
			if _, declared := fieldByName[k]; !declared && !allowExtra {
				e.addFinding("schema_unexpected_field", "schema", "breaking", k, k, rec.File,
					fmt.Sprintf("unexpected field %q is not declared in schema", k), nil, k, nil)
			}
		}
		if len(schema.PrimaryKey) > 0 {
			parts := make([]string, 0, len(schema.PrimaryKey))
			complete := true
			for _, name := range schema.PrimaryKey {
				v, ok := rec.Coerced[name]
				if !ok {
					rawVal, present := rec.Raw[name]
					if !present || rawVal == nil {
						complete = false
						break
					}
					v = rawVal
				}
				if v == nil {
					complete = false
					break
				}
				parts = append(parts, valueKey(v))
			}
			if complete {
				key := strings.Join(parts, "\x1f")
				if pkSeen[key] {
					e.addFinding("schema_key_violation", "schema", "breaking", strings.Join(schema.PrimaryKey, ","), strings.Join(schema.PrimaryKey, ","), rec.File,
						"primary key values must be unique across records", schema.PrimaryKey, key, nil)
				}
				pkSeen[key] = true
			}
		}
		for i, uk := range schema.UniqueKeys {
			key, vals, ok := recordCompositeKey(&rec, uk.Fields, true)
			if !ok {
				continue
			}
			if uniqueKeySeen[i][key] {
				label := uniqueKeyLabel(uk)
				fields := strings.Join(uk.Fields, ",")
				display := make([]string, len(vals))
				for j, v := range vals {
					display[j] = scalarString(v)
				}
				e.addFinding("schema_key_violation", "schema", "breaking", label, fields, rec.File,
					fmt.Sprintf("unique key %s over fields [%s] is violated by duplicate values [%s]", label, fields, strings.Join(display, ",")), uk.Fields, vals, nil)
			}
			uniqueKeySeen[i][key] = true
		}
	}
	e.validateForeignKeyRecords(schema, records)
}

// recordCompositeKey extracts a normalized key for names from one record.
// It skips records where any component is missing or null (SQL-like unique and
// foreign-key semantics: nulls do not participate). When fallbackRaw is true,
// an uncoerced raw value is used so schema conformance errors do not hide key
// duplicates.
func recordCompositeKey(rec *rawRecord, names []string, fallbackRaw bool) (string, []any, bool) {
	if len(names) == 0 {
		return "", nil, false
	}
	parts := make([]string, 0, len(names))
	vals := make([]any, 0, len(names))
	for _, name := range names {
		v, ok := rec.Coerced[name]
		if !ok && fallbackRaw {
			if rawVal, present := rec.Raw[name]; present && rawVal != nil {
				v, ok = rawVal, true
			}
		}
		if !ok || v == nil {
			return "", nil, false
		}
		parts = append(parts, valueKey(v))
		vals = append(vals, v)
	}
	return strings.Join(parts, "\x1f"), vals, true
}

// validateForeignKeyRecords checks referential integrity between local
// foreign-key fields and referenced fields within the evaluated dataset.
func (e *evaluator) validateForeignKeyRecords(schema *client.ContractSchema, records []rawRecord) {
	if len(schema.ForeignKeys) == 0 {
		return
	}
	for _, fk := range schema.ForeignKeys {
		targets := map[string]bool{}
		for i := range records {
			if key, _, ok := recordCompositeKey(&records[i], fk.References, false); ok {
				targets[key] = true
			}
		}
		label := foreignKeyLabel(fk)
		fields := strings.Join(fk.Fields, ",")
		refs := strings.Join(fk.References, ",")
		for i := range records {
			key, vals, ok := recordCompositeKey(&records[i], fk.Fields, false)
			if !ok {
				continue
			}
			if !targets[key] {
				display := make([]string, len(vals))
				for j, v := range vals {
					display[j] = scalarString(v)
				}
				e.addFinding("schema_reference_violation", "schema", "breaking", label, fields, records[i].File,
					fmt.Sprintf("foreign key %s values [%s] in fields [%s] have no matching values in referenced fields [%s]",
						label, strings.Join(display, ","), fields, refs),
					fk.References, vals, nil)
			}
		}
	}
}

var (
	uuidRE    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	emailRE   = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	decimalRE = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]+)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
)

func validateValue(ft client.ContractFieldType, constraints *client.ContractConstraints, raw any, fromCSV bool, fieldName string) (any, string, string) {
	value, err := coerceValue(ft, raw, fromCSV, fieldName)
	if err != nil {
		return nil, "schema_type_mismatch", err.Error()
	}
	if constraints != nil {
		if msg := checkConstraints(constraints, value, fieldName); msg != "" {
			return nil, "schema_constraint_violation", msg
		}
	}
	return value, "", ""
}

func coerceValue(ft client.ContractFieldType, raw any, fromCSV bool, fieldName string) (any, error) {
	switch ft.Type {
	case "boolean":
		if b, ok := raw.(bool); ok {
			return b, nil
		}
		if s, ok := raw.(string); ok {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "true":
				return true, nil
			case "false":
				return false, nil
			}
		}
		return nil, fmt.Errorf("field %q must be a boolean", fieldName)
	case "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64":
		n, err := parseInteger(ft.Type, raw)
		if err != nil {
			return nil, fmt.Errorf("field %q: %v", fieldName, err)
		}
		return n, nil
	case "float32", "float64":
		f, err := parseFloatValue(raw)
		if err != nil {
			return nil, fmt.Errorf("field %q must be a number", fieldName)
		}
		if ft.Type == "float32" {
			if math.Abs(f) > math.MaxFloat32 {
				return nil, fmt.Errorf("field %q exceeds float32 range", fieldName)
			}
			return float32(f), nil
		}
		return f, nil
	case "string":
		if s, ok := raw.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("field %q must be a string", fieldName)
	case "binary":
		if s, ok := raw.(string); ok {
			return s, nil
		}
		return nil, fmt.Errorf("field %q must be binary/string", fieldName)
	case "date":
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("field %q must be a date string", fieldName)
		}
		t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("field %q must be a date (YYYY-MM-DD)", fieldName)
		}
		return t.UTC(), nil
	case "time":
		s, ok := raw.(string)
		if !ok {
			return nil, fmt.Errorf("field %q must be a time string", fieldName)
		}
		t, err := parseClock(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("field %q must be a time (HH:MM:SS)", fieldName)
		}
		return t, nil
	case "json":
		if s, ok := raw.(string); ok && fromCSV {
			v, err := decodeJSONValue([]byte(s))
			if err != nil {
				return nil, fmt.Errorf("field %q must be valid JSON: %v", fieldName, err)
			}
			return v, nil
		}
		return raw, nil
	case "uuid":
		s, ok := raw.(string)
		if !ok || !uuidRE.MatchString(s) {
			return nil, fmt.Errorf("field %q must be a UUID string", fieldName)
		}
		return s, nil
	case "decimal":
		s := scalarString(raw)
		if !decimalRE.MatchString(strings.TrimSpace(s)) {
			return nil, fmt.Errorf("field %q must be a decimal number", fieldName)
		}
		rat, ok := new(big.Rat).SetString(strings.TrimSpace(s))
		if !ok {
			return nil, fmt.Errorf("field %q must be a decimal number", fieldName)
		}
		prec := 38
		scale := 0
		if ft.Precision != nil {
			prec = *ft.Precision
		}
		if ft.Scale != nil {
			scale = *ft.Scale
		}
		if !decimalFits(rat, prec, scale) {
			return nil, fmt.Errorf("field %q violates decimal(%d,%d)", fieldName, prec, scale)
		}
		f, _ := rat.Float64()
		return f, nil
	case "timestamp":
		t, err := parseTimestampValue(raw, ft.Unit, ft.Timezone)
		if err != nil {
			return nil, fmt.Errorf("field %q must be a timestamp: %v", fieldName, err)
		}
		return t, nil
	case "struct":
		obj, ok := raw.(map[string]any)
		if !ok {
			if s, sOK := raw.(string); sOK && fromCSV {
				v, err := decodeJSONValue([]byte(s))
				if err == nil {
					obj, ok = v.(map[string]any)
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("field %q must be an object", fieldName)
		}
		out := map[string]any{}
		for _, sf := range ft.Fields {
			sv, present := obj[sf.Name]
			if !present {
				if sf.EffectiveRequired() {
					return nil, fmt.Errorf("nested field %q.%q is missing", fieldName, sf.Name)
				}
				continue
			}
			if sv == nil {
				if sf.EffectiveNullable() {
					out[sf.Name] = nil
					continue
				}
				return nil, fmt.Errorf("nested field %q.%q is null but nullable=false", fieldName, sf.Name)
			}
			cv, err := coerceValue(sf.Type, sv, false, fieldName+"."+sf.Name)
			if err != nil {
				return nil, err
			}
			if sf.Constraints != nil {
				if msg := checkConstraints(sf.Constraints, cv, fieldName+"."+sf.Name); msg != "" {
					return nil, fmt.Errorf("%s", msg)
				}
			}
			out[sf.Name] = cv
		}
		return out, nil
	case "list":
		arr, ok := raw.([]any)
		if !ok {
			if s, sOK := raw.(string); sOK && fromCSV {
				v, err := decodeJSONValue([]byte(s))
				if err == nil {
					arr, ok = v.([]any)
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("field %q must be an array", fieldName)
		}
		out := make([]any, 0, len(arr))
		for i, item := range arr {
			if ft.Element == nil {
				return nil, fmt.Errorf("field %q list type has no element type", fieldName)
			}
			if item == nil {
				return nil, fmt.Errorf("field %q list element %d is null", fieldName, i)
			}
			cv, err := coerceValue(*ft.Element, item, false, fmt.Sprintf("%s[%d]", fieldName, i))
			if err != nil {
				return nil, err
			}
			out = append(out, cv)
		}
		return out, nil
	case "map":
		obj, ok := raw.(map[string]any)
		if !ok {
			if s, sOK := raw.(string); sOK && fromCSV {
				v, err := decodeJSONValue([]byte(s))
				if err == nil {
					obj, ok = v.(map[string]any)
				}
			}
		}
		if !ok {
			return nil, fmt.Errorf("field %q must be an object map", fieldName)
		}
		out := map[string]any{}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if ft.Value == nil {
				return nil, fmt.Errorf("field %q map type has no value type", fieldName)
			}
			cv, err := coerceValue(*ft.Value, obj[k], false, fieldName+"."+k)
			if err != nil {
				return nil, err
			}
			out[k] = cv
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported type %q", ft.Type)
	}
}

func checkConstraints(c *client.ContractConstraints, value any, fieldName string) string {
	if len(c.Enum) > 0 {
		found := false
		for _, item := range c.Enum {
			if valuesEqual(item, value) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Sprintf("field %q value is not in enum", fieldName)
		}
	}
	if c.Minimum != nil || c.Maximum != nil {
		f, ok := numericValue(value)
		if ok {
			if c.Minimum != nil && f < *c.Minimum {
				return fmt.Sprintf("field %q is below minimum", fieldName)
			}
			if c.Maximum != nil && f > *c.Maximum {
				return fmt.Sprintf("field %q exceeds maximum", fieldName)
			}
		} else {
			return fmt.Sprintf("field %q numeric constraint applied to non-numeric value", fieldName)
		}
	}
	if c.MinLength != nil || c.MaxLength != nil {
		s, ok := value.(string)
		if !ok {
			return fmt.Sprintf("field %q length constraint applied to non-string value", fieldName)
		}
		n := utf8.RuneCountInString(s)
		if c.MinLength != nil && n < *c.MinLength {
			return fmt.Sprintf("field %q is shorter than minLength", fieldName)
		}
		if c.MaxLength != nil && n > *c.MaxLength {
			return fmt.Sprintf("field %q exceeds maxLength", fieldName)
		}
	}
	if c.Pattern != "" {
		s, ok := value.(string)
		if !ok {
			return fmt.Sprintf("field %q pattern constraint applied to non-string value", fieldName)
		}
		ok, err := regexp.MatchString(c.Pattern, s)
		if err != nil || !ok {
			return fmt.Sprintf("field %q does not match pattern", fieldName)
		}
	}
	if c.Format != "" {
		s := scalarString(value)
		switch c.Format {
		case "email":
			if !emailRE.MatchString(s) {
				return fmt.Sprintf("field %q is not a valid email", fieldName)
			}
		case "uri":
			if !strings.Contains(s, "://") && !strings.HasPrefix(s, "mailto:") {
				return fmt.Sprintf("field %q is not a valid uri", fieldName)
			}
		case "uuid":
			if !uuidRE.MatchString(s) {
				return fmt.Sprintf("field %q is not a valid uuid", fieldName)
			}
		case "date":
			if _, err := time.Parse("2006-01-02", s); err != nil {
				return fmt.Sprintf("field %q is not a valid date", fieldName)
			}
		case "time":
			if _, err := parseClock(s); err != nil {
				return fmt.Sprintf("field %q is not a valid time", fieldName)
			}
		case "date-time":
			if _, err := time.Parse(time.RFC3339Nano, s); err != nil {
				return fmt.Sprintf("field %q is not a valid date-time", fieldName)
			}
		}
	}
	if c.MinItems != nil || c.MaxItems != nil {
		switch x := value.(type) {
		case []any:
			if c.MinItems != nil && len(x) < *c.MinItems {
				return fmt.Sprintf("field %q has fewer than minItems", fieldName)
			}
			if c.MaxItems != nil && len(x) > *c.MaxItems {
				return fmt.Sprintf("field %q exceeds maxItems", fieldName)
			}
		case map[string]any:
			if c.MinItems != nil && len(x) < *c.MinItems {
				return fmt.Sprintf("field %q has fewer than minItems", fieldName)
			}
			if c.MaxItems != nil && len(x) > *c.MaxItems {
				return fmt.Sprintf("field %q exceeds maxItems", fieldName)
			}
		case string:
			// length constraints already cover strings
		default:
			return fmt.Sprintf("field %q item constraint applied to non-collection value", fieldName)
		}
	}
	return ""
}
