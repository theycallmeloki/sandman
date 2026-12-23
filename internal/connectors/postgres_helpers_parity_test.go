package connectors

import (
	"encoding/hex"
	"testing"
)

// TestPostgresHelperParity pins the observable wire, decoding, and schema
// outputs of the extracted protocol/decode/schema helpers to golden values.
func TestPostgresHelperParity(t *testing.T) {
	if got := hex.EncodeToString(postgresSSLRequestBytes()); got != "0000000804d2162f" {
		t.Fatalf("SSLRequest = %s", got)
	}
	if got := hex.EncodeToString(postgresStartupBytes("u", "d")); got != "00000053000300007573657200750064617461626173650064006170706c69636174696f6e5f6e616d650073616e646d616e2d636f6e6e6563746f7200636c69656e745f656e636f64696e6700555446380000" {
		t.Fatalf("startup message = %s", got)
	}
	if got := hex.EncodeToString(postgresFrontendMessage('Q', appendCString(nil, "SELECT 1"))); got != "510000000d53454c454354203100" {
		t.Fatalf("simple query message = %s", got)
	}

	encoded, nulls, err := encodePostgresParams([]PostgresValue{
		{Type: PostgresTypeNumber, Value: "42"},
		PostgresNullValue(),
		{Type: PostgresTypeBytes, Value: "00ff"},
	})
	if err != nil {
		t.Fatalf("encodePostgresParams: %v", err)
	}
	if len(encoded) != 3 || len(nulls) != 3 || nulls[0] || !nulls[1] || nulls[2] {
		t.Fatalf("encoded params = %q nulls=%v", encoded, nulls)
	}
	if string(encoded[0]) != "42" || string(encoded[2]) != `\x00ff` {
		t.Fatalf("encoded param values = %q", encoded)
	}

	if got := hex.EncodeToString(buildPostgresExtendedQuery("SELECT 1", nil, nil, true)); got != "50000000100053454c4543542031000000440000000653005300000004" {
		t.Fatalf("introspection message = %s", got)
	}
	if got := hex.EncodeToString(buildPostgresExtendedQuery("SELECT $1", [][]byte{[]byte("42")}, []bool{false}, false)); got != "50000000150053454c454354202431000001000000004200000012000000000001000000023432000044000000065000450000000900000000005300000004" {
		t.Fatalf("extended query message = %s", got)
	}

	rowDesc, err := hex.DecodeString("0001696400000000000000000000170004ffffffff0000")
	if err != nil {
		t.Fatal(err)
	}
	cols, err := parsePostgresRowDescription(rowDesc)
	if err != nil {
		t.Fatalf("parsePostgresRowDescription: %v", err)
	}
	if len(cols) != 1 || cols[0] != (PostgresColumn{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1}) {
		t.Fatalf("columns = %+v", cols)
	}
	dataRow, err := hex.DecodeString("0001000000023432")
	if err != nil {
		t.Fatal(err)
	}
	row, total, err := parsePostgresDataRow(dataRow, cols)
	if err != nil {
		t.Fatalf("parsePostgresDataRow: %v", err)
	}
	if total != 2 || len(row) != 1 || row[0] != (PostgresValue{Type: PostgresTypeNumber, Value: "42"}) {
		t.Fatalf("row = %+v total=%d", row, total)
	}

	schema := pgTestSchema()
	canonical, err := schema.CanonicalBytes()
	if err != nil {
		t.Fatalf("CanonicalBytes: %v", err)
	}
	const wantCanonical = `{"schemaVersion":1,"provider":"postgres","columns":[{"ordinal":1,"name":"id","type":"int4","typeOid":23,"typeSize":4,"typeModifier":-1},{"ordinal":2,"name":"updated_at","type":"timestamptz","typeOid":1184,"typeSize":8,"typeModifier":-1},{"ordinal":3,"name":"title","type":"text","typeOid":25,"typeSize":-1,"typeModifier":-1},{"ordinal":4,"name":"body","type":"text","typeOid":25,"typeSize":-1,"typeModifier":-1}]}`
	if string(canonical) != wantCanonical {
		t.Fatalf("CanonicalBytes = %s", canonical)
	}
	fp, err := schema.Fingerprint()
	if err != nil {
		t.Fatalf("Fingerprint: %v", err)
	}
	if fp != "b123d8dbddb3bae88b64be393cb6917667e89d2de1d803885424e2f313cb7194" {
		t.Fatalf("Fingerprint = %s", fp)
	}
	if postgresTypeName(23) != "int4" || postgresTypeName(999999) != "oid:999999" {
		t.Fatalf("type names = %q %q", postgresTypeName(23), postgresTypeName(999999))
	}
	if postgresValueTypeForOID(23) != PostgresTypeNumber || postgresValueTypeForOID(1184) != PostgresTypeTimestamp || postgresValueTypeForOID(999999) != PostgresTypeText {
		t.Fatalf("value types = %s %s %s", postgresValueTypeForOID(23), postgresValueTypeForOID(1184), postgresValueTypeForOID(999999))
	}
}
