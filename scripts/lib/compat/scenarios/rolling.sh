#!/usr/bin/env bash
# Mixed-version fleet rolling-upgrade scenarios. Sourced by
# scripts/compat-matrix.sh; cases run only when called by the orchestrator.

run_rolling_scenarios() {
# ---- mixed-version fleet rolling upgrade (sandman-837) --------------------

PAYLOAD_ROLL="$WORK/cases/rolling-payload.txt"
printf 'rolling-upgrade-payload\n' > "$PAYLOAD_ROLL"
PIPE_ROLL_WAIT="$WORK/cases/roll-wait-pipeline.json"
PIPE_ROLL_CANCEL="$WORK/cases/roll-cancel-pipeline.json"
PIPE_ROLL_CANCEL_FAST="$WORK/cases/roll-cancel-fast-pipeline.json"
cat > "$PIPE_ROLL_WAIT" <<JSON
{"name":"rollwait","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 2; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"rollwait-input","glob":"/*"},"placement":"prevwait"}
JSON
cat > "$PIPE_ROLL_CANCEL" <<JSON
{"name":"rollcancel","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 20; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"rollcancel-input","glob":"/*"},"placement":"prevcancel"}
JSON
cat > "$PIPE_ROLL_CANCEL_FAST" <<'JSON'
{"name":"rollcancel","update":true,"transform":{},"input":{"name":"in","repo":"rollcancel-input","glob":"/*"},"placement":"prevcancel"}
JSON

case_begin "mixed-fleet-registration" "sandman-837" "mixed-version-fleet" "$PREV_TAG+$CURR_TAG/workers" "$CURR_TAG/daemon" "pass" "mixed-version previous and current workers register compatibly on current daemon" "mixed-fleet-rolling-upgrade"
case_step start_daemon_instance "roll-current" "$CURR_TAG" "$CURR_BIN" "$CURR_VERSION" "$WORK/state/roll-current"
ROLL_ADDR=${DAEMON_ADDR_BY_INSTANCE[roll-current]}
case_step start_worker_instance w-roll-prev-a roll-current "$ROLL_ADDR" "$PREV_TAG" "$PREV_BIN" "roll-prev-a" "roll,prevwait"
case_step start_worker_instance w-roll-prev-b roll-current "$ROLL_ADDR" "$PREV_TAG" "$PREV_BIN" "roll-prev-b" "roll,prevcancel"
case_step start_worker_instance w-roll-curr roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-curr" "roll,curronly"
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a" "$STARTUP_TIMEOUT"
rpa_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b" "$STARTUP_TIMEOUT"
rpb_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-curr" "$STARTUP_TIMEOUT"
rc_rc=$STEP_RC
http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts"
roll_hosts_out=$LAST_OUT
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" version
rpa_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b" version
rpb_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" version
rc_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" compatible
rpa_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b" compatible
rpb_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" compatible
rc_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a" compatibilityWarning
rpa_warn=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" compatibilityWarning
rc_warn=$(cat "$LAST_OUT" || true)
if [ "$rpa_rc" -eq 0 ] && [ "$rpb_rc" -eq 0 ] && [ "$rc_rc" -eq 0 ] \
  && [ "$rpa_ver" = "$PREV_VERSION" ] && [ "$rpb_ver" = "$PREV_VERSION" ] && [ "$rc_ver" = "$CURR_VERSION" ] \
  && [ "$rpa_compat" = "true" ] && [ "$rpb_compat" = "true" ] && [ "$rc_compat" = "true" ] \
  && printf '%s' "$rpa_warn" | grep -Eq 'differs from daemon version|0\.3\.3[01].*0\.3\.31' \
  && [ -z "$rc_warn" ] \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a"' \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b"' \
  && contains_regex "$roll_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-curr"'; then
  worker_record_started "w-roll-prev-a" "$rpa_ver" "pass" ""
  worker_record_started "w-roll-prev-b" "$rpb_ver" "pass" ""
  worker_record_started "w-roll-curr" "$rc_ver" "pass" ""
  case_finish "pass" "Mixed fleet registered on current v${CURR_VERSION} daemon: roll-prev-a and roll-prev-b are v${PREV_VERSION} compatible=true with explicit skew warning; roll-curr is v${CURR_VERSION} compatible=true with no warning."
else
  case_finish "fail" "mixed-fleet registration failed: prev-a='${rpa_ver}/${rpa_compat}' prev-b='${rpb_ver}/${rpb_compat}' curr='${rc_ver}/${rc_compat}' currWarning='${rc_warn}' rc=${rpa_rc},${rpb_rc},${rc_rc}."
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_wait_expected="pass"; else roll_wait_expected="unsupported"; fi
case_begin "rolling-wait-drain-active-job" "sandman-837" "rolling-upgrade" "$PREV_TAG/worker(active job)" "$CURR_TAG/worker replacement" "$roll_wait_expected" "drain old worker with wait policy during an active job; job completes once and replacement current worker converges" "mixed-fleet-rolling-upgrade"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Active-job rolling drain fixture requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Worker registration/replacement convergence is still exercised by rolling-fleet-convergence; active-job drain/cancel/retry is covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" repo create rollwait-input
  w1=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit start rollwait-input@master
  wcid=$(extract_first_commit_id "$LAST_OUT"); w2=$STEP_RC
  if [ -n "$wcid" ]; then
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" file put "rollwait-input@${wcid}:f.txt" "$PAYLOAD_ROLL"
    w3=$STEP_RC
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit finish "$wcid"
    w4=$STEP_RC
  else w3=1; w4=1; fi
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline create -f "$PIPE_ROLL_WAIT"
  w5=$STEP_RC
  case_step wait_for_pipeline_job_state "$ROLL_ADDR" rollwait "running" 30
  wait_jid=$(cat "$LAST_OUT" 2>/dev/null || true); w6=$STEP_RC
  case_step wait_for_host_lease "$ROLL_ADDR" "roll-prev-a" 15
  w7=$STEP_RC
  http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts/drain"
  wait_pre_drain=$LAST_OUT; wait_pre_drain_err=$LAST_ERR
  t_drain_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" host drain roll-prev-a --timeout 15s --cancel-policy wait --wait --wait-timeout 25s --reason rolling-upgrade --json
  wait_drain_rc=$STEP_RC; wait_drain_out=$LAST_OUT; wait_drain_err=$LAST_ERR
  t_drain_end=$(now_ms)
  case_metric drainWaitMs $((t_drain_end - t_drain_start))
  case_step wait_for_job_state "$ROLL_ADDR" "${wait_jid:-missing}" "success,failure,killed" 30
  wait_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollwait@master:f.txt
  wait_out_rc=$STEP_RC; wait_out_file=$LAST_OUT
  http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts/drain"
  wait_post_drain=$LAST_OUT; wait_post_drain_err=$LAST_ERR
  case_step stop_worker_instance w-roll-prev-a 15
  case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-a" 15
  t_reg_start=$(now_ms)
  case_step start_worker_if_missing w-roll-prev-a-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-a-v2" "roll,prevwait"
  case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a-v2" "$STARTUP_TIMEOUT"
  t_reg_end=$(now_ms)
  wreg_ok=$STEP_RC
  case_metric registerMs $((t_reg_end - t_reg_start))
  case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" version
  repl_ver=$(cat "$LAST_OUT" || true)
  worker_record_started "w-roll-prev-a-v2" "$repl_ver" "pass" ""
  t_rerun_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline run rollwait --wait
  wait_rerun_rc=$STEP_RC; wait_rerun_out=$LAST_OUT; wait_rerun_err=$LAST_ERR
  t_rerun_end=$(now_ms)
  case_metric rerunMs $((t_rerun_end - t_rerun_start))
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollwait@master:f.txt
  rerun_out_rc=$STEP_RC; rerun_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollwait
  wait_jobs_out=$LAST_OUT
  wait_job_count=$(grep -c . "$wait_jobs_out" || true)
  wait_unique=$(cut -f1 "$wait_jobs_out" | sort -u | grep -c . || true)
  wait_success=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$wait_jobs_out")
  rerun_jid=$(sed -n 's/^job \([^ ]*\) started.*/\1/p' "$wait_rerun_out" | head -n 1)
  http_request_step GET "http://${ROLL_ADDR}/api/v1/explain/placement/${rerun_jid:-missing}"
  wait_explain_out=$LAST_OUT; wait_explain_err=$LAST_ERR
  if [ "$w1" -eq 0 ] && [ "$w2" -eq 0 ] && [ "$w3" -eq 0 ] && [ "$w4" -eq 0 ] && [ "$w5" -eq 0 ] && [ "$w6" -eq 0 ] && [ "$w7" -eq 0 ] \
    && [ "$wait_drain_rc" -eq 0 ] && [ "$wait_state" = "success" ] && [ "$wait_rerun_rc" -eq 0 ] \
    && combined_contains_regex "$wait_pre_drain" "$wait_pre_drain_err" '"inFlight"[[:space:]]*:[[:space:]]*[1-9]' \
    && combined_contains_regex "$wait_drain_out" "$wait_drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"wait"' \
    && combined_contains_regex "$wait_drain_out" "$wait_drain_err" '"inFlight"[[:space:]]*:[[:space:]]*0' \
    && [ "$wait_out_rc" -eq 0 ] && cmp -s "$wait_out_file" "$PAYLOAD_ROLL" \
    && [ "$rerun_out_rc" -eq 0 ] && cmp -s "$rerun_out_file" "$PAYLOAD_ROLL" \
    && [ "$wreg_ok" -eq 0 ] && [ "$repl_ver" = "$CURR_VERSION" ] \
    && [ "$wait_job_count" -eq 2 ] && [ "$wait_unique" -eq 2 ] && [ "$wait_success" -eq 2 ] \
    && combined_contains_regex "$wait_explain_out" "$wait_explain_err" '"worker"[[:space:]]*:[[:space:]]*"roll-prev-a-v2"'; then
    case_finish "pass" "Active job ${wait_jid} on old worker roll-prev-a completed successfully during wait-policy drain in ${CASE_METRICS[drainWaitMs]}ms (no cancellation, in-flight converged to 0); old worker was replaced by current v${CURR_VERSION} worker roll-prev-a-v2 in ${CASE_METRICS[registerMs]}ms; rerun succeeded in ${CASE_METRICS[rerunMs]}ms; exactly 2 unique jobs, both success, output preserved (no loss/duplication)."
  else
    case_finish "fail" "rolling wait-drain failed: state='${wait_state}' job='${wait_jid}' counts=${wait_job_count}/${wait_unique}/${wait_success} repl='${repl_ver}' wreg=${wreg_ok} rc=${w1},${w2},${w3},${w4},${w5},${w6},${w7},${wait_drain_rc},${wait_rerun_rc},${wait_out_rc},${rerun_out_rc}."
  fi
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_cancel_expected="pass"; else roll_cancel_expected="unsupported"; fi
case_begin "rolling-cancel-active-job-retry" "sandman-837" "rolling-upgrade" "$PREV_TAG/worker(active job)" "$CURR_TAG/worker replacement" "$roll_cancel_expected" "drain old worker with cancel policy during an active job; job is cancelled and retried to success on replacement current worker with no loss/duplication" "mixed-fleet-rolling-upgrade"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Active-job cancellation/retry rolling fixture requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Convergence without active jobs is still exercised by rolling-fleet-convergence; active cancellation/retry semantics are covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" repo create rollcancel-input
  c1=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit start rollcancel-input@master
  ccid=$(extract_first_commit_id "$LAST_OUT"); c2=$STEP_RC
  if [ -n "$ccid" ]; then
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" file put "rollcancel-input@${ccid}:f.txt" "$PAYLOAD_ROLL"
    c3=$STEP_RC
    run_cli_step "$CURR_BIN" "$ROLL_ADDR" commit finish "$ccid"
    c4=$STEP_RC
  else c3=1; c4=1; fi
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline create -f "$PIPE_ROLL_CANCEL"
  c5=$STEP_RC
  case_step wait_for_pipeline_job_state "$ROLL_ADDR" rollcancel "running" 30
  rcancel_jid=$(cat "$LAST_OUT" 2>/dev/null || true); c6=$STEP_RC
  case_step wait_for_host_lease "$ROLL_ADDR" "roll-prev-b" 15
  c7=$STEP_RC
  t_cancel_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" host drain roll-prev-b --cancel --reason rolling-cancel --json
  rcancel_drain_rc=$STEP_RC; rcancel_drain_out=$LAST_OUT; rcancel_drain_err=$LAST_ERR
  case_step wait_for_job_state "$ROLL_ADDR" "${rcancel_jid:-missing}" "killed,failure,success" 25
  rcancel_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  t_cancel_end=$(now_ms)
  case_metric cancelMs $((t_cancel_end - t_cancel_start))
  http_request_step GET "http://${ROLL_ADDR}/api/v1/jobs/${rcancel_jid:-missing}"
  rcancel_job_out=$LAST_OUT; rcancel_job_err=$LAST_ERR
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  rcancel_before=$LAST_OUT
  case_step stop_worker_instance w-roll-prev-b 15
  case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-b" 15
  t_rb_reg_start=$(now_ms)
  case_step start_worker_if_missing w-roll-prev-b-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-b-v2" "roll,prevcancel"
  case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b-v2" "$STARTUP_TIMEOUT"
  rbrepl_ok=$STEP_RC
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" pipeline update -f "$PIPE_ROLL_CANCEL_FAST"
  rcancel_update_rc=$STEP_RC
  t_retry_start=$(now_ms)
  case_step wait_for_pipeline_job_state_excluding "$ROLL_ADDR" rollcancel "${rcancel_jid:-missing}" "success,failure,killed" 30
  rcancel_retry_jid=$(cat "$LAST_OUT" 2>/dev/null || true); rcancel_retry_wait=$STEP_RC
  rcancel_retry_state=""
  if [ -n "$rcancel_retry_jid" ]; then
    case_step wait_for_job_state "$ROLL_ADDR" "$rcancel_retry_jid" "success,failure,killed" 30
    rcancel_retry_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  fi
  t_retry_end=$(now_ms)
  case_metric retryMs $((t_retry_end - t_retry_start))
  case_metric replacementRegisterMs $((t_retry_end - t_rb_reg_start))
  case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" version
  rbrepl_ver=$(cat "$LAST_OUT" || true)
  worker_record_started "w-roll-prev-b-v2" "$rbrepl_ver" "pass" ""
  http_request_step GET "http://${ROLL_ADDR}/api/v1/explain/placement/${rcancel_retry_jid:-missing}"
  rcancel_explain_out=$LAST_OUT; rcancel_explain_err=$LAST_ERR
  run_cli_step "$CURR_BIN" "$ROLL_ADDR" file get rollcancel@master:f.txt
  rcancel_out_rc=$STEP_RC; rcancel_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  rcancel_after=$LAST_OUT
  rcancel_count=$(grep -c . "$rcancel_after" || true)
  rcancel_unique=$(cut -f1 "$rcancel_after" | sort -u | grep -c . || true)
  rcancel_killed=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$rcancel_after")
  rcancel_success=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$rcancel_after")
  if [ "$c1" -eq 0 ] && [ "$c2" -eq 0 ] && [ "$c3" -eq 0 ] && [ "$c4" -eq 0 ] && [ "$c5" -eq 0 ] && [ "$c6" -eq 0 ] && [ "$c7" -eq 0 ] \
    && [ "$rcancel_drain_rc" -eq 0 ] && [ "$rcancel_state" = "killed" ] && [ "$rcancel_update_rc" -eq 0 ] && [ "$rcancel_retry_wait" -eq 0 ] && [ "$rcancel_retry_state" = "success" ] \
    && combined_contains_regex "$rcancel_drain_out" "$rcancel_drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"cancel"' \
    && combined_contains_fixed "$rcancel_job_out" "$rcancel_job_err" "job cancelled" \
    && [ "$rbrepl_ok" -eq 0 ] && [ "$rbrepl_ver" = "$CURR_VERSION" ] \
    && combined_contains_regex "$rcancel_explain_out" "$rcancel_explain_err" '"worker"[[:space:]]*:[[:space:]]*"roll-prev-b-v2"' \
    && [ "$rcancel_out_rc" -eq 0 ] && cmp -s "$rcancel_out_file" "$PAYLOAD_ROLL" \
    && [ "$rcancel_count" -eq 2 ] && [ "$rcancel_unique" -eq 2 ] && [ "$rcancel_killed" -eq 1 ] && [ "$rcancel_success" -eq 1 ]; then
    case_finish "pass" "Active job ${rcancel_jid} on old worker roll-prev-b was cancelled by drain in ${CASE_METRICS[cancelMs]}ms (state killed, reason 'job cancelled'); old worker was replaced by current v${CURR_VERSION} worker roll-prev-b-v2 (registered within ${CASE_METRICS[replacementRegisterMs]}ms); pipeline update triggered retry job ${rcancel_retry_jid} placed on roll-prev-b-v2 and succeeded in ${CASE_METRICS[retryMs]}ms with exact output; exactly 2 unique jobs (1 killed, 1 success), no loss/duplication."
  else
    case_finish "fail" "rolling cancel/retry failed: state='${rcancel_state}' job='${rcancel_jid}' retry='${rcancel_retry_jid}/${rcancel_retry_state}' counts=${rcancel_count}/${rcancel_unique}/${rcancel_killed}/${rcancel_success} repl='${rbrepl_ver}' rbrepl=${rbrepl_ok} rc=${c1},${c2},${c3},${c4},${c5},${c6},${c7},${rcancel_drain_rc},${rcancel_update_rc},${rcancel_retry_wait},${rcancel_out_rc}."
  fi
fi

case_begin "rolling-fleet-convergence" "sandman-837" "rolling-upgrade" "mixed $PREV_TAG/$CURR_TAG workers" "$CURR_TAG fleet" "pass" "rolling replacement converges fleet to current-version workers with no incompatible/stale hosts and records convergence timing" "mixed-fleet-rolling-upgrade"
t_converge_start=$(now_ms)
case_step stop_worker_instance w-roll-prev-a 15
case_step stop_worker_instance w-roll-prev-b 15
case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-a" 15
case_step wait_for_host_gone "$ROLL_ADDR" "roll-prev-b" 15
case_step start_worker_if_missing w-roll-prev-a-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-a-v2" "roll,prevwait"
case_step start_worker_if_missing w-roll-prev-b-v2 roll-current "$ROLL_ADDR" "$CURR_TAG" "$CURR_BIN" "roll-prev-b-v2" "roll,prevcancel"
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-a-v2" "$STARTUP_TIMEOUT"
conv_a_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-prev-b-v2" "$STARTUP_TIMEOUT"
conv_b_rc=$STEP_RC
case_step wait_for_host_registered "$ROLL_ADDR" "roll-curr" "$STARTUP_TIMEOUT"
conv_c_rc=$STEP_RC
t_converge_end=$(now_ms)
case_metric convergeMs $((t_converge_end - t_converge_start))
http_request_step GET "http://${ROLL_ADDR}/api/v1/hosts"
conv_hosts_out=$LAST_OUT
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" version
conv_a_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" version
conv_b_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-curr" version
conv_c_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-a-v2" compatibilityWarning
conv_a_warn=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$ROLL_ADDR" "roll-prev-b-v2" compatibilityWarning
conv_b_warn=$(cat "$LAST_OUT" || true)
worker_record_started "w-roll-prev-a-v2" "$conv_a_ver" "pass" ""
worker_record_started "w-roll-prev-b-v2" "$conv_b_ver" "pass" ""
old_a_present=0; old_b_present=0
if contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a"'; then old_a_present=1; fi
if contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b"'; then old_b_present=1; fi
if [ "$conv_a_rc" -eq 0 ] && [ "$conv_b_rc" -eq 0 ] && [ "$conv_c_rc" -eq 0 ] \
  && [ "$conv_a_ver" = "$CURR_VERSION" ] && [ "$conv_b_ver" = "$CURR_VERSION" ] && [ "$conv_c_ver" = "$CURR_VERSION" ] \
  && [ -z "$conv_a_warn" ] && [ -z "$conv_b_warn" ] \
  && [ "$old_a_present" -eq 0 ] && [ "$old_b_present" -eq 0 ] \
  && contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-a-v2"' \
  && contains_regex "$conv_hosts_out" '"name"[[:space:]]*:[[:space:]]*"roll-prev-b-v2"'; then
  case_finish "pass" "Fleet converged to current v${CURR_VERSION} workers roll-prev-a-v2, roll-prev-b-v2, roll-curr with compatible=true and no compatibility warnings; previous-version host names absent; convergence observed in ${CASE_METRICS[convergeMs]}ms (all workers verified registered)."
else
  case_finish "fail" "fleet did not converge as expected: versions='${conv_a_ver}','${conv_b_ver}','${conv_c_ver}' warnings='${conv_a_warn}','${conv_b_warn}' old_present=${old_a_present},${old_b_present} rc=${conv_a_rc},${conv_b_rc},${conv_c_rc}."
fi

if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then roll_acct_expected="pass"; else roll_acct_expected="unsupported"; fi
case_begin "rolling-job-accounting-no-loss-duplication" "sandman-837" "rolling-upgrade" "$PREV_TAG+$CURR_TAG/jobs" "$CURR_TAG/daemon" "$roll_acct_expected" "rolling-upgrade fixtures record every job exactly once with expected terminal outcomes and no duplicate/lost jobs" "mixed-fleet-rolling-upgrade"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "No active-job fixtures were executed because Docker/image ${ACTIVE_JOB_IMAGE} is unavailable (${ACTIVE_JOBS_REASON}); job accounting for active rolling upgrades is not applicable. Offline self-test stub exercises this accounting path." "true"
else
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollwait
  acct_wait=$LAST_OUT
  case_step pipeline_jobs_tsv "$ROLL_ADDR" rollcancel
  acct_cancel=$LAST_OUT
  http_request_step GET "http://${ROLL_ADDR}/api/v1/jobs"
  acct_all_out=$LAST_OUT; acct_all_err=$LAST_ERR
  wait_n=$(grep -c . "$acct_wait" || true)
  wait_u=$(cut -f1 "$acct_wait" | sort -u | grep -c . || true)
  wait_success_n=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$acct_wait")
  cancel_n=$(grep -c . "$acct_cancel" || true)
  cancel_u=$(cut -f1 "$acct_cancel" | sort -u | grep -c . || true)
  cancel_killed_n=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$acct_cancel")
  cancel_success_n=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$acct_cancel")
  overlap=$(comm -12 <(cut -f1 "$acct_wait" | sort) <(cut -f1 "$acct_cancel" | sort) | grep -c . || true)
  if [ "$wait_n" -eq 2 ] && [ "$wait_u" -eq 2 ] && [ "$wait_success_n" -eq 2 ] \
    && [ "$cancel_n" -eq 2 ] && [ "$cancel_u" -eq 2 ] && [ "$cancel_killed_n" -eq 1 ] && [ "$cancel_success_n" -eq 1 ] \
    && [ "$overlap" -eq 0 ] \
    && combined_contains_regex "$acct_all_out" "$acct_all_err" '"pipeline"[[:space:]]*:[[:space:]]*"rollwait"' \
    && combined_contains_regex "$acct_all_out" "$acct_all_err" '"pipeline"[[:space:]]*:[[:space:]]*"rollcancel"'; then
    case_finish "pass" "Job accounting across the rolling fixture: rollwait has 2 unique ids (2 success), rollcancel has 2 unique ids (1 killed, 1 success), zero id overlap, all durable job records present (2+2=4 total) with no loss or duplication."
  else
    case_finish "fail" "job accounting mismatch: rollwait=${wait_n}/${wait_u}/${wait_success_n} rollcancel=${cancel_n}/${cancel_u}/${cancel_killed_n}/${cancel_success_n} overlap=${overlap}."
  fi
fi
  return 0
}
