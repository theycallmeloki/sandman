#!/usr/bin/env bash
# CLI-to-daemon compatibility scenarios (previous CLI -> current daemon and
# current CLI -> previous daemon). Sourced by scripts/compat-matrix.sh; case
# bodies run only when the orchestrator calls the functions below.

run_previous_cli_current_daemon_cases() {
# ---- previous CLI -> current daemon (sandman-xix) ------------------------

case_begin "prev-cli-version-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI version reports its own build and the current daemon version" "previous-cli-current-daemon"
run_cli_step "$PREV_BIN" "$CURR_ADDR" version
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ] && contains_fixed "$out" "sandman ${PREV_VERSION}" && contains_fixed "$out" "daemon: ${CURR_VERSION} (${CURR_ADDR})"; then
  case_finish "pass" "previous CLI printed sandman ${PREV_VERSION} and reached current daemon ${CURR_VERSION} at ${CURR_ADDR}."
else
  case_finish "fail" "expected previous CLI version banner with current daemon ${CURR_VERSION}; rc=${rc}"
fi

case_begin "prev-cli-capabilities-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI decodes current daemon capability document" "previous-cli-current-daemon"
run_cli_step "$PREV_BIN" "$CURR_ADDR" capabilities --json
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_regex "$out" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${CURR_VERSION}"'"' \
  && contains_regex "$out" '"schemaVersion"[[:space:]]*:[[:space:]]*1' \
  && contains_fixed "$out" '"streamInputs"' && contains_fixed "$out" '"backfillChunking"'; then
  case_finish "pass" "previous CLI decoded /api/v1/capabilities from the current daemon (daemonVersion=${CURR_VERSION}, schemaVersion=1)."
else
  case_finish "fail" "expected previous CLI to decode current capability document; rc=${rc}"
fi

case_begin "prev-cli-repo-commit-file-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI repository/commit/file round-trip against current daemon" "previous-cli-current-daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo create legacy-repo; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "created repo legacy-repo"; then ok=0; why="repo create rc=${rc1}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" commit start legacy-repo@master; rc2=$STEP_RC; out2=$LAST_OUT
cid=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$cid" ]; then ok=0; why="${why:+$why; }commit start rc=${rc2}"; fi
if [ -n "$cid" ]; then
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put "legacy-repo@${cid}:hello.txt" "$PAYLOAD_LEGACY"; rc3=$STEP_RC
  if [ "$rc3" -ne 0 ]; then ok=0; why="${why:+$why; }file put rc=${rc3}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" commit finish "$cid"; rc4=$STEP_RC
  if [ "$rc4" -ne 0 ]; then ok=0; why="${why:+$why; }commit finish rc=${rc4}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file get legacy-repo@master:hello.txt; rc5=$STEP_RC; out5=$LAST_OUT
  if [ "$rc5" -ne 0 ] || ! cmp -s "$out5" "$PAYLOAD_LEGACY"; then ok=0; why="${why:+$why; }file get mismatch rc=${rc5}"; fi
  run_cli_step "$PREV_BIN" "$CURR_ADDR" repo list --json; rc6=$STEP_RC; out6=$LAST_OUT
  if [ "$rc6" -ne 0 ] || ! contains_regex "$out6" '"name"[[:space:]]*:[[:space:]]*"legacy-repo"'; then ok=0; why="${why:+$why; }repo list rc=${rc6}"; fi
else
  ok=0; why="${why:+$why; }no commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI created repo/commit, wrote and read hello.txt on current daemon (commit ${cid})."
else
  case_finish "fail" "repository/commit/file round-trip failed: ${why:-unknown}"
fi

case_begin "prev-cli-tag-secret-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI tag and secret commands against current daemon" "previous-cli-current-daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag put compat-tag "$PAYLOAD_TAG"; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="tag put rc=${rc1}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag list; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_fixed "$out2" "compat-tag"; then ok=0; why="${why:+$why; }tag list rc=${rc2}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" tag get compat-tag; rc3=$STEP_RC; out3=$LAST_OUT
if [ "$rc3" -ne 0 ] || ! cmp -s "$out3" "$PAYLOAD_TAG"; then ok=0; why="${why:+$why; }tag get rc=${rc3}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" secret create compat-secret "$PAYLOAD_SECRET"; rc4=$STEP_RC
[ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }secret create rc=${rc4}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" secret list; rc5=$STEP_RC; out5=$LAST_OUT
if [ "$rc5" -ne 0 ] || ! contains_fixed "$out5" "compat-secret"; then ok=0; why="${why:+$why; }secret list rc=${rc5}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI tag put/list/get and secret create/list round-tripped against current daemon."
else
  case_finish "fail" "tag/secret contract failed: ${why:-unknown}"
