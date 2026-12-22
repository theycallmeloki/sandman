package stateinventory

import (
	"fmt"
	"strings"
)

func cell(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "|", "\\|")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

func backupCell(b BackupPolicy) string {
	if b.Included {
		cell := "included (" + string(b.Capture) + ")"
		if len(b.ExcludePaths) > 0 {
			cell += "; omits " + strings.Join(b.ExcludePaths, ", ")
		}
		return cell
	}
	return "excluded: " + b.ExcludedReason
}

func restoreCell(r RestorePolicy) string {
	return string(r.Behavior) + ": " + r.Detail
}

func retentionCell(r RetentionPolicy) string {
	if r.Category != "" {
		return string(r.Mode) + " [" + r.Category + "]: " + r.Description
	}
	return string(r.Mode) + ": " + r.Description
}

func gcCell(g GCPolicy) string {
	if g.Protected {
		return "protected (never collected by GC)"
	}
	return "eligible: " + g.Eligible
}

// Markdown renders the operator state-ownership documentation from the
// registry. The output is deterministic; TestStateOwnershipDocInSync keeps
// docs/operations/state-ownership.md byte-for-byte in sync with it.
func Markdown() string {
	var b strings.Builder
	b.WriteString("# Persistent state ownership and lifecycle\n\n")
	b.WriteString("This document is generated from `internal/stateinventory` (registry schema version ")
	fmt.Fprintf(&b, "%d", RegistrySchemaVersion)
	b.WriteString("). It is the single source of truth for every persistent state location sandman owns: ")
	b.WriteString("authority, backup inclusion, restore behavior, retention, reset, GC protection, required ")
	b.WriteString("consistency checks, diagnostics surfaces, and schema/upgrade contract. The durable ")
	b.WriteString("product guarantees this inventory supports are specified in ")
	b.WriteString("[correctness-invariants.md](../architecture/correctness-invariants.md) and modeled in ")
	b.WriteString("[lifecycle-models.md](../architecture/lifecycle-models.md). Do not edit this ")
	b.WriteString("file by hand; update `internal/stateinventory` and regenerate/verify with:\n\n")
	b.WriteString("```sh\n")
	b.WriteString("UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$'\n")
	b.WriteString("go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$' -count=1\n")
	b.WriteString("```\n\n")
	b.WriteString("Lifecycle code consumes the registry directly: backups build their inventory, captures, ")
	b.WriteString("and exclusions from it; reset honors its wipe/preserve declarations; retention and GC ")
	b.WriteString("resolve their roots and categories from it; storage accounting imports the root names; ")
	b.WriteString("and `TestStateOwnershipRegistryGuard` fails CI when an undeclared state root appears. ")
	b.WriteString("The registry is stateless (no package-level mutable state) and validated at test time.\n\n")

	b.WriteString("## Daemon state directory (`<state>/`)\n\n")
	b.WriteString("Every top-level entry under the daemon state directory must be declared here. ")
	b.WriteString("`Authoritative` state is durable control-plane data; losing it changes observable ")
	b.WriteString("behavior. `Rebuildable` state is derived, cached, or observability data whose loss is ")
	b.WriteString("safe (or recoverable by rebuilding).\n\n")
	b.WriteString("### Ownership and lifecycle\n\n")
	b.WriteString("| Root | Kind | Owner | Authority | Backup | Restore | Retention | Reset | GC | Schema / upgrade |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|\n")
	for _, e := range all() {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %s | %s | v%d: %s |\n",
			e.Name,
			e.Kind,
			cell(e.Owner),
			e.Authority,
			cell(backupCell(e.Backup)),
			cell(restoreCell(e.Restore)),
			cell(retentionCell(e.Retention)),
			e.Reset.Behavior,
			cell(gcCell(e.GC)),
			e.SchemaVersion,
			cell(e.Upgrade),
		)
	}

	b.WriteString("\n### Ownership detail, consistency checks, and diagnostics\n\n")
	b.WriteString("| Root | Description | Required consistency checks | Diagnostics |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, e := range all() {
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n",
			e.Name,
			cell(e.Description),
			cell(strings.Join(e.ConsistencyChecks, "; ")),
			cell(strings.Join(e.Diagnostics, "; ")),
		)
	}

	b.WriteString("\n## Worker-local state (outside the daemon state directory)\n\n")
	b.WriteString("Worker cache state is declared separately because each execution host owns it and it is ")
	b.WriteString("never part of a daemon control-plane backup.\n\n")
	w := WorkerCache()
	b.WriteString("| Location | Kind | Owner | Authority | Backup | Restore | Retention | Reset | GC | Schema / upgrade |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|\n")
	fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %s | %s | v%d: %s |\n",
		w.Name,
		w.Kind,
		cell(w.Owner),
		w.Authority,
		cell(backupCell(w.Backup)),
		cell(restoreCell(w.Restore)),
		cell(retentionCell(w.Retention)),
		w.Reset.Behavior,
		cell(gcCell(w.GC)),
		w.SchemaVersion,
		cell(w.Upgrade),
	)
	b.WriteString("\n")
	fmt.Fprintf(&b, "- **Description:** %s\n", cell(w.Description))
	fmt.Fprintf(&b, "- **Required consistency checks:** %s\n", cell(strings.Join(w.ConsistencyChecks, "; ")))
	fmt.Fprintf(&b, "- **Diagnostics:** %s\n", cell(strings.Join(w.Diagnostics, "; ")))

	b.WriteString("\n## Ignored and temporary paths\n\n")
	b.WriteString("These transient patterns are intentionally outside the lifecycle inventory and are never ")
	b.WriteString("treated as authoritative state:\n\n")
	b.WriteString("| Pattern | Reason |\n")
	b.WriteString("|---|---|\n")
	for _, p := range IgnoredPatterns() {
		fmt.Fprintf(&b, "| `%s` | %s |\n", p.Pattern, cell(p.Reason))
	}

	b.WriteString(`
## Lifecycle wiring and operator expectations

### Backup and restore

- The backup writer (` + "`backup.go`" + ` / ` + "`internal/backup`" + `) captures every root whose Backup
  declaration is ` + "`included`" + `, using the declared capture mode: ` + "`store_locked`" + ` roots are
  captured atomically under the store write lock, ` + "`jobs_filtered`" + ` prunes each
  ` + "`ExcludePaths`" + ` subtree (` + "`jobs/*/secrets`" + `), and ` + "`directory`" + ` roots are walked recursively
  with ` + "`.tmp`" + ` scratch omitted. The manifest ` + "`state`" + ` inventory is the registry's
  included-root list and the manifest ` + "`excluded`" + ` list is derived from the registry.
- Secrets (` + "`secrets`" + `) and per-job secret mounts are explicitly excluded and declared
  ` + "`excluded_secret`" + `; after a restore, recreate them from the operator-controlled secret
  store before running affected pipelines. Operator-managed fleet configuration (` + "`peers`" + `)
  is declared ` + "`excluded_operator_managed`" + ` and restored with ` + "`sandman attach`" + ` if needed.
- Rebuildable excluded roots (` + "`indexes`" + `, ` + "`replay-dedup`" + `, ` + "`registry`" + `) are rebuilt lazily
  after extraction; the daemon does not require them in the archive.
- ` + "`sandman backup verify`" + ` validates the manifest state inventory against the same
  registry-backed root list and never overlays live state. Restore remains the documented
  offline procedure: verify, stop the daemon, extract into the state directory, start,
  then run ` + "`sandman check`" + ` and ` + "`sandman doctor`" + `.

### Reset

- ` + "`POST /api/v1/reset?yes=1`" + ` / ` + "`sandman reset --yes`" + ` honors each declaration's Reset
  behavior: ` + "`wipe`" + ` roots are removed and ` + "`preserve`" + ` roots would remain (currently every
  declared root is ` + "`wipe`" + `). It still refuses corrupted metadata and recreates the internal
  ` + "`spec`" + ` repository.

### Retention and GC

- ` + "`internal/retention`" + ` resolves its roots from the declared constants and its plan
  categories from the declared RetentionPolicy owners: ` + "`jobs`" + ` owns
  ` + "`terminal_jobs_scratch`" + `, ` + "`logs`" + ` owns ` + "`logs`" + `, ` + "`deliveries`" + ` owns
  ` + "`terminal_deliveries`" + `, and ` + "`repos`" + ` owns ` + "`unreferenced_blobs`" + `. Apply only runs categories
  the registry still declares, and GC deletes only inside roots whose GC policy is eligible
  for that mechanism (` + "`repos/.objects`" + ` unreferenced blobs and expired terminal job scratch);
  every other declared root is GC-protected.

### Storage accounting

- ` + "`storage.go`" + ` accounts state using the registry root names and the declared
  ` + "`unreferenced_blobs`" + ` GC owner; any undeclared top-level directory would still be counted
  as metadata, and the CI guard fails before that can ship.

### Consistency checks and diagnostics

- ` + "`sandman check`" + ` / ` + "`POST /api/v1/check`" + ` validates parseable control-plane metadata;
  ` + "`sandman doctor`" + `, health, storage, retention plan, and GC dry-run provide the diagnostics
  surfaces listed per root. Derived checkpoints/indexes rebuild automatically when missing
  or corrupt; authoritative records are never deleted to silence an alert.

### Adding or changing state

1. Declare the root in ` + "`internal/stateinventory`" + ` with every lifecycle field filled in.
2. Wire it into backup/restore/reset/retention/GC as its declarations require.
3. Regenerate this document and run the registry, backup, retention, reset, storage, and
   guard tests. The CI guard rejects undeclared state roots and validates every
   declaration's lifecycle fields.
`)
	return b.String()
}
