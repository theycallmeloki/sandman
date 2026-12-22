package migrations

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObjectStoreConfigMigrationPreservesFieldsAndNoOps(t *testing.T) {
	// Missing config is a disabled no-op that does not create state.
	empty := t.TempDir()
	res, err := Apply(empty, Options{})
	if err != nil {
		t.Fatalf("apply empty state: %v", err)
	}
	if res.After["objectstore"] != 1 {
		t.Fatalf("objectstore version after missing-config migration = %d, want 1", res.After["objectstore"])
	}
	if _, err := os.Stat(filepath.Join(empty, "objectstore")); !os.IsNotExist(err) {
		t.Fatalf("missing-config migration created objectstore root: %v", err)
	}

	state := t.TempDir()
	raw := `{"enabled":false,"backend":"filesystem","custom":"keep-me","nested":{"a":1}}`
	writeTestFile(t, state, "objectstore/config.json", raw)
	res, err = Apply(state, Options{})
	if err != nil {
		t.Fatalf("apply objectstore migration: %v", err)
	}
	if res.After["objectstore"] != 1 {
		t.Fatalf("objectstore version = %d, want 1", res.After["objectstore"])
	}
	body := readTestFile(t, state, "objectstore/config.json")
	obj := decodeObject(t, body)
	if obj["schemaVersion"] != float64(1) || obj["custom"] != "keep-me" || obj["nested"] == nil {
		t.Fatalf("migrated config = %v", obj)
	}
	// Replay is a strict no-op with unchanged bytes.
	before := body
	res, err = Apply(state, Options{})
	if err != nil || !res.NoOp {
		t.Fatalf("replay apply = %+v, %v; want no-op", res, err)
	}
	if got := readTestFile(t, state, "objectstore/config.json"); got != before {
		t.Fatalf("idempotent replay rewrote config:\n%s", got)
	}
}

func TestObjectStoreConfigMigrationRefusesNewerSchema(t *testing.T) {
	state := t.TempDir()
	raw := `{"schemaVersion":2,"enabled":false}`
	writeTestFile(t, state, "objectstore/config.json", raw)
	_, err := Apply(state, Options{})
	if err == nil || !errors.Is(err, ErrNewerVersion) || !strings.Contains(err.Error(), "objectstore/config.json") {
		t.Fatalf("apply newer objectstore config = %v, want ErrNewerVersion naming config", err)
	}
	if got := readTestFile(t, state, "objectstore/config.json"); got != raw {
		t.Fatalf("newer config was rewritten: %s", got)
	}
}
