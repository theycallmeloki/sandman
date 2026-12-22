package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/objectstore"
	"sandman/internal/retention"
	"sandman/internal/store"
)

func objectStoreTestDaemon(t *testing.T) (*daemon, string, *httptest.ResponseRecorder, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	state := t.TempDir()
	d := &daemon{
		state:   state,
		name:    "objectstore-test",
		store:   store.New(state),
		running: map[string]*runningJob{},
	}
	h := d.apiHandler()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		h.ServeHTTP(rr, req)
		return rr
	}
	return d, state, nil, call
}

func TestObjectStoreAPIMigrationBackupGCAndRollback(t *testing.T) {
	d, state, _, call := objectStoreTestDaemon(t)
	shared := t.TempDir()

	// Compatibility default: no config file, disabled status, no state root created.
	rr := call("GET", "/api/v1/object-store/status", "")
	if rr.Code != 200 {
		t.Fatalf("status code = %d: %s", rr.Code, rr.Body.String())
	}
	var st client.ObjectStoreStatus
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Enabled || st.Configured || st.SchemaVersion != client.ObjectStoreSchemaVersion {
		t.Fatalf("default status = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(state, "objectstore")); !os.IsNotExist(err) {
		t.Fatalf("status created objectstore root: %v", err)
	}

	// Seed local CAS objects (authoritative). These are unreferenced, so GC
	// compatibility and rollback/prune can be exercised against them.
	data1 := []byte("first local cas object payload")
	data2 := []byte(strings.Repeat("second-", 40))
	sha1, err := d.store.WriteBlob(data1)
	if err != nil {
		t.Fatalf("write blob 1: %v", err)
	}
	sha2, err := d.store.WriteBlob(data2)
	if err != nil {
		t.Fatalf("write blob 2: %v", err)
	}

	// Invalid config rejected at the boundary.
	rr = call("PUT", "/api/v1/object-store/config", `{"schemaVersion":1,"enabled":true,"backend":"filesystem","root":"relative"}`)
	if rr.Code != 400 {
		t.Fatalf("invalid config code = %d: %s", rr.Code, rr.Body.String())
	}
	// Opt-in configuration.
	cfgBody, _ := json.Marshal(client.ObjectStoreConfig{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Enabled:       true,
		Backend:       client.ObjectStoreBackendFilesystem,
		Root:          shared,
	})
	rr = call("PUT", "/api/v1/object-store/config", string(cfgBody))
	if rr.Code != 200 {
		t.Fatalf("set config code = %d: %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode set status: %v", err)
	}
	if !st.Enabled || !st.Configured || st.Config.Root != shared {
		t.Fatalf("configured status = %+v", st)
	}

	// Migration backfills existing local CAS objects into the derived mirror.
	rr = call("POST", "/api/v1/object-store/migrate", `{}`)
	if rr.Code != 200 {
		t.Fatalf("migrate code = %d: %s", rr.Code, rr.Body.String())
	}
	var mig client.ObjectStoreMigrateResult
	if err := json.Unmarshal(rr.Body.Bytes(), &mig); err != nil {
		t.Fatalf("decode migrate: %v", err)
	}
	if !mig.Done || mig.Journal.State != client.ObjectStoreMigrationCompleted ||
		mig.Journal.Copied != 2 || mig.Journal.Scanned != 2 {
		t.Fatalf("migrate result = %+v", mig)
	}
	for _, sha := range []string{sha1, sha2} {
		if _, err := os.Stat(filepath.Join(shared, "objects", "sha256", sha[:2], sha[2:])); err != nil {
			t.Fatalf("mirror missing %s: %v", sha, err)
		}
	}

	// Verification is complete and includes extra-key checks.
	rr = call("POST", "/api/v1/object-store/verify", `{"checkExtras":true}`)
	if rr.Code != 200 {
		t.Fatalf("verify code = %d: %s", rr.Code, rr.Body.String())
	}
	var vr client.ObjectStoreVerifyResult
	if err := json.Unmarshal(rr.Body.Bytes(), &vr); err != nil {
		t.Fatalf("decode verify: %v", err)
	}
	if !vr.OK() || vr.Checked != 2 || vr.Verified != 2 {
		t.Fatalf("verify result = %+v", vr)
	}

	// Backup includes the opt-in config and migration journal (state
	// ownership registry backup integration) and passes offline verification.
	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("verify backup: %v", err)
	}
	files := backupFilesForTest(t, archive)
	for _, want := range []string{"objectstore/config.json", "objectstore/migration.json"} {
		if _, ok := files[want]; !ok {
			t.Fatalf("backup missing %s", want)
		}
	}
	// Restore extracts the objectstore root and local CAS authority; startup
	// migration accepts the restored config/journal and mirror verification
	// works without importing mirror data as authority.
	restored := t.TempDir()
	migExtractArchive(t, restored, archive)
	if _, err := migrateMetadataAtStartup(restored); err != nil {
		t.Fatalf("restored state startup migration: %v", err)
	}
	restoredDaemon := &daemon{state: restored, store: store.New(restored), running: map[string]*runningJob{}}
	rst, err := restoredDaemon.objectStoreStatus()
	if err != nil || !rst.Enabled || !rst.Configured || rst.Journal == nil || rst.Journal.State != client.ObjectStoreMigrationCompleted {
		t.Fatalf("restored object-store status = %+v, %v", rst, err)
	}
	rLocal, rShared, err := objectstore.OpenBackends(restored, rst.Config)
	if err != nil {
		t.Fatalf("restored open backends: %v", err)
	}
	rv, verr := objectstore.Verify(t.Context(), rLocal, rShared, objectstore.VerifyOptions{CheckExtras: true})
	_ = rLocal.Close()
	_ = rShared.Close()
	if verr != nil || !rv.OK() || rv.Checked != 2 {
		t.Fatalf("restored mirror verify = %+v, %v", rv, verr)
	}

	// Corruption in the derived mirror is detected; repair is explicit.
	corruptPath := filepath.Join(shared, "objects", "sha256", sha1[:2], sha1[2:])
	if err := os.WriteFile(corruptPath, bytes.Repeat([]byte("x"), len(data1)), 0o644); err != nil {
		t.Fatal(err)
	}
	rr = call("POST", "/api/v1/object-store/verify", `{}`)
	if rr.Code != 200 {
		t.Fatalf("verify corrupt code = %d: %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &vr); err != nil {
		t.Fatal(err)
	}
	if vr.CorruptCount != 1 || vr.OK() {
		t.Fatalf("verify corrupt = %+v", vr)
	}
	rr = call("POST", "/api/v1/object-store/migrate", `{}`)
	if rr.Code != 409 || !strings.Contains(rr.Body.String(), "object_store_corrupt") {
		t.Fatalf("migrate over corrupt code = %d: %s", rr.Code, rr.Body.String())
	}
	rr = call("POST", "/api/v1/object-store/migrate", `{"repair":true}`)
	if rr.Code != 200 {
		t.Fatalf("repair migrate code = %d: %s", rr.Code, rr.Body.String())
	}
	rr = call("POST", "/api/v1/object-store/verify", `{"checkExtras":true}`)
	if rr.Code != 200 {
		t.Fatalf("verify repaired code = %d: %s", rr.Code, rr.Body.String())
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &vr); err != nil || !vr.OK() {
		t.Fatalf("verify repaired = %+v, %v", vr, err)
	}

	// Local GC still operates only on local CAS: the objectstore config and
	// journal are GC-protected, and the derived mirror is not authority. The
	// mirror keys become stale and are removed only by explicit rollback/prune.
	removed, err := retention.CollectGarbage(state, retention.BuildReferences(retention.ReferencesInput{}))
	if err != nil || removed != 2 {
		t.Fatalf("local GC = %d, %v; want 2", removed, err)
	}
	for _, p := range []string{filepath.Join(state, "objectstore", "config.json"), filepath.Join(state, "objectstore", "migration.json")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("GC removed protected objectstore state %s: %v", p, err)
		}
	}
	for _, sha := range []string{sha1, sha2} {
		if _, err := os.Stat(filepath.Join(shared, "objects", "sha256", sha[:2], sha[2:])); err != nil {
			t.Fatalf("local GC unexpectedly touched derived mirror %s: %v", sha, err)
		}
	}
	rr = call("POST", "/api/v1/object-store/rollback", `{"prune":true}`)
	if rr.Code != 200 {
		t.Fatalf("rollback code = %d: %s", rr.Code, rr.Body.String())
	}
	var rb client.ObjectStoreRollbackResult
	if err := json.Unmarshal(rr.Body.Bytes(), &rb); err != nil {
		t.Fatal(err)
	}
	if rb.Journal.State != client.ObjectStoreMigrationRolledBack || rb.Prune.Removed != 2 || !rb.Prune.Complete {
		t.Fatalf("rollback = %+v", rb)
	}
	// Rollback left local state authority intact (config/journal present).
	if _, err := os.Stat(filepath.Join(state, "objectstore", "config.json")); err != nil {
		t.Fatalf("rollback removed config: %v", err)
	}

	// Reset wipes the declared objectstore state root (registry integration)
	// while leaving the external mirror directory untouched.
	if err := os.WriteFile(filepath.Join(shared, "operator-owned-marker"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.reset(); err != nil {
		t.Fatalf("reset: %v", err)
	}
	for _, root := range []string{"objectstore", "repos"} {
		if root == "repos" {
			if fi, err := os.Stat(filepath.Join(state, root)); err != nil || !fi.IsDir() {
				t.Fatalf("reset did not recreate %s: %v", root, err)
			}
			continue
		}
		if _, err := os.Stat(filepath.Join(state, root)); !os.IsNotExist(err) {
			t.Fatalf("reset left %s behind: %v", root, err)
		}
	}
	if _, err := os.Stat(filepath.Join(shared, "operator-owned-marker")); err != nil {
		t.Fatalf("reset touched external mirror root: %v", err)
	}
}

func TestObjectStoreDisabledMigrationAndValidation(t *testing.T) {
	_, state, _, call := objectStoreTestDaemon(t)
	rr := call("POST", "/api/v1/object-store/migrate", `{}`)
	if rr.Code != 409 || !strings.Contains(rr.Body.String(), "object_store_disabled") {
		t.Fatalf("disabled migrate code = %d: %s", rr.Code, rr.Body.String())
	}
	// Newer config state is refused at startup load (downgrade guard).
	root := filepath.Join(state, "objectstore")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"schemaVersion":2,"enabled":false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d2 := &daemon{state: state, store: store.New(state), running: map[string]*runningJob{}}
	if _, err := d2.objectStoreManager(); err == nil {
		t.Fatal("newer objectstore config was accepted")
	}
	// Package-level config validation mirrors the daemon boundary.
	if err := objectstore.ValidateConfig(state, &objectstore.Config{SchemaVersion: 1, Enabled: true, Backend: "filesystem", Root: filepath.Join(state, "nested")}); err == nil {
		t.Fatal("nested mirror root accepted")
	}
}
