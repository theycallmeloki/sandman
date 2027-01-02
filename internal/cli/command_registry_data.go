package cli

// Authoritative CLI command metadata. Keep this table in sync with the
// command constructors; registry tests fail on missing or stale entries.

var commandRegistryData = withCommandExamples([]CommandMetadata{
	{Path: "sandman", Short: "sandman — versioned data pipelines on machines you own"},
	{Path: "repo", Group: GroupWorkingWithData, Short: "manage repositories"},
	{Path: "repo create", Use: "create <name>", Short: "create a repository"},
	{Path: "repo delete", Use: "delete <name>", Short: "delete a repository and its history"},
	{Path: "repo inspect", Use: "inspect <name>", Short: "show a repository's size and branches"},
	{Path: "repo list", Short: "list repositories"},
	{Path: "commit", Group: GroupWorkingWithData, Short: "manage commits"},
	{Path: "commit delete", Use: "delete <id|repo@branch>", Short: "delete a commit"},
	{Path: "commit diff", Use: "diff <id>", Short: "show an open commit's changes and conflicts against a target branch or head"},
	{Path: "commit finish", Use: "finish <id>", Short: "finish an open commit and advance its branch head"},
	{Path: "commit inspect", Use: "inspect <id|repo@branch>", Short: "show one commit's branch, state, metadata, and producer disposition"},
	{Path: "commit list", Use: "list <repo>[@branch]", Short: "list commits on a repository branch"},
	{Path: "commit rebase", Use: "rebase <id>", Short: "reparent an open commit onto a target branch or head when conflict-free"},
	{Path: "commit recover", Use: "recover <id>", Short: "finish an open commit after a stale-head conflict, rebasing it onto the current head when clean"},
	{Path: "commit start", Use: "start <repo>[@branch]", Short: "start an open commit on a repository branch"},
	{Path: "branch", Group: GroupWorkingWithData, Short: "manage branches"},
	{Path: "branch create", Use: "create <repo> <branch> [head]", Short: "create a branch at the given commit head"},
	{Path: "branch delete", Use: "delete <repo> <branch>", Short: "delete a branch"},
	{Path: "branch inspect", Use: "inspect <repo> <branch>", Short: "show a branch's head commit"},
	{Path: "branch list", Use: "list [repo]", Short: "list branches, optionally for one repository"},
	{Path: "file", Group: GroupWorkingWithData, Short: "manage files"},
	{Path: "file copy", Use: "copy <src@branch:path> <dst@branch:path>", Short: "copy a file between branch paths as a new commit"},
	{Path: "file delete", Use: "delete <repo@branch:path>", Short: "delete a file from a branch path as a new commit"},
	{Path: "file get", Use: "get <repo@branch:path>", Short: "fetch a file to stdout or a local file or directory"},
	{Path: "file inspect", Use: "inspect <repo@branch:path>", Short: "show a file's path and size"},
	{Path: "file list", Use: "list <repo@branch>[:path]", Short: "list files under a repository branch path"},
	{Path: "file put", Use: "put <repo@branch:path> <src|->", Short: "write a local file or stdin to a branch path"},
	{Path: "check", Group: GroupDevelopingPipelines, Short: "consistency check (fsck analog) and recovery health indicators"},
	{Path: "doctor", Group: GroupDevelopingPipelines, Short: "aggregate operational health report (daemons, workers, pipelines, recovery)"},
	{Path: "explain", Group: GroupDevelopingPipelines, Short: "explain why a pipeline, job, commit, worker, or revision is (not) running"},
	{Path: "explain commit", Use: "commit <id>", Short: "explain one commit's branches, changes, deliveries, downstream jobs, and disposition"},
	{Path: "explain job", Use: "job <id>", Short: "explain one job's bindings, attempts, blockers, bounded logs, and disposition", Long: "Explain one job's frozen input bindings, dependencies, attempts, bounded logs, assessment, disposition, terminal recovery summary, and incremental execution explanation. \n\nThe incremental block reports reused versus executed work from durable evidence: cache policy, execution identity, conserved counts with by-reason totals, explicit unavailable/truncated/gap states, transfer-cache availability, and bounded per-datum reason codes with evidence. The human output stays bounded; --json is authoritative and carries every server-returned entry.\n\nFailed and killed jobs add a recovery block (failure category/reason, datum counts, output state and lifecycle/publication, revision-level promotion status and reasons, preserved work, and advisory next actions). The human output and --json expose the same values; --json is authoritative."},
	{Path: "explain pipeline", Use: "pipeline <name>", Short: "explain a pipeline's state, inputs, placement, and queued work"},
	{Path: "explain placement", Use: "placement <job-id>", Short: "explain the persisted placement decision for one job"},
	{Path: "explain revision", Use: "revision <repo@rev>", Short: "explain one dataset revision against its parent across changes, inputs, pipeline, schema, quality, cost, promotion, and downstream", Long: "Explain one dataset revision against its resolved parent (or report an\nexplicit null base when the revision has no parent) using the unified\nrevision comparison document. The revision argument is repo@rev, where rev\nresolves as a commit id, branch head, or tag (a plain repo means its master\nbranch).\n\nThe eight answers, statuses, reasons, evidence targets, gaps, bounds, cost\nassumptions, and optional --destination promotion plan are identical to\n'sandman compare'. Use 'sandman compare <base> <head>' to compare two\nexplicit revisions. --record-path and --record-key add a bounded keyed CSV\nrecord comparison for one explicit file and header column (both required\ntogether; incomplete conditions are reported explicitly). --json emits the\nexact client.RevisionComparison document."},
	{Path: "explain worker", Use: "worker <name>", Short: "explain a worker's heartbeat, capacity, running/queued work, and placement reasons"},
	{Path: "validate", Use: "validate <file>", Group: GroupGettingStarted, Short: "validate a declarative project definition (sandman.yaml)", Long: "Validate a project definition file locally (no daemon required).\nChecks the schema strictly: unknown fields, missing required fields,\nduplicate names, unresolved input/image/resource/secret references,\nmalformed resource/GPU quantities and secret references, and rejects\nliteral secret values. See docs/guides/project-definition.md."},
	{Path: "plan", Use: "plan <file>", Group: GroupGettingStarted, Short: "dry-run plan comparing a project definition with live state", Long: "Compare a declarative project definition (sandman.yaml) with live\ncontrol-plane state without mutating anything. Reports new repositories,\npipeline creates/updates with versions, missing secrets, resource\nrequirements, affected downstream pipelines, and likely reprocessing.\nSee docs/guides/project-definition.md."},
	{Path: "apply", Use: "apply <file>", Group: GroupGettingStarted, Short: "create or update a project's repositories and pipelines atomically", Long: "Validate a declarative project definition (sandman.yaml) and apply it\nto the control plane. Missing repositories and pipeline creates/updates\nare applied atomically in one server-side deployment transaction;\nmissing secrets block apply, concurrent drift is refused, and a definite\nrejection leaves no partial deployment. An ambiguous or lost response\nnever deletes deployed repositories: retry with the same\n--idempotency-key to discover the original deployment result. Rerunning\nagainst unchanged state is a no-op. See docs/guides/project-definition.md."},
	{Path: "storage", Group: GroupOperatingSandman, Short: "account for repositories, dedup savings, scratch, logs, metadata, and capacity"},
	{Path: "retention", Group: GroupOperatingSandman, Short: "plan and apply state retention"},
	{Path: "retention apply", Short: "apply configured retention (requires --yes)"},
	{Path: "retention plan", Short: "preview terminal job scratch, log, delivery, and blob retention"},
	{Path: "gc", Group: GroupOperatingSandman, Short: "inspect a read-only reclaim plan or run garbage collection"},
	{Path: "artifacts", Use: "artifacts <job-id>", Group: GroupDevelopingPipelines, Short: "list a job's captured artifacts with sizes, digests, and availability", Long: "List a job's captured artifacts from its durable manifest.\n\nThe listing shows each artifact's relative path, size, SHA-256 digest,\ncontent type, and whether its content is still stored. Unavailable or\nexpired artifacts stay listed and are marked unavailable, so the manifest\nnever silently shrinks.\n\nListing is bounded by default (--limit 100). Use --offset or --page to\nwalk later pages, or --limit 0 to list every artifact. --json emits the\nmanifest fields plus pagination metadata (total, offset, limit, hasMore,\nnextOffset).", Aliases: []string{"artifact"}},
	{Path: "fetch", Use: "fetch <job-id>:/path --output <path>", Group: GroupDevelopingPipelines, Short: "fetch a captured job artifact securely to a local file", Long: "Fetch one captured artifact from a job's durable artifact store.\n\n  sandman fetch <job-id>:/dir/report.csv --output report.csv\n  sandman fetch <output-commit>:/dir/report.csv --output report.csv\n  sandman fetch <pipeline>:/dir/report.csv --output report.csv\n  sandman fetch <pipeline>@latest:/dir/report.csv --output report.csv\n  sandman fetch pipeline:<pipeline>:/dir/report.csv --output report.csv\n\nThe path after ':' is artifact-relative; one leading '/' is the syntax\nseparator and the remainder is validated as a strict relative path\n(traversal, absolute spellings, empty segments and backslashes are\nrejected). The artifact is streamed to a temporary file in the target's\ndirectory and verified against the manifest's size and SHA-256 digest;\nonly then is it named at --output, so a failed or partial fetch never\nleaves a corrupt target file. An existing target file is refused unless\n--overwrite is given, in which case the verified temp file replaces it\natomically."},
	{Path: "watch", Use: "watch [flags] <directory> <repo@branch:path>", Group: GroupDevelopingPipelines, Short: "publish a local directory's changes to a repo as immutable revisions", Long: "Watch a local source directory and publish its changes to a repository\nas deterministic, immutable commits.\n\nChanges are debounced into batches: a quiet window after the last event\nstarts one commit containing every new, modified, and (with --delete)\nremoved file. Temporary and partial files (*.tmp, *.part, *.incomplete,\neditor locks, and any file with a sibling <name>.incomplete marker) are\nnever published, and every file is read with a stability check and digest\nverification so a half-written file aborts its batch rather than entering\na revision. Symlinks and special files are skipped.\n\nThe watch keeps a durable journal (path, size, mtime, digest, last\npublished commit, and any in-flight commit intent) at\n<directory>/.sandman-watch.json by default, or at --state. Restarting\nresumes from the journal: a commit that finished before a crash is adopted\nwithout republishing, an unfinished one is abandoned and the directory is\nrescanned. Periodic full scans reconcile changes even if no event was\nobserved; events are polled by metadata fingerprint, with content changes\ncaught by reconciliation.\n\n  sandman watch ./data in@master:data\n  sandman watch --delete --ignore '*.log' --ignore secret/ ./data in@master:data\n  sandman watch --once ./data in@master:data\n"},
	{Path: "job", Group: GroupDevelopingPipelines, Short: "manage jobs"},
	{Path: "job compare", Use: "compare <job-a> <job-b>", Short: "compare two jobs' reproducibility manifests and lineage (read-only)"},
	{Path: "job delete", Use: "delete <id>", Short: "delete a job record"},
	{Path: "job inspect", Use: "inspect <id>", Short: "show a job's state, counts, timings, assessment, and disposition", Long: "Show a job's state, reason, counts, timings, output commit, assessment, and disposition. \n\nFailed and killed jobs add a recovery block (failure category/reason, datum counts, output state and lifecycle/publication, revision-level promotion status and reasons, preserved work, and advisory next actions). The human output and --json expose the same values; --json is authoritative."},
	{Path: "job list", Use: "list [pipeline]", Short: "list jobs, optionally filtered by pipeline and state"},
	{Path: "job prune", Short: "delete terminal job scratch (in/out/view/datum/tmp) older than a retention age"},
	{Path: "job replay", Use: "replay <job-id>", Short: "replay a job from its recorded inputs, pipeline version, and image digest", Long: "Replay a terminal job from its recorded immutable inputs, archived pipeline version, and pinned image digest.\n\nHistorical side-effect policy: a replay publishes only to its linked replay-<job-id> output branch; external egress, statistics publication, live dedup reads/writes, downstream propagation, and live pipeline state/health mutations are disabled. Full replay executes every selected datum from the recorded version; --failed-only carries successful datums from the original job's immutable per-datum outputs after validating their recorded execution identity, and rejects wrong-version outputs.\n\nWarning: Sandman isolates the side effects it manages (branches, egress, stats, dedup, downstream, health). User transform commands still run as declared and may write to arbitrary external systems (files, sockets, network services, mounted volumes); Sandman cannot sandbox or observe those transform-owned writes."},
	{Path: "job reproduce", Use: "reproduce <job-id>", Short: "export a versioned, self-contained reproducibility manifest (inspection only)"},
	{Path: "job restart-datum", Use: "restart-datum <job> <datum>", Short: "restart one datum of a job"},
	{Path: "job stop", Use: "stop <id>", Short: "stop a queued or running job"},
	{Path: "datum", Group: GroupDevelopingPipelines, Short: "manage datums"},
	{Path: "datum inspect", Use: "inspect <job> <datum>", Short: "show one datum's state, reason, timings, and incremental explanation", Long: "Show one datum's state, reason, timing, and, when the daemon provides it, the per-datum incremental execution explanation (outcome, reason code, source, input hash, prior/carried evidence, mismatch fields, and evidence targets). --json emits the raw datum record including the incremental object."},
	{Path: "datum list", Use: "list <job>", Short: "list a job's datums"},
	{Path: "datum restart", Use: "restart <job> <datum>", Short: "restart one datum of a job"},
	{Path: "pipeline", Group: GroupDevelopingPipelines, Short: "manage pipelines"},
	{Path: "pipeline create", Use: "create [name]", Short: "create a pipeline from a spec file (-f) or builder flags"},
	{Path: "pipeline delete", Use: "delete <name>", Short: "delete a pipeline (optionally with downstream consumers)"},
	{Path: "pipeline edit", Use: "edit <name>", Short: "edit a pipeline's normalized spec in $EDITOR and update it"},
	{Path: "pipeline extract", Use: "extract <name>", Short: "print a normalized pipeline spec for create or update"},
	{Path: "pipeline inspect", Use: "inspect <name>", Short: "show a pipeline's state, version, and reason"},
	{Path: "pipeline list", Short: "list pipelines with state and version"},
	{Path: "pipeline run", Use: "run <name>", Short: "trigger a pipeline run and optionally wait for the job"},
	{Path: "pipeline run-cron", Use: "run-cron <name>", Short: "trigger a pipeline's cron schedule immediately"},
	{Path: "pipeline start", Use: "start <name>", Short: "start a stopped pipeline"},
	{Path: "pipeline stop", Use: "stop <name>", Short: "stop a pipeline"},
	{Path: "pipeline update", Use: "update [name]", Short: "update a pipeline from a spec file (-f) or builder flags"},
	{Path: "flush", Group: GroupDevelopingPipelines, Short: "wait for a commit's downstream jobs"},
	{Path: "flush commit", Use: "commit <repo@branch>", Short: "wait for the downstream jobs triggered by a branch head commit"},
	{Path: "secret", Group: GroupWorkingWithData, Short: "manage secrets"},
	{Path: "secret create", Use: "create <name> [<json|->]", Short: "create a secret from a JSON object file or stdin"},
	{Path: "secret delete", Use: "delete <name>", Short: "delete a secret"},
	{Path: "secret inspect", Use: "inspect <name>", Short: "show secret metadata: name, type, and creation time"},
	{Path: "secret list", Short: "list secret names and types"},
	{Path: "tag", Group: GroupWorkingWithData, Short: "manage tags"},
	{Path: "tag delete", Use: "delete <name>", Short: "delete a tag"},
	{Path: "tag get", Use: "get <name>", Short: "write a tag's bytes to stdout"},
	{Path: "tag list", Short: "list tag names and target refs"},
	{Path: "tag put", Use: "put <name> <src|->", Short: "create or replace a tag from a local file or stdin"},
	{Path: "logs", Use: "logs [pipeline-or-job]", Group: GroupDevelopingPipelines, Short: "job and pipeline logs"},
	{Path: "transaction", Group: GroupWorkingWithData, Short: "manage transactions"},
	{Path: "transaction delete", Use: "delete <id>", Short: "delete a transaction"},
	{Path: "transaction finish", Use: "finish <id>", Short: "commit a transaction's staged operations"},
	{Path: "transaction inspect", Use: "inspect <id>", Short: "show a transaction's staged operations"},
	{Path: "transaction list", Short: "list transactions"},
	{Path: "transaction resume", Use: "resume <id>", Short: "make a transaction active for subsequent pipeline creates and updates"},
	{Path: "transaction start", Short: "start a transaction and print its id"},
	{Path: "transaction stop", Short: "clear the active transaction"},
	{Path: "backup", Use: "backup [dest]", Group: GroupOperatingSandman, Short: "snapshot the full control-plane state to a tar.gz"},
	{Path: "backup restore-drill", Use: "restore-drill <archive>", Short: "verify a backup and test-restore it into an isolated directory", Long: "Verify a backup archive (manifest, state inventory, checksums), extract it\ninto an isolated directory (never the live state directory), and validate\ncritical restored records (metadata/versions, job records, backup config/state).\nThe default extraction directory is a temporary directory removed after the\ndrill unless --keep is set; an explicit --target must not exist or must be\nempty and is preserved. Live daemon state is never read or modified."},
	{Path: "backup verify", Use: "verify <archive>", Short: "verify a backup archive's manifest and checksums without restoring"},
	{Path: "backup-schedule", Group: GroupOperatingSandman, Short: "configure, inspect, and run automated scheduled backups"},
	{Path: "backup-schedule run-now", Short: "run a verified backup immediately and report the result"},
	{Path: "backup-schedule set", Short: "validate and save the scheduled backup configuration"},
	{Path: "backup-schedule status", Short: "show schedule config, durable run state, artifacts, and failure alert"},
	{Path: "capabilities", Group: GroupOperatingSandman, Short: "show daemon version, protocol range, and negotiated capabilities"},
	{Path: "federation", Group: GroupOperatingSandman, Short: "inspect the opt-in federated execution prototype status", Availability: AvailabilityExperimental},
	{Path: "federation status", Short: "show federation prototype opt-in state, limits, non-goals, and security boundaries"},
	{Path: "quotas", Group: GroupOperatingSandman, Short: "inspect and configure fleet/project/pipeline resource quotas"},
	{Path: "quotas set", Use: "set --file <config.json>", Short: "validate and save quota configuration from a JSON file (or - for stdin)"},
	{Path: "quotas status", Short: "show quota config, active accounting, waiting jobs, and diagnostics"},
	{Path: "notifications", Group: GroupOperatingSandman, Short: "inspect, configure, and test durable notification integrations"},
	{Path: "notifications set", Use: "set --file <config.json>", Short: "validate and save notification configuration from a JSON file (or - for stdin)"},
	{Path: "notifications status", Short: "show notification config and durable delivery state"},
	{Path: "notifications test", Short: "enqueue a test event through the configured integrations"},
	{Path: "events", Group: GroupOperatingSandman, Short: "read/replay durable events, tail SSE, and manage subscriptions"},
	{Path: "events deliveries", Use: "deliveries <subscription-id>", Short: "show bounded delivery history for a subscription"},
	{Path: "events list", Short: "read one bounded page of durable events by cursor"},
	{Path: "events log", Short: "show durable event log identity, retention, and delivery counts"},
	{Path: "events retry-delivery", Use: "retry-delivery <subscription-id> <event-id>", Short: "reset a dead event delivery for bounded manual retry"},
	{Path: "events subscription", Short: "create, inspect, acknowledge, replay-reset, and delete event subscriptions"},
	{Path: "events subscription ack", Use: "ack <id> --cursor <cursor>", Short: "advance a pull subscription's acknowledged cursor"},
	{Path: "events subscription create", Use: "create --file <subscription.json>", Short: "create an event subscription from a JSON document (or - for stdin)"},
	{Path: "events subscription delete", Use: "delete <id>", Short: "delete an event subscription"},
	{Path: "events subscription list", Short: "list event subscriptions"},
	{Path: "events subscription replay-reset", Use: "replay-reset <id>", Short: "audited explicit replay reset of a subscription cursor"},
	{Path: "events subscription show", Use: "show <id>", Short: "inspect one event subscription"},
	{Path: "events tail", Short: "stream events live over SSE (resume with --cursor or --from)"},
	{Path: "events types", Short: "show the registered event type catalog"},
	{Path: "connector", Group: GroupWorkingWithData, Short: "validate and manage source connector definitions, secret bindings, and sync runs"},
	{Path: "connector create", Use: "create <file>", Short: "validate and create a connector from a YAML/JSON declaration"},
	{Path: "connector delete", Use: "delete <name>", Short: "delete a connector definition and its state (produced commits remain)"},
	{Path: "connector inspect", Use: "inspect <name>", Short: "show a connector definition and immutable version metadata"},
	{Path: "connector list", Short: "list connector definitions"},
	{Path: "connector pause", Use: "pause <name>", Short: "pause scheduled and manual connector admissions"},
	{Path: "connector reset-checkpoint", Use: "reset-checkpoint <name> --confirm", Short: "clear a connector checkpoint and manifest references (requires --confirm; no active run)"},
	{Path: "connector resume", Use: "resume <name>", Short: "resume a paused connector"},
	{Path: "connector run", Use: "run <name>", Short: "accept and execute a manual connector sync run"},
	{Path: "connector runs", Use: "runs <name>", Short: "list durable connector sync runs (newest first)"},
	{Path: "connector status", Use: "status <name>", Short: "show redacted connector state, checkpoint summary, run history pointers, and secret resolution outcomes"},
	{Path: "connector update", Use: "update <name> <file>", Short: "validate and update a connector, archiving a new immutable version"},
	{Path: "connector validate", Use: "validate <file>", Short: "validate a connector declaration locally (strict schema; no daemon required)"},
	{Path: "contract", Group: GroupWorkingWithData, Short: "validate, apply, inspect, bind, and check versioned dataset contracts"},
	{Path: "contract apply", Short: "validate and apply a dataset contract (immutable version assignment)", Aliases: []string{"create"}},
	{Path: "contract bind", Short: "create or replace an exclusive dataset selector binding"},
	{Path: "contract bindings", Short: "list dataset selector bindings"},
	{Path: "contract check", Use: "check <repo@ref>", Short: "evaluate a dataset contract or active binding against an immutable revision"},
	{Path: "contract drift", Use: "drift <repo@ref>", Short: "alias for `contract check` emitting the drift-focused report"},
	{Path: "contract inspect", Use: "inspect <name>[@version]", Short: "inspect a contract's current or immutable version record"},
	{Path: "contract list", Short: "list current versions of dataset contracts"},
	{Path: "contract status", Use: "status <name>", Short: "show a contract's versions, dataset bindings, pipeline associations, and recent evaluations"},
	{Path: "contract unbind", Use: "unbind <id>", Short: "delete a dataset selector binding"},
	{Path: "contract validate", Short: "validate a dataset contract locally (strict schema; no daemon required)"},
	{Path: "workspace", Group: GroupWorkingWithData, Short: "manage workspaces, environments, and resource ownership"},
	{Path: "workspace adopt", Use: "adopt <workspace>", Short: "move existing repository/pipeline/deployment ownership to a workspace environment"},
	{Path: "workspace apply", Use: "apply [<file>]", Short: "validate and apply a workspace definition idempotently"},
	{Path: "workspace delete", Use: "delete <name>", Short: "delete an empty explicit workspace (the default workspace is protected)"},
	{Path: "workspace health", Use: "health <workspace> <environment>", Short: "show derived read-only health for one workspace environment"},
	{Path: "workspace list", Short: "list workspaces and their owned resources"},
	{Path: "workspace migrate-contexts", Use: "migrate-contexts [<sandman.yaml>]", Short: "generate .sandman/workspace.yaml bindings from .sandman/contexts.yaml"},
	{Path: "workspace owner", Use: "owner <kind> <name>", Short: "resolve the owning workspace/environment of a repository, pipeline, or deployment"},
	{Path: "workspace plan", Use: "plan [<file>]", Short: "show how applying a workspace definition would change control-plane state"},
	{Path: "workspace show", Use: "show <name>", Short: "show one workspace definition, environments, and ownership"},
	{Path: "workspace status", Use: "status [<name>]", Short: "summarize workspace ownership and environment health scope"},
	{Path: "workspace validate", Use: "validate [<file>]", Short: "validate a workspace definition offline"},
	{Path: "replication", Group: GroupReleasingData, Short: "pull, inspect, and materialize cross-installation dataset replicas"},
	{Path: "replication grant", Short: "manage source-side scoped read-only peer grants"},
	{Path: "replication grant create", Short: "create a scoped source grant from JSON (token resolved from a source secret)"},
	{Path: "replication grant delete", Use: "delete <grantId>", Short: "revoke and delete a source-side grant"},
	{Path: "replication grant list", Short: "list source-side grants (public metadata only)"},
	{Path: "replication import", Short: "inspect materialization provenance sidecars"},
	{Path: "replication import get", Use: "get <importId>", Short: "inspect one materialization provenance sidecar"},
	{Path: "replication link", Short: "manage destination pull links, sync, refs, and materialization"},
	{Path: "replication link create", Short: "create a destination pull link from JSON"},
	{Path: "replication link disable", Use: "disable <linkId>", Short: "disable a destination pull link"},
	{Path: "replication link enable", Use: "enable <linkId>", Short: "enable a destination pull link"},
	{Path: "replication link inspect", Use: "inspect <linkId>", Short: "inspect one destination pull link"},
	{Path: "replication link list", Short: "list destination pull links"},
	{Path: "replication link materialize", Use: "materialize <linkId>", Short: "explicitly materialize a verified replica revision as a new local commit"},
	{Path: "replication link reset-ref", Use: "reset-ref <linkId>", Short: "explicitly CAS-reset a replica ref to a verified revision"},
	{Path: "replication link status", Use: "status <linkId>", Short: "show cursor, divergence, tombstone, and storage state for a link"},
	{Path: "replication link sync", Use: "sync <linkId>", Short: "trigger one bounded destination-initiated pull sync"},
	{Path: "replication peer", Short: "enroll, inspect, and revoke pinned source peers"},
	{Path: "replication peer enroll", Short: "enroll a source peer from a pinned peer JSON file (out of band)"},
	{Path: "replication peer inspect", Use: "inspect <peerId>", Short: "inspect one enrolled peer and its pinned keys"},
	{Path: "replication peer list", Short: "list enrolled source peers"},
	{Path: "replication peer revoke", Use: "revoke <peerId>", Short: "revoke a pinned source peer and its keys"},
	{Path: "replication revision", Short: "inspect origin-qualified replica revisions"},
	{Path: "replication revision get", Use: "get <replica:origin/repo@commit>", Short: "inspect one origin-qualified replica revision"},
	{Path: "replication revision list", Use: "list <origin> <repo>", Short: "list replica revisions for an origin repository"},
	{Path: "replication status", Short: "show local installation id, peers, links, grants, replica counts"},
	{Path: "replication tombstone", Short: "create and list signed replica retirement tombstones"},
	{Path: "replication tombstone create", Short: "create a signed source-side tombstone for a repo/ref/commit/tag"},
	{Path: "replication tombstone list", Short: "list local source- and destination-side tombstones"},
	{Path: "shutdown-status", Group: GroupOperatingSandman, Short: "show daemon graceful-shutdown state, policy, and in-flight jobs"},
	{Path: "disk-pressure", Group: GroupOperatingSandman, Short: "inspect, configure, and trigger safe disk-pressure reclaim"},
	{Path: "disk-pressure reclaim", Short: "trigger safe retention/GC reclaim and show resulting disk-pressure status"},
	{Path: "disk-pressure set", Use: "set --file <config.json>", Short: "validate and save disk-pressure thresholds/reclaim config from JSON (or - for stdin)"},
	{Path: "disk-pressure status", Short: "show disk-pressure state, thresholds, storage, alerts, and reclaim history"},
	{Path: "capacity", Group: GroupOperatingSandman, Short: "capacity-planning reports, bounded history, configuration, and manual sampling"},
	{Path: "capacity config", Short: "show the effective capacity history/forecast/scheduling config"},
	{Path: "capacity history", Short: "query bounded stored capacity history samples"},
	{Path: "capacity report", Short: "generate the deterministic capacity-planning report"},
	{Path: "capacity sample", Short: "capture one manual capacity history sample (requires history.enabled=true)"},
	{Path: "capacity set", Short: "validate and atomically replace the full capacity config from a JSON file ('-' for stdin)"},
	{Path: "object-store", Group: GroupOperatingSandman, Short: "inspect, configure, migrate, verify, and roll back the opt-in shared object-store mirror", Availability: AvailabilityExperimental},
	{Path: "object-store config", Short: "show the effective object-store configuration"},
	{Path: "object-store migrate", Short: "copy/resume existing local CAS objects into the configured shared mirror"},
	{Path: "object-store rollback", Short: "mark the derived mirror migration rolled back and optionally prune stale derived keys"},
	{Path: "object-store set", Use: "set --file <config.json>", Short: "validate and save the opt-in object-store config from JSON (or - for stdin)"},
	{Path: "object-store status", Short: "show effective object-store config and resumable migration journal status"},
	{Path: "object-store verify", Short: "verify mirror objects against authoritative local CAS digests and exact sizes"},
	{Path: "usage", Group: GroupOperatingSandman, Short: "report measured resource usage totals by pipeline and job", Long: "Report persisted job usage attribution totals, per-pipeline rows, and\nper-job rows from GET /api/v1/usage.\n\n--since accepts an RFC3339 timestamp or a Go duration relative to the\ndaemon's current time (for example 24h or 2026-12-19T00:00:00Z). The report\nincludes terminal jobs only and, with --since, terminal jobs whose finished\ntimestamp is at or after the effective window start. --pipeline filters by\nan exact pipeline name.\n\nLegacy terminal jobs without a persisted usage document are reported as\nexplicit missing-usage gaps, never as zero measured usage. Labels distinguish\nmeasured values from derived allocation values and explicit unknowns: CPU is\nmeasured or unknown, GPU is allocated_wall (derived from the persisted GPU\nrequest and measured execution window, not kernel utilization),\nnot_requested, or unknown, energy is unknown, and rate is configured or\nunconfigured. Energy and cost/rate estimation are out of scope for this\nusage report; use 'sandman cost estimate' or 'sandman cost compare' for\ncost estimates derived from measured usage and recorded assumptions."},
	{Path: "cost", Group: GroupOperatingSandman, Short: "estimate and compare job or backfill costs from measured usage and configurable assumptions"},
	{Path: "cost compare", Use: "compare <left-target> <right-target>", Short: "compare costs of two jobs or backfills under one set of assumptions", Long: "Compare two targets using the same measured-usage-derived cost estimate\nand the same configurable assumptions.\n\nTargets use the form job:<id> or backfill:<id>. The comparison reports\nright-minus-left component deltas and marks a delta unavailable when either\nside's estimate component is unavailable instead of treating unknown cost as\nzero."},
	{Path: "cost estimate", Short: "estimate a job or backfill cost from measured usage and recorded assumptions", Long: "Estimate the cost of one job or backfill from its persisted measured\nusage documents and configurable electricity/hardware/storage assumptions.\n\nPass exactly one of --job <id> or --backfill <id>. Estimates are derived\nvalues: the report keeps measured usage (from terminal job usage documents)\nseparate from the cost estimate, records the effective assumptions, and\nlists which assumption fields used documented reference defaults. Missing\nusage or unmeasured CPU/GPU inputs make the affected components explicitly\nunavailable rather than zero."},
	{Path: "reset", Group: GroupOperatingSandman, Short: "destroy every repo and pipeline (state to zero)"},
	{Path: "backfill", Group: GroupDevelopingPipelines, Short: "plan, execute, inspect, and cancel historical revision backfills"},
	{Path: "backfill cancel", Use: "cancel <backfill-id>", Short: "gracefully cancel a backfill (stop new dispatch; report running jobs)"},
	{Path: "backfill execute", Use: "execute [repo]", Short: "accept and execute a durable historical revision backfill", Long: "Accept a backfill request as a durable control-plane record and execute\nits planned jobs with bounded concurrency. Each job is pinned to the\nselected revision's immutable commit and publishes to the destination\nbranch in its pipeline's output repository; source branches and normal\npipeline output branches are never modified."},
	{Path: "backfill plan", Use: "plan [repo]", Short: "dry-run backfill plan with affected pipelines and estimated jobs", Long: "Plan a historical revision backfill without creating jobs or changing\nbranches. Selects inclusive from/to ranges on one or more branches,\noptionally restricts to revisions with failed jobs, and previews\ndirectly affected pipelines plus downstream propagation impact.\nExecution is `sandman backfill execute`; see docs/guides/backfill.md."},
	{Path: "backfill status", Use: "status <backfill-id>", Short: "show durable backfill progress and item states"},
	{Path: "dispositions", Group: GroupOperatingSandman, Short: "operate durable producer disposition records"},
	{Path: "dispositions backfill", Short: "backfill immutable producer dispositions for historical managed output commits", Long: "Derive immutable schema-version-1 producer dispositions for historical\nmanaged output commits from surviving job, commit, assessment, quality, and\nlifecycle evidence in bounded, resumable passes.\n\nExisting valid dispositions are verified and never rewritten; newer schema\nversions and corrupt records are refused and reported; manual/unmanaged\ncommits are never given fabricated producer records; unknown evidence is\nrecorded as an explicit fail-closed unknown disposition. Runs are opt-in and\noff the daemon startup path; --all loops bounded passes until done.\n\nSee docs/operations/migrations.md."},
	{Path: "compare", Use: "compare <base> <head>", Group: GroupWorkingWithData, Short: "compare two dataset revisions across changes, inputs, pipeline, schema, quality, cost, promotion, and downstream", Long: "Compare two dataset revisions in one deterministic, read-only review over\nthe resolved (base, head) pair. Each argument is repo@rev, where rev resolves\nas a commit id, branch head, or tag (a plain repo means its master branch);\nboth revisions must share a repository.\n\nThe report answers eight questions in fixed order: changes, inputs,\npipeline identity, schema deltas, quality/contract deltas, cost differences,\npromotion suitability, and downstream impact. Every answer carries an explicit\nstatus, structured reasons, pinned evidence targets, gaps, and truncation and\ncompleteness flags; missing evidence is never reported as unchanged, passed,\nor zero cost.\n\n--destination evaluates an optional same-repo promotion destination plan\nseparately from revision-level production eligibility. --jobs-limit,\n--max-files, --max-rows, and --max-bytes bound server work (0 uses the server\ndefault); cost-assumption flags apply one shared assumption set to both sides.\n--record-path and --record-key add a bounded keyed CSV record comparison for\none explicit file and header column (both required together; incomplete\nconditions are reported explicitly). --json emits the exact\nclient.RevisionComparison document. Use diff, lineage, impact, explain\ncommit, and promote plan as drill-down views."},
	{Path: "diff", Use: "diff <repo@v1> <repo@v2>", Group: GroupWorkingWithData, Short: "compare two dataset revisions (added/modified/deleted paths, sizes, hashes)", Long: "Compare two dataset revisions and show added, modified, and deleted\npaths with old/new sizes and content hashes. Each argument is repo@rev,\nwhere rev resolves as a commit id, branch head, or tag (a plain repo means\nits master branch). Rename detection is not inferred: a rename appears\ndeterministically as a deleted path plus an added path.\n\nChanges are sorted by path and paginated (default --limit 200, capped at\n1000 by the server). Use --offset to walk later pages; JSON output carries\ntotal, limit, offset, hasMore, and nextOffset.\n\nOptional --record-path and --record-key request an additive bounded keyed CSV\nrecord comparison for one explicit file path and header column; both are\nrequired together. Small rows/bytes/columns are bounded (0 uses the server\ndefault; caps apply), duplicate/missing keys and truncation are reported as\nexplicit incomplete reasons, and keys/additions/removals/changes are sorted\ndeterministically. This is a single-file record comparison, not a query or\nanalytics engine."},
	{Path: "lineage", Use: "lineage <repo@rev>", Group: GroupWorkingWithData, Short: "trace a dataset revision back through jobs, workers, inputs, and manifests", Long: "Trace an output dataset revision back through its producing job, pipeline\nversion, execution worker, input bindings/commits/files/hashes, and\nimmutable reproducibility manifest, breadth-first across multi-stage\nchains. Output is deterministic (root commit first, then depth and commit\norder). Missing provenance evidence is reported explicitly in the gaps\narray (missing_producer_job, missing_manifest, missing_worker,\nmissing_input_bindings, missing_input_commit, missing_files,\ncommit_not_finished, lineage_truncated); complete is true only when no gap\nexists and the traversal was not truncated. File lists are bounded by\n--files-limit."},
	{Path: "investigate", Use: "investigate <repo@rev>", Group: GroupWorkingWithData, Short: "show the read-only nine-stage dataset investigation journey for a revision", Long: "Show the bounded, read-only dataset investigation journey for one\nresolved revision: nine fixed stages (dataset, revision, job, inputs,\npipeline, quality, comparison, promotion, recovery_rollback) with closed\nstatuses (blocked, unknown, not_applicable, attention, ok), counts,\nstructured reasons, explicit gaps, read-only evidence targets, and console\nnavigation links. Nothing is mutated and missing evidence is never reported\nas ok.\n\nThe revision argument is repo@rev (a plain repo means its master branch).\nUse --base for an explicit same-repository comparison base, --destination\nto select the promotion destination, and --job/--pipeline to focus related\nwork. Every stage lists its gaps and truncation; the top-level complete flag\nis true only when no stage reported a gap or truncation. Bounds follow the\njourney API defaults and caps; 0 selects the server default. Default human\noutput prints the structured summary, reproducible identity, and one compact\nline per stage; --detail adds full stage details and the copyable incident\nsummary, and --incident prints only that summary."},
	{Path: "impact", Use: "impact <repo@rev>", Group: GroupWorkingWithData, Short: "report downstream pipelines, branches, and jobs affected by a dataset revision", Long: "Report every pipeline affected by a dataset revision: direct consumers of\nthe resolved repo@branch, then transitive downstream consumers through\neach affected pipeline's output repository and output branch. Matched\ninput bindings come from the stored pipeline specs. Stopped pipelines are\nincluded with stopped=true, and downstream pipelines whose path passes\nthrough a stopped or failed/crashed upstream report it in blockedBy.\nExisting affected jobs are those in flight (queued/running) or already\nconsuming the resolved revision commit; each pipeline's job listing is\nbounded by --jobs-limit."},
	{Path: "trace", Use: "trace <repo>@<revision>:<path>", Group: GroupWorkingWithData, Short: "trace one dataset file to its datum, job, inputs, worker, logs, and earlier versions", Long: "Resolve one output path at a dataset revision to its producing datum,\njob, exact input files/hashes, pipeline spec/version, execution worker,\nbounded logs, and earlier same-repository versions of the path.\n\nThe reference is <repo>@<revision>:<path>, where revision resolves as a\ncommit id, branch head, or tag and path is relative to the revision tree.\nWhen several datum results contributed to the path, all contributors are\nlisted in datumCandidates (sorted by datum id), the lowest datum id is\nselected deterministically, and ambiguous=true. Missing evidence is never\nfabricated: gaps carry explicit codes such as missing_artifact,\nartifact_mismatch, logs_expired, missing_manifest, missing_revision,\nmissing_producer_job, missing_input_commit, missing_worker,\nmissing_input_bindings, logs_unavailable, and trace_truncated."},
	{Path: "promote", Group: GroupReleasingData, Short: "preview, apply, and roll back dataset branch promotions"},
	{Path: "promote apply", Use: "apply <source> --to <destination> --expect-head <commit>", Short: "atomically promote a revision onto a destination branch with an audit manifest", Long: "Apply a guarded, idempotent promotion: the destination branch moves from\nthe exact expected head to the existing finished source revision in the same\nrepository (atomic compare-and-swap), records an immutable audit manifest,\nand journals downstream delivery exactly once through the existing durable\ndelivery path. Stale heads, changed source/plan pins, failed required\nvalidation, and missing evidence are refused before mutation. A no-op\n(source already the destination head) writes no ref and triggers nothing.\n\nA random 32-hex idempotency key is generated when --idempotency-key is\nomitted and is reported in the result and failure envelopes; retry an\nambiguous/lost response with the same key to reconcile. --expect-head is\nrequired and must match the reviewed plan's expectedDestinationHead."},
	{Path: "promote approval", Short: "request, inspect, decide, cancel, or revoke promotion approvals"},
	{Path: "promote approval approve", Use: "approve <approval-id>", Short: "approve one active approval stage as the authenticated approver"},
	{Path: "promote approval cancel", Use: "cancel <approval-id>", Short: "cancel a pending or approved request as requester or policy owner"},
	{Path: "promote approval list", Short: "list durable approval requests (newest first)"},
	{Path: "promote approval reject", Use: "reject <approval-id>", Short: "reject one active approval stage as the authenticated approver"},
	{Path: "promote approval request", Use: "request [source]", Short: "create a durable approval request bound to the exact plan snapshot"},
	{Path: "promote approval revoke", Use: "revoke <approval-id>", Short: "revoke a pending or approved request as a policy owner"},
	{Path: "promote approval show", Use: "show <approval-id|idempotency-key>", Short: "inspect a durable approval request and its stage decisions"},
	{Path: "promote inspect", Use: "inspect <promotion-id>", Short: "inspect a persisted promotion audit manifest"},
	{Path: "promote list", Short: "list persisted promotion audit manifests (newest first)"},
	{Path: "promote plan", Use: "plan <source> --to <destination>", Short: "show a deterministic, read-only promotion plan and impact preview", Long: "Compute a read-only promotion plan: source/destination revisions, file-level\ndiff and size deltas, pipeline provenance, recorded validation outcomes,\naffected downstream pipelines, expected destination head, rollback revision,\nand the delivery preview. Planning never moves a branch, creates a delivery,\nspawns a job, or writes a promotion audit record.\n\nSource refs are <repo>@<branch>, <repo>@<16-hex-commit>, or a bare\n<16-hex-commit>. Destination is <repo>@<branch> or a bare branch in the\nsource repository. Tags resolve after branches using <repo>@<tag> then\n<tag>. Path suffixes (:path) are rejected. Validation policy defaults to\nrequire; advisory records an explicit override warning for failed or\nunavailable validation evidence."},
	{Path: "promote rollback", Use: "rollback <destination>", Short: "restore a destination branch to its recorded prior revision without downstream replay", Long: "Restore the destination branch (canonical <repo>@<branch>) to the prior\nrevision recorded by the active completed promotion using the same guarded\ncompare-and-swap, validation policy, idempotent audit record, and lost-response\nreconciliation as promote apply. --promotion selects an explicit promotion id,\nwhich must be the latest completed operation for the destination; omit it to\nselect the active promotion. A second rollback is refused until a new promotion\nis applied.\n\nRollback never creates, promotes, or consumes a downstream delivery and never\nreplays history. --dry-run computes the deterministic, read-only rollback plan.\nApply requires --expect-head matching the plan's expectedDestinationHead; a\nrandom 32-hex idempotency key is generated when omitted and reported in results\nand failure envelopes."},
	{Path: "host", Group: GroupOperatingSandman, Short: "inspect, drain, and undrain execution hosts"},
	{Path: "host drain", Use: "drain <name>", Short: "stop new placement on a host and let in-flight jobs finish (or follow the timeout policy)"},
	{Path: "host status", Short: "show host drain, in-flight lease, and queue state"},
	{Path: "host undrain", Use: "undrain <name>", Short: "return a drained host to placement service"},
	{Path: "access", Group: GroupOperatingSandman, Short: "inspect principals and manage scoped role bindings"},
	{Path: "access grant", Short: "grant a scoped role binding"},
	{Path: "access list", Short: "list instance or workspace role bindings"},
	{Path: "access revoke", Short: "revoke a role binding by id"},
	{Path: "access whoami", Short: "show the authenticated principal and effective roles"},
	{Path: "service-account", Group: GroupOperatingSandman, Short: "manage service account principals"},
	{Path: "service-account create", Use: "create <name>", Short: "create a service account principal"},
	{Path: "service-account disable", Use: "disable <id>", Short: "disable a service account and revoke all its tokens"},
	{Path: "service-account list", Short: "list service accounts"},
	{Path: "service-account show", Use: "show <id>", Short: "show one service account (metadata only)"},
	{Path: "token", Group: GroupOperatingSandman, Short: "manage service account API tokens"},
	{Path: "token create", Use: "create <service-account-id>", Short: "create a service token (plaintext returned once)"},
	{Path: "token list", Use: "list <service-account-id>", Short: "list service token metadata (no secrets or hashes)"},
	{Path: "token revoke", Use: "revoke <service-account-id> <token-id>", Short: "revoke a service token immediately"},
	{Path: "token rotate", Use: "rotate <service-account-id> <token-id>", Short: "rotate a service token (plaintext returned once; old token revoked unless overlap is set)"},
	{Path: "user", Group: GroupOperatingSandman, Short: "manage local operator principals"},
	{Path: "user create", Use: "create <name>", Short: "create a local operator principal with a password"},
	{Path: "user delete", Use: "delete <id>", Short: "tombstone-delete a principal, remove bindings, and revoke credentials"},
	{Path: "user disable", Use: "disable <id>", Short: "disable a principal and revoke its sessions and tokens"},
	{Path: "user enable", Use: "enable <id>", Short: "enable a disabled principal"},
	{Path: "user identities", Use: "identities <id>", Short: "list verified OIDC identity links for a principal"},
	{Path: "user list", Short: "list principals visible to the caller"},
	{Path: "user password", Use: "password <id>", Short: "rotate a local operator password and revoke its sessions"},
	{Path: "user restore", Use: "restore <id>", Short: "restore a suspended (or explicitly deleted) principal"},
	{Path: "user suspend", Use: "suspend <id>", Short: "suspend a principal, revoking its sessions and tokens"},
	{Path: "user unlink", Use: "unlink <id> <link-id>", Short: "unlink and tombstone a verified OIDC identity link"},
	{Path: "session", Group: GroupOperatingSandman, Short: "manage ephemeral local sessions"},
	{Path: "session create", Short: "create an ephemeral local session for the authenticated principal"},
	{Path: "session list", Short: "list session metadata for the caller (instance admins may filter by principal)"},
	{Path: "session logout", Short: "revoke all local sessions for the authenticated principal"},
	{Path: "session revoke", Use: "revoke <session-id>", Short: "revoke a local session"},
	{Path: "session rotate", Use: "rotate <session-id>", Short: "rotate a session secret (old credential is invalidated immediately)"},
	{Path: "invite", Group: GroupOperatingSandman, Short: "manage one-time invitations"},
	{Path: "invite create", Short: "create a one-time invite (secret returned once)"},
	{Path: "invite list", Short: "list invite metadata (no secrets or hashes)"},
	{Path: "invite redeem", Use: "redeem <invite-id>", Short: "redeem a local invitation and set the new account password"},
	{Path: "invite revoke", Use: "revoke <invite-id>", Short: "revoke an invitation immediately"},
	{Path: "provider", Group: GroupOperatingSandman, Short: "manage non-secret OIDC provider configuration"},
	{Path: "provider create", Short: "create a provider from a JSON configuration file (secret-ref only)"},
	{Path: "provider delete", Use: "delete <id>", Short: "delete a provider, revoke its sessions, and tombstone its links"},
	{Path: "provider disable", Use: "disable <id>", Short: "disable a provider and revoke its sessions"},
	{Path: "provider enable", Use: "enable <id>", Short: "enable a disabled provider"},
	{Path: "provider list", Short: "list non-secret provider configuration"},
	{Path: "provider show", Use: "show <id>", Short: "show one provider (metadata only)"},
	{Path: "provider update", Use: "update <id>", Short: "replace provider configuration from a JSON file"},
	{Path: "get", Use: "get [flags] <repo[@branch][:path]>", Group: GroupWorkingWithData, Short: "fetch files from a repo (stdout, or -o to a file or directory)", Long: "Fetch a file from a commit, cp/less-style. Without -o the content\ngoes to stdout (pipe it anywhere); with -o it lands in a file or — for\na directory or a glob — a whole tree:\n\n  sandman get in@master:data.csv                    stdout\n  sandman get in@master:data.csv -o data.csv        to a file\n  sandman get in@master:dataset -o out/             a whole directory\n  sandman get in@master:data/*.csv -o out/          a glob of files\n  sandman get in@master -o snap/                    the whole repo\n\nA directory destination (trailing slash) keeps the file's base name;\na tree download strips the requested prefix from each path."},
	{Path: "get file", Use: "file <repo@branch:path>", Short: "fetch a file from a commit (same as `get` without -o)"},
	{Path: "put", Use: "put [flags] <src>... <repo[@branch][:path]>", Group: GroupWorkingWithData, Short: "upload local files to a repo (cp-like; directories upload recursively)", Long: "Upload local files into a repository, cp-style: sources first,\ndestination last.\n\n  sandman put data.csv in@master:data.csv         single file\n  sandman put - data.json < data.json            stdin\n  sandman put dataset/ in@master:dataset         a whole tree\n  sandman put a.csv b.csv in@master:data/        files into data/\n  sandman put f.csv <commit-id>:f.csv            write into an open commit\n\nA branch destination starts one commit holding every file of the\ntransfer and finishes it (the branch head advances); a commit-id\ndestination writes into that open commit without finishing — the\nexplicit commit flow. A plain put replaces content at each destination\npath (cp semantics); --append grows accumulated content instead."},
	{Path: "patch", Use: "patch [flags] [dir]", Group: GroupWorkingWithData, Short: "deliver a git checkout's edits as a delta to a git-input repo", Long: "Deliver the edits a git checkout holds as a delta: the changed and\nadded paths' content plus the deleted paths are POSTed to the control\nplane's git delta receiver, where the pipeline whose git input binds the\ncheckout's remote URL and the tracked branch commits the edit as one new\nrevision and re-triggers. The checkout itself is never modified — nothing\nis staged, committed, or pushed.\n\nThe base defaults to the checkout's HEAD (uncommitted-edits mode, the\nagent loop: constant base, every delta applies); edits committed locally\nneed --base <the revision they fork from> (e.g. HEAD^) so the delta\nmatches what the mapped repository already holds. Content travels as\nUTF-8 text (the git-input wire format; binary file edits are out of\nscope for deltas).\n\n  sandman patch                      # deliver worktree edits vs HEAD\n  sandman patch ~/w/sandman --base HEAD~1\n  sandman patch --url https://github.com/you/repo.git\n"},
	{Path: "delta", Use: "delta [payload.json|-]", Group: GroupWorkingWithData, Short: "submit a git delta and print its delivery report", Long: "Submit one edit to a git-input mapped repository and print the\nreceiver's report as JSON ({applied, reason, head}). The payload is the\ndelta wire contract — {\"url\",\"branch\",\"revision\",\"base\",\"files\",\n\"deleted\",\"private\"} — read from the named file, or from stdin when the\nargument is \"-\" (the shape programmatic callers like RepoDelta already\nbuild). Unlike \"patch\", this does not diff a checkout: it forwards the\nexact files map you supply. Exit is 0 either way: applied=false is\nreported in JSON (reason names the refusal), not as a process failure.\n"},
	{Path: "ls", Use: "ls [repo[@branch][:path]]", Group: GroupWorkingWithData, Short: "list repos, or files in a repo (default: all repos)"},
	{Path: "cat", Use: "cat <repo@branch:path>...", Group: GroupWorkingWithData, Short: "fetch files to stdout (get without -o)"},
	{Path: "ps", Use: "ps [pipeline]", Group: GroupDevelopingPipelines, Short: "list jobs (alias for `job list`)"},
	{Path: "status", Use: "status [project]", Group: GroupGettingStarted, Short: "one-glance view: daemon, hosts, pipelines, jobs; or project status"},
	{Path: "dag", Group: GroupDevelopingPipelines, Short: "show the pipeline/repo DAG (summary, JSON, or DOT)"},
	{Path: "context", Group: GroupGettingStarted, Short: "validate and evaluate evidence-bound context packs", Long: "Context packs describe what a class of subject means, what evidence is\nrequired, and what would settle each gap. Evaluation is deterministic and\noffline; see docs/guides/context-packs.md."},
	{Path: "context claims", Short: "list and verify evidence-bound pack claims"},
	{Path: "context claims list", Short: "list a pack's claim verification states"},
	{Path: "context claims verify", Short: "verify claim bindings against the pack's current bytes", Long: "Verify every claim's stored status, evaluator contract, definition hashes,\nand file evidence. Exits non-zero when any claim is not current."},
	{Path: "context coverage", Short: "evaluate a subject record against a pack"},
	{Path: "context diff", Short: "report pack-change impact against a baseline revision or pack directory", Long: "Compare the current pack (--pack) with a baseline pack and report affected\nrequirements, relations, and terms; subjects whose coverage or requirement\nstatuses change; and claims added, removed, or whose verification state or\nreasons change (unchanged stale/revoked claims are not reported).\n--against accepts a baseline pack directory or a git revision of the\nrepository containing the pack directory. The comparison uses the same\nevaluator as `context coverage`, is deterministic and offline, and never\ncontacts the daemon."},
	{Path: "context import", Use: "import", Short: "convert Ossie ontology and mapping documents into pack vocabulary", Long: "Convert local Apache Ossie ontology and mapping documents into context/v1\nterms and relations. The import is deterministic, offline, and read-only: it\nprints the converted vocabulary and source hashes, never executes expressions,\nand never fetches referenced documents. See docs/guides/context-packs.md."},
	{Path: "context list", Short: "list a pack's terms, relations and requirements"},
	{Path: "context resolve", Short: "resolve task-scoped decisions, fixes, conventions and gaps from a pack", Long: "Resolve task-scoped context from a pack: keyword matches and named subject\nseeds, relation traversal up to two hops, and the decisions, fixes,\nconventions, source references, and named gaps reachable from them.\nDeterministic and offline; no embeddings or model calls."},
	{Path: "context trace", Short: "show one claim's evidence and definition trace"},
	{Path: "context validate", Short: "validate a context pack"},
	{Path: "init", Use: "init [template] [directory]", Group: GroupGettingStarted, Short: "scaffold a deterministic local project from a template", Long: "Create a project directory from one of six offline templates:\n  python-etl, document-ocr, embeddings, model-evaluation, image-processing, repository-analysis\nInit writes sandman.yaml, README.md, .gitignore, deterministic sample data\nunder data/, .sandman/contexts.yaml, and .sandman/template.json. It never\ncontacts a daemon or the network. Rerunning the same template is idempotent;\nmodified managed files conflict unless --force is set, and seeded files are\nnever overwritten. See docs/reference/templates.md."},
	{Path: "dev", Use: "dev [sandman.yaml]", Group: GroupGettingStarted, Short: "run a project in an isolated local dev environment", Long: "Start an isolated control plane and worker under .sandman/dev, apply the\nproject, bootstrap template sample data, execute the primary pipeline, and\n(without --once) watch sandman.yaml and sample data for safe reloads.\nDev binds loopback only, disables mDNS, strips host SANDMAN_* state/auth from\nchild processes, and leaves host-global state untouched. See\ndocs/reference/local-dev.md."},
	{Path: "version", Group: GroupGettingStarted, Short: "print the binary and daemon versions"},
	{Path: "daemon", Group: GroupOperatingSandman, Short: "run the Sandman daemon control plane, serving the API and coordinating jobs", DisableFlagParsing: true, RootOnly: true},
	{Path: "worker", Group: GroupOperatingSandman, Short: "run a Sandman worker execution host that registers with the control plane and executes placed work", DisableFlagParsing: true, RootOnly: true},
	{Path: "run", Group: GroupOperatingSandman, Short: "stream an ad-hoc job to a node or worker (ssh-like)", DisableFlagParsing: true, RootOnly: true},
	{Path: "nodes", Group: GroupOperatingSandman, Short: "list the fleet via the control plane, mDNS browse, or static registry files", DisableFlagParsing: true, RootOnly: true},
	{Path: "stats", Group: GroupOperatingSandman, Short: "poll every fleet node and emit resource stats as JSONL", DisableFlagParsing: true, RootOnly: true},
	{Path: "dashboard", Group: GroupOperatingSandman, Short: "show a live terminal dashboard of nodes, containers, CPU, and memory", DisableFlagParsing: true, RootOnly: true},
	{Path: "attach", Group: GroupOperatingSandman, Short: "remember a static peer name and address for non-mDNS networks", DisableFlagParsing: true, RootOnly: true},
	{Path: "detach", Group: GroupOperatingSandman, Short: "forget a remembered static peer", DisableFlagParsing: true, RootOnly: true},
	{Path: "update", Group: GroupOperatingSandman, Short: "check GitHub releases and install the latest build over the current binary", DisableFlagParsing: true, RootOnly: true},
	{Path: "completion", Use: "completion bash|zsh|fish", Group: GroupOperatingSandman, Short: "generate shell completion"},
	{Path: "help", Group: GroupOperatingSandman, Short: "Help about any command"},
})

