package objectstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sandman/client"
)

func seedLocalCAS(t *testing.T, local Backend, sizes ...int) []ObjectInfo {
	t.Helper()
	ctx := context.Background()
	out := make([]ObjectInfo, 0, len(sizes))
	for i, size := range sizes {
		data := testPayload(size, byte(i+1))
		sha := shaHex(data)
		if _, err := local.Put(ctx, sha, int64(len(data)), bytes.NewReader(data)); err != nil {
			t.Fatalf("seed local %d: %v", i, err)
		}
		out = append(out, ObjectInfo{SHA256: sha, Size: int64(len(data))})
	}
	slices.SortFunc(out, func(a, b ObjectInfo) int { return strings.Compare(a.SHA256, b.SHA256) })
	return out
}

func listSizes(t *testing.T, b Backend) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	if err := b.List(context.Background(), ListOptions{}, func(info ObjectInfo) error {
		out[info.SHA256] = info.Size
		return nil
	}); err != nil {
		t.Fatalf("list: %v", err)
	}
	return out
}

func TestMigrateResumableIdempotentAndBounded(t *testing.T) {
	ctx := context.Background()
	local := NewLocalBackend(filepath.Join(t.TempDir(), "objects"))
	sharedRoot := t.TempDir()
	shared := NewSharedBackend(sharedRoot, FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 0, 12, ReadBufferSize+5, 3)
	if len(objects) != 4 {
		t.Fatalf("seeded %d objects", len(objects))
	}

	// Fail during the third object before any copy/journal advance.
	calls := 0
	_, err := Migrate(ctx, local, shared, state, MigrateOptions{
		Fault: func(point string) error {
			if point == "before-object" {
				calls++
				if calls == 3 {
					return errors.New("injected crash before third object")
				}
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "injected crash") {
		t.Fatalf("faulted migrate = %v", err)
	}
	j, err := LoadJournal(state)
	if err != nil || j == nil {
		t.Fatalf("journal after crash = %+v, %v", j, err)
	}
	if j.State != client.ObjectStoreMigrationFailed || j.Copied != 2 || j.Cursor != objects[1].SHA256 || j.Failed == 0 {
		t.Fatalf("journal after crash = %+v", j)
	}
	if j.LastError == "" || strings.Contains(j.LastError, objects[0].SHA256) {
		t.Fatalf("journal lastError = %q", j.LastError)
	}
	if got := listSizes(t, shared); len(got) != 2 {
		t.Fatalf("mirror after crash has %d objects, want 2", len(got))
	}

	// Resume one object at a time; each call preserves the cursor and reports Done=false until exhausted.
	res, err := Migrate(ctx, local, shared, state, MigrateOptions{MaxObjects: 1})
	if err != nil || res.Done || res.Journal.State != client.ObjectStoreMigrationInProgress {
		t.Fatalf("bounded resume 1 = %+v, %v", res, err)
	}
	if res.Journal.Cursor != objects[2].SHA256 || res.Journal.Copied != 3 {
		t.Fatalf("journal after bounded resume 1 = %+v", res.Journal)
	}
	res, err = Migrate(ctx, local, shared, state, MigrateOptions{})
	if err != nil || !res.Done || res.Journal.State != client.ObjectStoreMigrationCompleted {
		t.Fatalf("final resume = %+v, %v", res, err)
	}
	if res.Journal.Scanned != len(objects) || res.Journal.Copied != len(objects) || res.Journal.Verified != len(objects) {
		t.Fatalf("final journal = %+v", res.Journal)
	}
	got := listSizes(t, shared)
	for _, obj := range objects {
		if got[obj.SHA256] != obj.Size {
			t.Errorf("mirror missing/size mismatch %s: got %d want %d", obj.SHA256, got[obj.SHA256], obj.Size)
		}
		if err := VerifyObject(ctx, shared, obj.SHA256, obj.Size); err != nil {
			t.Errorf("mirror verify %s: %v", obj.SHA256, err)
		}
		if err := VerifyObject(ctx, local, obj.SHA256, obj.Size); err != nil {
			t.Errorf("local verify %s: %v", obj.SHA256, err)
		}
	}

	// A completed migration rerun is incremental and idempotent: everything
	// already mirrored is verified and skipped, nothing is copied twice.
	res, err = Migrate(ctx, local, shared, state, MigrateOptions{})
	if err != nil || !res.Done || res.Journal.State != client.ObjectStoreMigrationCompleted {
		t.Fatalf("idempotent rerun = %+v, %v", res, err)
	}
	if res.Journal.Copied != 0 || res.Journal.Skipped != len(objects) || res.Journal.Verified != len(objects) {
		t.Fatalf("idempotent rerun journal = %+v", res.Journal)
	}
	assertNoTempObjects(t, sharedRoot)
}

func TestMigrateCrashAfterPutBeforeJournalCommitRecovers(t *testing.T) {
	ctx := context.Background()
	local := NewLocalBackend(filepath.Join(t.TempDir(), "objects"))
	shared := NewSharedBackend(t.TempDir(), FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 16, 64)

	// The object reaches the mirror, then the process dies before the journal
	// cursor commits. Resume must verify/skip the existing target, not fail or
	// overwrite it.
	_, err := Migrate(ctx, local, shared, state, MigrateOptions{
		Fault: func(point string) error {
			if point == "after-object" {
				return errors.New("injected crash after put")
			}
			return nil
		},
	})
	if err == nil {
		t.Fatal("expected injected crash")
	}
	j, err := LoadJournal(state)
	if err != nil || j == nil {
		t.Fatalf("journal: %+v, %v", j, err)
	}
	if j.Cursor != "" || j.Copied != 0 || j.State != client.ObjectStoreMigrationFailed {
		t.Fatalf("uncommitted journal = %+v", j)
	}
	if got := listSizes(t, shared); len(got) != 1 {
		t.Fatalf("mirror after crash = %v, want 1 object", got)
	}
	res, err := Migrate(ctx, local, shared, state, MigrateOptions{})
	if err != nil || !res.Done || res.Journal.State != client.ObjectStoreMigrationCompleted {
		t.Fatalf("resume = %+v, %v", res, err)
	}
	if res.Journal.Copied != len(objects)-1 || res.Journal.Skipped != 1 || res.Journal.Verified != len(objects) {
		t.Fatalf("resume journal = %+v", res.Journal)
	}
	for _, obj := range objects {
		if err := VerifyObject(ctx, shared, obj.SHA256, obj.Size); err != nil {
			t.Fatalf("verify %s: %v", obj.SHA256, err)
		}
	}
}

func TestMigrateTargetSwitchResetsJournal(t *testing.T) {
	ctx := context.Background()
	local := NewLocalBackend(filepath.Join(t.TempDir(), "objects"))
	rootA, rootB := t.TempDir(), t.TempDir()
	sharedA := NewSharedBackend(rootA, FilesystemOptions{Layout: LayoutShared})
	sharedB := NewSharedBackend(rootB, FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 5, 9)

	res, err := Migrate(ctx, local, sharedA, state, MigrateOptions{})
	if err != nil || !res.Done {
		t.Fatalf("migrate A = %+v, %v", res, err)
	}
	res, err = Migrate(ctx, local, sharedB, state, MigrateOptions{})
	if err != nil || !res.Done {
		t.Fatalf("migrate B = %+v, %v", res, err)
	}
	if res.Journal.TargetID != sharedB.TargetID() || res.Journal.Copied != len(objects) {
		t.Fatalf("switched journal = %+v", res.Journal)
	}
	if got := listSizes(t, sharedB); len(got) != len(objects) {
		t.Fatalf("mirror B = %v", got)
	}
	if got := listSizes(t, sharedA); len(got) != len(objects) {
		t.Fatalf("mirror A changed = %v", got)
	}
}

func TestMigrateVerifyRepairRollbackAndPrune(t *testing.T) {
	ctx := context.Background()
	local := NewLocalBackend(filepath.Join(t.TempDir(), "objects"))
	sharedRoot := t.TempDir()
	shared := NewSharedBackend(sharedRoot, FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 4, 8, 12)
	if _, err := Migrate(ctx, local, shared, state, MigrateOptions{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Corrupt one mirror object with same-length wrong bytes and remove another.
	corruptPath := filepath.Join(sharedRoot, "objects", "sha256", objects[1].SHA256[:2], objects[1].SHA256[2:])
	if err := os.WriteFile(corruptPath, bytes.Repeat([]byte("z"), int(objects[1].Size)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := shared.Delete(ctx, objects[2].SHA256); err != nil {
		t.Fatal(err)
	}
	// Add a derived extra object not present in local CAS.
	extraData := []byte("derived extra")
	extraSHA := shaHex(extraData)
	if _, err := shared.Put(ctx, extraSHA, int64(len(extraData)), bytes.NewReader(extraData)); err != nil {
		t.Fatal(err)
	}

	vr, err := Verify(ctx, local, shared, VerifyOptions{CheckExtras: true})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if vr.Complete != true || vr.Checked != len(objects) || vr.Verified != len(objects)-2 ||
		vr.CorruptCount != 1 || vr.MissingCount != 1 || vr.ExtraCount != 1 || vr.OK() {
		t.Fatalf("verify result = %+v", vr)
	}
	if len(vr.Corrupt) != 1 || vr.Corrupt[0] != objects[1].SHA256 ||
		len(vr.Missing) != 1 || vr.Missing[0] != objects[2].SHA256 ||
		len(vr.Extra) != 1 || vr.Extra[0] != extraSHA {
		t.Fatalf("verify samples = %+v", vr)
	}

	// Without explicit Repair, corruption is refused and never overwritten.
	if _, err := Migrate(ctx, local, shared, state, MigrateOptions{}); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("migrate over corrupt = %v, want ErrCorrupt", err)
	}
	j, err := LoadJournal(state)
	if err != nil || j == nil || j.State != client.ObjectStoreMigrationFailed || j.LastError == "" {
		t.Fatalf("failed journal = %+v, %v", j, err)
	}
	// Corrupt target bytes remain untouched.
	got, err := os.ReadFile(corruptPath)
	if err != nil || !bytes.Equal(got, bytes.Repeat([]byte("z"), int(objects[1].Size))) {
		t.Fatalf("corrupt target was overwritten: err=%v", err)
	}

	// Explicit Repair restores the corrupt object and copies the missing one.
	res, err := Migrate(ctx, local, shared, state, MigrateOptions{Repair: true})
	if err != nil || !res.Done {
		t.Fatalf("repair migrate = %+v, %v", res, err)
	}
	for _, obj := range objects {
		if err := VerifyObject(ctx, shared, obj.SHA256, obj.Size); err != nil {
			t.Fatalf("verify repaired %s: %v", obj.SHA256, err)
		}
	}

	// Bounded prune removes the derived extra one key at a time.
	pr, err := PruneMirror(ctx, local, shared, PruneOptions{MaxObjects: 1})
	if err != nil {
		t.Fatalf("bounded prune: %v", err)
	}
	if pr.Scanned != 1 || pr.Complete {
		t.Fatalf("bounded prune = %+v", pr)
	}
	pr, err = PruneMirror(ctx, local, shared, PruneOptions{})
	if err != nil || !pr.Complete {
		t.Fatalf("prune = %+v, %v", pr, err)
	}
	if _, err := shared.Stat(ctx, extraSHA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("extra still present: %v", err)
	}
	vr, err = Verify(ctx, local, shared, VerifyOptions{CheckExtras: true})
	if err != nil || !vr.OK() {
		t.Fatalf("verify after prune = %+v, %v", vr, err)
	}

	// Rollback with prune removes a newly added derived extra, marks the
	// journal rolled back, and never modifies local CAS.
	if _, err := shared.Put(ctx, extraSHA, int64(len(extraData)), bytes.NewReader(extraData)); err != nil {
		t.Fatal(err)
	}
	rb, err := Rollback(ctx, local, shared, state, RollbackOptions{Prune: true})
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if rb.Journal.State != client.ObjectStoreMigrationRolledBack || rb.Prune.Removed != 1 || !rb.Prune.Complete {
		t.Fatalf("rollback result = %+v", rb)
	}
	if _, err := shared.Stat(ctx, extraSHA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("extra after rollback prune: %v", err)
	}
	for _, obj := range objects {
		if err := VerifyObject(ctx, local, obj.SHA256, obj.Size); err != nil {
			t.Fatalf("local changed by rollback %s: %v", obj.SHA256, err)
		}
		if err := VerifyObject(ctx, shared, obj.SHA256, obj.Size); err != nil {
			t.Fatalf("mirror lost local object %s: %v", obj.SHA256, err)
		}
	}
}

func TestMigrateLocalCorruptionIsNotPublished(t *testing.T) {
	ctx := context.Background()
	localRoot := filepath.Join(t.TempDir(), "objects")
	local := NewLocalBackend(localRoot)
	shared := NewSharedBackend(t.TempDir(), FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 10)
	// Corrupt the authoritative local object; migration must never publish it.
	p := filepath.Join(localRoot, objects[0].SHA256[:2], objects[0].SHA256[2:])
	if err := os.WriteFile(p, bytes.Repeat([]byte("!"), int(objects[0].Size)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Migrate(ctx, local, shared, state, MigrateOptions{})
	if err == nil || (!errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrDigestMismatch)) {
		t.Fatalf("migrate corrupt local = %v, want corruption error", err)
	}
	if got := listSizes(t, shared); len(got) != 0 {
		t.Fatalf("corrupt local object was published: %v", got)
	}
}

func TestJournalCorruptRecoveryAndNewerRefusal(t *testing.T) {
	ctx := context.Background()
	local := NewLocalBackend(filepath.Join(t.TempDir(), "objects"))
	shared := NewSharedBackend(t.TempDir(), FilesystemOptions{Layout: LayoutShared})
	state := t.TempDir()
	objects := seedLocalCAS(t, local, 6)
	jp := JournalPath(state)
	if err := os.MkdirAll(filepath.Dir(jp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jp, []byte("{truncated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadJournal(state); !errors.Is(err, ErrCorruptJournal) {
		t.Fatalf("LoadJournal corrupt = %v, want ErrCorruptJournal", err)
	}
	res, err := Migrate(ctx, local, shared, state, MigrateOptions{})
	if err != nil || !res.Done || res.Journal.Copied != len(objects) {
		t.Fatalf("migrate after corrupt journal = %+v, %v", res, err)
	}

	newer := `{"schemaVersion":99,"state":"in_progress"}`
	if err := os.WriteFile(jp, []byte(newer), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadJournal(state); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("LoadJournal newer = %v, want ErrNewerVersion", err)
	}
	if _, err := Migrate(ctx, local, shared, state, MigrateOptions{}); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("migrate newer = %v, want ErrNewerVersion", err)
	}
	if _, err := Rollback(ctx, local, shared, state, RollbackOptions{}); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("rollback newer = %v, want ErrNewerVersion", err)
	}

	// Corrupt journal rollback replaces the hint safely.
	if err := os.WriteFile(jp, []byte("not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	rb, err := Rollback(ctx, local, shared, state, RollbackOptions{})
	if err != nil || rb.Journal.State != client.ObjectStoreMigrationRolledBack {
		t.Fatalf("rollback corrupt journal = %+v, %v", rb, err)
	}
}

func TestConfigDefaultsValidationAndPersistence(t *testing.T) {
	state := t.TempDir()
	cfg, exists, err := LoadConfig(state)
	if err != nil || exists || cfg.Enabled || cfg.SchemaVersion != client.ObjectStoreSchemaVersion ||
		cfg.Backend != client.ObjectStoreBackendFilesystem {
		t.Fatalf("missing config = %+v exists=%v err=%v", cfg, exists, err)
	}
	if _, err := os.Stat(ConfigPath(state)); !os.IsNotExist(err) {
		t.Fatalf("LoadConfig created config: %v", err)
	}

	// Zero/disabled config is the compatibility default and needs no root.
	var zero Config
	if err := ValidateConfig(state, &zero); err != nil || zero.Enabled || zero.SchemaVersion != 1 || zero.Backend != client.ObjectStoreBackendFilesystem {
		t.Fatalf("zero config = %+v, %v", zero, err)
	}

	shared := t.TempDir()
	good := Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: shared + string(filepath.Separator)}
	if err := SaveConfig(state, good); err != nil {
		t.Fatalf("save config: %v", err)
	}
	loaded, exists, err := LoadConfig(state)
	if err != nil || !exists || !loaded.Enabled || loaded.Root != filepath.Clean(shared) {
		t.Fatalf("loaded config = %+v exists=%v err=%v", loaded, exists, err)
	}

	// Legacy config without schemaVersion/backend normalizes in memory; the
	// metadata migration materializes schemaVersion on disk.
	legacy := `{"enabled":false,"custom":"keep"}`
	if err := os.WriteFile(ConfigPath(state), []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, exists, err = LoadConfig(state)
	if err != nil || !exists || loaded.SchemaVersion != 1 || loaded.Backend != client.ObjectStoreBackendFilesystem {
		t.Fatalf("legacy config = %+v exists=%v err=%v", loaded, exists, err)
	}

	cases := []struct {
		name string
		cfg  Config
	}{
		{"enabled-missing-root", Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem}},
		{"relative-root", Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: "relative/path"}},
		{"root-is-filesystem-root", Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: "/"}},
		{"unsupported-backend", Config{Enabled: true, Backend: "memory", Root: shared}},
		{"newer-schema", Config{SchemaVersion: 2, Enabled: false}},
	}
	for _, tc := range cases {
		if err := ValidateConfig(state, &tc.cfg); err == nil {
			t.Errorf("%s: config accepted", tc.name)
		}
	}
	if err := os.WriteFile(ConfigPath(state), []byte(`{"schemaVersion":2,"enabled":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadConfig(state); !errors.Is(err, ErrNewerVersion) {
		t.Fatalf("load newer config = %v, want ErrNewerVersion", err)
	}

	// Root overlapping the state directory (either direction) is rejected.
	nested := filepath.Join(state, "shared-mirror")
	if err := ValidateConfig(state, &Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: nested}); err == nil {
		t.Fatal("nested root accepted")
	}
	parent := filepath.Dir(state)
	if err := ValidateConfig(state, &Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: parent}); err == nil {
		t.Fatal("state-under-root accepted")
	}

	// OpenBackends requires opt-in and returns distinct local/shared targets.
	if _, _, err := OpenBackends(state, Config{Enabled: false}); !errors.Is(err, ErrDisabled) {
		t.Fatalf("OpenBackends disabled = %v, want ErrDisabled", err)
	}
	local, mirror, err := OpenBackends(state, Config{Enabled: true, Backend: client.ObjectStoreBackendFilesystem, Root: shared})
	if err != nil {
		t.Fatalf("OpenBackends enabled: %v", err)
	}
	defer func() { _ = local.Close() }()
	defer func() { _ = mirror.Close() }()
	if local.TargetID() == mirror.TargetID() ||
		!slices.Contains([]string{LayoutLocalCAS, LayoutShared}, local.Capabilities().Layout) ||
		mirror.Capabilities().Layout != LayoutShared {
		t.Fatalf("backend identities/capabilities mismatch: local=%+v shared=%+v", local.Capabilities(), mirror.Capabilities())
	}
}
