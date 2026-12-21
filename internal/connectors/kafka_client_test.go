package connectors

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"testing"
	"time"
)

func kafkaTestVarint(b *bytes.Buffer, v int64) {
	u := uint64(v<<1) ^ uint64(v>>63)
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], u)
	b.Write(tmp[:n])
}

func kafkaTestRecord(offsetDelta int64, tsDelta int64, key, value []byte, headers []KafkaHeader) []byte {
	var body bytes.Buffer
	body.WriteByte(0) // attributes
	kafkaTestVarint(&body, tsDelta)
	kafkaTestVarint(&body, offsetDelta)
	if key == nil {
		kafkaTestVarint(&body, -1)
	} else {
		kafkaTestVarint(&body, int64(len(key)))
		body.Write(key)
	}
	if value == nil {
		kafkaTestVarint(&body, -1)
	} else {
		kafkaTestVarint(&body, int64(len(value)))
		body.Write(value)
	}
	kafkaTestVarint(&body, int64(len(headers)))
	for _, h := range headers {
		kafkaTestVarint(&body, int64(len(h.Key)))
		body.WriteString(h.Key)
		if h.Value == nil {
			kafkaTestVarint(&body, -1)
		} else {
			kafkaTestVarint(&body, int64(len(h.Value)))
			body.Write(h.Value)
		}
	}
	var rec bytes.Buffer
	kafkaTestVarint(&rec, int64(body.Len()))
	rec.Write(body.Bytes())
	return rec.Bytes()
}

func kafkaTestRecordBatch(baseOffset int64, baseTimestamp int64, compression int16, records ...[]byte) []byte {
	var recs bytes.Buffer
	for _, r := range records {
		recs.Write(r)
	}
	recordBytes := recs.Bytes()
	if compression == 1 {
		var gz bytes.Buffer
		w := gzip.NewWriter(&gz)
		_, _ = w.Write(recordBytes)
		_ = w.Close()
		recordBytes = gz.Bytes()
	}
	payload := make([]byte, 49+len(recordBytes))
	binary.BigEndian.PutUint32(payload[0:4], 0) // leader epoch
	payload[4] = 2                              // magic
	binary.BigEndian.PutUint16(payload[9:11], uint16(compression))
	binary.BigEndian.PutUint32(payload[11:15], uint32(len(records)-1))
	binary.BigEndian.PutUint64(payload[15:23], uint64(baseTimestamp))
	binary.BigEndian.PutUint64(payload[23:31], uint64(baseTimestamp))
	binary.BigEndian.PutUint64(payload[31:39], 0)
	binary.BigEndian.PutUint16(payload[39:41], 0)
	binary.BigEndian.PutUint32(payload[41:45], 0)
	binary.BigEndian.PutUint32(payload[45:49], uint32(len(records)))
	copy(payload[49:], recordBytes)
	crc := kafkaCRC32C(payload[9:])
	binary.BigEndian.PutUint32(payload[5:9], crc)
	var batch bytes.Buffer
	var off [8]byte
	binary.BigEndian.PutUint64(off[:], uint64(baseOffset))
	batch.Write(off[:])
	var blen [4]byte
	binary.BigEndian.PutUint32(blen[:], uint32(len(payload)))
	batch.Write(blen[:])
	batch.Write(payload)
	return batch.Bytes()
}

func kafkaCRC32C(data []byte) uint32 {
	return crc32.Checksum(data, crc32.MakeTable(crc32.Castagnoli))
}

func TestKafkaWireRecordBatchDecode(t *testing.T) {
	recs := [][]byte{
		kafkaTestRecord(0, 1000, []byte("k0"), []byte(`{"id":"a"}`), []KafkaHeader{{Key: "trace", Value: []byte("t0")}}),
		kafkaTestRecord(1, 2000, nil, []byte(`{"id":"b"}`), nil),
		kafkaTestRecord(2, 3000, []byte{}, nil, nil),
	}
	batch := kafkaTestRecordBatch(5, 1700000000000, 0, recs...)
	parsed, err := parseKafkaRecordSet(batch, "events", 2, 6)
	if err != nil {
		t.Fatalf("parse record set: %v", err)
	}
	if len(parsed) != 2 {
		t.Fatalf("parsed records = %d, want 2 (offset 5 filtered)", len(parsed))
	}
	if parsed[0].Topic != "events" || parsed[0].Partition != 2 || parsed[0].Offset != 6 ||
		parsed[0].Timestamp != time.UnixMilli(1700000002000).UTC() ||
		parsed[0].Key != nil || string(parsed[0].Value) != `{"id":"b"}` ||
		len(parsed[0].Headers) != 0 {
		t.Fatalf("parsed[0] = %+v", parsed[0])
	}
	if parsed[1].Offset != 7 || parsed[1].Key == nil || len(parsed[1].Key) != 0 || parsed[1].Value != nil {
		t.Fatalf("parsed[1] = %+v", parsed[1])
	}

	// Gzip-compressed record batches are decoded transparently.
	gzBatch := kafkaTestRecordBatch(5, 1700000000000, 1, recs...)
	parsedGZ, err := parseKafkaRecordSet(gzBatch, "events", 2, 0)
	if err != nil {
		t.Fatalf("parse gzip record set: %v", err)
	}
	if len(parsedGZ) != 3 || string(parsedGZ[0].Key) != "k0" || parsedGZ[0].Headers[0].Key != "trace" || string(parsedGZ[0].Headers[0].Value) != "t0" {
		t.Fatalf("gzip parsed records = %+v", parsedGZ)
	}

	// Corrupt CRC is rejected.
	bad := append([]byte(nil), batch...)
	bad[len(bad)-1] ^= 0xff
	if _, err := parseKafkaRecordSet(bad, "events", 2, 0); err == nil {
		t.Fatal("corrupt record batch accepted")
	}
	// Unsupported compression fails closed.
	snappy := kafkaTestRecordBatch(5, 1700000000000, 2, recs...)
	if _, err := parseKafkaRecordSet(snappy, "events", 2, 0); err == nil {
		t.Fatal("unsupported compression accepted")
	}
	// Truncated batch fails closed.
	if _, err := parseKafkaRecordSet(batch[:len(batch)-3], "events", 2, 0); err == nil {
		t.Fatal("truncated record batch accepted")
	}
}

