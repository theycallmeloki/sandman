package migrations

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	wsmodel "sandman/internal/workspace"
)

// BuiltinRegistry returns a fresh registry describing every persisted
// control-plane metadata family. The families mirror the authoritative state
// inventory in internal/backup; read-compatible families carry an explicit
// baseline migration so their adoption is recorded, while families whose
// legacy records need a record rewrite register ordered version steps.
//
// Feature packages extend the framework by constructing a registry (or
// cloning this one through Register) and registering descriptors before
// applying it; the daemon applies the built-in registry at startup.
func BuiltinRegistry() *Registry {
	r := NewRegistry()

	baseline := func(family, description string) Descriptor {
		return Descriptor{
			Family:         family,
			CurrentVersion: 1,
			Description:    description,
			Migrations: []Migration{{
				From:        0,
				To:          1,
				Name:        family + "-v1-baseline",
				Description: description,
				Reversible:  true,
				Apply:       noOpMigration,
			}},
		}
	}

	r.MustRegister(Descriptor{
		Family:         "artifacts",
		CurrentVersion: 1,
		Description:    "per-job artifact manifests under artifacts/<job>/manifest.json",
		Migrations: []Migration{{
			From:        0,
			To:          1,
			Name:        "artifacts-manifest-schema-v1",
			Description: "materialize schemaVersion=1 on artifact manifests that predate the field; all artifact fields are preserved",
			Reversible:  true,
			Apply:       migrateArtifactsV1,
		}},
	})
	r.MustRegister(baseline("assessments", "immutable per-job revision assessments under assessments/<jobId>.json; records are created only by new terminal settlements and never rewritten"))
	r.MustRegister(baseline("dispositions", "immutable per-output-commit producer dispositions under dispositions/<outputCommit>/<producer>.json; v1 sealed records are created only by settlement/deletion guard and backfill is idempotent"))
	r.MustRegister(baseline("audit", "append-only mutation audit JSONL; format is read-compatible across v0.3.9-v0.3.23"))
	r.MustRegister(Descriptor{
		Family:         "backfills",
		CurrentVersion: 2,
		Description:    "durable backfill manifests under backfills/<id>.json plus bounded plan/progress chunks under backfills/<id>/ (legacy single-record files remain readable)",
		Migrations: []Migration{
			{
				From:        0,
				To:          1,
				Name:        "backfills-record-v1-baseline",
				Description: "legacy schema-version-1 backfill records (v0.3.21) are read-compatible; frozen execution plans are absent and reconstructed at dispatch or fail explicitly",
				Reversible:  true,
				Apply:       noOpMigration,
			},
			{
				From:        1,
				To:          2,
				Name:        "backfills-schema-v2",
				Description: "record schemaVersion=2 and inputPolicy=original for legacy single-record backfill files and add the documented reconstruction warning; item data is preserved; chunked manifests are already schemaVersion 2 and untouched",
				Reversible:  true,
				Apply:       migrateBackfillsV2,
			},
		},
	})
	r.MustRegister(baseline("capacity", "opt-in bounded capacity observability state under capacity/: strict schemaVersion 1 config, append-only history segments, and collector status; advisory only and never admission/placement authority"))
	r.MustRegister(baseline("connectors", "source connector definitions, versions, checkpoints, manifests, and run journals under connectors/; schemaVersion 1"))
	r.MustRegister(baseline("contracts", "versioned dataset contract definitions, immutable versions, selector bindings, and evaluation records under contracts/; schemaVersion 1"))
	r.MustRegister(baseline("dedup", "per-pipeline dedup tables under dedup/; rebuildable skip memory"))
	r.MustRegister(baseline("deliveries", "publication delivery journal under deliveries/; records are read-compatible"))
	r.MustRegister(baseline("events", "durable structured event log under events/; schemaVersion 1 envelope segments, log metadata, and rebuildable dedupe index"))
	r.MustRegister(baseline("health", "daemon durability counters under health/state.json; missing state is normal"))
	r.MustRegister(Descriptor{
		Family:         "identity",
		CurrentVersion: 2,
		Description:    "identity principals/token/provider/invite/link metadata under identity/ and scoped role bindings under workspaces/access.json",
		Migrations: []Migration{{
			From:        0,
			To:          1,
			Name:        "identity-v1",
			Description: "create the identity directories and default empty access-binding state when absent; preserve existing principal, token, and access records, and refuse newer unknown schema versions",
			Reversible:  true,
			Apply:       migrateIdentityV1,
		}, {
			From:        1,
			To:          2,
			Name:        "identity-v2",
			Description: "create identity/providers, identity/invites, and identity/links directories for additive OIDC provider, invitation, and identity-link metadata; preserve existing principal, token, and access records; refuse newer unknown record schema versions",
			Reversible:  true,
			Apply:       migrateIdentityV2,
		}},
	})
	r.MustRegister(Descriptor{
		Family:         "jobs",
		CurrentVersion: 1,
		Description:    "job records under jobs/<id>/job.json, including embedded reproducibility manifests",
		Migrations: []Migration{{
			From:        0,
			To:          1,
			Name:        "jobs-manifest-schema-v1",
			Description: "materialize schemaVersion=1 on embedded job manifests that predate the field; job and manifest fields are preserved",
			Reversible:  true,
			Apply:       migrateJobsV1,
		}},
	})
	r.MustRegister(baseline("journal", "multi-step operation journal under journal/; hints only"))
	r.MustRegister(baseline("logs", "per-job log JSONL under logs/; append-only telemetry"))
	r.MustRegister(baseline("pipelines", "pipeline records and archived versions under pipelines/; v0.3.9+ JSON is read-compatible"))
	r.MustRegister(baseline("indexes", "rebuildable derived projections under indexes/: job index jobs.jsonl (sandman.job.index v1) and reverse provenance index provenance.jsonl (sandman.provenance.index v1, projectionVersion 1, classifierRulesVersion 1); missing, corrupt, or version-mismatched files rebuild deterministically from authoritative records, so no authoritative record rewrite or version bump is required"))
	r.MustRegister(Descriptor{
		Family:         "objectstore",
		CurrentVersion: 1,
		Description:    "opt-in shared object-store config (objectstore/config.json) and resumable local-CAS mirror migration journal (objectstore/migration.json); local CAS under repos/.objects remains authoritative",
		Migrations: []Migration{{
			From:        0,
			To:          1,
			Name:        "objectstore-config-schema-v1",
			Description: "materialize schemaVersion=1 on existing objectstore/config.json records that predate the field, preserving every field and leaving missing config as a disabled no-op; newer unknown schema versions are refused; local CAS is unchanged",
			Reversible:  true,
			Apply:       migrateObjectStoreV1,
		}},
	})
	r.MustRegister(baseline("peers", "static peer list file; whitespace-separated peer lines, operator-managed"))
	r.MustRegister(baseline("recovery", "orphan report/checkpoint under recovery/; rebuildable diagnostics"))
	r.MustRegister(baseline("registry", "rebuildable plain-text peer registry snapshot"))
	r.MustRegister(baseline("replay-dedup", "rebuildable replay dedup cache under replay-dedup/; torn content fails open"))
	r.MustRegister(baseline("replication", "cross-installation replication state under replication/: public installation identity, pinned peers, scoped grants, links, cursors, immutable manifests/revisions/refs/evidence/tombstones, materialization sidecars, and reconciliation journals; schemaVersion 1"))
	r.MustRegister(baseline("secrets", "named secret records under secrets/; values remain opaque and excluded from backups"))
	r.MustRegister(baseline("spout", "spout marker working state under spout/"))
	r.MustRegister(baseline("store", "repository commit/ref/object/tag state under repos/ and tags/; legacy supersede fields are read-converted by internal/store"))
	r.MustRegister(baseline("transactions", "staged transaction operations, finish journals, and deployment outcomes under transactions/"))
	r.MustRegister(Descriptor{
		Family:         "workspaces",
		CurrentVersion: 1,
		Description:    "workspace definitions and the exclusive resource ownership index under workspaces/",
		Migrations: []Migration{{
			From:        0,
			To:          1,
			Name:        "workspaces-v1",
			Description: "create the implicit default/default workspace and ownership index; existing repositories and pipelines are owned by default/default; existing workspace records are preserved",
			Reversible:  true,
			Apply:       migrateWorkspacesV1,
		}},
	})
	r.MustRegister(Descriptor{
		Family:         "triggers",
		CurrentVersion: 2,
		Description:    "size-trigger ledgers and pending deliveries under triggers/",
		Migrations: []Migration{
			{
				From:        0,
				To:          1,
				Name:        "triggers-ledger-v1-baseline",
				Description: "legacy bare-count and versionless trigger ledgers are read-compatible",
				Reversible:  true,
				Apply:       noOpMigration,
			},
			{
				From:        1,
				To:          2,
				Name:        "triggers-ledger-v2",
				Description: "materialize version=2 ledgers, merge legacy .seen.json replay windows into processed entries, and remove migrated sidecars",
				Reversible:  true,
				Apply:       migrateTriggersV2,
			},
		},
	})

	return r
}

