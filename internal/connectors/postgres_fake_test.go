package connectors

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePG is a minimal in-process PostgreSQL protocol 3.0 (pgwire) server
// covering the subset the source client uses: SSL negotiation, startup,
// cleartext/MD5/SCRAM-SHA-256/trust authentication, simple and extended query
// protocol framing, RowDescription/DataRow/ErrorResponse/ReadyForQuery, and
// test hooks for failures, delays, malformed responses, and connection drops.
// It has no SQL engine; tests configure the result columns and rows returned
// for user queries.

type fakePGValue struct {
	Data string
	Null bool
}

func fakePGText(s string) fakePGValue { return fakePGValue{Data: s} }
func fakePGNull() fakePGValue         { return fakePGValue{Null: true} }

type fakePGParam struct {
	Data []byte
	Null bool
}

type fakePGEvent struct {
	Kind       string // simple, parse, bind, describe, execute, sync, close, terminate
	Query      string
	Statement  string
	Params     []fakePGParam
	ParamCount int
	MessageTyp byte
}

type fakePGHookResult struct {
	Delay         time.Duration
	ErrorSQLState string
	ErrorMessage  string
	ErrorDetail   string
	CloseConn     bool
	RawThenClose  []byte
	ReadyStatus   byte
}

type fakePGConfig struct {
	authMode  string // cleartext | md5 | scram | trust | unsupported
	username  string
	password  string
	database  string
	superuser bool
	tlsCert   *tls.Certificate

	columns          []PostgresColumn
	rows             [][]fakePGValue
	queryErrSQLState string
	queryErrMessage  string
	queryErrDetail   string
}

type fakePG struct {
	t        *testing.T
	listener net.Listener
	mu       sync.Mutex
	cfg      fakePGConfig
	hook     func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult
	events   []fakePGEvent
	conns    map[*fakePGConn]struct{}
	closed   bool
	wg       sync.WaitGroup
}

func newFakePostgres(t *testing.T, cfg fakePGConfig) *fakePG {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake postgres: %v", err)
	}
	if cfg.authMode == "" {
		cfg.authMode = "trust"
	}
	s := &fakePG{t: t, listener: ln, cfg: cfg, conns: map[*fakePGConn]struct{}{}}
	s.wg.Add(1)
	go s.acceptLoop()
	t.Cleanup(func() {
		s.close()
	})
	return s
}

func (s *fakePG) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	conns := make([]*fakePGConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	_ = s.listener.Close()
	for _, c := range conns {
		_ = c.conn.Close()
	}
	s.wg.Wait()
}

func (s *fakePG) addr() (string, int) {
	host, portStr, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		panic(err)
	}
	port := 0
	for i := 0; i < len(portStr); i++ {
		port = port*10 + int(portStr[i]-'0')
	}
	return host, port
}

func (s *fakePG) setConfig(update func(*fakePGConfig)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(&s.cfg)
}

func (s *fakePG) setHook(h func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = h
}

func (s *fakePG) config() fakePGConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.cfg
	if cfg.columns != nil {
		cfg.columns = append([]PostgresColumn(nil), cfg.columns...)
	}
	return cfg
}

func (s *fakePG) hookFor(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
	s.mu.Lock()
	s.events = append(s.events, ev)
	h := s.hook
	s.mu.Unlock()
	if h == nil {
		return nil
	}
	return h(c, ev)
}

func (s *fakePG) eventLog() []fakePGEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]fakePGEvent, len(s.events))
	copy(out, s.events)
	return out
}

func (s *fakePG) countEvents(kind string) int {
	n := 0
	for _, ev := range s.eventLog() {
		if ev.Kind == kind {
			n++
		}
	}
	return n
}

func (s *fakePG) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		c := &fakePGConn{srv: s, conn: conn, reader: bufio.NewReader(conn)}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				_ = c.conn.Close()
			}()
			c.serve()
		}()
	}
}

type fakePGConn struct {
	srv    *fakePG
	conn   net.Conn
	reader *bufio.Reader

	startupParams map[string]string
	sslUsed       bool
	txStatus      byte // I | T | E
	pendingError  bool
	parsedSQL     string
	paramCount    int
	params        []fakePGParam
}

