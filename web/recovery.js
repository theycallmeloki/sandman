// Read-only failed-job recovery summary normalization for the dashboard job
// view. Mirrors web/dataset.js: keep the wire summary deterministic, default
// arrays rather than fabricating values, and fail closed when an older daemon
// omits recovery or a reader does not understand the schema version.

function recObj(v) {
  return v && typeof v === "object" && !Array.isArray(v) ? v : {};
}

function recArr(v) {
  return Array.isArray(v) ? v : [];
}

function recStr(v) {
  return v === undefined || v === null ? "" : String(v);
}

function recNum(v, fallback = 0) {
  const n = Number(v);
  return Number.isFinite(n) ? n : fallback;
}

function recBool(v) {
  return v === true;
}

function recOrder(a, b) {
  const x = recStr(a);
  const y = recStr(b);
  return x < y ? -1 : x > y ? 1 : 0;
}

function recReasons(v) {
  const seen = new Set();
  const out = [];
  for (const raw of recArr(v)) {
    const o = recObj(raw);
    const reason = { code: recStr(o.code), blocking: recBool(o.blocking), message: recStr(o.message) };
    if (!reason.code && !reason.message) continue;
    const key = reason.code + "\u0000" + reason.message;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(reason);
  }
  out.sort((a, b) => recOrder(a.code, b.code) || recOrder(a.message, b.message));
  return out;
}

function recWarnings(v) {
  const seen = new Set();
  const out = [];
  for (const raw of recArr(v)) {
    const o = recObj(raw);
    const warning = { code: recStr(o.code), message: recStr(o.message) };
    if (!warning.code && !warning.message) continue;
    const key = warning.code + "\u0000" + warning.message;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(warning);
  }
  out.sort((a, b) => recOrder(a.code, b.code) || recOrder(a.message, b.message));
  return out;
}

function recQuarantine(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const q = recObj(raw);
  const out = {
    repository: recStr(q.repository),
    branch: recStr(q.branch),
    pathPrefix: recStr(q.pathPrefix),
    commit: recStr(q.commit),
    error: recStr(q.error),
  };
  if (!out.repository && !out.branch && !out.pathPrefix && !out.commit && !out.error) return null;
  return out;
}

// recoveryModel returns a render-ready recovery summary for a failed or
// killed job, or null when the daemon did not emit a supported summary.
export function recoveryModel(job) {
  const raw = job && job.recovery;
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  if (recNum(raw.schemaVersion, 0) !== 1) return null;
  const state = recStr(raw.state);
  if (state !== "failure" && state !== "killed") return null;

  const failure = recObj(raw.failure);
  const counts = recObj(raw.counts);
  const output = recObj(raw.output);
  const promotion = recObj(raw.promotion);
  const preserved = recObj(raw.preserved);

  const actions = [];
  for (const item of recArr(raw.suggestedActions)) {
    const a = recObj(item);
    const action = {
      kind: recStr(a.kind),
      label: recStr(a.label),
      command: recStr(a.command),
      safetyNote: recStr(a.safetyNote),
    };
    if (!action.kind && !action.label && !action.command) continue;
    actions.push(action);
  }

  return {
    schemaVersion: 1,
    jobId: recStr(raw.jobId),
    pipeline: recStr(raw.pipeline),
    pipelineVersion: recNum(raw.pipelineVersion),
    state,
    failure: {
      category: recStr(failure.category) || "unknown",
      reason: recStr(failure.reason),
      categorySource: recStr(failure.categorySource) || "unknown",
    },
    counts: {
      total: recNum(counts.total),
      processed: recNum(counts.processed),
      recovered: recNum(counts.recovered),
      failed: recNum(counts.failed),
      skipped: recNum(counts.skipped),
      remaining: recNum(counts.remaining),
    },
    output: {
      state: recStr(output.state) || "unknown",
      commit: recStr(output.commit),
      branch: recStr(output.branch),
      lifecycle: recStr(output.lifecycle),
      publication: recStr(output.publication),
      partial: recBool(output.partial),
      empty: recBool(output.empty),
      reason: recStr(output.reason),
    },
    promotion: {
      status: recStr(promotion.status) || "unknown",
      classification: recStr(promotion.classification) || "unverified",
      productionEligible: recBool(promotion.productionEligible),
      policy: recStr(promotion.policy) || "require",
      destinationEvaluated: recBool(promotion.destinationEvaluated),
      reasons: recReasons(promotion.reasons),
      warnings: recWarnings(promotion.warnings),
    },
    preserved: {
      datumResults: recBool(preserved.datumResults),
      successfulDatums: recNum(preserved.successfulDatums),
      outputCommit: recStr(preserved.outputCommit),
      outputLifecycle: recStr(preserved.outputLifecycle),
      quarantine: recQuarantine(preserved.quarantine),
      manifestId: recStr(preserved.manifestId),
      logsAvailable: recBool(preserved.logsAvailable),
    },
    suggestedActions: actions,
  };
}