func noOpMigration(_ *Context) error { return nil }

// migrateArtifactsV1 adds schemaVersion=1 to artifact manifests that lack it,
// preserving every other raw field. A manifest carrying a newer schema version
// is refused rather than rewritten.
func migrateArtifactsV1(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "artifacts")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("artifacts migration: read %s: %w", root, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name(), "manifest.json")
		rel := filepath.ToSlash(filepath.Join("artifacts", entry.Name(), "manifest.json"))
		obj, err := readJSONObject(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("artifacts migration: %w", err)
		}
		version, present, err := decodeIntField(obj, "schemaVersion")
		if err != nil {
			return fmt.Errorf("artifacts migration: %s: %w", rel, err)
		}
		if present && version > 1 {
			return fmt.Errorf("%w: %s has schemaVersion %d (supported 1)", ErrNewerVersion, rel, version)
		}
		if present && version == 1 {
			continue
		}
		if present && version < 0 {
			return fmt.Errorf("%w: %s has negative schemaVersion %d", ErrCorruptRegistry, rel, version)
		}
		if err := ctx.Checkpoint("before-write:" + rel); err != nil {
			return err
		}
		obj["schemaVersion"] = json.RawMessage("1")
		b, err := encodeJSONObject(obj, false)
		if err != nil {
			return fmt.Errorf("artifacts migration: encode %s: %w", rel, err)
		}
		if err := writeFileAtomic(path, b, 0o644); err != nil {
			return fmt.Errorf("artifacts migration: write %s: %w", rel, err)
		}
		if err := ctx.Checkpoint("after-write:" + rel); err != nil {
			return err
		}
	}
	return nil
}

