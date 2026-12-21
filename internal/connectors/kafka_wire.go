package connectors

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KafkaWireConsumer is the production KafkaClient implementation. It speaks
// the Kafka wire protocol directly for the subset the connector needs:
// Metadata v1, FindCoordinator v0, JoinGroup v1, SyncGroup v0, Heartbeat v0,
// LeaveGroup v0, OffsetFetch v1, OffsetCommit v1, ListOffsets v1, Fetch v4,
// SaslHandshake v1, and SaslAuthenticate v0. It supports PLAINTEXT, SSL,
// SASL_PLAINTEXT, and SASL_SSL with TLS 1.2+, PLAIN and SCRAM-SHA-256/512.
// No external Kafka SDK is linked.

const (
	kafkaClientID            = "sandman-connector"
	kafkaMaxFrameBytes       = int64(256 << 20)
	kafkaConsumerProtocolVer = int16(0)
	kafkaFetchVersion        = int16(4)
	kafkaMetadataVersion     = int16(1)
	kafkaOffsetFetchVersion  = int16(1)
	kafkaOffsetCommitVersion = int16(1)
	kafkaListOffsetsVersion  = int16(1)
	kafkaFindCoordVersion    = int16(0)
	kafkaJoinGroupVersion    = int16(1)
	kafkaSyncGroupVersion    = int16(0)
	kafkaHeartbeatVersion    = int16(0)
	kafkaLeaveGroupVersion   = int16(0)
	kafkaSaslHandshakeVer    = int16(1)
	kafkaSaslAuthVersion     = int16(0)
)

// NewKafkaClient validates configuration and resolved credentials and builds
// the wire-protocol client.
func NewKafkaClient(cfg KafkaConfig, creds Credentials, opts KafkaClientOptions) (KafkaClient, error) {
	normalized, err := normalizeKafkaConfig(cfg)
	if err != nil {
		return nil, err
	}
	cfg = normalized
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepWithContext
	}
	if opts.Dial == nil {
		opts.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: cfg.RequestTimeout}
			return d.DialContext(ctx, network, addr)
		}
	}
	usesSASL := cfg.Security.Protocol == "SASL_PLAINTEXT" || cfg.Security.Protocol == "SASL_SSL"
	usesTLS := cfg.Security.Protocol == "SSL" || cfg.Security.Protocol == "SASL_SSL"
	if usesSASL {
		if cfg.Security.SASL == nil {
			return nil, kafkaConfigError("source.security.sasl is required for SASL protocols")
		}
		if strings.ContainsAny(creds.KafkaSASLPassword, "\x00") || creds.KafkaSASLPassword == "" {
			return nil, &KafkaError{Code: "credentials_unavailable", Message: "Kafka SASL password credential is empty or invalid", Retryable: false}
		}
	}
	var tlsConfig *tls.Config
	if usesTLS {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.Security.TLS != nil {
			if cfg.Security.TLS.CACertSecretRef != "" {
				if strings.TrimSpace(creds.KafkaTLSCACert) == "" {
					return nil, &KafkaError{Code: "credentials_unavailable", Message: "Kafka TLS CA certificate credential is empty", Retryable: false}
				}
				pool, _ := x509.SystemCertPool()
				if pool == nil {
					pool = x509.NewCertPool()
				}
				if !pool.AppendCertsFromPEM([]byte(creds.KafkaTLSCACert)) {
					return nil, &KafkaError{Code: "credentials_unavailable", Message: "Kafka TLS CA certificate is not valid PEM", Retryable: false}
				}
				tlsConfig.RootCAs = pool
			}
			if cfg.Security.TLS.ClientCertSecretRef != "" || cfg.Security.TLS.ClientKeySecretRef != "" {
				if strings.TrimSpace(creds.KafkaTLSClientCert) == "" || strings.TrimSpace(creds.KafkaTLSClientKey) == "" {
					return nil, &KafkaError{Code: "credentials_unavailable", Message: "Kafka TLS client certificate or key credential is empty", Retryable: false}
				}
				cert, cerr := tls.X509KeyPair([]byte(creds.KafkaTLSClientCert), []byte(creds.KafkaTLSClientKey))
				if cerr != nil {
					return nil, &KafkaError{Code: "credentials_unavailable", Message: "Kafka TLS client certificate/key pair is invalid", Retryable: false}
				}
				tlsConfig.Certificates = []tls.Certificate{cert}
			}
		}
	}
	return &kafkaWireConsumer{
		cfg:       cfg,
		creds:     creds,
		opts:      opts,
		conns:     map[string]*kafkaWireConn{},
		tlsConfig: tlsConfig,
	}, nil
}

type kafkaTopicMetadata struct {
	brokers    map[int32]string
	partitions map[int32]int32 // partition -> leader node id
}

type kafkaGroupState struct {
	coordAddr  string
	memberID   string
	generation int32
	assignment []int32
	stale      bool
}

type kafkaWireConsumer struct {
	cfg       KafkaConfig
	creds     Credentials
	opts      KafkaClientOptions
	tlsConfig *tls.Config

	mu       sync.Mutex
	conns    map[string]*kafkaWireConn
	metadata *kafkaTopicMetadata
	closed   bool

	groupMu   sync.Mutex
	group     *kafkaGroupState
	hbCancel  context.CancelFunc
	hbDone    chan struct{}
	hbStarted bool
}

func (c *kafkaWireConsumer) dropConn(addr string, conn *kafkaWireConn) {
	if conn != nil {
		conn.close()
	}
	c.mu.Lock()
	if c.conns[addr] == conn {
		delete(c.conns, addr)
	}
	c.mu.Unlock()
}

func (c *kafkaWireConsumer) connFor(ctx context.Context, addr string) (*kafkaWireConn, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, &KafkaError{Code: "cancelled", Message: "Kafka client is closed", Retryable: false}
	}
	if conn := c.conns[addr]; conn != nil {
		c.mu.Unlock()
		return conn, nil
	}
	c.mu.Unlock()
	conn, err := c.dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		conn.close()
		return nil, &KafkaError{Code: "cancelled", Message: "Kafka client is closed", Retryable: false}
	}
	if existing := c.conns[addr]; existing != nil {
		c.mu.Unlock()
		conn.close()
		return existing, nil
	}
	c.conns[addr] = conn
	c.mu.Unlock()
	return conn, nil
}

func (c *kafkaWireConsumer) dial(ctx context.Context, addr string) (*kafkaWireConn, error) {
	dialCtx := ctx
	var cancel context.CancelFunc
	if _, ok := ctx.Deadline(); !ok {
		dialCtx, cancel = context.WithTimeout(ctx, c.cfg.RequestTimeout)
		defer cancel()
	}
	raw, err := c.opts.Dial(dialCtx, "tcp", addr)
	if err != nil {
		return nil, kafkaTransportError(ctx, addr, err)
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		host = addr
	}
	if c.tlsConfig != nil {
		tlsCfg := c.tlsConfig.Clone()
		if c.cfg.Security.TLS != nil && c.cfg.Security.TLS.ServerName != "" {
			tlsCfg.ServerName = c.cfg.Security.TLS.ServerName
		} else {
			tlsCfg.ServerName = strings.Trim(host, "[]")
		}
		tconn := tls.Client(raw, tlsCfg)
		deadline := time.Now().Add(c.cfg.RequestTimeout)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		_ = tconn.SetDeadline(deadline)
		if err := tconn.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, kafkaTransportError(ctx, addr, err)
		}
		_ = tconn.SetDeadline(time.Time{})
		raw = tconn
	}
	conn := &kafkaWireConn{
		consumer: c,
		addr:     addr,
		conn:     raw,
		timeout:  c.cfg.RequestTimeout,
	}
	if c.cfg.Security.Protocol == "SASL_PLAINTEXT" || c.cfg.Security.Protocol == "SASL_SSL" {
		if err := conn.authenticate(ctx); err != nil {
			conn.close()
			return nil, err
		}
	}
	return conn, nil
}

