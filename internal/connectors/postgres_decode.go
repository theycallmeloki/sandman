package connectors

// PostgreSQL value decoding: wire-to-canonical conversion, typed value
// canonicalization/validation, and DataRow decoding.

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func CanonicalizePostgresValue(typ PostgresValueType, raw string) (PostgresValue, error) {
	canonical, err := canonicalizePostgresValue(typ, raw)
	if err != nil {
		return PostgresValue{}, &PostgresError{Code: DiagInvalidConnector, Message: "invalid PostgreSQL value: " + err.Error(), Retryable: false}
	}
	return PostgresValue{Type: typ, Value: canonical}, nil
}

func canonicalizePostgresValue(typ PostgresValueType, raw string) (string, error) {
	switch typ {
	case PostgresTypeNull:
		if raw != "" {
			return "", fmt.Errorf("null value must be empty")
		}
		return "", nil
	case PostgresTypeBoolean:
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "t", "true", "1", "yes", "on":
			return "true", nil
		case "f", "false", "0", "no", "off":
			return "false", nil
		default:
			return "", fmt.Errorf("invalid boolean %q", raw)
		}
	case PostgresTypeNumber:
		return canonicalPostgresNumber(raw)
	case PostgresTypeTimestamp:
		return canonicalPostgresTimestamp(raw)
	case PostgresTypeDate:
		return canonicalPostgresDate(raw)
	case PostgresTypeText:
		if !utf8.ValidString(raw) {
			return "", fmt.Errorf("text value is not valid UTF-8")
		}
		return raw, nil
	case PostgresTypeBytes:
		s := strings.TrimSpace(raw)
		if strings.HasPrefix(s, `\x`) || strings.HasPrefix(s, `\X`) {
			s = s[2:]
		}
		if len(s)%2 != 0 {
			return "", fmt.Errorf("bytea hex value has odd length")
		}
		if _, err := hex.DecodeString(s); err != nil {
			return "", fmt.Errorf("bytea hex value is invalid")
		}
		return strings.ToLower(s), nil
	}
	return "", fmt.Errorf("unknown value type %q", string(typ))
}

// ValidatePostgresValue checks that a value is typed and canonical.
func ValidatePostgresValue(v PostgresValue) error {
	canonical, err := canonicalizePostgresValue(v.Type, v.Value)
	if err != nil {
		return err
	}
	if canonical != v.Value {
		return fmt.Errorf("value is not canonical for type %s", v.Type)
	}
	return nil
}

func canonicalPostgresNumber(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("number is empty")
	}
	switch strings.ToLower(s) {
	case "nan":
		return "NaN", nil
	case "infinity", "+infinity", "inf", "+inf":
		return "Infinity", nil
	case "-infinity", "-inf":
		return "-Infinity", nil
	}
	if len(s) > maxPostgresValueLength {
		return "", fmt.Errorf("number is too long")
	}
	sign := ""
	if s[0] == '+' || s[0] == '-' {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
	}
	if s == "" {
		return "", fmt.Errorf("invalid number")
	}
	exp := 0
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		e, err := strconv.Atoi(s[idx+1:])
		if err != nil || e > 100000 || e < -100000 {
			return "", fmt.Errorf("invalid number exponent")
		}
		exp = e
		s = s[:idx]
	}
	dot := strings.IndexByte(s, '.')
	intPart := s
	fracPart := ""
	if dot >= 0 {
		intPart = s[:dot]
		fracPart = s[dot+1:]
		if strings.Contains(fracPart, ".") {
			return "", fmt.Errorf("invalid number")
		}
	}
	if intPart == "" && fracPart == "" {
		return "", fmt.Errorf("invalid number")
	}
	for _, part := range []string{intPart, fracPart} {
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return "", fmt.Errorf("invalid number")
			}
		}
	}
	digits := strings.TrimLeft(intPart+fracPart, "0")
	scale := len(fracPart) - exp
	// Strip trailing zeros in the significant digits, shifting the scale.
	if digits == "" {
		return "0", nil
	}
	trimmed := strings.TrimRight(digits, "0")
	scale -= len(digits) - len(trimmed)
	digits = trimmed
	if len(digits)+absInt(scale) > maxPostgresValueLength {
		return "", fmt.Errorf("number is too long")
	}
	var out string
	if scale > 0 {
		if len(digits) <= scale {
			out = "0." + strings.Repeat("0", scale-len(digits)) + digits
		} else {
			cut := len(digits) - scale
			out = digits[:cut] + "." + digits[cut:]
		}
	} else {
		out = digits + strings.Repeat("0", -scale)
	}
	return sign + out, nil
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func canonicalPostgresTimestamp(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("timestamp is empty")
	}
	layouts := []string{
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999Z0700",
		"2006-01-02 15:04:05.999999999Z07",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05Z0700",
		"2006-01-02 15:04:05Z07",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		time.RFC3339Nano,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC().Format(time.RFC3339Nano), nil
		}
	}
	return "", fmt.Errorf("invalid timestamp %q", raw)
}

func canonicalPostgresDate(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return "", fmt.Errorf("invalid date %q", raw)
	}
	return t.Format("2006-01-02"), nil
}

func decodePostgresWireValue(col PostgresColumn, raw []byte) (PostgresValue, error) {
	typ := postgresValueTypeForOID(col.TypeOID)
	canonical, err := canonicalizePostgresValue(typ, string(raw))
	if err != nil {
		return PostgresValue{}, fmt.Errorf("column %q: %v", col.Name, err)
	}
	return PostgresValue{Type: typ, Value: canonical}, nil
}

func parsePostgresDataRow(payload []byte, columns []PostgresColumn) ([]PostgresValue, int64, error) {
	if len(payload) < 2 {
		return nil, 0, fmt.Errorf("short DataRow")
	}
	count := int(int16(binary.BigEndian.Uint16(payload[0:2])))
	if count < 0 {
		return nil, 0, fmt.Errorf("negative DataRow column count")
	}
	if count != len(columns) {
		return nil, 0, fmt.Errorf("DataRow column count %d does not match RowDescription count %d", count, len(columns))
	}
	offset := 2
	row := make([]PostgresValue, count)
	var total int64
	for i := 0; i < count; i++ {
		if offset+4 > len(payload) {
			return nil, 0, fmt.Errorf("truncated DataRow value length")
		}
		n := int32(binary.BigEndian.Uint32(payload[offset : offset+4]))
		offset += 4
		if n == -1 {
			row[i] = PostgresNullValue()
			continue
		}
		if n < 0 {
			return nil, 0, fmt.Errorf("invalid DataRow value length")
		}
		if offset+int(n) > len(payload) {
			return nil, 0, fmt.Errorf("truncated DataRow value")
		}
		raw := payload[offset : offset+int(n)]
		offset += int(n)
		total += int64(n)
		v, err := decodePostgresWireValue(columns[i], raw)
		if err != nil {
			return nil, 0, err
		}
		row[i] = v
	}
	if offset != len(payload) {
		return nil, 0, fmt.Errorf("trailing bytes in DataRow")
	}
	return row, total, nil
}
