#!/usr/bin/env bash
# Current state -> previous binary and rollback scenarios. Sourced by
# scripts/compat-matrix.sh; cases run only when called by the orchestrator
# after run_state_backup_scenarios has created the shared upgrade fixtures.

run_rollback_scenarios() {
# ---- current state -> previous binary / rollback (sandman-1hh) ------------

case_begin "supported-rollback-pre-upgrade-backup-prev-binary" "sandman-1hh" "rollback" "pre-upgrade $PREV_TAG backup" "$PREV_TAG binary" "pass" "supported rollback: restore verified pre-upgrade backup into stopped state dir and start previous binary" "current-state-backup-previous-binary"
case_step mkdir -p "$WORK/state/rollback-prev"
case_step tar -xzf "$UPGRADE_BACKUP" -C "$WORK/state/rollback-prev"
rb_tar_rc=$STEP_RC
case_step start_daemon_instance "rollback-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/rollback-prev"
RB_ADDR=${DAEMON_ADDR_BY_INSTANCE[rollback-prev]}
run_cli_step "$PREV_BIN" "$RB_ADDR" repo list --json
rb_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" file get uprepo@master:f.txt
rb_file_rc=$STEP_RC; rb_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" job list --json
rb_jobs=$LAST_OUT
run_cli_step "$PREV_BIN" "$RB_ADDR" pipeline run upcopy --wait
rb_exec=$STEP_RC; rb_exec_out=$LAST_OUT; rb_exec_err=$LAST_ERR
run_cli_step "$PREV_BIN" "$RB_ADDR" file get upcopy@master:f.txt
rb_exec_file_rc=$STEP_RC; rb_exec_file=$LAST_OUT
if [ "$rb_tar_rc" -eq 0 ] && [ "$rb_file_rc" -eq 0 ] && [ "$rb_exec" -eq 0 ] && [ "$rb_exec_file_rc" -eq 0 ] \
  && cmp -s "$rb_file" "$PAYLOAD_UPGRADE" && cmp -s "$rb_exec_file" "$PAYLOAD_UPGRADE" \
  && contains_regex "$rb_repos" '"name"[[:space:]]*:[[:space:]]*"uprepo"' \
  && contains_regex "$rb_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && combined_contains_fixed "$rb_exec_out" "$rb_exec_err" ": success"; then
  case_finish "pass" "Pre-upgrade v${PREV_VERSION} backup restored into a stopped empty state dir; previous v${PREV_VERSION} binary started, preserved repo/file/jobs, and executed a new job with exact output."
else
  case_finish "fail" "supported rollback path failed: tar=${rb_tar_rc} file=${rb_file_rc} exec=${rb_exec} execfile=${rb_exec_file_rc}."
fi

case_begin "current-state-prev-binary-supported-start" "sandman-1hh" "current-state-previous-binary" "$CURR_TAG/state" "$PREV_TAG/daemon" "pass" "current daemon state is accepted by previous binary for this release pair (observed supported read-compatible rollback)" "current-state-backup-previous-binary"
case_step start_daemon_instance "downgrade-seed" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/downgrade-seed"
DOWN_SEED_ADDR=${DAEMON_ADDR_BY_INSTANCE[downgrade-seed]}
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" repo create currepo
d1=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" commit start currepo@master
cur_cid=$(extract_first_commit_id "$LAST_OUT"); d2=$STEP_RC
if [ -n "$cur_cid" ]; then
  run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" file put "currepo@${cur_cid}:f.txt" "$PAYLOAD_CURRENT_STATE"
  d3=$STEP_RC
  run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" commit finish "$cur_cid"
  d4=$STEP_RC
else d3=1; d4=1; fi
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" pipeline create -f "$PIPE_CURCOPY"
d5=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" pipeline run curcopy --wait
d6=$STEP_RC
run_cli_step "$CURR_BIN" "$DOWN_SEED_ADDR" backup "$DOWNGRADE_BACKUP"
d7=$STEP_RC
case_step stop_daemon_instance "downgrade-seed"
d8=$STEP_RC
case_step cp -R "$WORK/state/downgrade-seed" "$WORK/state/downgrade-inplace"
d9=$STEP_RC
case_step start_daemon_instance "downgrade-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/downgrade-inplace"
DOWN_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[downgrade-prev]}
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" version
down_ver_out=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" repo list --json
down_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" file get currepo@master:f.txt
down_file_rc=$STEP_RC; down_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" job list --json
down_jobs=$LAST_OUT
case_step cat "$WORK/state/downgrade-inplace/metadata/versions.json"
down_meta=$LAST_OUT
if [ "$d1" -eq 0 ] && [ "$d2" -eq 0 ] && [ "$d3" -eq 0 ] && [ "$d4" -eq 0 ] && [ "$d5" -eq 0 ] && [ "$d6" -eq 0 ] && [ "$d7" -eq 0 ] && [ "$d8" -eq 0 ] && [ "$d9" -eq 0 ] \
  && file_nonempty "$DOWNGRADE_BACKUP" \
  && contains_fixed "$down_ver_out" "daemon: ${PREV_VERSION}" \
  && contains_regex "$down_repos" '"name"[[:space:]]*:[[:space:]]*"currepo"' \
  && [ "$down_file_rc" -eq 0 ] && cmp -s "$down_file" "$PAYLOAD_CURRENT_STATE" \
  && contains_regex "$down_jobs" '"state"[[:space:]]*:[[:space:]]*"success"' \
  && contains_fixed "$down_meta" '"format": "sandman-metadata"'; then
  case_finish "pass" "Previous v${PREV_VERSION} binary started directly on current v${CURR_VERSION} daemon state and served repo/file/jobs with metadata preserved. Between v${PREV_VERSION} and v${CURR_VERSION} no migration family version advanced, so in-place rollback is observed read-compatible rather than refused; explicit newer-state refusal is pinned separately by current-state-prev-binary-refuses-newer-registry."