// migrateJobsV1 normalizes embedded reproducibility manifests whose
// schemaVersion field is absent or zero. Job records without a manifest and
// manifests already at schemaVersion 1 are left byte-for-byte unchanged.
func migrateJobsV1(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "jobs")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("jobs migration: read %s: %w", root, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name(), "job.json")
		rel := filepath.ToSlash(filepath.Join("jobs", entry.Name(), "job.json"))
		obj, err := readJSONObject(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("jobs migration: %w", err)
		}
		rawManifest, ok := obj["manifest"]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(rawManifest)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var manifest map[string]json.RawMessage
		if err := json.Unmarshal(rawManifest, &manifest); err != nil {
			return fmt.Errorf("jobs migration: %s: manifest: %w", rel, err)
		}
		version, present, err := decodeIntField(manifest, "schemaVersion")
		if err != nil {
			return fmt.Errorf("jobs migration: %s: %w", rel, err)
		}
		if present && version > 1 {
			return fmt.Errorf("%w: %s manifest has schemaVersion %d (supported 1)", ErrNewerVersion, rel, version)
		}
		if present && version == 1 {
			continue
		}
		if present && version < 0 {
			return fmt.Errorf("%w: %s manifest has negative schemaVersion %d", ErrCorruptRegistry, rel, version)
		}
		if err := ctx.Checkpoint("before-write:" + rel); err != nil {
			return err
		}
		manifest["schemaVersion"] = json.RawMessage("1")
		encodedManifest, err := json.Marshal(manifest)
		if err != nil {
			return fmt.Errorf("jobs migration: encode %s manifest: %w", rel, err)
		}
		obj["manifest"] = encodedManifest
		b, err := encodeJSONObject(obj, false)
		if err != nil {
			return fmt.Errorf("jobs migration: encode %s: %w", rel, err)
		}
		if err := writeFileAtomic(path, b, 0o644); err != nil {
			return fmt.Errorf("jobs migration: write %s: %w", rel, err)
		}
		if err := ctx.Checkpoint("after-write:" + rel); err != nil {
			return err
		}
	}
	return nil
}