func (c *fakePGConn) writeMessage(typ byte, payload []byte) error {
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(4+len(payload)))
	copy(buf[5:], payload)
	_, err := c.conn.Write(buf)
	return err
}

func (c *fakePGConn) writeRaw(data []byte) error {
	_, err := c.conn.Write(data)
	return err
}

func (c *fakePGConn) readMessage() (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(c.reader, header[:]); err != nil {
		return 0, nil, err
	}
	typ := header[0]
	length := int64(binary.BigEndian.Uint32(header[1:5]))
	if length < 4 || length-4 > 64<<20 {
		return 0, nil, fmt.Errorf("bad message length %d", length)
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(c.reader, payload); err != nil {
		return 0, nil, err
	}
	return typ, payload, nil
}

func (c *fakePGConn) status() byte {
	if c.txStatus == 0 {
		return 'I'
	}
	return c.txStatus
}

func (c *fakePGConn) sendAuth(authType uint32, extra []byte) error {
	payload := make([]byte, 4+len(extra))
	binary.BigEndian.PutUint32(payload[0:4], authType)
	copy(payload[4:], extra)
	return c.writeMessage('R', payload)
}

func (c *fakePGConn) sendError(sqlstate, message, detail string) error {
	var payload []byte
	addField := func(code byte, val string) {
		if val == "" {
			return
		}
		payload = append(payload, code)
		payload = appendCString(payload, val)
	}
	addField('S', "ERROR")
	addField('V', "ERROR")
	addField('C', sqlstate)
	addField('M', message)
	addField('D', detail)
	payload = append(payload, 0)
	return c.writeMessage('E', payload)
}

func (c *fakePGConn) sendReady(status byte) error {
	if status == 0 {
		status = c.status()
	}
	return c.writeMessage('Z', []byte{status})
}

func (c *fakePGConn) sendCommandComplete(tag string) error {
	return c.writeMessage('C', appendCString(nil, tag))
}

func (c *fakePGConn) sendRowDescription(cols []PostgresColumn) error {
	if len(cols) == 0 {
		return c.writeMessage('n', nil)
	}
	payload := make([]byte, 2)
	binary.BigEndian.PutUint16(payload[0:2], uint16(len(cols)))
	for _, col := range cols {
		payload = appendCString(payload, col.Name)
		payload = binary.BigEndian.AppendUint32(payload, 0) // table oid
		payload = binary.BigEndian.AppendUint16(payload, 0) // column attr
		payload = binary.BigEndian.AppendUint32(payload, col.TypeOID)
		payload = binary.BigEndian.AppendUint16(payload, uint16(col.TypeSize))
		payload = binary.BigEndian.AppendUint32(payload, uint32(col.TypeModifier))
		payload = binary.BigEndian.AppendUint16(payload, 0) // text format
	}
	return c.writeMessage('T', payload)
}

func (c *fakePGConn) sendDataRow(values []fakePGValue) error {
	payload := make([]byte, 2)
	binary.BigEndian.PutUint16(payload[0:2], uint16(len(values)))
	for _, v := range values {
		if v.Null {
			payload = binary.BigEndian.AppendUint32(payload, 0xffffffff)
			continue
		}
		payload = binary.BigEndian.AppendUint32(payload, uint32(len(v.Data)))
		payload = append(payload, v.Data...)
	}
	return c.writeMessage('D', payload)
}

func (c *fakePGConn) serve() {
	if err := c.handshake(); err != nil {
		return
	}
	for {
		typ, payload, err := c.readMessage()
		if err != nil {
			return
		}
		switch typ {
		case 'Q':
			if err := c.handleSimple(payload); err != nil {
				return
			}
		case 'P':
			if err := c.handleParse(payload); err != nil {
				return
			}
		case 'B':
			if err := c.handleBind(payload); err != nil {
				return
			}
		case 'D':
			if err := c.handleDescribe(payload); err != nil {
				return
			}
		case 'E':
			if err := c.handleExecute(payload); err != nil {
				return
			}
		case 'S':
			if err := c.handleSync(); err != nil {
				return
			}
		case 'C':
			if err := c.writeMessage('3', nil); err != nil {
				return
			}
		case 'X':
			return
		default:
			_ = c.sendError("08P01", "unsupported frontend message", "")
			return
		}
	}
}

func readCString(data []byte) (string, []byte, error) {
	idx := -1
	for i, b := range data {
		if b == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", nil, fmt.Errorf("unterminated cstring")
	}
	return string(data[:idx]), data[idx+1:], nil
}

func (c *fakePGConn) handshake() error {
	var startupPayload []byte
	for {
		var lenBuf [4]byte
		if _, err := io.ReadFull(c.reader, lenBuf[:]); err != nil {
			return err
		}
		length := int64(binary.BigEndian.Uint32(lenBuf[:]))
		if length < 8 || length > 64<<20 {
			return fmt.Errorf("bad startup length %d", length)
		}
		payload := make([]byte, length-4)
		if _, err := io.ReadFull(c.reader, payload); err != nil {
			return err
		}
		code := binary.BigEndian.Uint32(payload[0:4])
		if code == postgresSSLRequestCode {
			cfg := c.srv.config()
			if cfg.tlsCert == nil {
				if _, err := c.conn.Write([]byte{'N'}); err != nil {
					return err
				}
				continue
			}
			if _, err := c.conn.Write([]byte{'S'}); err != nil {
				return err
			}
			tlsConn := tls.Server(c.conn, &tls.Config{Certificates: []tls.Certificate{*cfg.tlsCert}, MinVersion: tls.VersionTLS12})
			if err := tlsConn.Handshake(); err != nil {
				return err
			}
			c.conn = tlsConn
			c.reader = bufio.NewReader(tlsConn)
			c.sslUsed = true
			continue
		}
		startupPayload = payload
		break
	}
	cfg := c.srv.config()
	if len(startupPayload) < 4 {
		return fmt.Errorf("short startup message")
	}
	version := binary.BigEndian.Uint32(startupPayload[0:4])
	if version != postgresProtocolVersion {
		_ = c.sendError("08P01", "unsupported protocol version", "")
		return fmt.Errorf("bad protocol version")
	}
	rest := startupPayload[4:]
	params := map[string]string{}
	for len(rest) > 0 {
		if rest[0] == 0 {
			break
		}
		key, next, err := readCString(rest)
		if err != nil {
			return err
		}
		val, next2, err := readCString(next)
		if err != nil {
			return err
		}
		params[key] = val
		rest = next2
	}
	c.startupParams = params
	if cfg.username != "" && params["user"] != cfg.username {
		_ = c.sendError("28000", fmt.Sprintf("role %q does not exist", params["user"]), "")
		return fmt.Errorf("role mismatch")
	}
	if cfg.database != "" && params["database"] != cfg.database {
		_ = c.sendError("3D000", fmt.Sprintf("database %q does not exist", params["database"]), "")
		return fmt.Errorf("database mismatch")
	}
	ev := fakePGEvent{Kind: "startup", Query: params["user"] + "@" + params["database"]}
	if hook := c.srv.hookFor(c, ev); hook != nil {
		if hook.Delay > 0 {
			time.Sleep(hook.Delay)
		}
		if len(hook.RawThenClose) > 0 {
			_ = c.writeRaw(hook.RawThenClose)
			return fmt.Errorf("hook closed connection")
		}
		if hook.CloseConn {
			return fmt.Errorf("hook closed connection")
		}
		if hook.ErrorSQLState != "" {
			_ = c.sendError(hook.ErrorSQLState, hook.ErrorMessage, hook.ErrorDetail)
			return fmt.Errorf("hook startup error")
		}
	}
	switch cfg.authMode {
	case "trust":
		if err := c.sendAuth(0, nil); err != nil {
			return err
		}
	case "cleartext":
		if err := c.sendAuth(3, nil); err != nil {
			return err
		}
		typ, payload, err := c.readMessage()
		if err != nil || typ != 'p' {
			return fmt.Errorf("expected password message")
		}
		got := strings.TrimSuffix(string(payload), "\x00")
		if got != cfg.password {
			_ = c.sendError("28P01", "password authentication failed", "")
			return fmt.Errorf("bad password")
		}
		if err := c.sendAuth(0, nil); err != nil {
			return err
		}
	case "md5":
		salt := []byte{0x11, 0x22, 0x33, 0x44}
		if err := c.sendAuth(5, salt); err != nil {
			return err
		}
		typ, payload, err := c.readMessage()
		if err != nil || typ != 'p' {
			return fmt.Errorf("expected password message")
		}
		got := strings.TrimSuffix(string(payload), "\x00")
		inner := md5SumHex([]byte(cfg.password + cfg.username))
		outer := md5SumHex(append([]byte(inner), salt...))
		if got != "md5"+outer {
			_ = c.sendError("28P01", "password authentication failed", "")
			return fmt.Errorf("bad md5 password")
		}
		if err := c.sendAuth(0, nil); err != nil {
			return err
		}
	case "scram":
		if err := c.handleSCRAMAuth(cfg); err != nil {
			return err
		}
	case "unsupported":
		if err := c.sendAuth(7, nil); err != nil {
			return err
		}
		// GSSENC not supported by client; it should close.
		_, _, _ = c.readMessage()
		return fmt.Errorf("unsupported auth")
	default:
		_ = c.sendError("28P01", "unknown authentication mode", "")
		return fmt.Errorf("unknown auth mode")
	}
	for _, kv := range [][2]string{
		{"server_version", "16.2"},
		{"server_encoding", "UTF8"},
		{"client_encoding", "UTF8"},
		{"TimeZone", "UTC"},
	} {
		payload := appendCString(nil, kv[0])
		payload = appendCString(payload, kv[1])
		if err := c.writeMessage('S', payload); err != nil {
			return err
		}
	}
	key := make([]byte, 8)
	binary.BigEndian.PutUint32(key[0:4], 1234)
	binary.BigEndian.PutUint32(key[4:8], 5678)
	if err := c.writeMessage('K', key); err != nil {
		return err
	}
	return c.sendReady('I')
}

func md5SumHex(b []byte) string {
	sum := md5Sum(b)
	return hex.EncodeToString(sum[:])
}

func (c *fakePGConn) handleSCRAMAuth(cfg fakePGConfig) error {
	mechs := append(appendCString(nil, "SCRAM-SHA-256"), 0)
	if err := c.sendAuth(10, mechs); err != nil {
		return err
	}
	typ, payload, err := c.readMessage()
	if err != nil || typ != 'p' {
		return fmt.Errorf("expected SASL initial response")
	}
	mech, rest, err := readCString(payload)
	if err != nil || mech != "SCRAM-SHA-256" {
		_ = c.sendError("28P01", "unsupported SCRAM mechanism", "")
		return fmt.Errorf("bad SCRAM mechanism")
	}
	if len(rest) < 4 {
		return fmt.Errorf("short SASL initial response")
	}
	msgLen := int(binary.BigEndian.Uint32(rest[0:4]))
	if msgLen < 0 || 4+msgLen > len(rest) {
		return fmt.Errorf("bad SASL initial response length")
	}
	clientFirst := string(rest[4 : 4+msgLen])
	if !strings.HasPrefix(clientFirst, "n,,") {
		_ = c.sendError("28P01", "invalid SCRAM client-first message", "")
		return fmt.Errorf("bad SCRAM client-first")
	}
	bare := strings.TrimPrefix(clientFirst, "n,,")
	attrs, err := parseSCRAMAttributes(bare)
	if err != nil || attrs["r"] == "" {
		_ = c.sendError("28P01", "invalid SCRAM client-first message", "")
		return fmt.Errorf("bad SCRAM attrs")
	}
	combinedNonce := attrs["r"] + "servernonce"
	salt := []byte("fake-scram-salt!")
	iterations := 4096
	serverFirst := fmt.Sprintf("r=%s,s=%s,i=%d", combinedNonce, base64.StdEncoding.EncodeToString(salt), iterations)
	if err := c.sendAuth(11, []byte(serverFirst)); err != nil {
		return err
	}
	typ, payload, err = c.readMessage()
	if err != nil || typ != 'p' {
		return fmt.Errorf("expected SASL response")
	}
	clientFinal := string(payload)
	idx := strings.LastIndex(clientFinal, ",p=")
	if idx < 0 {
		return fmt.Errorf("missing SCRAM proof")
	}
	withoutProof := clientFinal[:idx]
	finalAttrs, err := parseSCRAMAttributes(withoutProof)
	if err != nil || finalAttrs["r"] != combinedNonce || finalAttrs["c"] != "biws" {
		_ = c.sendError("28P01", "invalid SCRAM client-final message", "")
		return fmt.Errorf("bad SCRAM client-final")
	}
	proof, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(clientFinal[idx:], ",p="))
	if err != nil || len(proof) != sha256.Size {
		_ = c.sendError("28P01", "invalid SCRAM proof", "")
		return fmt.Errorf("bad SCRAM proof encoding")
	}
	salted := fakePBKDF2([]byte(cfg.password), salt, iterations)
	clientKey := hmacSHA256Bytes(salted, []byte("Client Key"))
	storedKey := sha256.Sum256(clientKey)
	authMessage := bare + "," + serverFirst + "," + withoutProof
	clientSignature := hmacSHA256Bytes(storedKey[:], []byte(authMessage))
	recoveredKey := make([]byte, len(proof))
	for i := range proof {
		recoveredKey[i] = proof[i] ^ clientSignature[i]
	}
	if !hmac.Equal(sha256Sum(recoveredKey), storedKey[:]) {
		_ = c.sendError("28P01", "password authentication failed", "")
		return fmt.Errorf("bad SCRAM proof")
	}
	serverKey := hmacSHA256Bytes(salted, []byte("Server Key"))
	serverSignature := hmacSHA256Bytes(serverKey, []byte(authMessage))
	if err := c.sendAuth(12, []byte("v="+base64.StdEncoding.EncodeToString(serverSignature))); err != nil {
		return err
	}
	return c.sendAuth(0, nil)
}

