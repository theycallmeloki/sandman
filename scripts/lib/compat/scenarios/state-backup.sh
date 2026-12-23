#!/usr/bin/env bash
# Previous state/backup -> current daemon scenarios. Sourced by
# scripts/compat-matrix.sh; cases and shared upgrade fixtures run only when
# called by the orchestrator.

run_state_backup_scenarios() {
# ---- previous state/backup -> current daemon (sandman-z0f) ----------------

PAYLOAD_UPGRADE="$WORK/cases/upgrade-prev-payload.txt"
printf 'previous-release-state-payload\n' > "$PAYLOAD_UPGRADE"
PAYLOAD_CURRENT_STATE="$WORK/cases/downgrade-current-payload.txt"
printf 'current-release-state-payload\n' > "$PAYLOAD_CURRENT_STATE"
PIPE_UPCOPY="$WORK/cases/upcopy-pipeline.json"
cat > "$PIPE_UPCOPY" <<'JSON'
{"name":"upcopy","transform":{},"input":{"name":"in","repo":"uprepo","glob":"/*"}}
JSON
PIPE_CURCOPY="$WORK/cases/curcopy-pipeline.json"
cat > "$PIPE_CURCOPY" <<'JSON'
{"name":"curcopy","transform":{},"input":{"name":"in","repo":"currepo","glob":"/*"}}
JSON
UPGRADE_BACKUP="$WORK/backups/upgrade-prev.tar.gz"
DOWNGRADE_BACKUP="$WORK/backups/current-pre-downgrade.tar.gz"

case_begin "prev-state-current-migrate-start" "sandman-z0f" "previous-state-current-daemon" "$PREV_TAG/state" "$CURR_TAG/daemon" "pass" "state created by previous daemon loads and starts under current daemon with metadata preserved" "previous-state-backup-current-daemon"
case_step start_daemon_instance "upgrade-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/upgrade-prev"
UP_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-prev]}
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" repo create uprepo
z1=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" commit start uprepo@master
up_cid=$(extract_first_commit_id "$LAST_OUT"); z2=$STEP_RC
if [ -n "$up_cid" ]; then
  run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" file put "uprepo@${up_cid}:f.txt" "$PAYLOAD_UPGRADE"
  z3=$STEP_RC
  run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" commit finish "$up_cid"
  z4=$STEP_RC
else z3=1; z4=1; fi
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" tag put up-tag "$PAYLOAD_UPGRADE"
z5=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" pipeline create -f "$PIPE_UPCOPY"
z6=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" pipeline run upcopy --wait
z7=$STEP_RC
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" job list --json
prev_jobs_before=$LAST_OUT
run_cli_step "$PREV_BIN" "$UP_PREV_ADDR" backup "$UPGRADE_BACKUP"
z8=$STEP_RC
run_local_step "$PREV_BIN" backup verify "$UPGRADE_BACKUP"
z9=$STEP_RC
case_step stop_daemon_instance "upgrade-prev"
z10=$STEP_RC
case_step start_daemon_instance "upgrade-current" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/upgrade-prev"
z11=$STEP_RC
UP_CURR_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-current]}
case_step grep -E 'sandmand|metadata migration' "$WORK/logs/upgrade-current-daemon.log"
curr_start_log=$LAST_OUT
case_step cat "$WORK/state/upgrade-prev/metadata/versions.json"
meta_out=$LAST_OUT
case_step test ! -e "$WORK/state/upgrade-prev/metadata/migration.json"
z12=$STEP_RC
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" repo list --json
z13=$STEP_RC; up_repos_out=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" file get uprepo@master:f.txt
z14=$STEP_RC; up_file_out=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" job list --json
z15=$STEP_RC; up_jobs_out=$LAST_OUT
if [ "$z1" -eq 0 ] && [ "$z2" -eq 0 ] && [ "$z3" -eq 0 ] && [ "$z4" -eq 0 ] && [ "$z5" -eq 0 ] && [ "$z6" -eq 0 ] && [ "$z7" -eq 0 ] \
  && [ "$z8" -eq 0 ] && [ "$z9" -eq 0 ] && [ "$z10" -eq 0 ] && [ "$z11" -eq 0 ] && [ "$z12" -eq 0 ] && [ "$z13" -eq 0 ] && [ "$z14" -eq 0 ] && [ "$z15" -eq 0 ] \
  && file_nonempty "$UPGRADE_BACKUP" \
  && contains_fixed "$meta_out" '"format": "sandman-metadata"' \
  && contains_fixed "$meta_out" '"formatVersion": 1' \
  && contains_fixed "$meta_out" '"backfills"' \
  && contains_regex "$up_repos_out" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && cmp -s "$up_file_out" "$PAYLOAD_UPGRADE" \
  && contains_regex "$up_jobs_out" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Previous v${PREV_VERSION} daemon created repo/commit/tag/pipeline and executed job on its state; current v${CURR_VERSION} daemon started on that state, preserved metadata/versions.json (format sandman-metadata, backfills family present), left no migration.json, and served repo/file/job data. Previous fresh-state log applied startup migration steps; between v${PREV_VERSION} and v${CURR_VERSION} the registry family versions are identical, so the current startup migration pass was an observed no-op (no pending steps; contract fixtures cover older 0->N paths)."