// migrateBackfillsV2 mirrors the loader's legacy record upgrade onto disk:
// schemaVersion becomes 2, inputPolicy defaults to original, and the
// documented reconstruction warning is appended once. Every other raw field
// (including unknown future fields) is preserved. Records already at
// schemaVersion 2 are untouched, so replaying the migration is idempotent.
func migrateBackfillsV2(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "backfills")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("backfills migration: read %s: %w", root, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		rel := filepath.ToSlash(filepath.Join("backfills", entry.Name()))
		obj, err := readJSONObject(path)
		if err != nil {
			return fmt.Errorf("backfills migration: %w", err)
		}
		version, present, err := decodeIntField(obj, "schemaVersion")
		if err != nil {
			return fmt.Errorf("backfills migration: %s: %w", rel, err)
		}
		if !present {
			version = 0
		}
		if version > 2 {
			return fmt.Errorf("%w: %s has schemaVersion %d (supported 2)", ErrNewerVersion, rel, version)
		}
		if version < 0 {
			return fmt.Errorf("%w: %s has negative schemaVersion %d", ErrCorruptRegistry, rel, version)
		}
		if version == 2 {
			continue
		}
		if err := ctx.Checkpoint("before-write:" + rel); err != nil {
			return err
		}
		obj["schemaVersion"] = json.RawMessage("2")

		policy := ""
		if raw, ok := obj["inputPolicy"]; ok {
			if err := json.Unmarshal(raw, &policy); err != nil {
				return fmt.Errorf("backfills migration: %s: inputPolicy: %w", rel, err)
			}
		}
		if policy == "" {
			obj["inputPolicy"] = json.RawMessage(`"original"`)
		}

		var warnings []string
		if raw, ok := obj["warnings"]; ok {
			if err := json.Unmarshal(raw, &warnings); err != nil {
				return fmt.Errorf("backfills migration: %s: warnings: %w", rel, err)
			}
		}
		const warningMarker = "legacy backfill record migrated"
		already := false
		for _, w := range warnings {
			if strings.Contains(w, warningMarker) {
				already = true
				break
			}
		}
		if !already {
			warning := fmt.Sprintf("legacy backfill record migrated from schemaVersion %d to %d: items without frozen execution plans reconstruct complete input bindings under the original policy at dispatch; an item that cannot be reconstructed fails explicitly", version, 2)
			warnings = append(warnings, warning)
		}
		encodedWarnings, err := json.Marshal(warnings)
		if err != nil {
			return fmt.Errorf("backfills migration: encode %s warnings: %w", rel, err)
		}
		obj["warnings"] = encodedWarnings

		b, err := encodeJSONObject(obj, true)
		if err != nil {
			return fmt.Errorf("backfills migration: encode %s: %w", rel, err)
		}
		if err := writeFileAtomic(path, b, 0o644); err != nil {
			return fmt.Errorf("backfills migration: write %s: %w", rel, err)
		}
		if err := ctx.Checkpoint("after-write:" + rel); err != nil {
			return err
		}
	}
	return nil
}