fi

case_begin "prev-cli-status-ps-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI status and ps JSON against current daemon" "previous-cli-current-daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" status; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "$CURR_VERSION"; then ok=0; why="status rc=${rc1}"; fi
run_cli_step "$PREV_BIN" "$CURR_ADDR" ps --json; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_regex "$out2" '^[[:space:]]*\[' || ! contains_regex "$out2" '\]' ; then ok=0; why="${why:+$why; }ps --json rc=${rc2}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI status showed current daemon ${CURR_VERSION} and ps --json decoded job list."
else
  case_finish "fail" "status/ps contract failed: ${why:-unknown}"
fi

case_begin "prev-cli-promotion-plan-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI promotion plan request accepted by current daemon" "previous-cli-current-daemon"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo create legacy-promo; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$PREV_BIN" "$CURR_ADDR" commit start legacy-promo@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put "legacy-promo@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" branch create legacy-promo target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" file put legacy-promo@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan legacy-promo@master --to legacy-promo@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  if [ "$rc7" -ne 0 ] || ! contains_regex "$out7" '"applyable"[[:space:]]*:[[:space:]]*true' \
    || ! contains_regex "$out7" '"action"[[:space:]]*:[[:space:]]*"promote"' \
    || ! contains_fixed "$out7" '"planHash"'; then
    ok=0; why="${why:+$why; }promote plan rc=${rc7}"
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI promotion plan was accepted and returned an applyable plan from the current daemon."
else
  case_finish "fail" "previous CLI promotion plan failed: ${why:-unknown}"
fi

case_begin "prev-cli-backup-verify-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "pass" "previous CLI backup from current daemon verifies with current verifier" "previous-cli-current-daemon"
archive="$WORK/backups/prev-cli-current-daemon.tar.gz"
ok=1; why=""
run_cli_step "$PREV_BIN" "$CURR_ADDR" backup "$archive"; rc1=$STEP_RC
if [ "$rc1" -ne 0 ] || ! file_nonempty "$archive"; then ok=0; why="backup rc=${rc1}"; fi
run_local_step "$CURR_BIN" backup verify "$archive"; rc2=$STEP_RC; out2=$LAST_OUT; err2=$LAST_ERR
if [ "$rc2" -ne 0 ] || ! combined_contains_fixed "$out2" "$err2" "verified" || ! combined_contains_fixed "$out2" "$err2" "sandman-backup v1"; then
  ok=0; why="${why:+$why; }verify rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "previous CLI downloaded a current-daemon backup archive; current CLI backup verify accepted it."
else
  case_finish "fail" "backup/verify failed: ${why:-unknown}"
fi

case_begin "prev-cli-missing-repo-error-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "fail" "previous CLI surfaces a readable 404 contract error for a missing repo" "previous-cli-current-daemon"
run_cli_step "$PREV_BIN" "$CURR_ADDR" repo inspect missing-repo
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "previous CLI unexpectedly succeeded inspecting missing-repo on current daemon." "false"
elif combined_contains_regex "$out" "$err" 'repo "missing-repo" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "previous CLI received explicit readable 404 for missing repo (exit ${rc})." "true"
elif [ "$rc" -ne 0 ]; then
  case_finish "fail" "previous CLI exited ${rc} but error message did not carry the expected 404 contract wording." "false"
else
  case_finish "fail" "unexpected missing-repo result." "false"
fi

case_begin "prev-cli-missing-job-error-current-daemon" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "fail" "previous CLI surfaces a readable 404 contract error for a missing job" "previous-cli-current-daemon"
run_cli_step "$PREV_BIN" "$CURR_ADDR" job inspect missing-job
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "previous CLI unexpectedly succeeded inspecting missing-job on current daemon." "false"
elif combined_contains_regex "$out" "$err" 'job "missing-job" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "previous CLI received explicit readable 404 for missing job (exit ${rc})." "true"
else
  case_finish "fail" "previous CLI exited ${rc} without the expected missing-job 404 contract wording." "false"