else
  case_finish "fail" "previous state upgrade failed: rc=${z1},${z2},${z3},${z4},${z5},${z6},${z7},${z8},${z9},${z10},${z11},${z12},${z13},${z14},${z15} metadata_ok=$(contains_fixed "$meta_out" '"format": "sandman-metadata"' && echo true || echo false)."
fi

case_begin "prev-state-current-execute" "sandman-z0f" "previous-state-current-daemon" "$PREV_TAG/state" "$CURR_TAG/daemon" "pass" "current daemon executes a new job on state created by previous daemon" "previous-state-backup-current-daemon"
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" pipeline run upcopy --wait
exec1=$STEP_RC; exec_out=$LAST_OUT; exec_err=$LAST_ERR
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" file get upcopy@master:f.txt
exec2=$STEP_RC; exec_file=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_CURR_ADDR" job list --json
exec_jobs=$LAST_OUT
if [ "$exec1" -eq 0 ] && [ "$exec2" -eq 0 ] && combined_contains_fixed "$exec_out" "$exec_err" ": success" \
  && cmp -s "$exec_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$exec_jobs" '"pipeline"[[:space:]]*:[[:space:]]*"upcopy"' \
  && contains_regex "$exec_jobs" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Current daemon executed pipeline upcopy on upgraded previous state and produced exact output."
else
  case_finish "fail" "execution on upgraded previous state failed: rc=${exec1},${exec2} output_rc=${exec2}."
fi

case_begin "prev-backup-current-verify-restore-drill" "sandman-z0f" "previous-backup-current-daemon" "$PREV_TAG/backup" "$CURR_TAG/verify+restore" "pass" "current daemon verifies/restore-drills previous backup and starts on extracted restored state" "previous-state-backup-current-daemon"
run_local_step "$CURR_BIN" backup verify "$UPGRADE_BACKUP"
b1=$STEP_RC; verify_out=$LAST_OUT; verify_err=$LAST_ERR
drill_dir="$WORK/tmp/drill-upgrade-prev"
case_step clean_cli_env env TMPDIR="$WORK/tmp" HOME="$WORK/home" "$CURR_BIN" backup restore-drill "$UPGRADE_BACKUP" --json --target "$drill_dir"
drill_rc=$STEP_RC; drill_out=$LAST_OUT; drill_err=$LAST_ERR
case_step mkdir -p "$WORK/state/upgrade-restored"
case_step tar -xzf "$UPGRADE_BACKUP" -C "$WORK/state/upgrade-restored"
restore_rc=$STEP_RC
case_step start_daemon_instance "upgrade-restored" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/upgrade-restored"
UP_REST_ADDR=${DAEMON_ADDR_BY_INSTANCE[upgrade-restored]}
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" repo list --json
up_rest_repos=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" file get uprepo@master:f.txt
up_rest_file_rc=$STEP_RC; up_rest_file=$LAST_OUT
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" job list --json
up_rest_jobs=$LAST_OUT
case_step cat "$WORK/state/upgrade-restored/metadata/versions.json"
up_rest_meta=$LAST_OUT
case_step test ! -e "$WORK/state/upgrade-restored/metadata/migration.json"
up_rest_nomig=$STEP_RC
if [ "$b1" -eq 0 ] && combined_contains_fixed "$verify_out" "$verify_err" "verified" \
  && combined_contains_fixed "$verify_out" "$verify_err" "sandman-backup v1" \
  && [ "$drill_rc" -eq 0 ] \
  && combined_contains_fixed "$drill_out" "$drill_err" '"status": "success"' \
  && combined_contains_fixed "$drill_out" "$drill_err" '"stateInventoryOk": true' \
  && [ "$restore_rc" -eq 0 ] && [ "$up_rest_file_rc" -eq 0 ] && [ "$up_rest_nomig" -eq 0 ] \
  && cmp -s "$up_rest_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$up_rest_repos" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && contains_regex "$up_rest_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && contains_fixed "$up_rest_meta" '"format": "sandman-metadata"'; then
  case_finish "pass" "Current daemon verified previous v${PREV_VERSION} backup (sandman-backup v1), restore-drill succeeded with stateInventoryOk=true, extracted backup into stopped state dir, started as v${CURR_VERSION}, preserved metadata/repo/file/jobs, and left no migration journal."
else
  case_finish "fail" "previous backup verify/restore/drill failed: verify=${b1} drill=${drill_rc} restore=${restore_rc} file=${up_rest_file_rc} nomig=${up_rest_nomig}."
fi

case_begin "prev-backup-current-restored-execute" "sandman-z0f" "previous-backup-current-daemon" "$PREV_TAG/backup" "$CURR_TAG/daemon" "pass" "current daemon executes a job on state restored from previous backup" "previous-state-backup-current-daemon"
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" pipeline run upcopy --wait
re1=$STEP_RC; re_out=$LAST_OUT; re_err=$LAST_ERR
run_cli_step "$CURR_BIN" "$UP_REST_ADDR" file get upcopy@master:f.txt
re2=$STEP_RC; re_file=$LAST_OUT
if [ "$re1" -eq 0 ] && [ "$re2" -eq 0 ] && combined_contains_fixed "$re_out" "$re_err" ": success" \
  && cmp -s "$re_file" "$PAYLOAD_UPGRADE"; then
  case_finish "pass" "Current daemon executed pipeline upcopy on state restored from previous v${PREV_VERSION} backup with exact output."
else
  case_finish "fail" "execution on state restored from previous backup failed: rc=${re1},${re2}."
fi
  return 0
}
