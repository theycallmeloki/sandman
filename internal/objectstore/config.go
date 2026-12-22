package objectstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

const (
	// ConfigFileName is the optional opt-in config under the objectstore root.
	ConfigFileName = "config.json"
	// JournalFileName is the resumable migration journal under the same root.
	JournalFileName = "migration.json"
)

// Config aliases the public object-store configuration contract.
type Config = client.ObjectStoreConfig

// Journal aliases the public durable migration progress contract.
type Journal = client.ObjectStoreJournal

// DefaultConfig returns the compatibility default: disabled filesystem
// backend, so an absent or zero configuration leaves local state untouched.
func DefaultConfig() Config {
	return Config{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Enabled:       false,
		Backend:       client.ObjectStoreBackendFilesystem,
	}
}

// ConfigPath returns <state>/objectstore/config.json.
func ConfigPath(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootObjectStore, ConfigFileName)
}

// JournalPath returns <state>/objectstore/migration.json.
func JournalPath(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootObjectStore, JournalFileName)
}

// NormalizeConfig fills compatibility defaults and refuses newer schema
// versions. It does not check filesystem paths; ValidateConfig does.
func NormalizeConfig(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("object store config is nil")
	}
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.ObjectStoreSchemaVersion
	}
	if cfg.SchemaVersion > client.ObjectStoreSchemaVersion {
		return fmt.Errorf("%w: object store config schemaVersion %d (supported %d)",
			ErrNewerVersion, cfg.SchemaVersion, client.ObjectStoreSchemaVersion)
	}
	if cfg.SchemaVersion < 1 {
		return fmt.Errorf("object store config schemaVersion %d is invalid", cfg.SchemaVersion)
	}
	if cfg.Backend == "" {
		cfg.Backend = client.ObjectStoreBackendFilesystem
	}
	if cfg.Backend != client.ObjectStoreBackendFilesystem {
		return fmt.Errorf("unsupported object store backend %q (supported: %s)",
			cfg.Backend, client.ObjectStoreBackendFilesystem)
	}
	cfg.Root = strings.TrimSpace(cfg.Root)
	return nil
}

// ValidateConfig normalizes and validates an opt-in object-store config.
// Disabled configs are always valid (root is optional); enabled configs
// require an absolute root on a dedicated namespace that does not overlap
// the daemon state directory (so mirrors can never become backup/state
// authority or recursively include state).
func ValidateConfig(stateDir string, cfg *Config) error {
	if err := NormalizeConfig(cfg); err != nil {
		return err
	}
	if !cfg.Enabled {
		return nil
	}
	if cfg.Root == "" {
		return fmt.Errorf("object store root is required when enabled")
	}
	if !filepath.IsAbs(cfg.Root) {
		return fmt.Errorf("object store root must be an absolute path")
	}
	cleaned := filepath.Clean(cfg.Root)
	if cleaned == "." || cleaned == string(filepath.Separator) {
		return fmt.Errorf("object store root must name a dedicated directory, not %q", cleaned)
	}
	cfg.Root = cleaned
	if stateDir != "" {
		absState := filepath.Clean(stateDir)
		if abs, err := filepath.Abs(absState); err == nil {
			absState = abs
		}
		absRoot := cfg.Root
		if abs, err := filepath.Abs(absRoot); err == nil {
			absRoot = abs
		}
		if pathsOverlap(absState, absRoot) {
			return fmt.Errorf("object store root must be outside the daemon state directory")
		}
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	return pathWithin(a, b) || pathWithin(b, a)
}

func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// LoadConfig reads and validates the opt-in config. A missing file is the
// disabled default (configured=false) and is not written. Invalid or newer
// state is refused explicitly.
func LoadConfig(stateDir string) (Config, bool, error) {
	raw, err := os.ReadFile(ConfigPath(stateDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), false, nil
		}
		return Config{}, false, fmt.Errorf("object store config: read: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, true, fmt.Errorf("object store config: decode: %w", err)
	}
	if err := ValidateConfig(stateDir, &cfg); err != nil {
		return Config{}, true, err
	}
	return cfg, true, nil
}

// SaveConfig validates, normalizes, and atomically persists the config.
func SaveConfig(stateDir string, cfg Config) error {
	if err := ValidateConfig(stateDir, &cfg); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("object store config: encode: %w", err)
	}
	b = append(b, '\n')
	return writeFileAtomic(ConfigPath(stateDir), b, 0o644)
}

// OpenBackends returns the local CAS source backend and the configured shared
// mirror backend. The shared backend is always writable here; callers exposing
// a read-only worker path wrap it with NewReadOnlyBackend or
// NewSharedBackend(..., FilesystemOptions{ReadOnly: true}).
func OpenBackends(stateDir string, cfg Config) (local Backend, shared Backend, err error) {
	if err := ValidateConfig(stateDir, &cfg); err != nil {
		return nil, nil, err
	}
	if !cfg.Enabled {
		return nil, nil, ErrDisabled
	}
	local = NewLocalBackend(filepath.Join(stateDir, stateinventory.RootRepos, ".objects"))
	shared = NewSharedBackend(cfg.Root, FilesystemOptions{Layout: LayoutShared})
	return local, shared, nil
}

func nowTimestamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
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
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		return err
	}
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
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	syncDir(dir)
	return nil
}
