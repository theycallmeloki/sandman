package migrations

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// writeFileAtomic writes data to path through a uniquely named temp file in
// the same directory, fsyncs the file, renames it into place, and syncs the
// directory. A crash leaves either the old file or the complete new file,
// never a partial authoritative record.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	syncDir(dir)
	return nil
}

// syncDir reminds the kernel to persist the directory entry after an atomic
// rename. Some filesystems reject directory fsync; the file itself is already
// synced and renamed, so the rename still succeeded.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer func() { _ = d.Close() }()
	_ = d.Sync()
}

// readJSONObject reads a JSON object preserving every raw field.
func readJSONObject(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(b, &obj); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if obj == nil {
		return nil, fmt.Errorf("decode %s: expected a JSON object", path)
	}
	return obj, nil
}

// encodeJSONObject serializes a raw-field object. indent selects indented
// output with a trailing newline (matching backfill records); otherwise the
// compact form matches job and artifact records.
func encodeJSONObject(obj map[string]json.RawMessage, indent bool) ([]byte, error) {
	if indent {
		b, err := json.MarshalIndent(obj, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	}
	return json.Marshal(obj)
}

// decodeIntField decodes an optional integer field from a raw JSON object,
// reporting whether it was present.
func decodeIntField(obj map[string]json.RawMessage, key string) (int, bool, error) {
	raw, ok := obj[key]
	if !ok {
		return 0, false, nil
	}
	var v int
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, true, fmt.Errorf("field %q: %w", key, err)
	}
	return v, true, nil
}