func TestKafkaWireProtocolHelpersAndErrorMapping(t *testing.T) {
	meta := encodeConsumerMetadata([]string{"events"})
	topics, err := decodeConsumerMetadata(meta)
	if err != nil || len(topics) != 1 || topics[0] != "events" {
		t.Fatalf("consumer metadata roundtrip = %v err=%v", topics, err)
	}
	assignment := encodeConsumerAssignmentForTopic("events", []int32{0, 2, 3})
	parts, err := decodeConsumerAssignment(assignment)
	if err != nil || len(parts) != 3 || parts[0] != 0 || parts[1] != 2 || parts[2] != 3 {
		t.Fatalf("consumer assignment roundtrip = %v err=%v", parts, err)
	}
	if empty, err := decodeConsumerAssignment(encodeConsumerAssignmentForTopic("events", nil)); err != nil || len(empty) != 0 {
		t.Fatalf("empty assignment = %v err=%v", empty, err)
	}

	if got := scramEscape("user=name,with,comma"); got != "user=3Dname=2Cwith=2Ccomma" {
		t.Fatalf("scramEscape = %q", got)
	}
	attrs := parseSCRAMAttrs("r=nonce,s=c2FsdA==,i=4096")
	if attrs["r"] != "nonce" || attrs["s"] != "c2FsdA==" || attrs["i"] != "4096" {
		t.Fatalf("SCRAM attrs = %v", attrs)
	}
	// RFC 6070-style PBKDF2-HMAC-SHA256 vector.
	dk := kafkaPBKDF2([]byte("password"), []byte("salt"), 1, 32, sha256.New)
	if got := hex.EncodeToString(dk); got != "120fb6cffcf8b32c43e7225256c4f837a86548c92ccc35480805987cb70be17b" {
		t.Fatalf("PBKDF2-SHA256 vector = %s", got)
	}

	cases := []struct {
		code      int16
		wantCode  string
		retryable bool
	}{
		{58, "auth_failed", false},
		{29, "auth_failed", false},
		{27, "rebalance_in_progress", true},
		{25, "rebalance_in_progress", true},
		{1, "source_inconsistent", false},
		{3, "invalid_connector", false},
		{13, "source_unreachable", true},
		{76, "source_inconsistent", false},
	}
	for _, tc := range cases {
		ke := kafkaAPIError(tc.code, "test", "broker:9092")
		if ke == nil || ke.Code != tc.wantCode || ke.Retryable != tc.retryable {
			t.Fatalf("code %d => %+v, want %s retryable=%v", tc.code, ke, tc.wantCode, tc.retryable)
		}
	}
	if ke := kafkaAPIError(0, "test", ""); ke != nil {
		t.Fatalf("code 0 error = %+v", ke)
	}
}

func TestKafkaWireClientCredentialValidationFailsClosed(t *testing.T) {
	decl := kafkaFixtureDecl(t, "events-sasl.yaml")
	cfg, err := KafkaConfigFromConnector(*decl)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewKafkaClient(cfg, Credentials{}, KafkaClientOptions{}); err == nil {
		t.Fatal("missing SASL/TLS credentials accepted")
	} else if ke, ok := err.(*KafkaError); !ok || ke.Code != "credentials_unavailable" {
		t.Fatalf("missing credentials error = %v", err)
	}
	creds := Credentials{
		KafkaSASLPassword:  "test-password",
		KafkaTLSCACert:     "not a pem",
		KafkaTLSClientCert: "cert",
		KafkaTLSClientKey:  "key",
	}
	if _, err := NewKafkaClient(cfg, creds, KafkaClientOptions{}); err == nil {
		t.Fatal("invalid CA PEM accepted")
	}

	// A valid PLAINTEXT loopback config builds without dialing until used.
	plain, err := KafkaConfigFromConnector(*kafkaFixtureDecl(t, "defaults.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewKafkaClient(plain, Credentials{}, KafkaClientOptions{})
	if err != nil {
		t.Fatalf("plaintext client construction: %v", err)
	}
	if err := client.Close(); err != nil {
		t.Fatalf("close plaintext client: %v", err)
	}
}