// fakePBKDF2 intentionally uses a separate implementation from the client so
// SCRAM tests do not multiply a shared KDF bug.
func fakePBKDF2(password, salt []byte, iterations int) []byte {
	mac := hmac.New(sha256.New, password)
	mac.Write(salt)
	mac.Write([]byte{0, 0, 0, 1})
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

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func md5Sum(b []byte) [16]byte {
	return md5.Sum(b)
}

func (c *fakePGConn) applyHook(ev fakePGEvent) (handled bool, err error) {
	hook := c.srv.hookFor(c, ev)
	if hook == nil {
		return false, nil
	}
	if hook.Delay > 0 {
		time.Sleep(hook.Delay)
	}
	if len(hook.RawThenClose) > 0 {
		_ = c.writeRaw(hook.RawThenClose)
		return true, fmt.Errorf("hook raw close")
	}
	if hook.CloseConn {
		return true, fmt.Errorf("hook close")
	}
	if hook.ErrorSQLState != "" {
		_ = c.sendError(hook.ErrorSQLState, hook.ErrorMessage, hook.ErrorDetail)
		if ev.Kind == "simple" {
			if c.txStatus == 'T' {
				c.txStatus = 'E'
			}
			_ = c.sendReady(0)
		} else if ev.Kind != "sync" {
			c.pendingError = true
			if c.txStatus == 'T' {
				c.txStatus = 'E'
			}
		}
		return true, nil
	}
	return false, nil
}

func (c *fakePGConn) handleSimple(payload []byte) error {
	query, _, err := readCString(payload)
	if err != nil {
		return err
	}
	ev := fakePGEvent{Kind: "simple", Query: query, MessageTyp: 'Q'}
	if handled, err := c.applyHook(ev); err != nil || handled {
		return err
	}
	trimmed := strings.TrimSpace(query)
	upper := strings.ToUpper(trimmed)
	cfg := c.srv.config()
	switch {
	case strings.HasPrefix(upper, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		return c.sendReady(0)
	case strings.HasPrefix(upper, "SET STATEMENT_TIMEOUT"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		return c.sendReady(0)
	case strings.HasPrefix(upper, "SET TIME ZONE") || strings.HasPrefix(upper, "SET LOCAL TIME ZONE"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		return c.sendReady(0)
	case strings.HasPrefix(upper, "SELECT ROLSUPER FROM PG_CATALOG.PG_ROLES"):
		cols := []PostgresColumn{{Ordinal: 1, Name: "rolsuper", Type: "bool", TypeOID: 16, TypeSize: 1, TypeModifier: -1}}
		if err := c.sendRowDescription(cols); err != nil {
			return err
		}
		val := fakePGText("f")
		if cfg.superuser {
			val = fakePGText("t")
		}
		if err := c.sendDataRow([]fakePGValue{val}); err != nil {
			return err
		}
		if err := c.sendCommandComplete("SELECT 1"); err != nil {
			return err
		}
		return c.sendReady(0)
	case strings.HasPrefix(upper, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"),
		strings.HasPrefix(upper, "BEGIN TRANSACTION READ ONLY"):
		c.txStatus = 'T'
		if err := c.sendCommandComplete("BEGIN"); err != nil {
			return err
		}
		return c.sendReady(0)
	case upper == "ROLLBACK" || strings.HasPrefix(upper, "ROLLBACK"):
		c.txStatus = 'I'
		if err := c.sendCommandComplete("ROLLBACK"); err != nil {
			return err
		}
		return c.sendReady(0)
	default:
		if cfg.queryErrSQLState != "" {
			if err := c.sendError(cfg.queryErrSQLState, cfg.queryErrMessage, cfg.queryErrDetail); err != nil {
				return err
			}
			if c.txStatus == 'T' {
				c.txStatus = 'E'
			}
			return c.sendReady(0)
		}
		if err := c.sendError("42601", "fake server does not execute simple user queries", ""); err != nil {
			return err
		}
		if c.txStatus == 'T' {
			c.txStatus = 'E'
		}
		return c.sendReady(0)
	}
}

func (c *fakePGConn) handleParse(payload []byte) error {
	stmt, rest, err := readCString(payload)
	if err != nil {
		return err
	}
	query, rest, err := readCString(rest)
	if err != nil {
		return err
	}
	if len(rest) < 2 {
		return fmt.Errorf("short Parse")
	}
	count := int(binary.BigEndian.Uint16(rest[0:2]))
	if len(rest) < 2+4*count {
		return fmt.Errorf("short Parse parameter types")
	}
	c.parsedSQL = query
	c.paramCount = count
	c.params = nil
	ev := fakePGEvent{Kind: "parse", Query: query, Statement: stmt, ParamCount: count, MessageTyp: 'P'}
	if handled, err := c.applyHook(ev); err != nil || handled {
		return err
	}
	return c.writeMessage('1', nil)
}

func (c *fakePGConn) handleBind(payload []byte) error {
	portal, rest, err := readCString(payload)
	if err != nil {
		return err
	}
	stmt, rest, err := readCString(rest)
	if err != nil {
		return err
	}
	if len(rest) < 2 {
		return fmt.Errorf("short Bind")
	}
	fmtCount := int(binary.BigEndian.Uint16(rest[0:2]))
	rest = rest[2:]
	if len(rest) < 2*fmtCount {
		return fmt.Errorf("short Bind format codes")
	}
	rest = rest[2*fmtCount:]
	if len(rest) < 2 {
		return fmt.Errorf("short Bind param count")
	}
	paramCount := int(binary.BigEndian.Uint16(rest[0:2]))
	rest = rest[2:]
	params := make([]fakePGParam, 0, paramCount)
	for i := 0; i < paramCount; i++ {
		if len(rest) < 4 {
			return fmt.Errorf("short Bind param length")
		}
		n := int32(binary.BigEndian.Uint32(rest[0:4]))
		rest = rest[4:]
		if n == -1 {
			params = append(params, fakePGParam{Null: true})
			continue
		}
		if n < 0 || len(rest) < int(n) {
			return fmt.Errorf("short Bind param value")
		}
		params = append(params, fakePGParam{Data: append([]byte(nil), rest[:n]...)})
		rest = rest[int(n):]
	}
	if len(rest) >= 2 {
		resultFmtCount := int(binary.BigEndian.Uint16(rest[0:2]))
		if len(rest) >= 2+2*resultFmtCount {
			rest = rest[2+2*resultFmtCount:]
		}
	}
	c.params = params
	c.paramCount = paramCount
	ev := fakePGEvent{Kind: "bind", Query: c.parsedSQL, Statement: stmt, Params: params, ParamCount: paramCount, MessageTyp: 'B'}
	if c.pendingError {
		return nil
	}
	if handled, err := c.applyHook(ev); err != nil || handled {
		return err
	}
	_ = portal
	return c.writeMessage('2', nil)
}

func (c *fakePGConn) handleDescribe(payload []byte) error {
	if len(payload) < 2 {
		return fmt.Errorf("short Describe")
	}
	kind := payload[0]
	name, _, err := readCString(payload[1:])
	if err != nil {
		return err
	}
	ev := fakePGEvent{Kind: "describe", Query: c.parsedSQL, Statement: name, MessageTyp: 'D'}
	if c.pendingError {
		return nil
	}
	if handled, err := c.applyHook(ev); err != nil || handled {
		return err
	}
	cfg := c.srv.config()
	if kind == 'S' {
		paramDesc := make([]byte, 2)
		binary.BigEndian.PutUint16(paramDesc[0:2], uint16(c.paramCount))
		for i := 0; i < c.paramCount; i++ {
			paramDesc = binary.BigEndian.AppendUint32(paramDesc, 25) // text
		}
		if err := c.writeMessage('t', paramDesc); err != nil {
			return err
		}
	}
	if len(cfg.columns) == 0 {
		return c.writeMessage('n', nil)
	}
	return c.sendRowDescription(cfg.columns)
}

func (c *fakePGConn) handleExecute(payload []byte) error {
	portal, rest, err := readCString(payload)
	if err != nil {
		return err
	}
	if len(rest) < 4 {
		return fmt.Errorf("short Execute")
	}
	_ = portal
	ev := fakePGEvent{Kind: "execute", Query: c.parsedSQL, Params: append([]fakePGParam(nil), c.params...), MessageTyp: 'E'}
	if c.pendingError {
		return nil
	}
	if handled, err := c.applyHook(ev); err != nil || handled {
		return err
	}
	cfg := c.srv.config()
	if cfg.queryErrSQLState != "" {
		if err := c.sendError(cfg.queryErrSQLState, cfg.queryErrMessage, cfg.queryErrDetail); err != nil {
			return err
		}
		if c.txStatus == 'T' {
			c.txStatus = 'E'
		}
		c.pendingError = true
		return nil
	}
	for _, row := range cfg.rows {
		if err := c.sendDataRow(row); err != nil {
			return err
		}
	}
	if len(cfg.columns) > 0 {
		return c.sendCommandComplete(fmt.Sprintf("SELECT %d", len(cfg.rows)))
	}
	return c.sendCommandComplete("SELECT 0")
}

func (c *fakePGConn) handleSync() error {
	ev := fakePGEvent{Kind: "sync", Query: c.parsedSQL, MessageTyp: 'S'}
	hook := c.srv.hookFor(c, ev)
	var override byte
	if hook != nil {
		if hook.Delay > 0 {
			time.Sleep(hook.Delay)
		}
		if len(hook.RawThenClose) > 0 {
			_ = c.writeRaw(hook.RawThenClose)
			return fmt.Errorf("hook raw close")
		}
		if hook.CloseConn {
			return fmt.Errorf("hook close")
		}
		if hook.ErrorSQLState != "" {
			if err := c.sendError(hook.ErrorSQLState, hook.ErrorMessage, hook.ErrorDetail); err != nil {
				return err
			}
			if c.txStatus == 'T' {
				c.txStatus = 'E'
			}
			return c.sendReady(0)
		}
		override = hook.ReadyStatus
	}
	c.pendingError = false
	if override != 0 {
		return c.sendReady(override)
	}
	return c.sendReady(0)
}

// ---- TLS fixture helpers ----

type fakePGTLSFixture struct {
	cert  tls.Certificate
	caPEM string
}

func newFakePGTLS(t *testing.T, dnsNames []string, ips []string) fakePGTLSFixture {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sandman fake postgres CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var parsedIPs []net.IP
	for _, ip := range ips {
		parsed := net.ParseIP(ip)
		if parsed == nil {
			t.Fatalf("bad test IP %q", ip)
		}
		parsedIPs = append(parsedIPs, parsed)
	}
	leafTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "sandman fake postgres"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		DNSNames:              dnsNames,
		IPAddresses:           parsedIPs,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		BasicConstraintsValid: true,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return fakePGTLSFixture{
		cert: tls.Certificate{
			Certificate: [][]byte{leafDER, caDER},
			PrivateKey:  leafKey,
		},
		caPEM: string(caPEM),
	}
}
