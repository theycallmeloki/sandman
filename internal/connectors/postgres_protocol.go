package connectors

// PostgreSQL protocol helpers: wire framing, startup/auth/SCRAM primitives,
// backend message parsing, and extended-query/parameter encoding.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"unicode/utf8"
)

var errPostgresProtocol = errors.New("postgres protocol error")

func postgresProtocolErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errPostgresProtocol, fmt.Sprintf(format, args...))
}

func postgresSSLRequestBytes() []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], 8)
	binary.BigEndian.PutUint32(b[4:8], postgresSSLRequestCode)
	return b
}

func postgresStartupBytes(user, database string) []byte {
	var body []byte
	body = binary.BigEndian.AppendUint32(body, postgresProtocolVersion)
	body = appendCString(body, "user")
	body = appendCString(body, user)
	body = appendCString(body, "database")
	body = appendCString(body, database)
	body = appendCString(body, "application_name")
	body = appendCString(body, postgresApplicationName)
	body = appendCString(body, "client_encoding")
	body = appendCString(body, "UTF8")
	body = append(body, 0)
	out := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:], body)
	return out
}

func appendCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, 0)
}

func writeFullConn(conn net.Conn, data []byte) error {
	for len(data) > 0 {
		n, err := conn.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func postgresFrontendMessage(typ byte, payload []byte) []byte {
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(4+len(payload)))
	copy(buf[5:], payload)
	return buf
}

func postgresAuthProtocolError() *PostgresError {
	return &PostgresError{Code: "source_inconsistent", Message: "invalid PostgreSQL authentication exchange", Retryable: false}
}

func parsePostgresSASLMechanisms(data []byte) ([]string, error) {
	var out []string
	rest := data
	for {
		idx := strings.IndexByte(string(rest), 0)
		if idx < 0 {
			return nil, fmt.Errorf("unterminated SASL mechanism list")
		}
		if idx == 0 {
			return out, nil
		}
		out = append(out, string(rest[:idx]))
		rest = rest[idx+1:]
	}
}

func parseSCRAMAttributes(msg string) (map[string]string, error) {
	attrs := map[string]string{}
	if msg == "" {
		return attrs, nil
	}
	for _, part := range strings.Split(msg, ",") {
		eq := strings.IndexByte(part, '=')
		if eq <= 0 {
			return nil, fmt.Errorf("malformed SCRAM attribute")
		}
		key := part[:eq]
		if _, dup := attrs[key]; dup {
			return nil, fmt.Errorf("duplicate SCRAM attribute")
		}
		attrs[key] = part[eq+1:]
	}
	return attrs, nil
}

func hmacSHA256Bytes(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func pbkdf2SHA256(password, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, password)
	mac.Write(salt)
	var counter [4]byte
	binary.BigEndian.PutUint32(counter[:], 1)
	mac.Write(counter[:])
	u := mac.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < iterations; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(nil)
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return out
}

type postgresErrorFields struct {
	Severity string
	SQLState string
	Message  string
}

func parsePostgresErrorPayload(payload []byte) (postgresErrorFields, error) {
	var out postgresErrorFields
	i := 0
	for i < len(payload) {
		code := payload[i]
		i++
		if code == 0 {
			if i != len(payload) {
				return out, fmt.Errorf("trailing error fields")
			}
			return out, nil
		}
		end := i
		for end < len(payload) && payload[end] != 0 {
			end++
		}
		if end >= len(payload) {
			return out, fmt.Errorf("unterminated error field")
		}
		val := string(payload[i:end])
		i = end + 1
		switch code {
		case 'S', 'V':
			out.Severity = val
		case 'C':
			out.SQLState = val
		case 'M':
			out.Message = val
		}
	}
	return out, nil
}

func sanitizePostgresServerMessage(msg string) string {
	msg = strings.ToValidUTF8(msg, "")
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > maxPostgresServerMessageLen {
		msg = msg[:maxPostgresServerMessageLen] + "..."
	}
	return msg
}
func parsePostgresParameterStatus(payload []byte) (string, string, error) {
	first := strings.IndexByte(string(payload), 0)
	if first < 0 || first+1 >= len(payload) {
		return "", "", fmt.Errorf("malformed parameter status")
	}
	name := string(payload[:first])
	rest := payload[first+1:]
	second := strings.IndexByte(string(rest), 0)
	if second < 0 {
		return "", "", fmt.Errorf("malformed parameter status")
	}
	return name, string(rest[:second]), nil
}

// ---- message readers shared by simple/extended queries ----

func parseCStringPrefix(payload []byte) string {
	idx := strings.IndexByte(string(payload), 0)
	if idx < 0 {
		return ""
	}
	return string(payload[:idx])
}

func parsePostgresRowDescription(payload []byte) ([]PostgresColumn, error) {
	if len(payload) < 2 {
		return nil, fmt.Errorf("short RowDescription")
	}
	count := int(int16(binary.BigEndian.Uint16(payload[0:2])))
	if count < 0 {
		return nil, fmt.Errorf("negative column count")
	}
	offset := 2
	cols := make([]PostgresColumn, 0, count)
	for i := 0; i < count; i++ {
		zero := -1
		for j := offset; j < len(payload); j++ {
			if payload[j] == 0 {
				zero = j
				break
			}
		}
		if zero < 0 {
			return nil, fmt.Errorf("unterminated column name")
		}
		name := string(payload[offset:zero])
		if !utf8.ValidString(name) {
			return nil, fmt.Errorf("invalid UTF-8 column name")
		}
		offset = zero + 1
		if offset+18 > len(payload) {
			return nil, fmt.Errorf("truncated column descriptor")
		}
		typeOID := binary.BigEndian.Uint32(payload[offset+6 : offset+10])
		typeSize := int16(binary.BigEndian.Uint16(payload[offset+10 : offset+12]))
		typeModifier := int32(binary.BigEndian.Uint32(payload[offset+12 : offset+16]))
		format := int16(binary.BigEndian.Uint16(payload[offset+16 : offset+18]))
		offset += 18
		if format != 0 {
			return nil, fmt.Errorf("binary result format is not supported")
		}
		cols = append(cols, PostgresColumn{
			Ordinal:      i + 1,
			Name:         name,
			Type:         postgresTypeName(typeOID),
			TypeOID:      typeOID,
			TypeSize:     typeSize,
			TypeModifier: typeModifier,
		})
	}
	if offset != len(payload) {
		return nil, fmt.Errorf("trailing bytes in RowDescription")
	}
	return cols, nil
}

// ---- parameter and extended query encoding ----

func encodePostgresParams(params []PostgresValue) ([][]byte, []bool, error) {
	if len(params) > maxPostgresBindParams {
		return nil, nil, postgresConfigError(fmt.Sprintf("at most %d query parameters are supported", maxPostgresBindParams))
	}
	encoded := make([][]byte, len(params))
	nulls := make([]bool, len(params))
	for i, p := range params {
		if err := ValidatePostgresValue(p); err != nil {
			return nil, nil, postgresConfigError(fmt.Sprintf("parameter %d: %v", i+1, err))
		}
		if p.Type == PostgresTypeNull {
			nulls[i] = true
			continue
		}
		switch p.Type {
		case PostgresTypeBytes:
			raw, err := hex.DecodeString(p.Value)
			if err != nil {
				return nil, nil, postgresConfigError(fmt.Sprintf("parameter %d has invalid bytes", i+1))
			}
			encoded[i] = append([]byte(`\x`), []byte(hex.EncodeToString(raw))...)
		default:
			encoded[i] = []byte(p.Value)
		}
	}
	return encoded, nulls, nil
}

func buildPostgresExtendedQuery(query string, encoded [][]byte, nulls []bool, introspectOnly bool) []byte {
	var buf []byte
	// Parse (unnamed statement).
	var parse []byte
	parse = appendCString(parse, "")
	parse = appendCString(parse, query)
	if introspectOnly {
		parse = binary.BigEndian.AppendUint16(parse, 0)
	} else {
		parse = binary.BigEndian.AppendUint16(parse, uint16(len(encoded)))
		for range encoded {
			parse = binary.BigEndian.AppendUint32(parse, 0) // let server infer $N types
		}
	}
	buf = append(buf, postgresFrontendMessage('P', parse)...)
	if introspectOnly {
		// Describe statement.
		buf = append(buf, postgresFrontendMessage('D', append([]byte{'S'}, appendCString(nil, "")...))...)
		buf = append(buf, postgresFrontendMessage('S', nil)...)
		return buf
	}
	// Bind (unnamed portal -> unnamed statement, all text formats).
	var bind []byte
	bind = appendCString(bind, "")                // portal
	bind = appendCString(bind, "")                // statement
	bind = binary.BigEndian.AppendUint16(bind, 0) // no parameter format codes => all text
	bind = binary.BigEndian.AppendUint16(bind, uint16(len(encoded)))
	for i, data := range encoded {
		if nulls[i] {
			bind = binary.BigEndian.AppendUint32(bind, 0xffffffff)
			continue
		}
		bind = binary.BigEndian.AppendUint32(bind, uint32(len(data)))
		bind = append(bind, data...)
	}
	bind = binary.BigEndian.AppendUint16(bind, 0) // no result format codes => all text
	buf = append(buf, postgresFrontendMessage('B', bind)...)
	// Describe portal, Execute, Sync.
	buf = append(buf, postgresFrontendMessage('D', append([]byte{'P'}, appendCString(nil, "")...))...)
	var exec []byte
	exec = appendCString(exec, "")
	exec = binary.BigEndian.AppendUint32(exec, 0)
	buf = append(buf, postgresFrontendMessage('E', exec)...)
	buf = append(buf, postgresFrontendMessage('S', nil)...)
	return buf
}