// migrateTriggersV2 materializes the version-2 trigger ledger format (the
// same normalization the authoritative loader performs on a read-modify-write)
// for every legacy ledger: bare accumulated-byte JSON numbers, version-less
// objects, and the legacy .seen.json replay-guard sidecar. Ledger files are
// written atomically before their sidecar is removed; a crash between the two
// leaves the sidecar, and a retry deduplicates processed entries by commit id.
func migrateTriggersV2(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "triggers")
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("triggers migration: read %s: %w", root, err)
	}
	seenNames := map[string]struct{}{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".seen.json") {
			seenNames[name] = struct{}{}
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(root, name)
		rel := filepath.ToSlash(filepath.Join("triggers", name))
		seenPath := filepath.Join(root, strings.TrimSuffix(name, ".json")+".seen.json")
		seenRel := filepath.ToSlash(filepath.Join("triggers", strings.TrimSuffix(name, ".json")+".seen.json"))
		if err := mutateTriggerLedger(ctx, path, rel, seenPath, seenRel); err != nil {
			return err
		}
	}
	// Any replay-guard sidecar without a ledger still represents counted
	// source commits: materialize an empty ledger with those processed entries
	// so the guard is never dropped.
	for name := range seenNames {
		ledgerName := strings.TrimSuffix(name, ".seen.json") + ".json"
		ledgerPath := filepath.Join(root, ledgerName)
		if _, err := os.Stat(ledgerPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("triggers migration: stat %s: %w", ledgerPath, err)
		}
		rel := filepath.ToSlash(filepath.Join("triggers", ledgerName))
		seenRel := filepath.ToSlash(filepath.Join("triggers", name))
		if err := mutateTriggerLedger(ctx, ledgerPath, rel, filepath.Join(root, name), seenRel); err != nil {
			return err
		}
	}
	return nil
}

