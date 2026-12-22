# Dataset promotion rollback runbook

Emergency rollback restores a destination branch to the `rollbackRevision`
recorded by the active completed promotion. It uses the same deterministic
plan, CAS preconditions, idempotency, and audit manifest as promotion apply.
This runbook covers operator choices, tradeoffs, and verification; field and
error contracts are in [promotion.md](../guides/promotion.md).

## Before rolling back

1. Confirm the destination has an active rollbackable promotion:

   ```sh
   sandman promote list
   sandman promote rollback <repo@branch> --dry-run --json
   ```

   `rollbackRevision` is the prior destination head; `resultRevision` is what
   rollback restores. A missing/rolled-back/already-stale active promotion
   refuses with a structured `rollback_unavailable` or `rollback_stale` reason.
2. Review the rollback plan's `downstream[]` entries:
   `currentOutputRevision`, `inconsistent`, `inconsistentReason`, and
   `downstreamConsistency[]`. Rollback never triggers downstream pipelines
   implicitly; decide the downstream policy explicitly.
3. Ensure no destination head movement occurred since the promotion. If the
   destination moved externally or a newer promotion succeeded, rollback is
   refused; resolve with normal promotion/rebase procedures instead of forcing
   a ref.
4. Take a backup if there is any doubt about downstream restore targets or
   retention. Rollback itself is targeted and audited, not a substitute for
   backup/restore of unrelated state.

## Choose a downstream policy

```sh
sandman promote rollback <repo@branch> --dry-run --downstream none|recompute|restore
```

| Policy | Destination | Downstream branches/jobs | Tradeoffs |
| --- | --- | --- | --- |
| `none` (default) | Restored to `rollbackRevision` | No mutation, no jobs, no notifications; downstream datasets derived from the removed revision remain stale and are reported `inconsistent` | Safest/least surprising immediate action. Downstream consumers can see old destination data with newer downstream outputs until an operator recomputes/restores them. |
| `recompute` | Restored | Schedules durable normal recompute jobs for eligible direct inconsistent pipelines bound to the restored branch; no downstream branch is moved and no delivery record is created | Propagates consistency through normal execution but takes time and worker capacity; stopped/service/size-only pipelines are not auto-scheduled and must be handled separately. Job failures remain visible normal job failures; the rollback audit record is already completed. |
| `restore` | Restored | CASes each inconsistent downstream output branch to the previously consistent revision recorded in the promotion's `downstreamConsistency[]` evidence; no jobs/deliveries/notifications | Fast and deterministic when evidence is complete. Refuses before mutation when evidence is missing, mismatched, or blob/view evidence is unreadable (`rollback_restore_unavailable`). Subsequent downstream consumers may still need reconciliation if they ran between plan and apply. |

### Evidence and refusal behavior

- New promotion records persist `downstreamConsistency[]` (`pipeline`,
  `outputBranch`, observed `revision`, `destinationRevision`, `consistent`,
  `reason`) captured before the destination moves. Restore selects that
  recorded consistent revision and verifies its target commit, finished/repo
  identity, provenance (derived from restored head, not removed head), and
  content-addressed view/blob evidence.
- Legacy promotion records without the field retain the verified
  output-branch ancestry walk.
- `restore_target_missing`: no previously consistent downstream revision was
  recorded/exists. `restore_evidence_unavailable`: recorded evidence is
  missing for a downstream pipeline, mismatched to the restored revision or
  branch, corrupt/unreadable, or target content evidence cannot be verified.
  No destination/downstream branch moves and no audit record is reserved on
  refusal.
- `recompute` scheduling is idempotent and reuses an existing active input
  pairing; same-key retries return the completed rollback audit record and do
  not spawn duplicate jobs. Recompute job failures do not undo the rollback.

## Apply and verify

```sh
sandman promote rollback <repo@branch> \
  --expect-head <current-destination-head> \
  --expect-plan <reviewed-plan-hash> \
  --downstream restore \
  --idempotency-key <unique-key>
```

Use the reviewed plan hash and expected head pins for production rollback.
Retrying the same key after a lost response returns the persisted record
(`replayed: true`) without moving branches again.

Verify:

```sh
sandman branch inspect <repo>@<destination-branch>        # head == resultRevision
sandman promote inspect <promotion-id>                    # status/result/audit
sandman promote rollback <repo@branch> --dry-run --json   # expect rolled_back refusal
# For restore/recompute policies:
sandman branch inspect <downstream-pipeline>@<output-branch>
sandman job list --pipeline <downstream-pipeline>
sandman check --deep --job <scheduled-recompute-job-id>
```

Expected audit fields: `action: "rollback"`, `rollbackOf`, `downstreamPolicy`,
per-entry `downstreamOutcome`/`restoreTargetRevision`/`recomputeJobId`,
`result.branchMoved: true`, `result.downstreamRestored`/`downstreamRecomputed`,
`result.downstreamTriggered` only for recompute scheduling, and no destination
delivery consumed or created.

## Failure handling

- **Stale destination head / plan conflict:** re-plan and review; do not
  bypass CAS by hand-editing refs.
- **Restore refused for missing evidence:** do not delete commit/quality
  evidence to force a pass. Choose `none` and restore/recompute the affected
  downstream dataset manually, or restore from a verified backup.
- **Recompute job fails:** the rollback itself remains valid; inspect the job
  logs, fix the cause, and rerun/replay the pipeline normally. Do not retry
  the rollback key expecting new jobs.
- **Rollback policy needs changing after apply:** apply a new forward
  promotion (rollback is selected from the latest completed operation, not
  chained recursively). Re-run with a new idempotency key after reviewing the
  new plan.
- **Need to roll back the daemon/worker binary too:** that is a separate
  version rollback. Follow [rolling-upgrades.md](rolling-upgrades.md),
  [upgrade-recovery.md](upgrade-recovery.md), and
  [compatibility.md](../reference/compatibility.md). Never downgrade the daemon below a
  state migration boundary without restoring a pre-upgrade backup; never force
  the pin or refs outside the documented flow.

## Related

- [promotion.md](../guides/promotion.md): plan/record schemas, validation, errors,
  downstream impact, and policy semantics.
- [adr/0004-dataset-promotion.md](../adr/0004-dataset-promotion.md): promotion
  audit, CAS, delivery, and rollback design.
- [runbook-operations.md](runbook-operations.md): broader recovery and
  operations procedures.
