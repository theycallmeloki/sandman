package main

// Metadata migration fixtures and previous-release compatibility tests
// (sandman-9j9.2.18-.20).
//
// Fixtures under testdata/migrations are deterministic reconstructions of the
// on-disk formats documented by the tagged releases (provenance.json records
// the source tag/commit and construction method). These tests pin that:
//   - previous-release state dirs load under current code after the startup
//     migration pass, with legacy records preserved and expected migrations
//     materialized;
//   - synthetic pre-schema records migrate idempotently;
//   - old backup fixtures fail current verification with explicit diagnostics
//     while still matching their release's own backup contract;
//   - current backups keep the v1 manifest/legacy verifier contract and now
//     carry the metadata schema registry for rollback refusal after restore.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/migrations"
	"sandman/internal/store"
)

const migFixtureRoot = "testdata/migrations"

func migCopyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatalf("copy fixture tree %s: %v", src, err)
	}
}

func migReadJSON(t *testing.T, path string, out any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func migStateFiles(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return files
}

// migBuildArchive writes files (sorted) and then the manifest.json entry at
// the end, matching the archive contract's final-manifest ordering.
func migBuildArchive(t *testing.T, files map[string][]byte, manifest []byte) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	writeEntry := func(name string, data []byte) {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0).UTC()}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range names {
		writeEntry(name, files[name])
	}
	if manifest != nil {
		writeEntry(backup.ManifestName, manifest)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func migExtractArchive(t *testing.T, dst string, body []byte) {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeDir || hdr.Name == backup.ManifestName {
			continue
		}
		p := filepath.Join(dst, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// legacyBackupVerify implements the v0.3.18/v0.3.21 backup verify contract
// exactly: sandman-backup v1, entry/checksum equality, and the legacy state
// root inventory. It is the tested "old CLI verifier" for new backups.
func legacyBackupVerify(r io.Reader) (*backup.Manifest, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	actual := map[string]backup.Entry{}
	var manifest *backup.Manifest
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Name == backup.ManifestName {
			if manifest != nil {
				return nil, errors.New("duplicate manifest")
			}
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, err
			}
			var m backup.Manifest
			if err := json.Unmarshal(b, &m); err != nil {
				return nil, err
			}
			manifest = &m
			continue
		}
		h := sha256.New()
		n, err := io.Copy(h, tr)
		if err != nil {
			return nil, err
		}
		actual[hdr.Name] = backup.Entry{Path: hdr.Name, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}
	}
	if manifest == nil {
		return nil, errors.New("missing manifest.json")
	}
	if manifest.Format != "sandman-backup" || manifest.Version != 1 {
		return nil, errors.New("unsupported format/version")
	}
	listed := map[string]backup.Entry{}
	for _, e := range manifest.Entries {
		if _, dup := listed[e.Path]; dup {
			return nil, errors.New("duplicate manifest entry")
		}
		listed[e.Path] = e
	}
	for _, want := range manifest.Entries {
		got, ok := actual[want.Path]
		if !ok || got.Size != want.Size || got.SHA256 != want.SHA256 {
			return nil, errors.New("missing or corrupt entry " + want.Path)
		}
	}
	for path := range actual {
		if _, ok := listed[path]; !ok {
			return nil, errors.New("unexpected entry " + path)
		}
	}
	declared := map[string]bool{}
	for _, root := range manifest.State {
		declared[root] = true
	}
	for _, root := range []string{
		"repos", "tags", "jobs", "pipelines", "dedup", "logs", "spout",
		"triggers", "transactions", "deliveries", "journal", "audit", "recovery",
		"health", "artifacts",
	} {
		if !declared[root] {
			return nil, errors.New("missing state root " + root)
		}
	}
	return manifest, nil
}

func migNewFixtureDaemon(state string) *daemon {
	d := &daemon{
		state:   state,
		name:    "fixture",
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

func TestMigrationFixtureProvenanceAndDirectories(t *testing.T) {
	var prov struct {
		Format               string            `json:"format"`
		Version              int               `json:"version"`
		Documentation        string            `json:"documentation"`
		CaptureMethod        string            `json:"captureMethod"`
		CompatibilityExpects map[string]string `json:"compatibilityExpectations"`
		Releases             map[string]struct {
			Tag     string   `json:"tag"`
			Commit  string   `json:"commit"`
			Sources []string `json:"sources"`
		} `json:"releases"`
	}
	migReadJSON(t, filepath.Join(migFixtureRoot, "provenance.json"), &prov)
	if prov.Format != "sandman-migration-fixtures" || prov.Version != 1 {
		t.Fatalf("provenance format/version = %q/%d", prov.Format, prov.Version)
	}
	if prov.Documentation != "docs/operations/migrations.md" {
		t.Fatalf("provenance documentation = %q", prov.Documentation)
	}
	if !strings.Contains(prov.CaptureMethod, "git show") {
		t.Fatalf("provenance capture method does not describe source reconstruction: %q", prov.CaptureMethod)
	}
	for _, rel := range []string{"v0.3.9", "v0.3.18", "v0.3.21"} {
		r, ok := prov.Releases[rel]
		if !ok || r.Tag != rel || len(r.Commit) != 40 {
			t.Errorf("release %s provenance = %+v", rel, r)
		}
		if _, err := os.Stat(filepath.Join(migFixtureRoot, rel, "state")); err != nil {
			t.Errorf("release %s state fixture missing: %v", rel, err)
		}
	}
	for _, want := range []string{"currentLoad", "oldBackupVerify", "newBackupOldCli"} {
		if prov.CompatibilityExpects[want] == "" {
			t.Errorf("provenance missing compatibility expectation %q", want)
		}
	}
}

func TestPreviousReleaseStateFixturesLoadAndMigrate(t *testing.T) {
	tests := []struct {
		release   string
		jobID     string
		pipeline  string
		artifacts string
		backfill  string
		commitID  string
	}{
		{release: "v0.3.9", jobID: "job-v039", pipeline: "web", commitID: "c0000000000000002"},
		{release: "v0.3.18", jobID: "job-v0318", pipeline: "web", artifacts: "job-v0318"},
		{release: "v0.3.21", jobID: "job-v0321", pipeline: "web", artifacts: "job-v0321", backfill: "bf-v0321"},
	}
	for _, tc := range tests {
		t.Run(tc.release, func(t *testing.T) {
			state := t.TempDir()
			migCopyDir(t, filepath.Join(migFixtureRoot, tc.release, "state"), state)

			st, err := migrations.Inspect(state)
			if err != nil {
				t.Fatalf("Inspect legacy fixture: %v", err)
			}
			if st.Persisted || len(st.Pending) == 0 {
				t.Fatalf("legacy fixture status = persisted %v pending %d", st.Persisted, len(st.Pending))
			}

			res, err := migrateMetadataAtStartup(state)
			if err != nil {
				t.Fatalf("startup migration: %v", err)
			}
			if res == nil || len(res.Steps) == 0 || res.DryRun {
				t.Fatalf("startup migration result = %+v", res)
			}
			again, err := migrateMetadataAtStartup(state)
			if err != nil || again == nil || !again.NoOp {
				t.Fatalf("second startup migration = %+v, err %v; want no-op", again, err)
			}

			// The registry is now persisted and current.
			st, err = migrations.Inspect(state)
			if err != nil || !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
				t.Fatalf("post-migration status = %+v, err %v", st, err)
			}

			d := migNewFixtureDaemon(state)
			rec, err := d.loadJobRec(tc.jobID)
			if err != nil {
				t.Fatalf("load job %s: %v", tc.jobID, err)
			}
			if rec.ID != tc.jobID || rec.State != stateSuccess || rec.Pipeline != tc.pipeline {
				t.Fatalf("loaded job = %+v", rec)
			}
			if tc.release == "v0.3.9" {
				if rec.InputBindingVersion != 0 || len(rec.InputBindings) != 0 {
					t.Fatalf("v0.3.9 job unexpectedly has bindings: %+v", rec)
				}
				if rec.Manifest != nil {
					t.Fatalf("v0.3.9 job unexpectedly has manifest: %+v", rec.Manifest)
				}
			} else {
				if rec.InputBindingVersion != 1 || len(rec.InputBindings) != 1 {
					t.Fatalf("%s job bindings = v%d %+v", tc.release, rec.InputBindingVersion, rec.InputBindings)
				}
				if rec.Manifest == nil || rec.Manifest.SchemaVersion != client.ManifestSchemaVersion {
					t.Fatalf("%s job manifest = %+v", tc.release, rec.Manifest)
				}
			}

			pl, err := d.loadPipeline(tc.pipeline)
			if err != nil {
				t.Fatalf("load pipeline: %v", err)
			}
			if pl.Pipeline.Name != tc.pipeline || pl.Version != 1 || pl.State != stateRunning {
				t.Fatalf("loaded pipeline = %+v", pl)
			}

			if tc.artifacts != "" {
				m, err := d.loadArtifactManifest(tc.artifacts)
				if err != nil || m == nil {
					t.Fatalf("load artifact manifest: %+v, %v", m, err)
				}
				if m.SchemaVersion != client.ArtifactSchemaVersion || len(m.Artifacts) != 1 || m.JobID != tc.artifacts {
					t.Fatalf("artifact manifest = %+v", m)
				}
			}
			if tc.backfill != "" {
				bf, err := d.loadBackfill(tc.backfill)
				if err != nil {
					t.Fatalf("load backfill: %v", err)
				}
				if bf.SchemaVersion != client.BackfillSchemaVersion || bf.InputPolicy != "original" {
					t.Fatalf("legacy backfill after migration = schema %d policy %q", bf.SchemaVersion, bf.InputPolicy)
				}
				if bf.State != client.BackfillStatePending || len(bf.Items) != 1 {
					t.Fatalf("backfill record = %+v", bf)
				}
				warnings := 0
				for _, w := range bf.Warnings {
					if strings.Contains(w, "legacy backfill record migrated") {
						warnings++
					}
				}
				if warnings != 1 {
					t.Fatalf("legacy backfill warnings = %v, want one migration warning", bf.Warnings)
				}
			}

			// Trigger ledgers migrate to the explicit version-2 format and
			// legacy .seen sidecars merge into processed entries.
			if tc.release != "v0.3.21" {
				if ledger := d.loadTriggerLedger(tc.pipeline, 0); ledger.Version != 2 || ledger.Accum == 0 {
					t.Fatalf("trigger ledger = %+v", ledger)
				} else {
					found := false
					for _, p := range ledger.Processed {
						if p.CommitID == "c0000000000000001" {
							found = true
						}
					}
					if !found {
						t.Fatalf("trigger ledger did not preserve processed commit: %+v", ledger)
					}
				}
			}
			seenPath := filepath.Join(state, "triggers", "web-0.seen.json")
			if _, err := os.Stat(seenPath); !os.IsNotExist(err) {
				t.Fatalf("legacy trigger .seen sidecar not removed after migration (err=%v)", err)
			}

			if tc.release != "v0.3.9" {
				lastBackup, _, failed := d.healthTrackerSnapshot()
				if lastBackup != "2025-01-01T00:00:00Z" || failed != 0 {
					t.Fatalf("health state = backup %q failed %d", lastBackup, failed)
				}
			}

			if tc.release == "v0.3.9" {
				cm, err := d.store.LoadCommitByID(tc.commitID)
				if err != nil || cm.ID != tc.commitID || !cm.Finished || cm.Repo != "demo" {
					t.Fatalf("load commit = %+v, %v", cm, err)
				}
				tag, err := d.store.GetTag("greeting")
				if err != nil || string(tag) != "v0.3.9-tag-value" {
					t.Fatalf("load tag = %q, %v", tag, err)
				}
				j, err := d.loadTxJournal("tx-v039")
				if err != nil || j == nil || len(j.Ops) != 1 || j.Ops[0].Name != "web" {
					t.Fatalf("load transaction journal = %+v, %v", j, err)
				}
			}
			if tc.release == "v0.3.18" {
				j, err := d.loadTxJournal("tx-v0318")
				if err != nil || j == nil || len(j.Ops) != 1 {
					t.Fatalf("load transaction journal = %+v, %v", j, err)
				}
			}
		})
	}
}

func TestSyntheticLegacyRecordsMigratePreservingFields(t *testing.T) {
	state := t.TempDir()
	// Artifact manifest missing schemaVersion.
	artSrc := filepath.Join(migFixtureRoot, "synthetic", "artifact-manifest-no-schema", "manifest.json")
	artDst := filepath.Join(state, "artifacts", "job-legacy", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(artDst), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(artSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artDst, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Job record with embedded manifest missing schemaVersion.
	jobSrc := filepath.Join(migFixtureRoot, "synthetic", "job-manifest-no-schema", "job.json")
	jobDst := filepath.Join(state, "jobs", "job-legacy", "job.json")
	if err := os.MkdirAll(filepath.Dir(jobDst), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(jobSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobDst, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// Backfill schemaVersion 1 record with sentinel field.
	bfSrc := filepath.Join(migFixtureRoot, "synthetic", "backfill-v1", "bf-synthetic.json")
	bfDst := filepath.Join(state, "backfills", "bf-synthetic.json")
	if err := os.MkdirAll(filepath.Dir(bfDst), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(bfSrc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bfDst, b, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := migrateMetadataAtStartup(state); err != nil {
		t.Fatalf("migrate synthetic state: %v", err)
	}
	checkSentinel := func(rel string) map[string]any {
		t.Helper()
		var obj map[string]any
		migReadJSON(t, filepath.Join(state, filepath.FromSlash(rel)), &obj)
		if obj["syntheticSentinel"] != "preserve-me" {
			t.Fatalf("%s lost syntheticSentinel: %v", rel, obj)
		}
		return obj
	}
	art := checkSentinel("artifacts/job-legacy/manifest.json")
	if art["schemaVersion"] != float64(1) {
		t.Fatalf("artifact schemaVersion = %v", art["schemaVersion"])
	}
	job := checkSentinel("jobs/job-legacy/job.json")
	manifest := job["manifest"].(map[string]any)
	if manifest["schemaVersion"] != float64(1) {
		t.Fatalf("job manifest schemaVersion = %v", manifest["schemaVersion"])
	}
	bf := checkSentinel("backfills/bf-synthetic.json")
	if bf["schemaVersion"] != float64(2) || bf["inputPolicy"] != "original" {
		t.Fatalf("backfill migrated fields = %+v", bf)
	}
	warnings, _ := bf["warnings"].([]any)
	if len(warnings) != 1 {
		t.Fatalf("backfill warnings = %v, want 1", bf["warnings"])
	}

	// The migrated records load through the production loaders.
	d := migNewFixtureDaemon(state)
	if rec, err := d.loadJobRec("job-legacy"); err != nil || rec.Manifest == nil || rec.Manifest.SchemaVersion != 1 {
		t.Fatalf("load migrated job = %+v, %v", rec, err)
	}
	if m, err := d.loadArtifactManifest("job-legacy"); err != nil || m == nil || m.SchemaVersion != 1 {
		t.Fatalf("load migrated artifact manifest = %+v, %v", m, err)
	}
	if bfRec, err := d.loadBackfill("bf-synthetic"); err != nil || bfRec.SchemaVersion != 2 {
		t.Fatalf("load migrated backfill = %+v, %v", bfRec, err)
	}
}

func TestPreviousReleaseBackupFixturesHaveExplicitLimitations(t *testing.T) {
	for _, release := range []string{"v0.3.18", "v0.3.21"} {
		t.Run(release, func(t *testing.T) {
			stateDir := filepath.Join(migFixtureRoot, release, "state")
			files := migStateFiles(t, stateDir)
			manifestPath := filepath.Join(migFixtureRoot, release, "backup", "manifest.json")
			manifestBytes, err := os.ReadFile(manifestPath)
			if err != nil {
				t.Fatal(err)
			}
			var manifest backup.Manifest
			if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
				t.Fatalf("decode manifest fixture: %v", err)
			}
			if manifest.Format != backup.ManifestFormat || manifest.Version != backup.ManifestVersion {
				t.Fatalf("manifest format/version = %q/%d", manifest.Format, manifest.Version)
			}
			if len(manifest.Entries) != len(files) {
				t.Fatalf("manifest entries = %d, state fixture files = %d", len(manifest.Entries), len(files))
			}
			for _, e := range manifest.Entries {
				data, ok := files[e.Path]
				if !ok {
					t.Fatalf("manifest entry %q missing from state fixture", e.Path)
				}
				sum := sha256.Sum256(data)
				if e.Size != int64(len(data)) || e.SHA256 != hex.EncodeToString(sum[:]) {
					t.Fatalf("manifest entry %q size/hash mismatch: %+v vs %d/%x", e.Path, e, len(data), sum)
				}
			}
			archive := migBuildArchive(t, files, manifestBytes)

			// The release's own verifier contract accepts the fixture.
			if _, err := legacyBackupVerify(bytes.NewReader(archive)); err != nil {
				t.Fatalf("legacy verifier rejected its own release fixture: %v", err)
			}
			// Current verification refuses the old manifest explicitly: the
			// current inventory includes newer roots (events, backfills,
			// promotions, metadata), absent from the release's declared inventory.
			err = verifyBackupArchive(bytes.NewReader(archive))
			if err == nil {
				t.Fatal("current verify accepted an old manifest with an incomplete inventory")
			}
			if !strings.Contains(err.Error(), "missing state root") ||
				(!strings.Contains(err.Error(), `"events"`) && !strings.Contains(err.Error(), `"backfills"`) && !strings.Contains(err.Error(), `"promotions"`)) {
				t.Fatalf("current verify error = %v, want missing state root (events, backfills, or promotions)", err)
			}
		})
	}

	t.Run("v0.3.9-unversioned", func(t *testing.T) {
		files := migStateFiles(t, filepath.Join(migFixtureRoot, "v0.3.9", "state"))
		var layout struct {
			Format   string `json:"format"`
			Manifest bool   `json:"manifest"`
		}
		migReadJSON(t, filepath.Join(migFixtureRoot, "v0.3.9", "backup", "layout.json"), &layout)
		if layout.Format != backup.ManifestFormat || layout.Manifest {
			t.Fatalf("v0.3.9 backup layout = %+v", layout)
		}
		archive := migBuildArchive(t, files, nil)
		err := verifyBackupArchive(bytes.NewReader(archive))
		if err == nil || !strings.Contains(err.Error(), "missing manifest.json") {
			t.Fatalf("verify unversioned archive error = %v, want missing manifest.json", err)
		}
		// Restore is manual for the unversioned release: extract then run the
		// current startup migration over the restored state.
		restored := t.TempDir()
		migExtractArchive(t, restored, archive)
		if _, err := migrateMetadataAtStartup(restored); err != nil {
			t.Fatalf("startup migrate restored v0.3.9 archive: %v", err)
		}
		d := migNewFixtureDaemon(restored)
		if rec, err := d.loadJobRec("job-v039"); err != nil || rec.ID != "job-v039" {
			t.Fatalf("restored v0.3.9 job = %+v, %v", rec, err)
		}
	})
}

func TestCurrentBackupPreservesMetadataRegistryAndLegacyVerifier(t *testing.T) {
	state := t.TempDir()
	if _, err := migrateMetadataAtStartup(state); err != nil {
		t.Fatalf("startup migration: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(state, "jobs", "job-backup"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "jobs", "job-backup", "job.json"), []byte(`{"id":"job-backup","pipeline":"web","state":"success","imageDigest":null}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d := migNewFixtureDaemon(state)
	rec := httptest.NewRecorder()
	if err := d.backupH(rec, httptest.NewRequest("GET", "/api/v1/backup", nil)); err != nil {
		t.Fatalf("backup: %v", err)
	}
	archive := rec.Body.Bytes()
	if err := verifyBackupArchive(bytes.NewReader(archive)); err != nil {
		t.Fatalf("current verify: %v", err)
	}
	if _, err := legacyBackupVerify(bytes.NewReader(archive)); err != nil {
		t.Fatalf("legacy v0.3.21 verifier rejected current backup: %v", err)
	}
	files := migArchiveFiles(t, archive)
	if _, ok := files["metadata/versions.json"]; !ok {
		t.Fatalf("current backup missing metadata/versions.json (entries: %v)", migSortedFileNames(files))
	}
	var manifest backup.Manifest
	if err := json.Unmarshal(files[backup.ManifestName], &manifest); err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, root := range manifest.State {
		declared[root] = true
	}
	if !declared["metadata"] {
		t.Fatalf("backup manifest state inventory missing metadata: %v", manifest.State)
	}

	restored := t.TempDir()
	migExtractArchive(t, restored, archive)
	st, err := migrations.Inspect(restored)
	if err != nil || !st.Persisted || !st.Compatible || len(st.Pending) != 0 {
		t.Fatalf("restored registry status = %+v, err %v", st, err)
	}
	again, err := migrateMetadataAtStartup(restored)
	if err != nil || again == nil || !again.NoOp {
		t.Fatalf("restored startup migration = %+v, err %v; want no-op", again, err)
	}
	// A binary whose schema registry is older refuses the restored newer
	// state explicitly instead of running against it.
	older := migrations.NewRegistry()
	older.MustRegister(migrations.Descriptor{
		Family: "backfills", CurrentVersion: 1,
		Migrations: []migrations.Migration{{From: 0, To: 1, Name: "backfills-v1", Apply: func(*migrations.Context) error { return nil }}},
	})
	if _, err := older.Apply(restored, migrations.Options{}); !errors.Is(err, migrations.ErrNewerVersion) {
		t.Fatalf("older binary error = %v, want ErrNewerVersion", err)
	}
}

func migArchiveFiles(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[hdr.Name] = b
	}
}

func migSortedFileNames(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