func kafkaTransportError(ctx context.Context, addr string, err error) *KafkaError {
	if ctx != nil && ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return &KafkaError{Code: "source_timeout", Message: "Kafka broker " + addr + " request timed out", Retryable: true}
		}
		return &KafkaError{Code: "cancelled", Message: "Kafka request cancelled", Retryable: false}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &KafkaError{Code: "source_timeout", Message: "Kafka broker " + addr + " request timed out", Retryable: true}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &KafkaError{Code: "source_timeout", Message: "Kafka broker " + addr + " request timed out", Retryable: true}
	}
	msg := "Kafka broker connection failed"
	if err != nil {
		msg = "Kafka broker " + addr + " request failed: " + sanitizeKafkaDetail(err.Error())
	}
	return &KafkaError{Code: "source_unreachable", Message: msg, Retryable: true}
}

func sanitizeKafkaDetail(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 256 {
		s = s[:256] + "..."
	}
	return s
}

type kafkaWireConn struct {
	consumer *kafkaWireConsumer
	addr     string
	mu       sync.Mutex
	conn     net.Conn
	corr     int32
	closed   bool
	timeout  time.Duration
}

func (w *kafkaWireConn) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed && w.conn != nil {
		_ = w.conn.Close()
	}
	w.closed = true
}

func (w *kafkaWireConn) request(ctx context.Context, apiKey, apiVersion int16, body []byte) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.conn == nil {
		return nil, &KafkaError{Code: "source_unreachable", Message: "Kafka broker " + w.addr + " connection is closed", Retryable: true}
	}
	deadline := time.Now().Add(w.timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	if err := w.conn.SetDeadline(deadline); err != nil {
		w.closeLocked()
		return nil, kafkaTransportError(ctx, w.addr, err)
	}
	w.corr++
	corr := w.corr
	var frame bytes.Buffer
	putInt16(&frame, apiKey)
	putInt16(&frame, apiVersion)
	putInt32(&frame, corr)
	putNullableString(&frame, kafkaClientID)
	frame.Write(body)
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], uint32(frame.Len()))
	if _, err := w.conn.Write(hdr[:]); err != nil {
		w.closeLocked()
		return nil, kafkaTransportError(ctx, w.addr, err)
	}
	if _, err := w.conn.Write(frame.Bytes()); err != nil {
		w.closeLocked()
		return nil, kafkaTransportError(ctx, w.addr, err)
	}
	var lenBuf [4]byte
	if _, err := io.ReadFull(w.conn, lenBuf[:]); err != nil {
		w.closeLocked()
		return nil, kafkaTransportError(ctx, w.addr, err)
	}
	size := int64(int32(binary.BigEndian.Uint32(lenBuf[:])))
	if size < 4 || size > kafkaMaxFrameBytes {
		w.closeLocked()
		return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka broker " + w.addr + " returned an invalid frame length", Retryable: false}
	}
	resp := make([]byte, size)
	if _, err := io.ReadFull(w.conn, resp); err != nil {
		w.closeLocked()
		return nil, kafkaTransportError(ctx, w.addr, err)
	}
	_ = w.conn.SetDeadline(time.Time{})
	gotCorr := int32(binary.BigEndian.Uint32(resp[:4]))
	if gotCorr != corr {
		w.closeLocked()
		return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka broker " + w.addr + " returned a mismatched correlation id", Retryable: true}
	}
	return resp[4:], nil
}

func (w *kafkaWireConn) closeLocked() {
	if w.conn != nil {
		_ = w.conn.Close()
	}
	w.closed = true
}

// ---- primitive encoding ----

func putInt8(b *bytes.Buffer, v int8) { b.WriteByte(byte(v)) }
func putInt16(b *bytes.Buffer, v int16) {
	var tmp [2]byte
	binary.BigEndian.PutUint16(tmp[:], uint16(v))
	b.Write(tmp[:])
}
func putInt32(b *bytes.Buffer, v int32) {
	var tmp [4]byte
	binary.BigEndian.PutUint32(tmp[:], uint32(v))
	b.Write(tmp[:])
}
func putInt64(b *bytes.Buffer, v int64) {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], uint64(v))
	b.Write(tmp[:])
}
func putString(b *bytes.Buffer, s string) {
	putInt16(b, int16(len(s)))
	b.WriteString(s)
}
func putNullableString(b *bytes.Buffer, s string) {
	putString(b, s)
}
func putBytes(b *bytes.Buffer, p []byte) {
	if p == nil {
		putInt32(b, -1)
		return
	}
	putInt32(b, int32(len(p)))
	b.Write(p)
}
func putNullableBytes(b *bytes.Buffer, p []byte) { putBytes(b, p) }

type kafkaReader struct {
	data []byte
	pos  int
	err  error
}

func (r *kafkaReader) fail(msg string) {
	if r.err == nil {
		r.err = errors.New(msg)
	}
}
func (r *kafkaReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || r.pos+n > len(r.data) {
		r.fail("truncated Kafka response")
		return nil
	}
	out := r.data[r.pos : r.pos+n]
	r.pos += n
	return out
}
func (r *kafkaReader) int8() int8 {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return int8(b[0])
}
func (r *kafkaReader) int16() int16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return int16(binary.BigEndian.Uint16(b))
}
func (r *kafkaReader) int32() int32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return int32(binary.BigEndian.Uint32(b))
}
func (r *kafkaReader) int64() int64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return int64(binary.BigEndian.Uint64(b))
}
func (r *kafkaReader) boolean() int8 { return r.int8() }
func (r *kafkaReader) str() string {
	n := r.int16()
	if r.err != nil || n < 0 {
		if n < 0 {
			return ""
		}
		return ""
	}
	return string(r.take(int(n)))
}
func (r *kafkaReader) nullableStr() *string {
	n := r.int16()
	if r.err != nil {
		return nil
	}
	if n < 0 {
		return nil
	}
	s := string(r.take(int(n)))
	return &s
}
func (r *kafkaReader) byteSlice() []byte {
	n := r.int32()
	if r.err != nil {
		return nil
	}
	if n < 0 {
		return nil
	}
	if n > int32(len(r.data)) {
		r.fail("Kafka response length exceeds frame")
		return nil
	}
	return r.take(int(n))
}
func (r *kafkaReader) arrayLen() int32 {
	n := r.int32()
	if r.err != nil {
		return 0
	}
	if n < 0 {
		return 0
	}
	if n > 1_000_000 {
		r.fail("Kafka response array is too large")
		return 0
	}
	return n
}
func (r *kafkaReader) bytesValue() []byte {
	n := r.int32()
	if r.err != nil {
		return nil
	}
	if n == -1 {
		return nil
	}
	if n < 0 || int(n) > len(r.data)-r.pos {
		r.fail("truncated Kafka byte field")
		return nil
	}
	return r.take(int(n))
}
func (r *kafkaReader) remaining() int { return len(r.data) - r.pos }
func (r *kafkaReader) errOrNil() error {
	if r.err != nil {
		return &KafkaError{Code: "source_inconsistent", Message: "invalid Kafka response: " + r.err.Error(), Retryable: true}
	}
	return nil
}