else
  case_finish "fail" "current state did not start under previous binary as expected: rc=${d1},${d2},${d3},${d4},${d5},${d6},${d7},${d8},${d9} file=${down_file_rc} version='${down_ver_out}'."
fi

case_begin "current-state-prev-binary-execute" "sandman-1hh" "current-state-previous-binary" "$CURR_TAG/state" "$PREV_TAG/daemon" "pass" "previous binary executes a new job on state produced by current daemon" "current-state-backup-previous-binary"
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" pipeline run curcopy --wait
de1=$STEP_RC; de_out=$LAST_OUT; de_err=$LAST_ERR
run_cli_step "$PREV_BIN" "$DOWN_PREV_ADDR" file get curcopy@master:f.txt
de2=$STEP_RC; de_file=$LAST_OUT
if [ "$de1" -eq 0 ] && [ "$de2" -eq 0 ] && combined_contains_fixed "$de_out" "$de_err" ": success" \
  && cmp -s "$de_file" "$PAYLOAD_CURRENT_STATE"; then
  case_finish "pass" "Previous v${PREV_VERSION} binary executed pipeline curcopy on current-state copy and produced exact output."
else
  case_finish "fail" "previous binary execution on current state failed: rc=${de1},${de2}."
fi

case_begin "current-backup-prev-binary-verify-restore" "sandman-1hh" "current-backup-previous-binary" "$CURR_TAG/backup" "$PREV_TAG/verify+restore" "pass" "previous binary verifies/restore-drills current backup and starts on extracted restored state" "current-state-backup-previous-binary"
run_local_step "$PREV_BIN" backup verify "$DOWNGRADE_BACKUP"
cb1=$STEP_RC; cb_verify_out=$LAST_OUT; cb_verify_err=$LAST_ERR
drill_prev_dir="$WORK/tmp/drill-current-backup-prev"
case_step clean_cli_env env TMPDIR="$WORK/tmp" HOME="$WORK/home" "$PREV_BIN" backup restore-drill "$DOWNGRADE_BACKUP" --json --target "$drill_prev_dir"
cb2=$STEP_RC; cb_drill_out=$LAST_OUT; cb_drill_err=$LAST_ERR
case_step mkdir -p "$WORK/state/current-backup-restored-prev"
case_step tar -xzf "$DOWNGRADE_BACKUP" -C "$WORK/state/current-backup-restored-prev"
cb3=$STEP_RC
case_step start_daemon_instance "current-restored-prev" "$PREV_TAG" "$PREV_BIN" "$PREV_VERSION" "$WORK/state/current-backup-restored-prev"
CUR_REST_PREV_ADDR=${DAEMON_ADDR_BY_INSTANCE[current-restored-prev]}
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" repo list --json
cb_repos=$LAST_OUT
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" file get currepo@master:f.txt
cb_file_rc=$STEP_RC; cb_file=$LAST_OUT
run_cli_step "$PREV_BIN" "$CUR_REST_PREV_ADDR" job list --json
cb_jobs=$LAST_OUT
if [ "$cb1" -eq 0 ] && combined_contains_fixed "$cb_verify_out" "$cb_verify_err" "verified" \
  && [ "$cb2" -eq 0 ] && combined_contains_fixed "$cb_drill_out" "$cb_drill_err" '"status": "success"' \
  && [ "$cb3" -eq 0 ] && [ "$cb_file_rc" -eq 0 ] && cmp -s "$cb_file" "$PAYLOAD_CURRENT_STATE" \
  && contains_regex "$cb_repos" '"name"[[:space:]]*:[[:space:]]*"currepo"' \
  && contains_regex "$cb_jobs" '"state"[[:space:]]*:[[:space:]]*"success"'; then
  case_finish "pass" "Previous v${PREV_VERSION} binary verified current v${CURR_VERSION} backup (sandman-backup v1), restore-drill succeeded, extracted backup started under previous daemon, and repo/file/jobs were preserved."
