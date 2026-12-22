package contracts

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

func parseInteger(typeName string, raw any) (any, error) {
	var s string
	switch v := raw.(type) {
	case json.Number:
		s = v.String()
	case string:
		s = strings.TrimSpace(v)
	default:
		return nil, fmt.Errorf("expected integer type %s", typeName)
	}
	if strings.ContainsAny(s, ".eE") {
		return nil, fmt.Errorf("expected integer type %s", typeName)
	}
	var min, max int64
	var signed bool
	switch typeName {
	case "int8":
		signed, min, max = true, math.MinInt8, math.MaxInt8
	case "int16":
		signed, min, max = true, math.MinInt16, math.MaxInt16
	case "int32":
		signed, min, max = true, math.MinInt32, math.MaxInt32
	case "int64":
		signed, min, max = true, math.MinInt64, math.MaxInt64
	case "uint8":
		min, max = 0, math.MaxUint8
	case "uint16":
		min, max = 0, math.MaxUint16
	case "uint32":
		min, max = 0, math.MaxUint32
	case "uint64":
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("expected %s", typeName)
		}
		return n, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < min || n > max {
		return nil, fmt.Errorf("value out of range for %s", typeName)
	}
	if signed {
		return n, nil
	}
	return uint64(n), nil
}

func parseFloatValue(raw any) (float64, error) {
	switch v := raw.(type) {
	case json.Number:
		return strconv.ParseFloat(v.String(), 64)
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("not a number")
		}
		return f, nil
	case float64:
		return v, nil
	case float32:
		return float64(v), nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case uint64:
		return float64(v), nil
	}
	return 0, fmt.Errorf("not a number")
}

func scalarString(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	default:
		return fmt.Sprint(v)
	}
}

func parseClock(s string) (time.Time, error) {
	for _, layout := range []string{"15:04:05.999999999", "15:04:05", "15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid time")
}

func parseTimestampValue(raw any, unit, timezone string) (time.Time, error) {
	unit = strings.TrimSpace(unit)
	if unit == "" {
		unit = "micros"
	}
	switch v := raw.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(v.String(), 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("invalid numeric timestamp")
		}
		return epochToTime(f, unit), nil
	case string:
		s := strings.TrimSpace(v)
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), nil
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return epochToTime(f, unit), nil
		}
		for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
			if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
				return t.UTC(), nil
			}
		}
		return time.Time{}, fmt.Errorf("unsupported timestamp %q", s)
	case time.Time:
		return v.UTC(), nil
	default:
		return time.Time{}, fmt.Errorf("unsupported timestamp value")
	}
}

func epochToTime(v float64, unit string) time.Time {
	switch unit {
	case "seconds":
		sec := int64(v)
		return time.Unix(sec, int64((v-float64(sec))*1e9)).UTC()
	case "millis":
		return time.UnixMilli(int64(v)).UTC()
	default: // micros or nanos
		if unit == "nanos" {
			return time.Unix(0, int64(v)).UTC()
		}
		return time.UnixMicro(int64(v)).UTC()
	}
}

func decimalFits(rat *big.Rat, precision, scale int) bool {
	if precision < 1 || scale < 0 || scale > precision {
		return false
	}
	// Find the minimal scale needed to represent rat exactly, bounded by 38.
	ten := big.NewInt(10)
	pow := new(big.Int).Exp(ten, big.NewInt(int64(scale)), nil)
	scaled := new(big.Rat).Mul(rat, new(big.Rat).SetInt(pow))
	if !scaled.IsInt() {
		return false
	}
	num := new(big.Int).Abs(scaled.Num())
	digits := len(num.String())
	if num.Sign() == 0 {
		digits = 1
	}
	// Integer digits must fit precision-scale.
	intDigits := digits - scale
	if intDigits < 0 {
		intDigits = 0
	}
	fracDigits := digits
	if intDigits+scale < digits {
		fracDigits = digits
	}
	_ = fracDigits
	return intDigits <= precision-scale && digits <= precision
}

func valuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if af, ok := numericValue(a); ok {
		if bf, ok := numericValue(b); ok {
			return af == bf
		}
	}
	if at, ok := a.(time.Time); ok {
		if bt, ok := b.(time.Time); ok {
			return at.Equal(bt)
		}
	}
	return scalarString(a) == scalarString(b)
}

func numericValue(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(x.String(), 64)
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case int16:
		return float64(x), true
	case int8:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint8:
		return float64(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return 0, false
}

func valueKey(v any) string {
	if v == nil {
		return "null"
	}
	if t, ok := v.(time.Time); ok {
		return "t:" + t.UTC().Format(time.RFC3339Nano)
	}
	if f, ok := numericValue(v); ok {
		return "n:" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	if s, ok := v.(string); ok {
		return "s:" + s
	}
	b, err := json.Marshal(v)
	if err == nil {
		return "j:" + string(b)
	}
	return "v:" + fmt.Sprint(v)
}