// ---- error mapping ----

func kafkaAPIError(code int16, what, broker string) *KafkaError {
	if code == 0 {
		return nil
	}
	base := fmt.Sprintf("Kafka %s failed (error code %d)", what, code)
	mk := func(c, msg string, retry bool) *KafkaError {
		return &KafkaError{Code: c, Message: msg, Retryable: retry, KafkaCode: code, Broker: broker}
	}
	switch code {
	case 29, 30, 31, 33, 34, 53, 54, 58, 65:
		return mk("auth_failed", base+": authorization or SASL authentication failed", false)
	case 22, 25, 27:
		return mk("rebalance_in_progress", base+": consumer group rebalance in progress", true)
	case 1:
		return mk("source_inconsistent", base+": fetch offset is out of range; verify topic retention or reset the connector checkpoint", false)
	case 3, 17:
		return mk("invalid_connector", base+": topic or partition does not exist", false)
	case 10, 18, 42, 43, 76, 35, 23, 24, 26, 28:
		return mk("source_inconsistent", base+": broker rejected Kafka protocol request", false)
	case 2:
		return mk("source_inconsistent", base+": corrupt Kafka record batch", false)
	case 5, 6, 7, 8, 9, 11, 13, 14, 15, 16, 19, 20, 41, 56, 74, 75, 78, 80:
		return mk("source_unreachable", base+": transient broker condition", true)
	default:
		return mk("source_unreachable", base+": transient broker error", true)
	}
}

// ---- SASL authentication ----

func (w *kafkaWireConn) authenticate(ctx context.Context) error {
	sec := w.consumer.cfg.Security.SASL
	if sec == nil {
		return kafkaConfigError("Kafka SASL configuration is missing")
	}
	var body bytes.Buffer
	putString(&body, sec.Mechanism)
	resp, err := w.request(ctx, 17, kafkaSaslHandshakeVer, body.Bytes())
	if err != nil {
		return err
	}
	r := &kafkaReader{data: resp}
	code := r.int16()
	n := r.arrayLen()
	mechanisms := make([]string, 0, n)
	for i := int32(0); i < n && r.err == nil; i++ {
		mechanisms = append(mechanisms, r.str())
	}
	if rerr := r.errOrNil(); rerr != nil {
		return rerr
	}
	if code != 0 {
		return kafkaAPIError(code, "SASL handshake", w.addr)
	}
	found := false
	for _, m := range mechanisms {
		if m == sec.Mechanism {
			found = true
		}
	}
	if !found && len(mechanisms) > 0 {
		return &KafkaError{Code: "auth_failed", Message: fmt.Sprintf("Kafka broker %s does not support SASL mechanism %s", w.addr, sec.Mechanism), Retryable: false}
	}
	switch sec.Mechanism {
	case "PLAIN":
		return w.saslAuthenticateStep(ctx, []byte("\x00"+sec.Username+"\x00"+w.consumer.creds.KafkaSASLPassword), false)
	case "SCRAM-SHA-256":
		return w.scramAuthenticate(ctx, sha256.New, 32)
	case "SCRAM-SHA-512":
		return w.scramAuthenticate(ctx, sha512.New, 64)
	default:
		return &KafkaError{Code: "auth_failed", Message: "unsupported Kafka SASL mechanism", Retryable: false}
	}
}

func (w *kafkaWireConn) saslAuthenticateStep(ctx context.Context, authBytes []byte, needResponse bool) error {
	var body bytes.Buffer
	putBytes(&body, authBytes)
	resp, err := w.request(ctx, 36, kafkaSaslAuthVersion, body.Bytes())
	if err != nil {
		return err
	}
	r := &kafkaReader{data: resp}
	code := r.int16()
	msg := r.nullableStr()
	_ = r.byteSlice()
	if rerr := r.errOrNil(); rerr != nil {
		return rerr
	}
	if code != 0 {
		ke := kafkaAPIError(code, "SASL authentication", w.addr)
		if ke != nil {
			ke.Code = "auth_failed"
			ke.Retryable = false
			if msg != nil {
				ke.Message = "Kafka SASL authentication failed"
			}
			return ke
		}
	}
	_ = needResponse
	return nil
}

func (w *kafkaWireConn) saslAuthenticateExchange(ctx context.Context, authBytes []byte) ([]byte, error) {
	var body bytes.Buffer
	putBytes(&body, authBytes)
	resp, err := w.request(ctx, 36, kafkaSaslAuthVersion, body.Bytes())
	if err != nil {
		return nil, err
	}
	r := &kafkaReader{data: resp}
	code := r.int16()
	msg := r.nullableStr()
	payload := r.byteSlice()
	if rerr := r.errOrNil(); rerr != nil {
		return nil, rerr
	}
	if code != 0 {
		ke := kafkaAPIError(code, "SASL authentication", w.addr)
		if ke != nil {
			ke.Code = "auth_failed"
			ke.Retryable = false
			if msg != nil {
				_ = msg
			}
			ke.Message = "Kafka SASL authentication failed"
			return nil, ke
		}
	}
	return payload, nil
}

func scramEscape(s string) string {
	s = strings.ReplaceAll(s, "=", "=3D")
	return strings.ReplaceAll(s, ",", "=2C")
}