// mutateTriggerLedger rewrites one legacy ledger (if needed) and removes its
// migrated .seen.json sidecar. It preserves the ledger's semantics: balances,
// debits, and processed entries are deduplicated and carried forward.
func mutateTriggerLedger(ctx *Context, ledgerPath, ledgerRel, seenPath, seenRel string) error {
	type processed struct {
		Delivery string `json:"delivery,omitempty"`
		CommitID string `json:"commitId,omitempty"`
	}
	type ledger struct {
		Version   int         `json:"version,omitempty"`
		Accum     int64       `json:"accum"`
		Debits    []string    `json:"debits,omitempty"`
		Processed []processed `json:"processed,omitempty"`
	}
	var st ledger
	ledgerExists := false
	b, err := os.ReadFile(ledgerPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("triggers migration: read %s: %w", ledgerRel, err)
		}
	} else {
		ledgerExists = true
		var legacyAccum int64
		if uerr := json.Unmarshal(b, &legacyAccum); uerr == nil {
			st.Accum = legacyAccum
		} else {
			var raw map[string]json.RawMessage
			if uerr := json.Unmarshal(b, &raw); uerr != nil {
				return fmt.Errorf("triggers migration: decode %s: %w", ledgerRel, uerr)
			}
			version, present, verr := decodeIntField(raw, "version")
			if verr != nil {
				return fmt.Errorf("triggers migration: %s: %w", ledgerRel, verr)
			}
			if present && version > 2 {
				return fmt.Errorf("%w: %s has ledger version %d (supported 2)", ErrNewerVersion, ledgerRel, version)
			}
			if uerr := json.Unmarshal(b, &st); uerr != nil {
				return fmt.Errorf("triggers migration: decode %s: %w", ledgerRel, uerr)
			}
		}
	}
	var seen []string
	sidecarExists := false
	if sb, serr := os.ReadFile(seenPath); serr == nil {
		sidecarExists = true
		if uerr := json.Unmarshal(sb, &seen); uerr != nil {
			return fmt.Errorf("triggers migration: decode %s: %w", seenRel, uerr)
		}
	} else if !os.IsNotExist(serr) {
		return fmt.Errorf("triggers migration: read %s: %w", seenRel, serr)
	}
	if st.Version >= 2 && !sidecarExists {
		// Already current and no legacy sidecar: leave byte-for-byte intact.
		return nil
	}
	if ledgerExists || sidecarExists {
		if err := ctx.Checkpoint("before-write:" + ledgerRel); err != nil {
			return err
		}
	}
	for _, id := range seen {
		if id == "" {
			continue
		}
		found := false
		for _, p := range st.Processed {
			if p.CommitID == id {
				found = true
				break
			}
		}
		if !found {
			st.Processed = append(st.Processed, processed{CommitID: id})
		}
	}
	// Normalize debits and processed entries exactly as the trigger loader
	// does: drop empties and duplicates while preserving order.
	seenDebits := map[string]bool{}
	keptDebits := st.Debits[:0]
	for _, id := range st.Debits {
		if id == "" || seenDebits[id] {
			continue
		}
		seenDebits[id] = true
		keptDebits = append(keptDebits, id)
	}
	st.Debits = keptDebits
	type processedKey struct{ delivery, commit string }
	seenProc := map[processedKey]bool{}
	keptProc := st.Processed[:0]
	for _, p := range st.Processed {
		if p.Delivery == "" && p.CommitID == "" {
			continue
		}
		key := processedKey{p.Delivery, p.CommitID}
		if seenProc[key] {
			continue
		}
		seenProc[key] = true
		keptProc = append(keptProc, p)
	}
	st.Processed = keptProc
	st.Version = 2
	encoded, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("triggers migration: encode %s: %w", ledgerRel, err)
	}
	if err := writeFileAtomic(ledgerPath, encoded, 0o644); err != nil {
		return fmt.Errorf("triggers migration: write %s: %w", ledgerRel, err)
	}
	if err := ctx.Checkpoint("after-write:" + ledgerRel); err != nil {
		return err
	}
	if sidecarExists {
		if err := ctx.Checkpoint("before-remove:" + seenRel); err != nil {
			return err
		}
		if err := os.Remove(seenPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("triggers migration: remove %s: %w", seenRel, err)
		}
		if err := ctx.Checkpoint("after-remove:" + seenRel); err != nil {
			return err
		}
	}
	return nil
}

