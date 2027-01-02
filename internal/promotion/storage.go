package promotion

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// Dir returns the promotion record directory under the daemon state root.
func Dir(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootPromotions)
}

// RecordPath returns the on-disk path for one promotion record id.
func RecordPath(stateDir, id string) string {
	return filepath.Join(Dir(stateDir), id+".json")
}

// ValidID reports whether id is a canonical promotion record id:
// promo- followed by 32 lowercase hex characters.
func ValidID(id string) bool {
	if len(id) != len("promo-")+32 || !strings.HasPrefix(id, "promo-") {
		return false
	}
	if id != strings.ToLower(id) {
		return false
	}
	_, err := hex.DecodeString(id[len("promo-"):])
	return err == nil
}

// Save atomically persists one promotion record as
// <state>/promotions/<id>.json. Response-only replayed state is never written
// and the caller owns locking and event emission.
func Save(stateDir string, rec *client.PromotionRecord) error {
	if rec == nil || !ValidID(rec.ID) {
		return fmt.Errorf("invalid promotion record id")
	}
	out := *rec
	out.Replayed = false
	NormalizeRecord(&out)
	b, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := Dir(stateDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-promo-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, RecordPath(stateDir, rec.ID))
}

// Load reads and validates one persisted promotion record. A missing record or
// non-canonical id returns found=false without error; corrupt or mismatched
// records return an error.
func Load(stateDir, id string) (client.PromotionRecord, bool, error) {
	if !ValidID(id) {
		return client.PromotionRecord{}, false, nil
	}
	b, err := os.ReadFile(RecordPath(stateDir, id))
	if err != nil {
		if os.IsNotExist(err) {
			return client.PromotionRecord{}, false, nil
		}
		return client.PromotionRecord{}, false, err
	}
	var rec client.PromotionRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return client.PromotionRecord{}, false, fmt.Errorf("decode %s: %w", id, err)
	}
	if rec.ID == "" || rec.ID != id {
		return client.PromotionRecord{}, false, fmt.Errorf("promotion record %s has mismatched id %q", id, rec.ID)
	}
	return rec, true, nil
}

// List returns all valid persisted promotion records in the state directory.
// Missing promotion state is an empty list; the first corrupt record fails the
// listing rather than being silently skipped. The caller owns locking.
func List(stateDir string) ([]client.PromotionRecord, error) {
	entries, err := os.ReadDir(Dir(stateDir))
	if err != nil {
		if os.IsNotExist(err) {
			return []client.PromotionRecord{}, nil
		}
		return nil, err
	}
	out := make([]client.PromotionRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if !ValidID(id) {
			continue
		}
		rec, ok, err := Load(stateDir, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, rec)
		}
	}
	return out, nil
}