func kafkaPBKDF2(password, salt []byte, iter, keyLen int, h func() hash.Hash) []byte {
	prf := hmac.New(h, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var out []byte
	var block [4]byte
	for blockIndex := 1; blockIndex <= numBlocks; blockIndex++ {
		prf.Reset()
		prf.Write(salt)
		binary.BigEndian.PutUint32(block[:], uint32(blockIndex))
		prf.Write(block[:])
		u := prf.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func hmacSum(h func() hash.Hash, key, data []byte) []byte {
	m := hmac.New(h, key)
	m.Write(data)
	return m.Sum(nil)
}

func hashSum(h func() hash.Hash, data []byte) []byte {
	m := h()
	m.Write(data)
	return m.Sum(nil)
}

func parseSCRAMAttrs(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ",") {
		if len(part) >= 2 && part[1] == '=' {
			out[part[:1]] = part[2:]
		}
	}
	return out
}

func (w *kafkaWireConn) scramAuthenticate(ctx context.Context, h func() hash.Hash, keyLen int) error {
	sec := w.consumer.cfg.Security.SASL
	nonceBytes := make([]byte, 18)
	if _, err := rand.Read(nonceBytes); err != nil {
		return &KafkaError{Code: "auth_failed", Message: "cannot generate SASL nonce", Retryable: false}
	}
	nonce := base64.StdEncoding.EncodeToString(nonceBytes)
	clientFirstBare := "n=" + scramEscape(sec.Username) + ",r=" + nonce
	clientFirst := "n,," + clientFirstBare
	serverFirstBytes, err := w.saslAuthenticateExchange(ctx, []byte(clientFirst))
	if err != nil {
		return err
	}
	serverFirst := string(serverFirstBytes)
	attrs := parseSCRAMAttrs(serverFirst)
	serverNonce := attrs["r"]
	saltB64 := attrs["s"]
	iterStr := attrs["i"]
	if serverNonce == "" || !strings.HasPrefix(serverNonce, nonce) || len(serverNonce) == len(nonce) {
		return &KafkaError{Code: "auth_failed", Message: "Kafka broker returned an invalid SCRAM nonce", Retryable: false}
	}
	salt, err := base64.StdEncoding.DecodeString(saltB64)
	if err != nil || len(salt) == 0 {
		return &KafkaError{Code: "auth_failed", Message: "Kafka broker returned an invalid SCRAM salt", Retryable: false}
	}
	iterations, err := strconv.Atoi(iterStr)
	if err != nil || iterations < 1 || iterations > 1_000_000 {
		return &KafkaError{Code: "auth_failed", Message: "Kafka broker returned an invalid SCRAM iteration count", Retryable: false}
	}
	salted := kafkaPBKDF2([]byte(w.consumer.creds.KafkaSASLPassword), salt, iterations, keyLen, h)
	clientKey := hmacSum(h, salted, []byte("Client Key"))
	storedKey := hashSum(h, clientKey)
	clientFinalWithoutProof := "c=biws,r=" + serverNonce
	authMessage := clientFirstBare + "," + serverFirst + "," + clientFinalWithoutProof
	clientSignature := hmacSum(h, storedKey, []byte(authMessage))
	clientProof := make([]byte, len(clientKey))
	for i := range clientKey {
		clientProof[i] = clientKey[i] ^ clientSignature[i]
	}
	clientFinal := clientFinalWithoutProof + ",p=" + base64.StdEncoding.EncodeToString(clientProof)
	serverFinalBytes, err := w.saslAuthenticateExchange(ctx, []byte(clientFinal))
	if err != nil {
		return err
	}
	serverFinal := parseSCRAMAttrs(string(serverFinalBytes))
	if serverFinal["e"] != "" {
		return &KafkaError{Code: "auth_failed", Message: "Kafka SASL SCRAM authentication failed", Retryable: false}
	}
	serverKey := hmacSum(h, salted, []byte("Server Key"))
	want := hmacSum(h, serverKey, []byte(authMessage))
	got, err := base64.StdEncoding.DecodeString(serverFinal["v"])
	if err != nil || !hmac.Equal(want, got) {
		return &KafkaError{Code: "auth_failed", Message: "Kafka SASL SCRAM server signature verification failed", Retryable: false}
	}
	return nil
}

// ---- metadata and coordinator ----

func (c *kafkaWireConsumer) requestBroker(ctx context.Context, addr string, apiKey, apiVersion int16, body []byte) ([]byte, error) {
	conn, err := c.connFor(ctx, addr)
	if err != nil {
		return nil, err
	}
	resp, err := conn.request(ctx, apiKey, apiVersion, body)
	if err != nil {
		var ke *KafkaError
		if errors.As(err, &ke) && ke.Code == "source_unreachable" {
			c.dropConn(addr, conn)
		}
		return nil, err
	}
	return resp, nil
}

func (c *kafkaWireConsumer) refreshMetadata(ctx context.Context) (*kafkaTopicMetadata, error) {
	var body bytes.Buffer
	putInt32(&body, 1)
	putString(&body, c.cfg.Topic)
	var lastErr error
	for _, addr := range c.cfg.Brokers {
		resp, err := c.requestBroker(ctx, addr, 3, kafkaMetadataVersion, body.Bytes())
		if err != nil {
			lastErr = err
			continue
		}
		r := &kafkaReader{data: resp}
		brokerCount := r.arrayLen()
		brokers := map[int32]string{}
		for i := int32(0); i < brokerCount && r.err == nil; i++ {
			nodeID := r.int32()
			host := r.str()
			port := r.int32()
			_ = r.nullableStr()
			if host != "" && port > 0 {
				brokers[nodeID] = net.JoinHostPort(host, strconv.Itoa(int(port)))
			}
		}
		_ = r.int32() // controller id
		topicCount := r.arrayLen()
		found := false
		partitions := map[int32]int32{}
		var topicErr int16
		for i := int32(0); i < topicCount && r.err == nil; i++ {
			code := r.int16()
			name := r.str()
			_ = r.boolean()
			pcount := r.arrayLen()
			for j := int32(0); j < pcount && r.err == nil; j++ {
				pcode := r.int16()
				pid := r.int32()
				leader := r.int32()
				rc := r.arrayLen()
				for k := int32(0); k < rc && r.err == nil; k++ {
					_ = r.int32()
				}
				ic := r.arrayLen()
				for k := int32(0); k < ic && r.err == nil; k++ {
					_ = r.int32()
				}
				if name == c.cfg.Topic {
					if pcode != 0 {
						topicErr = pcode
					} else {
						partitions[pid] = leader
					}
				}
			}
			if name == c.cfg.Topic {
				found = true
				if code != 0 {
					topicErr = code
				}
			}
		}
		if rerr := r.errOrNil(); rerr != nil {
			lastErr = rerr
			continue
		}
		if !found {
			return nil, &KafkaError{Code: "invalid_connector", Message: fmt.Sprintf("Kafka topic %q was not returned by broker metadata", boundedKey(c.cfg.Topic)), Retryable: false}
		}
		if topicErr != 0 {
			return nil, kafkaAPIError(topicErr, "metadata", addr)
		}
		md := &kafkaTopicMetadata{brokers: brokers, partitions: partitions}
		c.mu.Lock()
		c.metadata = md
		c.mu.Unlock()
		return md, nil
	}
	if lastErr == nil {
		lastErr = &KafkaError{Code: "source_unreachable", Message: "no Kafka bootstrap broker is reachable", Retryable: true}
	}
	return nil, lastErr
}

func (c *kafkaWireConsumer) findCoordinator(ctx context.Context) (string, error) {
	var body bytes.Buffer
	putString(&body, c.cfg.ConsumerGroup)
	var lastErr error
	for _, addr := range c.cfg.Brokers {
		resp, err := c.requestBroker(ctx, addr, 10, kafkaFindCoordVersion, body.Bytes())
		if err != nil {
			lastErr = err
			continue
		}
		r := &kafkaReader{data: resp}
		code := r.int16()
		_ = r.int32() // node id
		host := r.str()
		port := r.int32()
		if rerr := r.errOrNil(); rerr != nil {
			lastErr = rerr
			continue
		}
		if code != 0 {
			return "", kafkaAPIError(code, "find coordinator", addr)
		}
		if host == "" || port <= 0 || port > 65535 {
			return "", &KafkaError{Code: "source_inconsistent", Message: "Kafka coordinator metadata is invalid", Retryable: true}
		}
		return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
	}
	if lastErr == nil {
		lastErr = &KafkaError{Code: "source_unreachable", Message: "no Kafka bootstrap broker is reachable", Retryable: true}
	}
	return "", lastErr
}

// ---- consumer group protocol ----

type kafkaMember struct {
	id     string
	topics []string
}

func encodeConsumerMetadata(topics []string) []byte {
	var b bytes.Buffer
	putInt16(&b, kafkaConsumerProtocolVer)
	putInt32(&b, int32(len(topics)))
	for _, t := range topics {
		putString(&b, t)
	}
	putBytes(&b, nil)
	return b.Bytes()
}

func decodeConsumerMetadata(data []byte) ([]string, error) {
	r := &kafkaReader{data: data}
	_ = r.int16()
	n := r.arrayLen()
	topics := make([]string, 0, n)
	for i := int32(0); i < n && r.err == nil; i++ {
		topics = append(topics, r.str())
	}
	_ = r.byteSlice()
	if rerr := r.errOrNil(); rerr != nil {
		return nil, rerr
	}
	return topics, nil
}

func encodeConsumerAssignmentForTopic(topic string, partitions []int32) []byte {
	var b bytes.Buffer
	putInt16(&b, kafkaConsumerProtocolVer)
	if len(partitions) == 0 {
		putInt32(&b, 0)
		putBytes(&b, nil)
		return b.Bytes()
	}
	putInt32(&b, 1)
	putString(&b, topic)
	putInt32(&b, int32(len(partitions)))
	for _, p := range partitions {
		putInt32(&b, p)
	}
	putBytes(&b, nil)
	return b.Bytes()
}

func decodeConsumerAssignment(data []byte) ([]int32, error) {
	if len(data) == 0 {
		return nil, nil
	}
	r := &kafkaReader{data: data}
	_ = r.int16()
	n := r.arrayLen()
	var out []int32
	for i := int32(0); i < n && r.err == nil; i++ {
		_ = r.str()
		pn := r.arrayLen()
		for j := int32(0); j < pn && r.err == nil; j++ {
			out = append(out, r.int32())
		}
	}
	_ = r.byteSlice()
	if rerr := r.errOrNil(); rerr != nil {
		return nil, rerr
	}
	return out, nil
}

func (c *kafkaWireConsumer) startHeartbeatLocked() {
	if c.hbStarted {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.hbCancel = cancel
	c.hbDone = make(chan struct{})
	c.hbStarted = true
	done := c.hbDone
	interval := c.cfg.GroupSessionTimeout / 3
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.heartbeatOnce(ctx)
			}
		}
	}()
}