// commandExampleData holds representative, accurate usage examples for
// high-use commands and command groups, keyed by canonical registry path.
// The metadata table above remains the single source for names, synopses,
// flags documentation, and availability; examples are merged into its
// CommandMetadata.Example field so Cobra help and legacy --help render the
// same text.
var commandExampleData = map[string]string{
	// Getting started.
	"init": `  sandman init python-etl demo
  sandman init document-ocr ./ocr --name ocr-demo --non-interactive`,
	"validate": `  sandman validate sandman.yaml
  sandman validate sandman.yaml --json`,
	"plan": `  sandman plan sandman.yaml --context prod
  sandman plan sandman.yaml --context prod --json`,
	"apply": `  sandman apply sandman.yaml --context prod
  sandman apply sandman.yaml --context prod --idempotency-key <key>`,
	"dev": `  sandman dev --once
  sandman dev --once --clean sandman.yaml`,
	"status": `  sandman status
  sandman status sandman.yaml --json`,
	"context": `  sandman context validate --pack ./context
  sandman context resolve --pack ./context --query "retry backoff"
  sandman context claims verify --pack ./context --json`,

	// Developing pipelines.
	"pipeline": `  sandman pipeline list
  sandman pipeline run build --wait
  sandman pipeline create build --image alpine --sh 'cp $in/* $OUT/' --input in@master`,
	"pipeline list": `  sandman pipeline list
  sandman pipeline list --json`,
	"pipeline run": `  sandman pipeline run build
  sandman pipeline run build --wait`,
	"pipeline create": `  sandman pipeline create build --image alpine --sh 'cp $in/* $OUT/' --input in@master
  sandman pipeline create -f pipeline.json`,
	"pipeline stop":  `  sandman pipeline stop build`,
	"pipeline start": `  sandman pipeline start build`,
	"job": `  sandman job list
  sandman job inspect <job-id>
  sandman job replay <job-id> --failed-only`,
	"job list": `  sandman job list
  sandman job list build --state running
  sandman job list --state queued --json`,
	"job inspect": `  sandman job inspect <job-id>
  sandman job inspect <job-id> --json`,
	"job replay": `  sandman job replay <job-id>
  sandman job replay <job-id> --failed-only --json`,
	"job reproduce": `  sandman job reproduce <job-id>
  sandman job reproduce <job-id> --export manifest.json`,
	"job compare": `  sandman job compare <job-a> <job-b>
  sandman job compare <job-a> <job-b> --json`,
	"job prune": `  sandman job prune --older-than 168h --dry-run
  sandman job prune --older-than 168h`,
	"job stop": `  sandman job stop <job-id>`,
	"ps": `  sandman ps
  sandman ps build --state running`,
	"logs": `  sandman logs build
  sandman logs --job <job-id> --follow
  sandman logs build --since 15m`,
	"datum": `  sandman datum list <job-id>
  sandman datum inspect <job-id> <datum>`,
	"datum list": `  sandman datum list <job-id>
  sandman datum list <job-id> --json`,
	"datum inspect": `  sandman datum inspect <job-id> <datum>
  sandman datum inspect <job-id> <datum> --json`,
	"datum restart": `  sandman datum restart <job-id> <datum>`,
	"flush":         `  sandman flush commit in@master`,
	"check": `  sandman check
  sandman check --deep --json`,
	"doctor": `  sandman doctor
  sandman doctor --fail-on-critical --json`,
	"explain": `  sandman explain pipeline build
  sandman explain job <job-id> --json
  sandman explain revision data@master --json`,
	"explain revision": `  sandman explain revision data@master
  sandman explain revision data@master --json`,
	"explain pipeline": `  sandman explain pipeline build
  sandman explain pipeline build --json`,
	"explain job": `  sandman explain job <job-id>
  sandman explain job <job-id> --json`,
	"explain commit": `  sandman explain commit <commit-id>
  sandman explain commit <commit-id> --json`,
	"explain worker": `  sandman explain worker <name>
  sandman explain worker <name> --json`,
	"artifacts": `  sandman artifacts <job-id>
  sandman artifacts <job-id> --limit 0 --json`,
	"fetch": `  sandman fetch <job-id>:/dir/report.csv --output report.csv
  sandman fetch <pipeline>@latest:/dir/report.csv --output report.csv --overwrite`,
	"watch": `  sandman watch ./data in@master:data
  sandman watch --delete --ignore '*.log' --once ./data in@master:data`,
	"dag": `  sandman dag
  sandman dag --pipeline build --format dot`,
	"backfill": `  sandman backfill plan data --branch master --failed-only
  sandman backfill execute data --branch master --max-concurrency 2`,
	"backfill plan": `  sandman backfill plan data --branch master --failed-only
  sandman backfill plan data --branch master --from <commit> --to <commit> --json`,
	"backfill execute": `  sandman backfill execute data --branch master --from <commit> --to <commit>
  sandman backfill execute data --max-concurrency 2 --failure-policy stop`,
	"backfill status": `  sandman backfill status <backfill-id>
  sandman backfill status <backfill-id> --json`,
	"backfill cancel": `  sandman backfill cancel <backfill-id>`,

	// Working with data.
	"repo": `  sandman repo list
  sandman repo create in
  sandman repo inspect in`,
	"repo list": `  sandman repo list
  sandman repo list --json`,
	"repo create": `  sandman repo create in`,
	"commit": `  sandman commit start in@master
  sandman commit list in@master
  sandman commit inspect <commit-id>`,
	"commit start":   `  sandman commit start in@master`,
	"commit finish":  `  sandman commit finish <commit-id>`,
	"commit list":    `  sandman commit list in@master --json`,
	"commit inspect": `  sandman commit inspect <commit-id>`,
	"branch": `  sandman branch list in
  sandman branch create in release`,
	"branch create": `  sandman branch create in release`,
	"branch list":   `  sandman branch list in`,
	"file": `  sandman file put in@master:data.csv data.csv
  sandman file get in@master:data.csv -o data.csv`,
	"file get": `  sandman file get in@master:data.csv -o data.csv`,
	"file put": `  sandman file put in@master:data.csv data.csv`,
	"get": `  sandman get in@master:data.csv -o data.csv
  sandman get in@master:dataset -o out/`,
	"put": `  sandman put data.csv in@master:data.csv
  sandman put dataset/ in@master:dataset`,
	"ls": `  sandman ls
  sandman ls in@master:data`,
	"cat": `  sandman cat in@master:data.csv`,
	"patch": `  sandman patch
  sandman patch ~/work/repo --base HEAD~1`,
	"delta": `  sandman delta payload.json`,
	"secret": `  sandman secret list
  sandman secret create api-key secrets.json`,
	"secret create": `  sandman secret create api-key secrets.json`,
	"tag": `  sandman tag put release-1 ./release.txt
  sandman tag list`,
	"tag put": `  sandman tag put release-1 ./release.txt`,
	"transaction": `  sandman transaction start
  sandman transaction finish <transaction-id>`,
	"connector": `  sandman connector validate connectors/events.yaml
  sandman connector create connectors/events.yaml
  sandman connector run events --wait`,
	"connector validate": `  sandman connector validate connectors/events.yaml
  sandman connector validate connectors/events.yaml --json`,
	"connector create":  `  sandman connector create connectors/events.yaml`,
	"connector update":  `  sandman connector update events connectors/events.yaml`,
	"connector list":    `  sandman connector list --json`,
	"connector inspect": `  sandman connector inspect events`,
	"connector status": `  sandman connector status events
  sandman connector status events --json`,
	"connector run": `  sandman connector run events
  sandman connector run events --wait --timeout 5m --json`,
	"connector runs":             `  sandman connector runs events --limit 10 --json`,
	"connector pause":            `  sandman connector pause events`,
	"connector resume":           `  sandman connector resume events`,
	"connector reset-checkpoint": `  sandman connector reset-checkpoint events --confirm`,
	"contract": `  sandman contract validate -f orders.json
  sandman contract apply -f orders.json
  sandman contract check orders@master --json`,
	"contract validate": `  sandman contract validate -f orders.json`,
	"contract apply":    `  sandman contract apply -f orders.json`,
	"contract bind":     `  sandman contract bind --contract orders --repo orders --path '/*.csv'`,
	"contract check":    `  sandman contract check orders@master --json`,
	"contract status":   `  sandman contract status orders`,
	"workspace": `  sandman workspace validate workspace.yaml
  sandman workspace plan workspace.yaml
  sandman workspace apply workspace.yaml`,
	"workspace validate": `  sandman workspace validate workspace.yaml
  sandman workspace validate workspace.yaml --json`,
	"workspace plan":  `  sandman workspace plan workspace.yaml`,
	"workspace apply": `  sandman workspace apply workspace.yaml`,
	"workspace status": `  sandman workspace status
  sandman workspace status --json`,
	"compare": `  sandman compare data@v1 data@master
  sandman compare data@v1 data@master --destination data@prod --json`,
	"diff": `  sandman diff data@v1 data@master
  sandman diff data@v1 data@master --limit 50 --json`,
	"lineage": `  sandman lineage data@master
  sandman lineage data@master --json`,
	"impact": `  sandman impact data@master
  sandman impact data@master --json`,
	"investigate": `  sandman investigate data@master
  sandman investigate data@candidate --base data@master --destination data@prod --json`,
	"trace": `  sandman trace data@master:reports/summary.csv
  sandman trace data@master:reports/summary.csv --json`,

	// Releasing data.
	"promote": `  sandman promote plan data@staging --to data@prod
  sandman promote apply data@staging --to data@prod --expect-head <commit>
  sandman promote rollback data@prod --dry-run`,
	"promote plan": `  sandman promote plan data@staging --to data@prod
  sandman promote plan data@staging --to data@prod --json`,
	"promote apply": `  sandman promote apply data@staging --to data@prod --expect-head <commit>
  sandman promote apply data@staging --to data@prod --expect-head <commit> --expect-plan <plan-hash>`,
	"promote rollback": `  sandman promote rollback data@prod --dry-run
  sandman promote rollback data@prod --expect-head <commit>
  sandman promote rollback data@prod --expect-head <commit> --downstream recompute`,
	"promote inspect": `  sandman promote inspect <promotion-id>`,
	"promote list": `  sandman promote list
  sandman promote list --json`,
	"promote approval": `  sandman promote approval request data@staging --to data@prod --expect-head <commit>
  sandman promote approval approve <approval-id>`,
	"promote approval request": `  sandman promote approval request data@staging --to data@prod --expect-head <commit>`,
	"promote approval approve": `  sandman promote approval approve <approval-id> --reason "reviewed"`,
	"replication": `  sandman replication status --json
  sandman replication peer enroll -f peer.json
  sandman replication link sync <linkId>`,
	"replication status": `  sandman replication status
  sandman replication status --json`,
	"replication peer enroll": `  sandman replication peer enroll -f peer.json`,
	"replication link sync":   `  sandman replication link sync <linkId> --json`,

	// Operating Sandman.
	"daemon": `  sandman daemon
  sandman daemon -bind 127.0.0.1 -port 4242 -state /var/lib/sandman`,
	"worker": `  sandman worker -control http://127.0.0.1:4242 -label gpu
  sandman worker -control http://127.0.0.1:4242 -advertise 10.0.0.9:4250`,
	"nodes": `  sandman nodes
  sandman nodes --local --json`,
	"run": `  sandman run node-1 -- alpine sh -c 'echo hello'
  sandman run --worker w1 --env GREETING=hello -- python:3.12-slim python -V`,
	"stats":     `  sandman stats`,
	"dashboard": `  sandman dashboard`,
	"attach":    `  sandman attach wan-node 10.0.0.9:4242`,
	"detach":    `  sandman detach wan-node`,
	"update":    `  sandman update --check`,
	"backup": `  sandman backup sandman-backup.tar.gz
  sandman backup verify sandman-backup.tar.gz
  sandman backup restore-drill sandman-backup.tar.gz --deep --json`,
	"backup verify": `  sandman backup verify sandman-backup.tar.gz`,
	"backup restore-drill": `  sandman backup restore-drill sandman-backup.tar.gz
  sandman backup restore-drill sandman-backup.tar.gz --target /var/tmp/restore-check --deep --json`,
	"backup-schedule": `  sandman backup-schedule status
  sandman backup-schedule set --enabled --interval 24h --retention-count 7
  sandman backup-schedule run-now --json`,
	"backup-schedule status":  `  sandman backup-schedule status --json`,
	"backup-schedule set":     `  sandman backup-schedule set --enabled --interval 24h --retention-count 7 --retention-age 720h --json`,
	"backup-schedule run-now": `  sandman backup-schedule run-now --json`,
	"host": `  sandman host status
  sandman host drain node-1 --timeout 30s --wait
  sandman host undrain node-1`,
	"host status": `  sandman host status
  sandman host status --json`,
	"host drain":   `  sandman host drain node-1 --timeout 30s --wait`,
	"host undrain": `  sandman host undrain node-1`,
	"storage": `  sandman storage
  sandman storage --json`,
	"retention": `  sandman retention plan
  sandman retention apply --yes`,
	"retention plan":  `  sandman retention plan --json`,
	"retention apply": `  sandman retention apply --yes`,
	"gc": `  sandman gc --dry-run
  sandman gc --yes`,
	"usage": `  sandman usage
  sandman usage --since 24h --pipeline build --json`,
	"cost": `  sandman cost estimate --job <job-id>
  sandman cost compare job:<job-a> job:<job-b>`,
	"cost estimate": `  sandman cost estimate --job <job-id>
  sandman cost estimate --backfill <backfill-id> --json`,
	"cost compare":    `  sandman cost compare job:<job-a> job:<job-b> --json`,
	"capabilities":    `  sandman capabilities --json`,
	"shutdown-status": `  sandman shutdown-status`,
	"disk-pressure": `  sandman disk-pressure status
  sandman disk-pressure reclaim`,
	"disk-pressure status":  `  sandman disk-pressure status --json`,
	"disk-pressure reclaim": `  sandman disk-pressure reclaim`,
	"events": `  sandman events list --limit 20
  sandman events tail --from head
  sandman events log --json`,
	"events list": `  sandman events list --limit 20 --json`,
	"events tail": `  sandman events tail --from head`,
	"dispositions": `  sandman dispositions backfill --limit 100 --dry-run
  sandman dispositions backfill --all --json`,
	"dispositions backfill": `  sandman dispositions backfill --limit 100 --dry-run
  sandman dispositions backfill --all --json`,
	"access": `  sandman access whoami
  sandman access list`,
	"access whoami": `  sandman access whoami --json`,
	"access grant":  `  sandman access grant --principal <principal-id> --role viewer`,
	"user": `  sandman user list
  sandman user create alice --password-file ./alice.pass`,
	"service-account": `  sandman service-account list
  sandman token create <service-account-id>`,
	"token": `  sandman token create <service-account-id> --label ci
  sandman token revoke <service-account-id> <token-id>`,
	"session": `  sandman session create
  sandman session list`,
	"completion": `  sandman completion bash
  sandman completion zsh`,
	"reset": `  sandman reset --yes`,
}

// withCommandExamples merges commandExampleData into commands by canonical
// path. Unknown example keys are caught by registry tests so stale examples
// cannot linger.
func withCommandExamples(commands []CommandMetadata) []CommandMetadata {
	for i := range commands {
		if commands[i].Example == "" {
			commands[i].Example = commandExampleData[commands[i].Path]
		}
	}
	return commands
}
