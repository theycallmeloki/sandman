#!/usr/bin/env bash
# Worker-to-daemon compatibility scenarios (previous worker -> current daemon
# and current worker -> previous daemon, including capability refusal). Sourced
# by scripts/compat-matrix.sh; cases run only when called by the orchestrator.

run_previous_worker_current_daemon_cases() {
# ---- previous worker -> current daemon (sandman-4nk) ----------------------

PAYLOAD_PREVW="$WORK/cases/prev-worker-payload.txt"
printf 'previous-worker-on-current-daemon\n' > "$PAYLOAD_PREVW"
PIPE_PREVW="$WORK/cases/prev-worker-pipeline.json"
cat > "$PIPE_PREVW" <<'JSON'
{"name":"prevw-copy","transform":{},"input":{"name":"in","repo":"prevw-input","glob":"/*"},"placement":"compat-prev"}
JSON

case_begin "prev-worker-current-daemon-register" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "pass" "previous release worker registers with current daemon and negotiates compatible protocol with version-skew warning" "previous-worker-current-daemon"
case_step start_worker_instance w-prev-4nk current "$CURR_ADDR" "$PREV_TAG" "$PREV_BIN" "prev-worker" "compat-prev"
case_step wait_for_host_registered "$CURR_ADDR" "prev-worker" "$STARTUP_TIMEOUT"
prevw_reg_rc=$STEP_RC
http_request_step GET "http://${CURR_ADDR}/api/v1/hosts"
hosts_out=$LAST_OUT
case_step json_get_host_field "$CURR_ADDR" "prev-worker" version
ver_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" protocol
proto_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" streamInputs
stream_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" compatible
compat_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "prev-worker" compatibilityWarning
warning_field=$(cat "$LAST_OUT" || true)
if [ "$prevw_reg_rc" -eq 0 ] && contains_regex "$hosts_out" '"name"[[:space:]]*:[[:space:]]*"prev-worker"' \
  && [ "$ver_field" = "$PREV_VERSION" ] && [ "$proto_field" = "1" ] && [ "$stream_field" = "true" ] \
  && [ "$compat_field" = "true" ] && printf '%s' "$warning_field" | grep -Eq '0\.3\.30.*0\.3\.31|differs from daemon version'; then
  worker_record_started "w-prev-4nk" "$ver_field" "pass" ""
  case_finish "pass" "Previous v${PREV_VERSION} worker registered on current v${CURR_VERSION} daemon as version=${ver_field} protocol=${proto_field} streamInputs=${stream_field} compatible=${compat_field} with explicit version-skew warning."
else
  worker_record_started "w-prev-4nk" "$ver_field" "fail" "registration fields incomplete"
  case_finish "fail" "previous worker registration did not negotiate as expected (version='${ver_field}' protocol='${proto_field}' streamInputs='${stream_field}' compatible='${compat_field}' warning='${warning_field}')."
fi

case_begin "prev-worker-current-daemon-legacy-registration" "sandman-4nk" "legacy-worker-registration" "legacy registration shape (protocol/version/capabilities omitted)" "$CURR_TAG/daemon" "pass" "legacy host registration shape is accepted with legacyProtocol warning and no fabricated version/protocol" "previous-worker-current-daemon"
http_request_step POST "http://${CURR_ADDR}/api/v1/hosts" '{"name":"legacy-registered","addr":"127.0.0.1:59999","labels":["legacy"],"streamInputs":true}'
legacy_post_out=$LAST_OUT; legacy_post_err=$LAST_ERR; legacy_post_rc=$STEP_RC
legacy_status=$(http_status "$legacy_post_out" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" legacyProtocol
legacy_proto_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" compatible
legacy_compat_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" version
legacy_version_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" protocol
legacy_protocol_field=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$CURR_ADDR" "legacy-registered" compatibilityWarning
legacy_warning_field=$(cat "$LAST_OUT" || true)
if [ "$legacy_post_rc" -eq 0 ] && [ "$legacy_status" = "200" ] \
  && combined_contains_fixed "$legacy_post_out" "$legacy_post_err" '"legacyProtocol":true' \
  && [ "$legacy_proto_field" = "true" ] && [ "$legacy_compat_field" = "true" ] \
  && [ -z "$legacy_version_field" ] && [ -z "$legacy_protocol_field" ] \
  && printf '%s' "$legacy_warning_field" | grep -Fq "legacy worker protocol"; then
  case_finish "pass" "Legacy-shaped registration (no version/protocol/capabilities) accepted by current daemon with legacyProtocol=true, compatible=true, explicit legacy warning, and empty version/protocol. Actual v${PREV_VERSION} worker sends protocol 1 (verified in prev-worker-current-daemon-register)."
else
  case_finish "fail" "legacy registration precondition failed: status='${legacy_status}' legacyProtocol='${legacy_proto_field}' compatible='${legacy_compat_field}' version='${legacy_version_field}' protocol='${legacy_protocol_field}' warning='${legacy_warning_field}'."
fi

case_begin "prev-worker-current-daemon-placement-execution" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "pass" "current daemon places and executes a job on the previous worker" "previous-worker-current-daemon"
run_cli_step "$CURR_BIN" "$CURR_ADDR" repo create prevw-input
step1_rc=$STEP_RC
run_cli_step "$CURR_BIN" "$CURR_ADDR" commit start prevw-input@master
prevw_cid=$(extract_first_commit_id "$LAST_OUT")
step2_rc=$STEP_RC
if [ -n "$prevw_cid" ]; then
  run_cli_step "$CURR_BIN" "$CURR_ADDR" file put "prevw-input@${prevw_cid}:f.txt" "$PAYLOAD_PREVW"
  step3_rc=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" commit finish "$prevw_cid"
  step4_rc=$STEP_RC
else
  step3_rc=1; step4_rc=1
fi
run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline create -f "$PIPE_PREVW"
step5_rc=$STEP_RC
case_step wait_for_pipeline_job_state "$CURR_ADDR" prevw-copy "running,queued,success,failure,killed" 30
prevw_jid=$(cat "$LAST_OUT" 2>/dev/null || true)
step6_rc=$STEP_RC
prevw_state=""
if [ -n "$prevw_jid" ]; then
  case_step wait_for_job_state "$CURR_ADDR" "$prevw_jid" "success,failure,killed" 60
  prevw_state=$(cat "$LAST_OUT" 2>/dev/null || true)
fi
run_cli_step "$CURR_BIN" "$CURR_ADDR" file get prevw-copy@master:f.txt
file_out_rc=$STEP_RC
prevw_out_file=$LAST_OUT
http_request_step GET "http://${CURR_ADDR}/api/v1/explain/placement/${prevw_jid:-missing}"
explain_out=$LAST_OUT; explain_err=$LAST_ERR
case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-copy
prevw_jobs_out=$LAST_OUT
prevw_job_count=$(grep -c . "$prevw_jobs_out" || true)
if [ "$step1_rc" -eq 0 ] && [ "$step2_rc" -eq 0 ] && [ "$step3_rc" -eq 0 ] && [ "$step4_rc" -eq 0 ] \
  && [ "$step5_rc" -eq 0 ] && [ "$step6_rc" -eq 0 ] && [ "$prevw_state" = "success" ] \
  && [ "$file_out_rc" -eq 0 ] && cmp -s "$prevw_out_file" "$PAYLOAD_PREVW" \
  && combined_contains_regex "$explain_out" "$explain_err" '"worker"[[:space:]]*:[[:space:]]*"prev-worker"' \
  && [ "$prevw_job_count" -eq 1 ]; then
  case_finish "pass" "Current daemon created pipeline prevw-copy (placement compat-prev), auto-dispatched job ${prevw_jid} to previous v${PREV_VERSION} worker prev-worker, job succeeded with exact output, explain placement named prev-worker (workerKind worker), and exactly 1 job recorded."
else
  case_finish "fail" "previous worker placement/execution failed: state='${prevw_state}' job='${prevw_jid}' jobs=${prevw_job_count} explain_rc=${STEP_RC} output_rc=${file_out_rc} steps=${step1_rc},${step2_rc},${step3_rc},${step4_rc},${step5_rc},${step6_rc}."
fi

PIPE_PREVW_CANCEL="$WORK/cases/prev-worker-cancel-pipeline.json"
PIPE_PREVW_FAST="$WORK/cases/prev-worker-fast-pipeline.json"
cat > "$PIPE_PREVW_CANCEL" <<JSON
{"name":"prevw-cancel","transform":{"image":"${ACTIVE_JOB_IMAGE}","cmd":["sh","-c","sleep 20; cat \\"\$in/f.txt\\" > \\"\$OUT/f.txt\\""]},"input":{"name":"in","repo":"prevw-cancel-input","glob":"/*"},"placement":"compat-prev"}
JSON
cat > "$PIPE_PREVW_FAST" <<'JSON'
{"name":"prevw-cancel","update":true,"transform":{},"input":{"name":"in","repo":"prevw-cancel-input","glob":"/*"},"placement":"compat-prev"}
JSON
if [ "$ACTIVE_JOBS_AVAILABLE" -eq 1 ]; then prevw_cancel_expected="pass"; else prevw_cancel_expected="unsupported"; fi
case_begin "prev-worker-current-daemon-cancel-retry" "sandman-4nk" "previous-worker-current-daemon" "$PREV_TAG/worker" "$CURR_TAG/daemon" "$prevw_cancel_expected" "active job on previous worker is cancelled by host drain and retried to success after undrain" "previous-worker-current-daemon"
case_step active_job_precondition
if [ "$STEP_RC" -ne 0 ]; then
  case_finish "unsupported" "Drain cancellation/retry of an active job on the actual previous worker requires Docker with image ${ACTIVE_JOB_IMAGE}: ${ACTIVE_JOBS_REASON}. Registration, placement, and no-Docker execution are covered by prev-worker-current-daemon-register/placement-execution; cancellation contract is covered by the offline self-test stub." "true"
else
  run_cli_step "$CURR_BIN" "$CURR_ADDR" repo create prevw-cancel-input
  r1=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" commit start prevw-cancel-input@master
  c1=$(extract_first_commit_id "$LAST_OUT"); r2=$STEP_RC
  if [ -n "$c1" ]; then
    run_cli_step "$CURR_BIN" "$CURR_ADDR" file put "prevw-cancel-input@${c1}:f.txt" "$PAYLOAD_PREVW"
    r3=$STEP_RC
    run_cli_step "$CURR_BIN" "$CURR_ADDR" commit finish "$c1"
    r4=$STEP_RC
  else r3=1; r4=1; fi
  run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline create -f "$PIPE_PREVW_CANCEL"
  r5=$STEP_RC
  case_step wait_for_pipeline_job_state "$CURR_ADDR" prevw-cancel "running" 30
  cancel_jid=$(cat "$LAST_OUT" 2>/dev/null || true); r6=$STEP_RC
  case_step wait_for_host_lease "$CURR_ADDR" "prev-worker" 15
  r7=$STEP_RC
  t_cancel_start=$(now_ms)
  run_cli_step "$CURR_BIN" "$CURR_ADDR" host drain prev-worker --cancel --reason compat-cancel --json
  drain_rc=$STEP_RC; drain_out=$LAST_OUT; drain_err=$LAST_ERR
  case_step wait_for_job_state "$CURR_ADDR" "${cancel_jid:-missing}" "killed,failure,success" 25
  cancel_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  t_cancel_end=$(now_ms)
  case_metric cancelMs $((t_cancel_end - t_cancel_start))
  http_request_step GET "http://${CURR_ADDR}/api/v1/jobs/${cancel_jid:-missing}"
  cancelled_job_out=$LAST_OUT; cancelled_job_err=$LAST_ERR
  case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-cancel
  cancel_jobs_before=$LAST_OUT
  run_cli_step "$CURR_BIN" "$CURR_ADDR" host undrain prev-worker --json
  undrain_rc=$STEP_RC
  run_cli_step "$CURR_BIN" "$CURR_ADDR" pipeline update -f "$PIPE_PREVW_FAST"
  update_rc=$STEP_RC
  t_retry_start=$(now_ms)
  case_step wait_for_pipeline_job_state_excluding "$CURR_ADDR" prevw-cancel "${cancel_jid:-missing}" "success,failure,killed" 30
  retry_jid=$(cat "$LAST_OUT" 2>/dev/null || true); retry_wait_rc=$STEP_RC
  retry_state=""
  if [ -n "$retry_jid" ]; then
    case_step wait_for_job_state "$CURR_ADDR" "$retry_jid" "success,failure,killed" 30
    retry_state=$(cat "$LAST_OUT" 2>/dev/null || true)
  fi
  t_retry_end=$(now_ms)
  case_metric retryMs $((t_retry_end - t_retry_start))
  run_cli_step "$CURR_BIN" "$CURR_ADDR" file get prevw-cancel@master:f.txt
  cancel_out_rc=$STEP_RC; cancel_out_file=$LAST_OUT
  case_step pipeline_jobs_tsv "$CURR_ADDR" prevw-cancel
  cancel_jobs_after=$LAST_OUT
  after_count=$(grep -c . "$cancel_jobs_after" || true)
  success_count=$(awk -F '\t' '$2 == "success" { n++ } END { print n+0 }' "$cancel_jobs_after")
  killed_count=$(awk -F '\t' '$2 == "killed" { n++ } END { print n+0 }' "$cancel_jobs_after")
  unique_ids=$(cut -f1 "$cancel_jobs_after" | sort -u | grep -c . || true)
  if [ "$r1" -eq 0 ] && [ "$r2" -eq 0 ] && [ "$r3" -eq 0 ] && [ "$r4" -eq 0 ] && [ "$r5" -eq 0 ] && [ "$r6" -eq 0 ] && [ "$r7" -eq 0 ] \
    && [ "$drain_rc" -eq 0 ] && [ "$undrain_rc" -eq 0 ] && [ "$update_rc" -eq 0 ] && [ "$retry_wait_rc" -eq 0 ] && [ "$retry_state" = "success" ] \
    && [ "$cancel_state" = "killed" ] \
    && combined_contains_regex "$drain_out" "$drain_err" '"cancelPolicy"[[:space:]]*:[[:space:]]*"cancel"' \
    && ( combined_contains_fixed "$drain_out" "$drain_err" "\"cancelledJobs\":[\"${cancel_jid}\"]" || combined_contains_fixed "$drain_out" "$drain_err" "$cancel_jid" ) \
    && combined_contains_fixed "$cancelled_job_out" "$cancelled_job_err" "job cancelled" \
    && [ "$cancel_out_rc" -eq 0 ] && cmp -s "$cancel_out_file" "$PAYLOAD_PREVW" \
    && [ "$after_count" -eq 2 ] && [ "$unique_ids" -eq 2 ] && [ "$killed_count" -eq 1 ] && [ "$success_count" -eq 1 ]; then
    case_finish "pass" "Active job ${cancel_jid} on previous worker was drained with cancel policy, settled killed (reason 'job cancelled') in ${CASE_METRICS[cancelMs]}ms, retried after undrain+pipeline update as job ${retry_jid} (success) in ${CASE_METRICS[retryMs]}ms with exact output; pipeline recorded exactly 2 unique jobs (1 killed, 1 success), no loss/duplication."
  else
    case_finish "fail" "cancel/retry contract failed: cancel_state='${cancel_state}' cancel_jid='${cancel_jid}' retry='${retry_jid}/${retry_state}' counts=${after_count}/${unique_ids} killed=${killed_count} success=${success_count} rc=${r1},${r2},${r3},${r4},${r5},${r6},${r7},${drain_rc},${undrain_rc},${update_rc},${retry_wait_rc} output_rc=${cancel_out_rc}."
  fi
fi
  return 0
}

run_current_worker_previous_daemon_cases() {
# ---- current worker -> previous daemon (sandman-ihj) ----------------------

case_begin "cur-worker-prev-daemon-register" "sandman-ihj" "current-worker-previous-daemon" "$CURR_TAG/worker" "$PREV_TAG/daemon" "pass" "current release worker registers with previous daemon and negotiates additive compatibility with version-skew warning" "current-worker-previous-daemon"
case_step start_worker_instance w-curr-ihj previous "$PREV_ADDR" "$CURR_TAG" "$CURR_BIN" "curr-worker" "compat-curr"
case_step wait_for_host_registered "$PREV_ADDR" "curr-worker" "$STARTUP_TIMEOUT"
ihj_reg_rc=$STEP_RC
http_request_step GET "http://${PREV_ADDR}/api/v1/hosts"
ihj_hosts_out=$LAST_OUT
case_step json_get_host_field "$PREV_ADDR" "curr-worker" version
ihj_ver=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" protocol
ihj_proto=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" compatible
ihj_compat=$(cat "$LAST_OUT" || true)
case_step json_get_host_field "$PREV_ADDR" "curr-worker" compatibilityWarning
ihj_warning=$(cat "$LAST_OUT" || true)
http_request_step GET "http://${PREV_ADDR}/api/v1/capabilities"
ihj_caps_out=$LAST_OUT; ihj_caps_err=$LAST_ERR
if [ "$ihj_reg_rc" -eq 0 ] && [ "$ihj_ver" = "$CURR_VERSION" ] && [ "$ihj_proto" = "1" ] && [ "$ihj_compat" = "true" ] \
  && printf '%s' "$ihj_warning" | grep -Eq 'differs from daemon version|0\.3\.3[01].*0\.3\.30' \
  && combined_contains_regex "$ihj_caps_out" "$ihj_caps_err" '"daemonVersion"[[:space:]]*:[[:space:]]*"'"${PREV_VERSION}"'"'; then
  worker_record_started "w-curr-ihj" "$ihj_ver" "pass" ""
  case_finish "pass" "Current v${CURR_VERSION} worker registered on previous v${PREV_VERSION} daemon as version=${ihj_ver} protocol=${ihj_proto} compatible=${ihj_compat} with explicit version-skew warning; previous daemon capability document served alongside."
else
  worker_record_started "w-curr-ihj" "$ihj_ver" "fail" "registration fields incomplete"
  case_finish "fail" "current worker registration on previous daemon failed verification: version='${ihj_ver}' protocol='${ihj_proto}' compatible='${ihj_compat}' warning='${ihj_warning}'."
fi

PIPE_CURW="$WORK/cases/curr-worker-pipeline.json"
cat > "$PIPE_CURW" <<'JSON'
{"name":"curw-copy","transform":{},"input":{"name":"in","repo":"curw-input","glob":"/*"},"placement":"compat-curr"}
JSON
case_begin "cur-worker-prev-daemon-placement-execution" "sandman-ihj" "current-worker-previous-daemon" "$CURR_TAG/worker" "$PREV_TAG/daemon" "pass" "previous daemon places and executes a job on the current worker (additive protocol compatibility)" "current-worker-previous-daemon"
run_cli_step "$PREV_BIN" "$PREV_ADDR" repo create curw-input
q1=$STEP_RC
run_cli_step "$PREV_BIN" "$PREV_ADDR" commit start curw-input@master
curw_cid=$(extract_first_commit_id "$LAST_OUT"); q2=$STEP_RC
if [ -n "$curw_cid" ]; then
  run_cli_step "$PREV_BIN" "$PREV_ADDR" file put "curw-input@${curw_cid}:f.txt" "$PAYLOAD_PREVW"
  q3=$STEP_RC
  run_cli_step "$PREV_BIN" "$PREV_ADDR" commit finish "$curw_cid"
  q4=$STEP_RC
else q3=1; q4=1; fi
run_cli_step "$PREV_BIN" "$PREV_ADDR" pipeline create -f "$PIPE_CURW"
q5=$STEP_RC
case_step wait_for_pipeline_job_state "$PREV_ADDR" curw-copy "running,queued,success,failure,killed" 30
curw_jid=$(cat "$LAST_OUT" 2>/dev/null || true); q6=$STEP_RC
curw_state=""
if [ -n "$curw_jid" ]; then
  case_step wait_for_job_state "$PREV_ADDR" "$curw_jid" "success,failure,killed" 60
  curw_state=$(cat "$LAST_OUT" 2>/dev/null || true)
fi
run_cli_step "$PREV_BIN" "$PREV_ADDR" file get curw-copy@master:f.txt
curw_out_rc=$STEP_RC; curw_out_file=$LAST_OUT
if [ "$q1" -eq 0 ] && [ "$q2" -eq 0 ] && [ "$q3" -eq 0 ] && [ "$q4" -eq 0 ] && [ "$q5" -eq 0 ] && [ "$q6" -eq 0 ] \
  && [ "$curw_state" = "success" ] && [ "$curw_out_rc" -eq 0 ] && cmp -s "$curw_out_file" "$PAYLOAD_PREVW"; then
  case_finish "pass" "Previous v${PREV_VERSION} daemon dispatched job ${curw_jid} to current v${CURR_VERSION} worker (placement compat-curr); job succeeded with exact output."
else
  case_finish "fail" "current worker execution on previous daemon failed: state='${curw_state}' job='${curw_jid}' rc=${q1},${q2},${q3},${q4},${q5},${q6},${curw_out_rc}."
fi

case_begin "cur-worker-prev-daemon-refuse-protocol" "sandman-ihj" "capability-refusal" "incompatible protocol 2 worker declaration" "$PREV_TAG/daemon" "fail" "previous daemon refuses unsupported worker protocol 2 with HTTP 426 before registry mutation" "current-worker-previous-daemon"
http_request_step POST "http://${PREV_ADDR}/api/v1/hosts" '{"name":"incompatible-proto","addr":"127.0.0.1:59998","labels":["compat"],"streamInputs":true,"version":"0.3.31","protocol":2,"capabilities":["streamInputs"]}'
proto_refuse_out=$LAST_OUT; proto_refuse_err=$LAST_ERR; proto_refuse_rc=$STEP_RC
proto_status=$(http_status "$proto_refuse_out" || true)
case_step host_registered "$PREV_ADDR" "incompatible-proto"
proto_present_rc=$STEP_RC
if [ "$proto_refuse_rc" -eq 0 ] && [ "$proto_status" = "426" ] \
  && combined_contains_fixed "$proto_refuse_out" "$proto_refuse_err" "incompatible worker protocol" \
  && combined_contains_fixed "$proto_refuse_out" "$proto_refuse_err" "protocol 2" \
  && [ "$proto_present_rc" -ne 0 ]; then
  case_finish "fail" "Previous daemon ${PREV_TAG} refused protocol 2 with HTTP 426 'incompatible worker protocol: worker protocol 2 is not supported...' and did not register the host. Actual v${CURR_VERSION} worker declares protocol 1; explicit refusal is pinned with an incompatible declaration against the actual previous daemon." "true"
else
  case_finish "fail" "protocol refusal had unexpected result: status='${proto_status}' host_present_rc=${proto_present_rc} rc=${proto_refuse_rc}." "false"
fi

case_begin "cur-worker-prev-daemon-refuse-major" "sandman-ihj" "capability-refusal" "major-version 1.0.0 worker declaration" "$PREV_TAG/daemon" "fail" "previous daemon refuses major-version 1.0.0 worker with HTTP 426 before registry mutation" "current-worker-previous-daemon"
http_request_step POST "http://${PREV_ADDR}/api/v1/hosts" '{"name":"incompatible-major","addr":"127.0.0.1:59997","labels":["compat"],"streamInputs":true,"version":"1.0.0","protocol":1,"capabilities":["streamInputs"]}'
major_refuse_out=$LAST_OUT; major_refuse_err=$LAST_ERR; major_refuse_rc=$STEP_RC
major_status=$(http_status "$major_refuse_out" || true)
case_step host_registered "$PREV_ADDR" "incompatible-major"
major_present_rc=$STEP_RC
if [ "$major_refuse_rc" -eq 0 ] && [ "$major_status" = "426" ] \
  && combined_contains_fixed "$major_refuse_out" "$major_refuse_err" "incompatible worker protocol" \
  && combined_contains_regex "$major_refuse_out" "$major_refuse_err" 'major 1.*daemon version|has major 1' \
  && [ "$major_present_rc" -ne 0 ]; then
  case_finish "fail" "Previous daemon ${PREV_TAG} refused major-version 1.0.0 worker declaration with HTTP 426 'incompatible worker protocol: ... has major 1 ...' and did not register the host. Actual v${CURR_VERSION} worker shares major 0 and is accepted with a skew warning as recorded in cur-worker-prev-daemon-register." "true"
else
  case_finish "fail" "major-version refusal had unexpected result: status='${major_status}' host_present_rc=${major_present_rc} rc=${major_refuse_rc}." "false"
fi
  return 0
}