func (c *kafkaWireConsumer) heartbeatOnce(ctx context.Context) {
	c.groupMu.Lock()
	g := c.group
	if g == nil || g.stale || g.memberID == "" || g.coordAddr == "" {
		c.groupMu.Unlock()
		return
	}
	coord, member, generation := g.coordAddr, g.memberID, g.generation
	c.groupMu.Unlock()
	var body bytes.Buffer
	putString(&body, c.cfg.ConsumerGroup)
	putInt32(&body, generation)
	putString(&body, member)
	reqCtx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	resp, err := c.requestBroker(reqCtx, coord, 12, kafkaHeartbeatVersion, body.Bytes())
	if err != nil {
		var ke *KafkaError
		if errors.As(err, &ke) {
			if ke.KafkaCode == 22 || ke.KafkaCode == 25 || ke.KafkaCode == 27 || ke.Code == "source_unreachable" || ke.Code == "source_timeout" {
				c.groupMu.Lock()
				if c.group == g {
					c.group.stale = true
					if ke.KafkaCode == 15 || ke.KafkaCode == 16 {
						c.group.coordAddr = ""
					}
				}
				c.groupMu.Unlock()
			}
		}
		return
	}
	r := &kafkaReader{data: resp}
	code := r.int16()
	if r.err != nil {
		return
	}
	if code != 0 {
		c.groupMu.Lock()
		if c.group == g {
			c.group.stale = true
		}
		c.groupMu.Unlock()
	}
}

func (c *kafkaWireConsumer) closeHeartbeat() {
	c.groupMu.Lock()
	cancel := c.hbCancel
	done := c.hbDone
	c.hbCancel = nil
	c.hbDone = nil
	c.hbStarted = false
	c.groupMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}
}