fi

case_begin "prev-cli-override-flags-unavailable" "sandman-xix" "previous-cli-current-daemon" "$PREV_TAG" "$CURR_TAG/current" "unsupported" "v0.3.31-only promotion override flags are absent from the previous CLI; post-release request shape cannot be invoked by it" "previous-cli-current-daemon"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous CLI (${PREV_TAG}) already supports --override-actor/--override-reason; the pre-override transition precondition does not apply to ${PREV_TAG}->${CURR_TAG}." "true"
else
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan --help
  rc_help=$STEP_RC; out_help=$LAST_OUT; err_help=$LAST_ERR
  run_cli_step "$PREV_BIN" "$CURR_ADDR" promote plan legacy-promo@master --to legacy-promo@target --override-actor ops --override-reason reason
  rc_flag=$STEP_RC; out_flag=$LAST_OUT; err_flag=$LAST_ERR
  help_no_override=true
  if combined_contains_fixed "$out_help" "$err_help" "--override-actor" || combined_contains_fixed "$out_help" "$err_help" "--override-reason"; then help_no_override=false; fi
  if [ "$rc_flag" -eq 0 ]; then
    case_finish "pass" "previous CLI unexpectedly accepted promotion override flags; unsupported precondition did not hold." "false"
  elif [ "$help_no_override" = true ] && combined_contains_fixed "$out_flag" "$err_flag" "unknown flag: --override-actor"; then
    case_finish "unsupported" "Previous CLI (${PREV_TAG}) has no --override-actor/--override-reason flags and rejects them locally (exit ${rc_flag}); the post-release promotion override cannot be requested by this client." "true"
  else
    case_finish "fail" "override-flag precondition not verified (help has no flags=${help_no_override}, rc=${rc_flag})." "false"
  fi
fi
  return 0
}

