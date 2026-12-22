# Data plane: repos, commits, files

Status: Stable — current files, immutable revisions, repos, commits, streaming transfer, and state layout contract.

Everything in Sandman's data plane is files and immutable revisions. State
lives in content-addressed repositories under the daemon's state directory;
output commits carry lineage to input commits and pipeline versions. All
endpoints hang off `/api/v1` on the daemon's port.

## Repositories

- **Repo**: a named, versioned dataset. Repos are auto-created as pipeline
  outputs; inputs must exist (or be another pipeline's output).
- `POST/GET/DELETE /api/v1/repos[/{name}]`: create, list, inspect (name,
  size, branches), delete. `DELETE` honors `?force=1` (a pipeline's output
  repo is protected from accidental deletion); the internal `spec`
  repository holding pipeline definitions can never be deleted.

## Branches

- A **branch** is a movable pointer to a commit. Finishing a commit advances
  its branch; the "view" of a branch is the accumulated content of its
  ancestry, newest write to a path wins.
- `GET /api/v1/repos/{name}/branches` lists them, `GET …/{branch}/head`
  returns the branch's head commit, and `GET …/{branch}` inspects one.
- `POST /api/v1/repos/{name}/branches/{branch}` creates a branch
  (optionally with a `head`); `DELETE …/{branch}` removes it. Retargeting a
  watched branch onto an existing finished commit processes it exactly
  once. Unfinished commits are refused with `409`.

## Commits

- **Commit**: an immutable revision. Writing files happens into an *open*
  commit; `finish` seals it and triggers subscribed pipelines.
- **Content addressing**: file content is stored by SHA, so identical
  content across commits is stored once (dedup is automatic).
- `POST /api/v1/repos/{repo}/commits`: start a revision on a branch.
- `PUT /api/v1/commits/{id}/files/{path}`: write a file into an open
  revision.
- `DELETE /api/v1/commits/{id}/files/{path}`: tombstone a path. The file
  is removed from the branch's view at this revision, and a pipeline's
  output reflects the deletion (the deleted file is absent, not stale).
- `POST /api/v1/commits/{id}/files/{path}`: copy a file or directory
  subtree from another commit (destinations already in the view are
  rejected; so are paths already written in the open commit).
- `POST /api/v1/commits/{id}/finish`: close it (`empty: true` makes it an
  explicit empty commit: nothing is readable through it, even at the head).
- `GET /api/v1/commits/{id}` / `GET …/files` / `GET …/files/{path}`: read;
  `?download=true` adds an attachment disposition, and the content type is
  sniffed from the bytes.
- `DELETE /api/v1/commits/{id}`: remove a commit and everything derived
  from it (see [Pipelines: commit deletion](../guides/pipelines.md#commit-deletion)).

A commit's view accumulates across its ancestors: the newest write to a path
wins, and a tombstoned path is gone. The job for the head revision always
sees the full accumulated content.

## Tags

- **Tags**: durable global names bound to a commit's file content.
- `PUT/GET/DELETE /api/v1/tags/{name}` / `GET /api/v1/tags`: create, read,
  delete, and list tags with their object reference.

## File-level features

- **Delimited uploads**: upload data split into records at a delimiter,
  each stored at `path/<i>`; with a header, the first chunk is replicated
  into every record's file. Appending under the same header continues the
  numbering, so earlier records keep their identity and dedup skips them; a
  changed header re-identifies every record and replaces them, so all are
  reprocessed. Files can also be ingested from an HTTP URL.
- **File revision history**: the revisions of a path across a commit's
  ancestry, newest first, with full-depth listings supported on
  multi-commit cross outputs.
- **Symlinked output**: a transform may emit its output as symbolic links.
  The output revision stores the linked content (a link to a file yields
  the target's content at the link's path; a link to a directory, its
  files), and a linked file's stored content is identical to the input's:
  referenced, not copied. Links to the in-container input paths
  (`/sandman/in/...`, `/sandman/view/...`) and to temp files the transform
  wrote (the job's directory is mounted at the container's `/tmp`) are
  resolved when the output is scanned.

## Secrets

Named metadata blobs with create/inspect/list/delete (the type is reported
as "Opaque", the creation timestamp is system-assigned). Pipelines bind
them explicitly: `transform.secrets` names existing secrets and mounts
each as a file at `MountPath/<key>` and/or an environment variable. On the
daemon host the secret store (`<state>/secrets/`) is `0700` and each
record `0600`; a job's mounted copies are also `0700`/`0600`. The store is
never included in a backup (see [operations.md](../operations/operations.md#backup-and-restore)).
The trusted-LAN model (no tokens by default; see
[Security](../operations/authentication.md)) means any peer on the LAN can
manage secrets and bind them into pipelines unless authentication is
enabled. See [Authentication](../operations/authentication.md#secret-handling-environment-isolation-and-the-mutation-audit-trail)
for the complete secret-handling contract.

## CLI file verbs

Day-to-day file transfers use cp/less-style verbs. `-addr` selects the
control plane (or `SANDMAN_ADDR`) and works in leading position or after
the verb. When HTTP Basic Auth is configured, pass `-auth-user` with
`-auth-password` or `-auth-password-file` (or set `SANDMAN_AUTH_USER` and
`SANDMAN_AUTH_PASSWORD` / `SANDMAN_AUTH_PASSWORD_FILE`); prefer the
environment or secret file because a password flag is visible in the
process list.

```sh
sandman put data.csv in@master:data.csv        # upload: src(s) then dest
sandman put dataset/ in@master:dataset         #   whole tree, one commit
sandman put - data.json < data.json            #   stdin
sandman put f.csv <commit-id>:f.csv            #   into an open commit
sandman get in@master:data.csv                 # download: stdout
sandman get in@master:data.csv -o data.csv     #   -o writes a file
sandman get in@master:dataset -o out/          #   a directory tree
sandman get 'in@master:data/*.csv' -o out/     #   a glob of files
sandman get in@master -o snap/                 #   the whole repo
sandman ls [in@master[:path]]                  # repos, or files in a repo
sandman cat in@master:data.csv                 # files to stdout
```

`put` is cp-like: sources first, destination last. A directory uploads its
whole tree, `-` reads stdin, and one transfer is one commit. `get` fetches
a single file to stdout (pipe it anywhere), while `-o` writes to a file,
directory, or glob match; `sandman get in@master -o snap/` downloads the
whole repo. Transfers over a megabyte show progress on stderr when stderr
is a terminal (`--no-progress` disables); stdout stays clean for scripts.
Every list verb takes `--json` for machine output, and missing repos and
unreachable daemons get pointed fixes instead of bare errors. Shell
completion: `sandman completion bash|zsh|fish`.

See [cli-reference.md](cli-reference.md) for the full CLI inventory and
[api docs / workflows](../guides/workflows.md) for end-to-end examples.