func (c *kafkaWireConsumer) ensureGroup(ctx context.Context) (*kafkaGroupState, error) {
	c.groupMu.Lock()
	defer c.groupMu.Unlock()
	if c.closed {
		return nil, &KafkaError{Code: "cancelled", Message: "Kafka client is closed", Retryable: false}
	}
	if c.group != nil && !c.group.stale {
		return c.group, nil
	}
	if c.group == nil {
		c.group = &kafkaGroupState{stale: true}
	}
	g := c.group
	if g.coordAddr == "" {
		coord, err := c.findCoordinator(ctx)
		if err != nil {
			return nil, err
		}
		g.coordAddr = coord
	}
	md, err := c.refreshMetadata(ctx)
	if err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 4; attempt++ {
		var joinBody bytes.Buffer
		putString(&joinBody, c.cfg.ConsumerGroup)
		putInt32(&joinBody, int32(c.cfg.GroupSessionTimeout/time.Millisecond))
		putInt32(&joinBody, int32(c.cfg.GroupRebalanceTimeout/time.Millisecond))
		putString(&joinBody, g.memberID)
		putString(&joinBody, "consumer")
		putInt32(&joinBody, 1)
		putString(&joinBody, "range")
		putBytes(&joinBody, encodeConsumerMetadata([]string{c.cfg.Topic}))
		resp, err := c.requestBroker(ctx, g.coordAddr, 11, kafkaJoinGroupVersion, joinBody.Bytes())
		if err != nil {
			var ke *KafkaError
			if errors.As(err, &ke) && (ke.KafkaCode == 15 || ke.KafkaCode == 16) {
				g.coordAddr = ""
				coord, ferr := c.findCoordinator(ctx)
				if ferr != nil {
					return nil, ferr
				}
				g.coordAddr = coord
			}
			return nil, err
		}
		r := &kafkaReader{data: resp}
		_ = r.int32() // throttle
		code := r.int16()
		generation := r.int32()
		_ = r.str() // group protocol
		leaderID := r.str()
		memberID := r.str()
		mcount := r.arrayLen()
		members := make([]kafkaMember, 0, mcount)
		for i := int32(0); i < mcount && r.err == nil; i++ {
			mid := r.str()
			meta := r.byteSlice()
			topics, terr := decodeConsumerMetadata(meta)
			if terr != nil {
				return nil, terr
			}
			members = append(members, kafkaMember{id: mid, topics: topics})
		}
		if rerr := r.errOrNil(); rerr != nil {
			return nil, rerr
		}
		if memberID != "" {
			g.memberID = memberID
		}
		if code != 0 {
			ke := kafkaAPIError(code, "join group", g.coordAddr)
			if ke == nil {
				ke = &KafkaError{Code: "source_unreachable", Message: "Kafka join group failed", Retryable: true}
			}
			if code == 79 || (code == 25 && g.memberID != "") {
				if code == 25 {
					g.memberID = ""
				}
				continue
			}
			if code == 27 || code == 22 {
				continue
			}
			if code == 15 || code == 16 {
				g.coordAddr = ""
				coord, ferr := c.findCoordinator(ctx)
				if ferr != nil {
					return nil, ferr
				}
				g.coordAddr = coord
				continue
			}
			return nil, ke
		}
		if g.memberID == "" {
			g.memberID = memberID
		}
		assignments := map[string][]byte{}
		if leaderID == g.memberID && memberID == g.memberID {
			parts := make([]int32, 0, len(md.partitions))
			for p := range md.partitions {
				parts = append(parts, p)
			}
			sortKafkaInt32(parts)
			subscribers := make([]string, 0, len(members))
			for _, m := range members {
				sub := false
				for _, t := range m.topics {
					if t == c.cfg.Topic {
						sub = true
						break
					}
				}
				if sub {
					subscribers = append(subscribers, m.id)
				}
			}
			if len(subscribers) == 0 {
				subscribers = append(subscribers, g.memberID)
			}
			sortStrings(subscribers)
			per := map[string][]int32{}
			for i, p := range parts {
				per[subscribers[i%len(subscribers)]] = append(per[subscribers[i%len(subscribers)]], p)
			}
			for _, mid := range subscribers {
				assignments[mid] = encodeConsumerAssignmentForTopic(c.cfg.Topic, per[mid])
			}
			for _, m := range members {
				if _, ok := assignments[m.id]; !ok {
					assignments[m.id] = encodeConsumerAssignmentForTopic(c.cfg.Topic, nil)
				}
			}
		}
		var syncBody bytes.Buffer
		putString(&syncBody, c.cfg.ConsumerGroup)
		putInt32(&syncBody, generation)
		putString(&syncBody, g.memberID)
		if leaderID == g.memberID {
			ids := make([]string, 0, len(assignments))
			for id := range assignments {
				ids = append(ids, id)
			}
			sortStrings(ids)
			putInt32(&syncBody, int32(len(ids)))
			for _, id := range ids {
				putString(&syncBody, id)
				putBytes(&syncBody, assignments[id])
			}
		} else {
			putInt32(&syncBody, 0)
		}
		syncResp, err := c.requestBroker(ctx, g.coordAddr, 14, kafkaSyncGroupVersion, syncBody.Bytes())
		if err != nil {
			return nil, err
		}
		sr := &kafkaReader{data: syncResp}
		scode := sr.int16()
		assignmentBytes := sr.byteSlice()
		if rerr := sr.errOrNil(); rerr != nil {
			return nil, rerr
		}
		if scode != 0 {
			ke := kafkaAPIError(scode, "sync group", g.coordAddr)
			if scode == 22 || scode == 25 || scode == 27 {
				if scode == 25 {
					g.memberID = ""
				}
				continue
			}
			if scode == 15 || scode == 16 {
				g.coordAddr = ""
				coord, ferr := c.findCoordinator(ctx)
				if ferr != nil {
					return nil, ferr
				}
				g.coordAddr = coord
				continue
			}
			if ke == nil {
				ke = &KafkaError{Code: "source_unreachable", Message: "Kafka sync group failed", Retryable: true}
			}
			return nil, ke
		}
		assigned, err := decodeConsumerAssignment(assignmentBytes)
		if err != nil {
			return nil, err
		}
		g.generation = generation
		g.assignment = assigned
		g.stale = false
		c.startHeartbeatLocked()
		return g, nil
	}
	return nil, &KafkaError{Code: "rebalance_in_progress", Message: "Kafka consumer group rebalance did not settle", Retryable: true}
}

func sortKafkaInt32(v []int32) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func (c *kafkaWireConsumer) AssignedPartitions(ctx context.Context) ([]int32, error) {
	g, err := c.ensureGroup(ctx)
	if err != nil {
		return nil, err
	}
	return append([]int32(nil), g.assignment...), nil
}

func (c *kafkaWireConsumer) ResolveStartOffset(ctx context.Context, partition int32, policy string) (int64, error) {
	md, err := c.refreshMetadata(ctx)
	if err != nil {
		return 0, err
	}
	leader, ok := md.partitions[partition]
	if !ok {
		return 0, &KafkaError{Code: "invalid_connector", Message: fmt.Sprintf("Kafka topic %q has no partition %d", boundedKey(c.cfg.Topic), partition), Retryable: false}
	}
	addr, ok := md.brokers[leader]
	if !ok || addr == "" {
		return 0, &KafkaError{Code: "source_unreachable", Message: "Kafka partition leader is unavailable", Retryable: true}
	}
	var ts int64
	switch policy {
	case "earliest":
		ts = -2
	case "latest":
		ts = -1
	default:
		return 0, kafkaConfigError(fmt.Sprintf("invalid initialOffset policy %q", policy))
	}
	var body bytes.Buffer
	putInt32(&body, -1)
	putInt32(&body, 1)
	putString(&body, c.cfg.Topic)
	putInt32(&body, 1)
	putInt32(&body, partition)
	putInt64(&body, ts)
	resp, err := c.requestBroker(ctx, addr, 2, kafkaListOffsetsVersion, body.Bytes())
	if err != nil {
		return 0, err
	}
	r := &kafkaReader{data: resp}
	tcount := r.arrayLen()
	for i := int32(0); i < tcount && r.err == nil; i++ {
		_ = r.str()
		pcount := r.arrayLen()
		for j := int32(0); j < pcount && r.err == nil; j++ {
			pid := r.int32()
			code := r.int16()
			_ = r.int64()
			offset := r.int64()
			if pid == partition {
				if rerr := r.errOrNil(); rerr != nil {
					return 0, rerr
				}
				if code != 0 {
					return 0, kafkaAPIError(code, "list offsets", addr)
				}
				if offset < 0 {
					return 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka broker returned a negative start offset", Retryable: true}
				}
				return offset, nil
			}
		}
	}
	if rerr := r.errOrNil(); rerr != nil {
		return 0, rerr
	}
	return 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka list offsets response omitted the requested partition", Retryable: true}
}

func (c *kafkaWireConsumer) CommittedOffset(ctx context.Context, partition int32) (int64, bool, error) {
	coord, err := c.coordinator(ctx)
	if err != nil {
		return 0, false, err
	}
	var body bytes.Buffer
	putString(&body, c.cfg.ConsumerGroup)
	putInt32(&body, 1)
	putString(&body, c.cfg.Topic)
	putInt32(&body, 1)
	putInt32(&body, partition)
	resp, err := c.requestBroker(ctx, coord, 9, kafkaOffsetFetchVersion, body.Bytes())
	if err != nil {
		return 0, false, err
	}
	r := &kafkaReader{data: resp}
	tcount := r.arrayLen()
	for i := int32(0); i < tcount && r.err == nil; i++ {
		_ = r.str()
		pcount := r.arrayLen()
		for j := int32(0); j < pcount && r.err == nil; j++ {
			pid := r.int32()
			offset := r.int64()
			_ = r.nullableStr()
			code := r.int16()
			if pid == partition {
				if rerr := r.errOrNil(); rerr != nil {
					return 0, false, rerr
				}
				if code != 0 {
					return 0, false, kafkaAPIError(code, "offset fetch", coord)
				}
				if offset < 0 {
					return 0, false, nil
				}
				return offset, true, nil
			}
		}
	}
	if rerr := r.errOrNil(); rerr != nil {
		return 0, false, rerr
	}
	return 0, false, nil
}