// migrateIdentityV1 creates the identity state directories and a default
// access-binding document with no grants. Existing principals, token
// records, and access bindings are preserved; a newer unknown schemaVersion
// is refused rather than downgraded.
func migrateIdentityV1(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "identity")
	for _, dir := range []string{filepath.Join(root, "principals"), filepath.Join(root, "tokens")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("identity migration: create %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("identity migration: chmod %s: %w", dir, err)
		}
	}
	for _, sub := range []string{"principals", "tokens"} {
		dir := filepath.Join(root, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("identity migration: read %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			rel := filepath.ToSlash(filepath.Join("identity", sub, entry.Name()))
			obj, err := readJSONObject(filepath.Join(dir, entry.Name()))
			if err != nil {
				return fmt.Errorf("identity migration: %w", err)
			}
			version, present, err := decodeIntField(obj, "schemaVersion")
			if err != nil {
				return fmt.Errorf("identity migration: %s: %w", rel, err)
			}
			if present && version > 1 {
				return fmt.Errorf("%w: %s has schemaVersion %d (supported 1)", ErrNewerVersion, rel, version)
			}
			if !present {
				if err := ctx.Checkpoint("before-write:" + rel); err != nil {
					return err
				}
				obj["schemaVersion"] = json.RawMessage("1")
				b, err := encodeJSONObject(obj, false)
				if err != nil {
					return fmt.Errorf("identity migration: encode %s: %w", rel, err)
				}
				if err := writeFileAtomic(filepath.Join(dir, entry.Name()), b, 0o600); err != nil {
					return fmt.Errorf("identity migration: write %s: %w", rel, err)
				}
				if err := ctx.Checkpoint("after-write:" + rel); err != nil {
					return err
				}
			}
		}
	}
	accessPath := filepath.Join(ctx.StateDir, "workspaces", "access.json")
	rel := "workspaces/access.json"
	obj, err := readJSONObject(accessPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("identity migration: %w", err)
		}
		if err := ctx.Checkpoint("before-write:" + rel); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(accessPath), 0o700); err != nil {
			return fmt.Errorf("identity migration: create workspaces dir: %w", err)
		}
		body := []byte("{\n  \"schemaVersion\": 1,\n  \"version\": 1,\n  \"bindings\": [],\n  \"instanceBindings\": []\n}\n")
		if err := writeFileAtomic(accessPath, body, 0o600); err != nil {
			return fmt.Errorf("identity migration: write %s: %w", rel, err)
		}
		if err := ctx.Checkpoint("after-write:" + rel); err != nil {
			return err
		}
		return nil
	}
	version, present, err := decodeIntField(obj, "schemaVersion")
	if err != nil {
		return fmt.Errorf("identity migration: %s: %w", rel, err)
	}
	if present && version > 1 {
		return fmt.Errorf("%w: %s has schemaVersion %d (supported 1)", ErrNewerVersion, rel, version)
	}
	if !present {
		if err := ctx.Checkpoint("before-write:" + rel); err != nil {
			return err
		}
		obj["schemaVersion"] = json.RawMessage("1")
		b, err := encodeJSONObject(obj, false)
		if err != nil {
			return fmt.Errorf("identity migration: encode %s: %w", rel, err)
		}
		if err := writeFileAtomic(accessPath, b, 0o600); err != nil {
			return fmt.Errorf("identity migration: write %s: %w", rel, err)
		}
		if err := ctx.Checkpoint("after-write:" + rel); err != nil {
			return err
		}
	}
	return nil
}

// migrateIdentityV2 creates the additive provider, invite, and identity-link
// directories under identity/ and refuses newer unknown record schema
// versions while preserving existing records byte-for-byte.
func migrateIdentityV2(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, "identity")
	for _, sub := range []string{"providers", "invites", "links"} {
		dir := filepath.Join(root, sub)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("identity migration: create %s: %w", dir, err)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("identity migration: chmod %s: %w", dir, err)
		}
	}
	for _, sub := range []string{"principals", "tokens", "providers", "invites", "links"} {
		dir := filepath.Join(root, sub)
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("identity migration: read %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			rel := filepath.ToSlash(filepath.Join("identity", sub, entry.Name()))
			obj, err := readJSONObject(filepath.Join(dir, entry.Name()))
			if err != nil {
				return fmt.Errorf("identity migration: %w", err)
			}
			version, present, err := decodeIntField(obj, "schemaVersion")
			if err != nil {
				return fmt.Errorf("identity migration: %s: %w", rel, err)
			}
			if present && version > 2 {
				return fmt.Errorf("%w: %s has schemaVersion %d (supported 2)", ErrNewerVersion, rel, version)
			}
		}
	}
	return nil
}

