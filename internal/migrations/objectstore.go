package migrations

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// migrateObjectStoreV1 materializes schemaVersion=1 on an existing opt-in
// objectstore/config.json that predates the field, preserving every other raw
// field. Missing state is a disabled no-op; local CAS layout is untouched. A
// newer unknown schemaVersion is refused rather than rewritten.
func migrateObjectStoreV1(ctx *Context) error {
	path := filepath.Join(ctx.StateDir, "objectstore", "config.json")
	rel := "objectstore/config.json"
	obj, err := readJSONObject(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("objectstore migration: %w", err)
	}
	version, present, err := decodeIntField(obj, "schemaVersion")
	if err != nil {
		return fmt.Errorf("objectstore migration: %s: %w", rel, err)
	}
	if present && version > 1 {
		return fmt.Errorf("%w: %s has schemaVersion %d (supported 1)", ErrNewerVersion, rel, version)
	}
	if present && version == 1 {
		return nil
	}
	if present && version < 0 {
		return fmt.Errorf("%w: %s has negative schemaVersion %d", ErrCorruptRegistry, rel, version)
	}
	if err := ctx.Checkpoint("before-write:" + rel); err != nil {
		return err
	}
	obj["schemaVersion"] = json.RawMessage("1")
	b, err := encodeJSONObject(obj, true)
	if err != nil {
		return fmt.Errorf("objectstore migration: encode %s: %w", rel, err)
	}
	if err := writeFileAtomic(path, b, 0o644); err != nil {
		return fmt.Errorf("objectstore migration: write %s: %w", rel, err)
	}
	if err := ctx.Checkpoint("after-write:" + rel); err != nil {
		return err
	}
	return nil
}