run_current_cli_previous_daemon_cases() {
# ---- current CLI -> previous daemon (sandman-ajr) ------------------------

case_begin "cur-cli-version-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI version reports previous daemon version" "current-cli-previous-daemon"
run_cli_step "$CURR_BIN" "$PREV_ADDR" version
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_fixed "$out" "sandman ${CURR_VERSION}" && contains_fixed "$out" "daemon: ${PREV_VERSION} (${PREV_ADDR})"; then
  case_finish "pass" "current CLI printed sandman ${CURR_VERSION} and reached previous daemon ${PREV_VERSION} at ${PREV_ADDR}."
else
  case_finish "fail" "expected current CLI banner with previous daemon ${PREV_VERSION}; rc=${rc}"
fi

case_begin "cur-cli-capabilities-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI consumes previous daemon capability document in JSON and human modes" "current-cli-previous-daemon"
run_cli_step "$CURR_BIN" "$PREV_ADDR" capabilities --json
rc1=$STEP_RC; out1=$LAST_OUT
ok=1; why=""
if [ "$rc1" -ne 0 ] || ! contains_regex "$out1" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"' \
  || ! contains_regex "$out1" '"schemaVersion"[[:space:]]*:[[:space:]]*1' \
  || ! contains_regex "$out1" '"protocol"[[:space:]]*:[[:space:]]*1'; then
  ok=0; why="capabilities --json rc=${rc1}"
fi
for cap in streamInputs inputCache execStream serviceStream hostCacheReport hostDrain workerToken backupSchedules workerDrain backfillChunking; do
  if ! contains_fixed "$out1" "\"${cap}\""; then ok=0; why="${why:+$why; }missing capability ${cap}"; fi
done
run_cli_step "$CURR_BIN" "$PREV_ADDR" capabilities
rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_fixed "$out2" "daemon: version=${PREV_VERSION}" || ! contains_fixed "$out2" "protocol=1"; then
  ok=0; why="${why:+$why; }capabilities human rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI decoded previous daemon ${PREV_VERSION} capability document (daemonVersion, protocol range, all advertised daemon capabilities) without errors."
else
  case_finish "fail" "capability fallback document failed: ${why:-unknown}"
fi

case_begin "cur-cli-repo-commit-file-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI repository/commit/file round-trip against previous daemon" "current-cli-previous-daemon"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-repo; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "created repo cur-repo"; then ok=0; why="repo create rc=${rc1}"; fi
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-repo@master; rc2=$STEP_RC; out2=$LAST_OUT
cid=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$cid" ]; then ok=0; why="${why:+$why; }commit start rc=${rc2}"; fi
if [ -n "$cid" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-repo@${cid}:hello.txt" "$PAYLOAD_CUR"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$cid"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }commit finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file get cur-repo@master:hello.txt; rc5=$STEP_RC; out5=$LAST_OUT
  if [ "$rc5" -ne 0 ] || ! cmp -s "$out5" "$PAYLOAD_CUR"; then ok=0; why="${why:+$why; }file get mismatch rc=${rc5}"; fi
  run_cli_step "$CURR_BIN" "$PREV_ADDR" repo list --json; rc6=$STEP_RC; out6=$LAST_OUT
  if [ "$rc6" -ne 0 ] || ! contains_regex "$out6" '"name"[[:space:]]*:[[:space:]]*"cur-repo"'; then ok=0; why="${why:+$why; }repo list rc=${rc6}"; fi
else
  ok=0; why="${why:+$why; }no commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI created repo/commit, wrote and read hello.txt on previous daemon (commit ${cid})."
else
  case_finish "fail" "repository/commit/file round-trip failed: ${why:-unknown}"
fi

case_begin "cur-cli-status-ps-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI status and ps JSON against previous daemon" "current-cli-previous-daemon"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" status; rc1=$STEP_RC; out1=$LAST_OUT
if [ "$rc1" -ne 0 ] || ! contains_fixed "$out1" "$PREV_VERSION"; then ok=0; why="status rc=${rc1}"; fi
run_cli_step "$CURR_BIN" "$PREV_ADDR" ps --json; rc2=$STEP_RC; out2=$LAST_OUT
if [ "$rc2" -ne 0 ] || ! contains_regex "$out2" '^[[:space:]]*\[' || ! contains_regex "$out2" '\]'; then ok=0; why="${why:+$why; }ps --json rc=${rc2}"; fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI status showed previous daemon ${PREV_VERSION} and ps --json decoded the legacy job list."
else
  case_finish "fail" "status/ps contract failed: ${why:-unknown}"
fi

case_begin "cur-cli-promotion-plan-legacy-response-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI decodes previous daemon promotion plan response missing v0.3.31 additive fields" "current-cli-previous-daemon"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-promo-plan; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-promo-plan@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-promo-plan@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create cur-promo-plan target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put cur-promo-plan@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan cur-promo-plan@master --to cur-promo-plan@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  if [ "$rc7" -ne 0 ] || ! contains_regex "$out7" '"applyable"[[:space:]]*:[[:space:]]*true' \
    || ! contains_regex "$out7" '"action"[[:space:]]*:[[:space:]]*"promote"' \
    || ! contains_fixed "$out7" '"planHash"'; then
    ok=0; why="${why:+$why; }promote plan rc=${rc7}"
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI decoded the previous daemon's legacy promotion plan response and reported an applyable plan."
else
  case_finish "fail" "legacy promotion plan decode failed: ${why:-unknown}"
fi

case_begin "cur-cli-promotion-apply-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI promotion apply existing workflow against previous daemon" "current-cli-previous-daemon"
ok=1; why=""; result_head=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create cur-promo-apply; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { ok=0; why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start cur-promo-apply@master; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then ok=0; why="${why:+$why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "cur-promo-apply@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { ok=0; why="${why:+$why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { ok=0; why="${why:+$why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create cur-promo-apply target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { ok=0; why="${why:+$why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put cur-promo-apply@master:feature.txt "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { ok=0; why="${why:+$why; }feature file put rc=${rc6}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan cur-promo-apply@master --to cur-promo-apply@target --json; rc7=$STEP_RC; out7=$LAST_OUT
  exp_head=$(extract_json_field_16hex "$out7" "expectedDestinationHead")
  if [ "$rc7" -ne 0 ] || [ -z "$exp_head" ]; then
    ok=0; why="${why:+$why; }plan rc=${rc7} expectedDestinationHead missing"
  else
    run_cli_step "$CURR_BIN" "$PREV_ADDR" promote apply cur-promo-apply@master --to cur-promo-apply@target --expect-head "$exp_head" --idempotency-key 0123456789abcdef0123456789abcdef --json; rc8=$STEP_RC; out8=$LAST_OUT
    result_head=$(extract_json_field_16hex "$out8" "resultingHead")
    if [ "$rc8" -ne 0 ] || ! contains_regex "$out8" '"action"[[:space:]]*:[[:space:]]*"promote"' || [ -z "$result_head" ]; then
      ok=0; why="${why:+$why; }promote apply rc=${rc8}"
    else
      run_cli_step "$CURR_BIN" "$PREV_ADDR" branch list cur-promo-apply; rc9=$STEP_RC; out9=$LAST_OUT
      if [ "$rc9" -ne 0 ] || ! contains_fixed "$out9" "$result_head"; then
        ok=0; why="${why:+$why; }branch list missing resultingHead rc=${rc9}"
      fi
    fi
  fi
else
  ok=0; why="${why:+$why; }no base commit id"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI promotion plan/apply succeeded against the previous daemon; target branch advanced to ${result_head}."
else
  case_finish "fail" "promotion apply against previous daemon failed: ${why:-unknown}"
fi

case_begin "cur-cli-backup-verify-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "pass" "current CLI backup from previous daemon verifies with current verifier" "current-cli-previous-daemon"
archive="$WORK/backups/cur-cli-prev-daemon.tar.gz"
ok=1; why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" backup "$archive"; rc1=$STEP_RC
if [ "$rc1" -ne 0 ] || ! file_nonempty "$archive"; then ok=0; why="backup rc=${rc1}"; fi
run_local_step "$CURR_BIN" backup verify "$archive"; rc2=$STEP_RC; out2=$LAST_OUT; err2=$LAST_ERR
if [ "$rc2" -ne 0 ] || ! combined_contains_fixed "$out2" "$err2" "verified" || ! combined_contains_fixed "$out2" "$err2" "sandman-backup v1"; then
  ok=0; why="${why:+$why; }verify rc=${rc2}"
fi
if [ "$ok" -eq 1 ]; then
  case_finish "pass" "current CLI downloaded a previous-daemon backup archive; current verifier accepted it as sandman-backup v1."
else
  case_finish "fail" "backup/verify failed: ${why:-unknown}"
fi

case_begin "cur-cli-missing-job-error-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "fail" "current CLI surfaces the previous daemon's readable 404 job error" "current-cli-previous-daemon"
run_cli_step "$CURR_BIN" "$PREV_ADDR" job inspect missing-job
rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
if [ "$rc" -eq 0 ]; then
  case_finish "pass" "current CLI unexpectedly succeeded inspecting missing-job on previous daemon." "false"
elif combined_contains_regex "$out" "$err" 'job "missing-job" not found' && combined_contains_fixed "$out" "$err" "(404)"; then
  case_finish "fail" "current CLI received explicit readable 404 from previous daemon (exit ${rc})." "true"
else
  case_finish "fail" "current CLI exited ${rc} without the expected missing-job 404 wording." "false"
fi

override_expected="fail"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then override_expected="unsupported"; fi
case_begin "cur-cli-promotion-override-plan-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "$override_expected" "current CLI promotion override plan is explicitly refused by previous daemon (no silent fallback)" "current-cli-previous-daemon"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous daemon (${PREV_TAG}) already supports promotion override fields; the unknown-field refusal precondition applies only to older releases." "true"
else
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote plan promo@master --to promo@target --override-actor ops --override-reason reason
  rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
  if [ "$rc" -eq 0 ]; then
    case_finish "pass" "previous daemon unexpectedly accepted promotion override plan request." "false"
  elif combined_contains_fixed "$out" "$err" 'unknown field "override"' && combined_contains_fixed "$out" "$err" "promote plan"; then
    case_finish "fail" "previous daemon explicitly rejected unknown promotion plan field \"override\" (exit ${rc}); current CLI surfaced the error with no fallback." "true"
  else
    case_finish "fail" "previous daemon exited ${rc} but error did not identify the unsupported override field." "false"
  fi
fi

override_expected="fail"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then override_expected="unsupported"; fi
case_begin "cur-cli-promotion-override-apply-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "$override_expected" "current CLI promotion override apply is explicitly refused by previous daemon before mutation" "current-cli-previous-daemon"
if [ "$PREV_SUPPORTS_PROMOTION_OVERRIDES" -eq 1 ]; then
  case_finish "unsupported" "Previous daemon (${PREV_TAG}) already supports promotion override fields; the unknown-field refusal precondition applies only to older releases." "true"
else
override_repo="cur-promo-override"
setup_ok=1; setup_why=""
run_cli_step "$CURR_BIN" "$PREV_ADDR" repo create "$override_repo"; rc1=$STEP_RC
[ "$rc1" -eq 0 ] || { setup_ok=0; setup_why="repo create rc=${rc1}"; }
run_cli_step "$CURR_BIN" "$PREV_ADDR" commit start "${override_repo}@master"; rc2=$STEP_RC; out2=$LAST_OUT
base=$(extract_first_commit_id "$out2")
if [ "$rc2" -ne 0 ] || [ -z "$base" ]; then setup_ok=0; setup_why="${setup_why:+$setup_why; }base commit rc=${rc2}"; fi
if [ -n "$base" ]; then
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "${override_repo}@${base}:base.txt" "$PAYLOAD_BASE"; rc3=$STEP_RC
  [ "$rc3" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }base file put rc=${rc3}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" commit finish "$base"; rc4=$STEP_RC
  [ "$rc4" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }base finish rc=${rc4}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" branch create "$override_repo" target "$base"; rc5=$STEP_RC
  [ "$rc5" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }branch create rc=${rc5}"; }
  run_cli_step "$CURR_BIN" "$PREV_ADDR" file put "${override_repo}@master:feature.txt" "$PAYLOAD_FEATURE"; rc6=$STEP_RC
  [ "$rc6" -eq 0 ] || { setup_ok=0; setup_why="${setup_why:+$setup_why; }feature file put rc=${rc6}"; }
else
  setup_ok=0; setup_why="${setup_why:+$setup_why; }no base commit id"
fi
if [ "$setup_ok" -ne 1 ]; then
  case_finish "fail" "override apply setup failed: ${setup_why:-unknown}" "false"
else
  run_cli_step "$CURR_BIN" "$PREV_ADDR" promote apply "${override_repo}@master" --to "${override_repo}@target" --expect-head "$base" --idempotency-key 0123456789abcdef0123456789abcdef --override-actor ops --override-reason reason
  rc=$STEP_RC; out=$LAST_OUT; err=$LAST_ERR
  if [ "$rc" -eq 0 ]; then
    case_finish "pass" "previous daemon unexpectedly accepted promotion override apply request." "false"
  elif ! combined_contains_fixed "$out" "$err" 'unknown field "override"' || ! combined_contains_fixed "$out" "$err" "promote apply"; then
    case_finish "fail" "previous daemon exited ${rc} but error did not identify the unsupported override field." "false"
  else
    run_cli_step "$CURR_BIN" "$PREV_ADDR" branch list "$override_repo"; rc_after=$STEP_RC; out_after=$LAST_OUT
    if [ "$rc_after" -ne 0 ] || ! contains_regex "$out_after" "^target[[:space:]]+${base}\$"; then
      case_finish "fail" "override apply was rejected (exit ${rc}) but target branch was not preserved at ${base} (branch list rc=${rc_after})." "false"
    else
      case_finish "fail" "previous daemon explicitly rejected unknown promotion apply field \"override\" (exit ${rc}); target branch remained at ${base} (no mutation, no silent fallback)." "true"
    fi
  fi
fi
fi

case_begin "cur-cli-absent-capabilities-endpoint-prev-daemon" "sandman-ajr" "current-cli-previous-daemon" "$CURR_TAG/current" "$PREV_TAG" "unsupported" "absent /api/v1/capabilities fallback cannot be executed because v0.3.30 already serves the endpoint" "current-cli-previous-daemon"
case_step curl -fsS "http://${PREV_ADDR}/api/v1/capabilities"
rc=$STEP_RC; out=$LAST_OUT
if [ "$rc" -eq 0 ] && contains_regex "$out" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"'; then
  case_finish "unsupported" "Previous daemon ${PREV_TAG} already serves /api/v1/capabilities (daemonVersion=${PREV_VERSION}); an absent-endpoint fallback is not exercisable with this release pair. Older pre-capability releases lack -no-mdns/-bind and are not started by this isolated harness; current CLI capability decoding is covered by cur-cli-capabilities-prev-daemon." "true"
else
  case_finish "fail" "precondition failed: previous daemon did not expose the expected /api/v1/capabilities document (rc=${rc})." "false"
fi
  return 0
}