// migrateWorkspacesV1 creates the implicit default/default workspace record
// and the exclusive ownership index. Existing workspace definitions and
// ownership entries are preserved; legacy repositories and pipelines are
// recorded under default/default so readers can resolve ownership explicitly.
func migrateWorkspacesV1(ctx *Context) error {
	root := filepath.Join(ctx.StateDir, wsmodel.DirName)
	defaultPath := filepath.Join(root, client.DefaultWorkspaceName+".json")
	if raw, err := os.ReadFile(defaultPath); err == nil {
		var rec struct {
			SchemaVersion int `json:"schemaVersion"`
		}
		if jerr := json.Unmarshal(raw, &rec); jerr != nil {
			return fmt.Errorf("%w: workspaces/default.json: %v", ErrCorruptRegistry, jerr)
		}
		if rec.SchemaVersion > client.WorkspaceSchemaVersion {
			return fmt.Errorf("%w: workspaces/default.json schemaVersion %d (supported %d)",
				ErrNewerVersion, rec.SchemaVersion, client.WorkspaceSchemaVersion)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("workspaces migration: read default workspace: %w", err)
	} else {
		def := wsmodel.Normalize(wsmodel.DefaultDefinition())
		now := nowTimestamp()
		rec := wsmodel.Record{
			SchemaVersion: client.WorkspaceSchemaVersion,
			Version:       1,
			ContentHash:   wsmodel.CanonicalHash(def),
			CreatedAt:     now,
			UpdatedAt:     now,
			Definition:    def,
		}
		body, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return fmt.Errorf("workspaces migration: encode default workspace: %w", err)
		}
		body = append(body, '\n')
		if err := ctx.Checkpoint("before-write:workspaces/default.json"); err != nil {
			return err
		}
		if err := writeFileAtomic(defaultPath, body, 0o600); err != nil {
			return fmt.Errorf("workspaces migration: write default workspace: %w", err)
		}
		if err := ctx.Checkpoint("after-write:workspaces/default.json"); err != nil {
			return err
		}
	}

	ownershipPath := filepath.Join(root, wsmodel.OwnershipFileName)
	if raw, err := os.ReadFile(ownershipPath); err == nil {
		var own struct {
			SchemaVersion int `json:"schemaVersion"`
		}
		if jerr := json.Unmarshal(raw, &own); jerr != nil {
			return fmt.Errorf("%w: workspaces/ownership.json: %v", ErrCorruptRegistry, jerr)
		}
		if own.SchemaVersion > client.WorkspaceSchemaVersion {
			return fmt.Errorf("%w: workspaces/ownership.json schemaVersion %d (supported %d)",
				ErrNewerVersion, own.SchemaVersion, client.WorkspaceSchemaVersion)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("workspaces migration: read ownership index: %w", err)
	}

	owner := client.WorkspaceOwner{
		Workspace:   client.DefaultWorkspaceName,
		Environment: client.DefaultEnvironmentName,
	}
	own := client.WorkspaceOwnership{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Repos:         map[string]client.WorkspaceOwner{},
		Pipelines:     map[string]client.WorkspaceOwner{},
		Deployments:   map[string]client.WorkspaceOwner{},
	}
	if entries, err := os.ReadDir(filepath.Join(ctx.StateDir, "repos")); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || name == "" || name == "." || name == ".." || name == "spec" || strings.HasPrefix(name, ".") {
				continue
			}
			own.Repos[name] = owner
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("workspaces migration: scan repositories: %w", err)
	}
	if entries, err := os.ReadDir(filepath.Join(ctx.StateDir, "pipelines")); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") {
				continue
			}
			own.Pipelines[strings.TrimSuffix(name, ".json")] = owner
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("workspaces migration: scan pipelines: %w", err)
	}
	body, err := json.MarshalIndent(own, "", "  ")
	if err != nil {
		return fmt.Errorf("workspaces migration: encode ownership index: %w", err)
	}
	body = append(body, '\n')
	if err := ctx.Checkpoint("before-write:workspaces/ownership.json"); err != nil {
		return err
	}
	if err := writeFileAtomic(ownershipPath, body, 0o600); err != nil {
		return fmt.Errorf("workspaces migration: write ownership index: %w", err)
	}
	if err := ctx.Checkpoint("after-write:workspaces/ownership.json"); err != nil {
		return err
	}
	return nil
}
