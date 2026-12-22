package store

import (
	"os"
	"path/filepath"
	"testing"

	"sandman/internal/stateinventory"
)

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func TestEnsureSecretDirAndWriteSecretFileModes(t *testing.T) {
	state := t.TempDir()
	if err := os.MkdirAll(filepath.Join(state, stateinventory.RootSecrets), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, stateinventory.RootSecrets)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSecretDir(dir); err != nil {
		t.Fatalf("EnsureSecretDir: %v", err)
	}
	if got := modeOf(t, dir); got != SecretDirMode {
		t.Fatalf("secret dir mode = %#o, want %#o", got, SecretDirMode)
	}

	file := filepath.Join(dir, "s.json")
	if err := os.WriteFile(file, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecretFile(dir, "s.json", "new"); err != nil {
		t.Fatalf("WriteSecretFile: %v", err)
	}
	if got := modeOf(t, file); got != SecretFileMode {
		t.Fatalf("secret file mode = %#o, want %#o", got, SecretFileMode)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "new" {
		t.Fatalf("secret file content = %q, want new", b)
	}
}

func TestHardenSecretStoreModesAndAbsent(t *testing.T) {
	state := t.TempDir()
	secrets := filepath.Join(state, stateinventory.RootSecrets)
	if err := os.MkdirAll(filepath.Join(secrets, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(secrets, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(secrets, "s.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	HardenSecretStore(state)
	if got := modeOf(t, secrets); got != SecretDirMode {
		t.Fatalf("hardened dir mode = %#o, want %#o", got, SecretDirMode)
	}
	if got := modeOf(t, file); got != SecretFileMode {
		t.Fatalf("hardened file mode = %#o, want %#o", got, SecretFileMode)
	}

	absent := t.TempDir()
	HardenSecretStore(absent)
	if _, err := os.Stat(filepath.Join(absent, stateinventory.RootSecrets)); !os.IsNotExist(err) {
		t.Fatalf("HardenSecretStore touched a missing store: %v", err)
	}

	notDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(notDir, stateinventory.RootSecrets), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	HardenSecretStore(notDir) // a file at the root is left untouched, not an error
}