func (c *kafkaWireConsumer) coordinator(ctx context.Context) (string, error) {
	c.groupMu.Lock()
	if c.group != nil && c.group.coordAddr != "" {
		addr := c.group.coordAddr
		c.groupMu.Unlock()
		return addr, nil
	}
	c.groupMu.Unlock()
	addr, err := c.findCoordinator(ctx)
	if err != nil {
		return "", err
	}
	c.groupMu.Lock()
	if c.group == nil {
		c.group = &kafkaGroupState{}
	}
	c.group.coordAddr = addr
	c.groupMu.Unlock()
	return addr, nil
}

func (c *kafkaWireConsumer) CommitOffsets(ctx context.Context, offsets map[int32]int64) error {
	if len(offsets) == 0 {
		return nil
	}
	g, err := c.ensureGroup(ctx)
	if err != nil {
		return err
	}
	partitions := kafkaSortedPartitions(offsets)
	var body bytes.Buffer
	putString(&body, c.cfg.ConsumerGroup)
	putInt32(&body, g.generation)
	putString(&body, g.memberID)
	putInt32(&body, 1)
	putString(&body, c.cfg.Topic)
	putInt32(&body, int32(len(partitions)))
	for _, p := range partitions {
		putInt32(&body, p)
		putInt64(&body, offsets[p])
		putNullableString(&body, "")
	}
	resp, err := c.requestBroker(ctx, g.coordAddr, 8, kafkaOffsetCommitVersion, body.Bytes())
	if err != nil {
		return err
	}
	r := &kafkaReader{data: resp}
	tcount := r.arrayLen()
	for i := int32(0); i < tcount && r.err == nil; i++ {
		_ = r.str()
		pcount := r.arrayLen()
		for j := int32(0); j < pcount && r.err == nil; j++ {
			_ = r.int32()
			code := r.int16()
			if code != 0 {
				if rerr := r.errOrNil(); rerr != nil {
					return rerr
				}
				ke := kafkaAPIError(code, "offset commit", g.coordAddr)
				if ke != nil && (ke.KafkaCode == 22 || ke.KafkaCode == 25 || ke.KafkaCode == 27) {
					c.groupMu.Lock()
					if c.group == g {
						c.group.stale = true
					}
					c.groupMu.Unlock()
				}
				return ke
			}
		}
	}
	return r.errOrNil()
}

