# watch: filesystem ingestion as immutable revisions

Status: Stable — current filesystem watch and durable ingestion journal contract.

`sandman watch <directory> <repo@branch:path>` mirrors a local source
directory into a repository, producing deterministic immutable commits for
new, modified, and deleted files.

```sh
sandman watch ./data in@master:data
sandman watch --delete --ignore '*.log' --ignore secret/ ./data in@master:data
sandman watch --once ./data in@master:data
```

The target is `repo@branch[:prefix]`; each local file at relative path `p`
is published to `prefix/p` (or `p` when no prefix is given). The watched
directory is treated as untrusted: symlinks and special files are skipped,
relative paths are validated against traversal, and no host path is stored
in the journal or commit metadata beyond the explicit watch target.

## Debounce and batching

Changes are batched into one commit per quiet window. The runner polls cheap
metadata fingerprints to synthesize change events portably (no inotify
assumption), and an external event source can drive the same debouncer.
When the debounce timer fires, every pending new, modified, and (with
`--delete`) removed file is published in one commit, with operations in
deterministic path order and a content-addressed batch description. Files
whose content digest has not changed are not republished merely for a
timestamp change.

Periodic full reconciliation runs independently of observed events, so a
change that produced no event (or only a same-size/same-mtime metadata
change) is still caught and published.

| Flag | Meaning |
| --- | --- |
| `--delete` | Delete remote files whose local source path vanished. Without it, removals leave the remote content and journal entry alone. |
| `--ignore <glob>` | Ignore paths matching a glob relative to the source directory. Repeatable. A pattern without `/` matches basenames at any depth; a trailing `/` or `/**` ignores a directory subtree. |
| `--debounce <duration>` | Quiet period after the last event before a batch publishes (default `300ms`). |
| `--reconcile <duration>` | Periodic full reconciliation interval (default `30s`, `0` disables). |
| `--poll <duration>` | Metadata poll interval for change events (default `200ms`, `0` disables). |
| `--state <path>` | Durable journal path (default `<directory>/.sandman-watch.json`). |
| `--once` | Reconcile once, publish any pending batch, and exit. |
| `--rebuild-state` | Quarantine a corrupt journal and rebuild state from the remote branch head. Not applied to a journal whose target differs from the requested target. |

## Partial and incomplete files

Temporary and partial files are never published:

- names with suffixes such as `.tmp`, `.temp`, `.part`, `.partial`,
  `.incomplete`, `.swp`, `.swx`, `~`, `.crdownload`, `.download`;
- editor lock/autosave names (`.~*`, `.#*`, `#*#`);
- any file with a sibling `<name>.incomplete` marker;
- any file that changes while it is being read: each read checks the file's
  size and mtime before and after reading and verifies the uploaded bytes
  against the digest captured during the scan.

A file skipped as changing does not trigger a deletion of its previously
published remote copy and sets a retry flag so the watcher scans again. If a
file changes between the scan and the upload, the in-flight batch is
abandoned (its open commit is deleted) and the directory is rescanned; a
half-written or stale file never enters a finished revision.

The same applies when a file changes only content between scan and upload
(same size and mtime), when a sibling `.incomplete` marker appears while the
batch is uploading, and when a file or directory is deleted during the
transfer: the open commit is deleted without finishing, the journal's
published entries stay unchanged, and the next reconciliation converges to
the current source directory (including the deletion under `--delete`).
An incomplete marker over an already-published file suppresses its deletion;
the previous remote copy remains until the marker is removed and the file is
publishable again.

## Permission and control-plane failures

Read failures (including `EACCES`) abort the scan or in-flight batch before a
revision is finished; no open commit is left behind and the journal is not
advanced. Errors name the failing path and include the recovery hint
(`check that the watcher user can read the source file and its parent
directories`). Journal writes are authoritative: if staging the pending
intent fails, the open commit is abandoned and no revision is finished; a
failed write after finishing is reported while the durable pending intent
lets the next run adopt the finished commit instead of republishing it. The
runner reports these errors on stderr and retries on the next event or
periodic reconciliation.

## Durable journal and restart recovery

The journal records, for every published file, its relative path, size,
mtime, SHA-256 digest, and the commit that published it, plus the target's
last published commit and any in-flight commit intent. It is written
atomically (temp file, fsync, rename) and validated on load; a corrupted
journal or one whose target or paths do not match fails instead of silently
deleting or republishing.

On startup the watcher settles the in-flight intent before scanning:

- **Commit finished before a crash or lost response** — the journal's
  pending batch is adopted as published (entries and last commit updated),
  then the directory is rescanned. The same content is not republished; only
  changes made since the crash produce a new revision.
- **Commit still open** — the abandoned open commit is deleted, the intent
  is cleared, and the directory is rescanned and published fresh.
- **Commit missing** — the intent is cleared and the directory rescanned.
- **Daemon restarted mid-batch** — an open commit lost by the restarted
  daemon is treated as missing: the intent is cleared and the whole pending
  batch is republished as a fresh commit. A partial batch is never finished.

A missing journal starts from the remote branch head (when the control plane
supports listing it): already-published files with identical content are not
republished, and remote-only files under the watched prefix are removed
under `--delete`, so recovery converges to the source directory. If listing
the branch fails, the sync reports an actionable error and publishes nothing;
the next sync retries the rebuild.

A corrupted or semantically invalid journal is detected and refused with an
error naming the journal and the `--rebuild-state` remedy. With
`--rebuild-state`, the bad file is renamed aside to
`<journal>.corrupt` (or `.corrupt.N` if that name exists) and excluded from
publication, state is rebuilt from the remote branch head, and the directory
is reconciled against that baseline. A valid journal for a different target
is a configuration mismatch, not corruption: `--rebuild-state` does not move
it, and the error points to using a different `--state` file.

All publication uses the control plane's normal start/put/delete/finish
commit lifecycle, so finished watch revisions are immutable and pass through
the daemon's authoritative publication and delivery path. If the branch head
moved between start and finish (a stale-head conflict), watch deletes its
abandoned open commit and retries from the new head on the next
reconciliation.

The journal lives in the watched directory by default and is automatically
excluded from publication; use `--state` to keep it elsewhere. Only relative
paths and the explicit target are persisted, never the host's absolute
source path.