else
  case_finish "fail" "current backup compatibility with previous binary failed: verify=${cb1} drill=${cb2} extract=${cb3} file=${cb_file_rc}."
fi

case_begin "current-state-prev-binary-refuses-newer-registry" "sandman-1hh" "current-state-previous-binary" "current-state copy with newer metadata family version" "$PREV_TAG/daemon" "fail" "previous binary safely refuses state whose metadata family version exceeds its supported version, before serving and without rewriting state" "current-state-backup-previous-binary"
case_step cp -R "$WORK/state/downgrade-seed" "$WORK/state/newer-registry"
nr_copy=$STEP_RC
case_step bump_metadata_family_version "$WORK/state/newer-registry/metadata/versions.json" backfills 3
nr_bump=$STEP_RC
case_step sha256_file "$WORK/state/newer-registry/metadata/versions.json"
nr_before=$(cat "$LAST_OUT" 2>/dev/null || true)
nr_port=$(allocate_port)
mkdir -p "$WORK/home/refuse" "$WORK/tmp/refuse"
case_step run_bounded "$STARTUP_TIMEOUT" env \
  -u SANDMAN_ADDR -u SANDMAN_AUTH_USER -u SANDMAN_AUTH_PASSWORD -u SANDMAN_AUTH_PASSWORD_FILE \
  -u SANDMAN_WORKER_TOKEN -u SANDMAN_STATE -u SANDMAN_UPDATE_PATH -u SANDMAN_UPDATE_REEXEC \
  HOME="$WORK/home/refuse" TMPDIR="$WORK/tmp/refuse" \
  "$PREV_BIN" daemon -state "$WORK/state/newer-registry" -port "$nr_port" -bind 127.0.0.1 -no-mdns \
  -runner process -name compat-refuse -job-retention 0 -job-view-retention 0
nr_rc=$STEP_RC; nr_out=$LAST_OUT; nr_err=$LAST_ERR
case_step sha256_file "$WORK/state/newer-registry/metadata/versions.json"
nr_after=$(cat "$LAST_OUT" 2>/dev/null || true)
case_step test ! -e "$WORK/state/newer-registry/metadata/migration.json"
nr_nomig=$STEP_RC
if [ "$nr_copy" -eq 0 ] && [ "$nr_bump" -eq 0 ] && [ "$nr_rc" -ne 0 ] && [ "$nr_rc" -ne 124 ] \
  && combined_contains_fixed "$nr_out" "$nr_err" "metadata migration" \
  && combined_contains_fixed "$nr_out" "$nr_err" "newer sandman release" \
  && combined_contains_fixed "$nr_out" "$nr_err" '"backfills"' \
  && combined_contains_fixed "$nr_out" "$nr_err" "newer than supported version 2" \
  && [ -n "$nr_before" ] && [ "$nr_before" = "$nr_after" ] && [ "$nr_nomig" -eq 0 ]; then
  case_finish "fail" "Actual previous v${PREV_VERSION} binary refused a current-state copy whose metadata family backfills version was bumped to 3 (higher than previous supported version 2): exited ${nr_rc} before serving with 'metadata migration: metadata written by a newer sandman release: metadata family \"backfills\" version 3 is newer than supported version 2'; versions.json bytes unchanged and no migration journal written. The fixture is a synthetic newer-registry copy because actual current v${CURR_VERSION} state is read-compatible and accepted (see current-state-prev-binary-supported-start)." "true"
else
  case_finish "fail" "newer-registry refusal precondition failed: rc=${nr_rc} unchanged=$([ "$nr_before" = "$nr_after" ] && echo true || echo false) nomig=${nr_nomig}." "false"
fi
  return 0
}