func (c *kafkaWireConsumer) Fetch(ctx context.Context, req KafkaFetchRequest) (KafkaFetchResult, error) {
	if len(req.Offsets) == 0 {
		return KafkaFetchResult{}, nil
	}
	md, err := c.refreshMetadata(ctx)
	if err != nil {
		return KafkaFetchResult{}, err
	}
	byLeader := map[int32][]int32{}
	partitions := kafkaSortedPartitions(req.Offsets)
	for _, p := range partitions {
		leader, ok := md.partitions[p]
		if !ok {
			return KafkaFetchResult{}, &KafkaError{Code: "invalid_connector", Message: fmt.Sprintf("Kafka topic %q has no partition %d", boundedKey(c.cfg.Topic), p), Retryable: false}
		}
		byLeader[leader] = append(byLeader[leader], p)
	}
	if req.MaxWait <= 0 {
		req.MaxWait = c.cfg.PollTimeout
	}
	if req.MaxWait > c.cfg.RequestTimeout {
		req.MaxWait = c.cfg.RequestTimeout
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 || maxBytes > int64(1<<31-1) {
		maxBytes = int64(1<<31 - 1)
	}
	var allRecords []KafkaRecord
	highWatermarks := map[int32]int64{}
	leaders := make([]int32, 0, len(byLeader))
	for l := range byLeader {
		leaders = append(leaders, l)
	}
	sortKafkaInt32(leaders)
	for _, leader := range leaders {
		addr, ok := md.brokers[leader]
		if !ok || addr == "" {
			return KafkaFetchResult{}, &KafkaError{Code: "source_unreachable", Message: "Kafka partition leader is unavailable", Retryable: true}
		}
		parts := byLeader[leader]
		var body bytes.Buffer
		putInt32(&body, -1)
		putInt32(&body, int32(req.MaxWait/time.Millisecond))
		putInt32(&body, 1)
		putInt32(&body, int32(maxBytes))
		putInt8(&body, 0) // isolation level read_uncommitted
		putInt32(&body, 1)
		putString(&body, c.cfg.Topic)
		putInt32(&body, int32(len(parts)))
		for _, p := range parts {
			putInt32(&body, p)
			putInt64(&body, req.Offsets[p])
			putInt32(&body, int32(maxBytes))
		}
		resp, err := c.requestBroker(ctx, addr, 1, kafkaFetchVersion, body.Bytes())
		if err != nil {
			return KafkaFetchResult{}, err
		}
		r := &kafkaReader{data: resp}
		_ = r.int32() // throttle
		tcount := r.arrayLen()
		for i := int32(0); i < tcount && r.err == nil; i++ {
			_ = r.str()
			pcount := r.arrayLen()
			for j := int32(0); j < pcount && r.err == nil; j++ {
				pid := r.int32()
				code := r.int16()
				hw := r.int64()
				_ = r.int64() // last stable offset
				abortedCount := r.arrayLen()
				for k := int32(0); k < abortedCount && r.err == nil; k++ {
					_ = r.int64()
					_ = r.int64()
				}
				recordSet := r.bytesValue()
				if rerr := r.errOrNil(); rerr != nil {
					return KafkaFetchResult{}, rerr
				}
				if code != 0 {
					return KafkaFetchResult{}, kafkaAPIError(code, "fetch", addr)
				}
				highWatermarks[pid] = hw
				startOffset := req.Offsets[pid]
				recs, perr := parseKafkaRecordSet(recordSet, c.cfg.Topic, pid, startOffset)
				if perr != nil {
					return KafkaFetchResult{}, perr
				}
				allRecords = append(allRecords, recs...)
			}
		}
		if rerr := r.errOrNil(); rerr != nil {
			return KafkaFetchResult{}, rerr
		}
	}
	sort.SliceStable(allRecords, func(i, j int) bool {
		if allRecords[i].Partition != allRecords[j].Partition {
			return allRecords[i].Partition < allRecords[j].Partition
		}
		return allRecords[i].Offset < allRecords[j].Offset
	})
	if req.MaxRecords > 0 && len(allRecords) > req.MaxRecords {
		allRecords = allRecords[:req.MaxRecords]
	}
	return KafkaFetchResult{Records: allRecords, HighWatermarks: highWatermarks}, nil
}

// ---- record batch decoding ----

func parseKafkaRecordSet(data []byte, topic string, partition int32, minOffset int64) ([]KafkaRecord, error) {
	var out []KafkaRecord
	pos := 0
	for pos < len(data) {
		if len(data)-pos < 12 {
			return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch is truncated", Retryable: false}
		}
		baseOffset := int64(binary.BigEndian.Uint64(data[pos : pos+8]))
		pos += 8
		batchLen := int(int32(binary.BigEndian.Uint32(data[pos : pos+4])))
		pos += 4
		if batchLen < 49 || pos+batchLen > len(data) {
			return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch length is invalid", Retryable: false}
		}
		payload := data[pos : pos+batchLen]
		pos += batchLen
		_ = binary.BigEndian.Uint32(payload[0:4]) // partition leader epoch
		magic := payload[4]
		if magic != 2 {
			return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch uses an unsupported message format", Retryable: false}
		}
		wantCRC := binary.BigEndian.Uint32(payload[5:9])
		gotCRC := crc32.Checksum(payload[9:], crc32.MakeTable(crc32.Castagnoli))
		if wantCRC != gotCRC {
			return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch checksum mismatch", Retryable: false}
		}
		attributes := int16(binary.BigEndian.Uint16(payload[9:11]))
		baseTimestamp := int64(binary.BigEndian.Uint64(payload[15:23]))
		recordCount := int32(binary.BigEndian.Uint32(payload[45:49]))
		recordsBytes := payload[49:]
		compression := attributes & 0x07
		switch compression {
		case 0:
		case 1:
			zr, err := gzip.NewReader(bytes.NewReader(recordsBytes))
			if err != nil {
				return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch gzip header is invalid", Retryable: false}
			}
			unzipped, err := io.ReadAll(io.LimitReader(zr, kafkaMaxFrameBytes))
			_ = zr.Close()
			if err != nil {
				return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch gzip data is invalid", Retryable: false}
			}
			recordsBytes = unzipped
		default:
			return nil, &KafkaError{Code: "source_inconsistent", Message: fmt.Sprintf("Kafka record batch compression codec %d is unsupported by the built-in connector client", compression), Retryable: false}
		}
		rr := &kafkaReader{data: recordsBytes}
		for i := int32(0); i < recordCount && rr.err == nil; i++ {
			declaredLen, ok := readKafkaVarint(rr)
			if !ok || declaredLen < 0 || declaredLen > int64(rr.remaining()) {
				return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record length is invalid", Retryable: false}
			}
			recordBytes := rr.take(int(declaredLen))
			if recordBytes == nil {
				return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record is truncated", Retryable: false}
			}
			rec, _, err := decodeKafkaRecord(recordBytes, topic, partition, baseOffset, baseTimestamp)
			if err != nil {
				return nil, err
			}
			if rec.Offset >= minOffset {
				out = append(out, rec)
			}
		}
		if rr.err != nil {
			return nil, &KafkaError{Code: "source_inconsistent", Message: "Kafka record batch records are malformed", Retryable: false}
		}
	}
	return out, nil
}

func decodeKafkaRecord(data []byte, topic string, partition int32, baseOffset, baseTimestamp int64) (KafkaRecord, int64, error) {
	r := &kafkaReader{data: data}
	_ = r.int8() // attributes
	tsDelta, ok := readKafkaVarint(r)
	if !ok {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record timestamp delta is invalid", Retryable: false}
	}
	offsetDelta, ok := readKafkaVarint(r)
	if !ok {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record offset delta is invalid", Retryable: false}
	}
	keyLen, ok := readKafkaVarint(r)
	if !ok || keyLen < -1 {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record key length is invalid", Retryable: false}
	}
	var key []byte
	if keyLen >= 0 {
		rawKey := r.take(int(keyLen))
		if r.err != nil {
			return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record key is truncated", Retryable: false}
		}
		key = append([]byte{}, rawKey...)
	}
	valueLen, ok := readKafkaVarint(r)
	if !ok || valueLen < -1 {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record value length is invalid", Retryable: false}
	}
	var value []byte
	if valueLen >= 0 {
		rawValue := r.take(int(valueLen))
		if r.err != nil {
			return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record value is truncated", Retryable: false}
		}
		value = append([]byte{}, rawValue...)
	}
	headerCount, ok := readKafkaVarint(r)
	if !ok || headerCount < 0 || headerCount > 1024 {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record header count is invalid", Retryable: false}
	}
	headers := make([]KafkaHeader, 0, headerCount)
	for i := int64(0); i < headerCount; i++ {
		hkLen, ok := readKafkaVarint(r)
		if !ok || hkLen < 0 {
			return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record header key length is invalid", Retryable: false}
		}
		rawKey := r.take(int(hkLen))
		if r.err != nil {
			return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record header key is truncated", Retryable: false}
		}
		hk := string(rawKey)
		hvLen, ok := readKafkaVarint(r)
		if !ok || hvLen < -1 {
			return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record header value length is invalid", Retryable: false}
		}
		var hv []byte
		if hvLen >= 0 {
			rawValue := r.take(int(hvLen))
			if r.err != nil {
				return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record header value is truncated", Retryable: false}
			}
			hv = append([]byte{}, rawValue...)
		}
		headers = append(headers, KafkaHeader{Key: hk, Value: hv})
	}
	if r.err != nil {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record is malformed", Retryable: false}
	}
	if offsetDelta < 0 || offsetDelta > int64(1<<31) {
		return KafkaRecord{}, 0, &KafkaError{Code: "source_inconsistent", Message: "Kafka record offset delta is invalid", Retryable: false}
	}
	offset := baseOffset + offsetDelta
	ts := baseTimestamp + tsDelta
	return KafkaRecord{
		Topic:     topic,
		Partition: partition,
		Offset:    offset,
		Timestamp: time.UnixMilli(ts).UTC(),
		Key:       key,
		Value:     value,
		Headers:   headers,
	}, offset, nil
}

func readKafkaVarint(r *kafkaReader) (int64, bool) {
	if r.err != nil || r.pos >= len(r.data) {
		r.fail("truncated Kafka varint")
		return 0, false
	}
	u, n := binary.Uvarint(r.data[r.pos:])
	if n <= 0 {
		r.fail("invalid Kafka varint")
		return 0, false
	}
	r.pos += n
	v := int64(u >> 1)
	if u&1 != 0 {
		v = ^v
	}
	return v, true
}

func (c *kafkaWireConsumer) Close() error {
	c.closeHeartbeat()
	c.groupMu.Lock()
	g := c.group
	c.groupMu.Unlock()
	if g != nil && g.memberID != "" && g.coordAddr != "" {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		var body bytes.Buffer
		putString(&body, c.cfg.ConsumerGroup)
		putString(&body, g.memberID)
		_, _ = c.requestBroker(ctx, g.coordAddr, 13, kafkaLeaveGroupVersion, body.Bytes())
		cancel()
	}
	c.mu.Lock()
	c.closed = true
	conns := make([]*kafkaWireConn, 0, len(c.conns))
	for _, conn := range c.conns {
		conns = append(conns, conn)
	}
	c.conns = map[string]*kafkaWireConn{}
	c.mu.Unlock()
	for _, conn := range conns {
		conn.close()
	}
	return nil
}
