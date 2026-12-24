// Read-only incremental execution/cache explanation normalization for the
// dashboard job and datum views. Mirrors web/recovery.js: deterministic,
// defaults arrays/objects, preserves explicit unknown/null counters, keeps
// server bounds visible, and fails closed on a missing or unsupported schema
// so missing evidence is never rendered as a fabricated cache hit.

export const INCREMENTAL_SCHEMA_VERSION = 1;
export const INCREMENTAL_DISPLAY_LIMIT = 50;

const PROVENANCE_VALUES = ["observed", "inferred", "unknown"];

const MISMATCH_FIELDS = [
  "pipelineVersion",
  "specCommit",
  "transformHash",
  "imageDigest",
  "execConfigHash",
];

function incObj(v) {
  return v && typeof v === "object" && !Array.isArray(v) ? v : {};
}

function incArr(v) {
  return Array.isArray(v) ? v : [];
}

function incStr(v) {
  return v === undefined || v === null ? "" : String(v);
}

function incNum(v, fallback = 0) {
  const n = Number(v);
  return Number.isFinite(n) ? n : fallback;
}

function incNullableNum(v) {
  if (v === undefined || v === null || v === "") return null;
  const n = Number(v);
  return Number.isFinite(n) ? n : null;
}

function incBool(v) {
  return v === true;
}

function incOrder(a, b) {
  const x = incStr(a);
  const y = incStr(b);
  return x < y ? -1 : x > y ? 1 : 0;
}

function incGaps(v) {
  const seen = new Set();
  const out = [];
  for (const raw of incArr(v)) {
    const g = incObj(raw);
    const gap = { code: incStr(g.code), subject: incStr(g.subject), message: incStr(g.message) };
    if (!gap.code && !gap.subject && !gap.message) continue;
    const key = gap.code + "\u0000" + gap.subject + "\u0000" + gap.message;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(gap);
  }
  out.sort((a, b) => incOrder(a.code, b.code) || incOrder(a.subject, b.subject) || incOrder(a.message, b.message));
  return out;
}

function incEvidence(v) {
  const seen = new Set();
  const out = [];
  for (const raw of incArr(v)) {
    const e = incObj(raw);
    const ev = { kind: incStr(e.kind), id: incStr(e.id), target: incStr(e.target) };
    if (!ev.kind && !ev.id && !ev.target) continue;
    const key = ev.kind + "\u0000" + ev.id + "\u0000" + ev.target;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(ev);
  }
  out.sort((a, b) => incOrder(a.kind, b.kind) || incOrder(a.id, b.id) || incOrder(a.target, b.target));
  return out;
}

function incMismatchFields(v) {
  const raw = incArr(v).map(incStr).filter(Boolean);
  const present = new Set(raw);
  const out = [];
  for (const field of MISMATCH_FIELDS) {
    if (present.has(field)) out.push(field);
  }
  const extras = raw.filter((f) => !MISMATCH_FIELDS.includes(f));
  extras.sort(incOrder);
  for (const field of extras) {
    if (!out.includes(field)) out.push(field);
  }
  return out;
}

function incReasonCounts(v) {
  const merged = new Map();
  for (const raw of incArr(v)) {
    const r = incObj(raw);
    const code = incStr(r.code);
    if (!code) continue;
    merged.set(code, (merged.get(code) || 0) + incNum(r.count));
  }
  const out = [];
  for (const [code, count] of merged.entries()) {
    if (count > 0) out.push({ code, count });
  }
  out.sort((a, b) => incOrder(a.code, b.code));
  return out;
}

function incObservedDecision(raw) {
  if (raw === undefined || raw === null) return null;
  const d = incObj(raw);
  const reason = incStr(d.reason);
  const source = incStr(d.source);
  if (!incBool(d.recorded) && !reason && !source) return null;
  return {
    recorded: incBool(d.recorded),
    reason,
    source,
    priorJobId: incStr(d.priorJobId),
    previousOutcome: incStr(d.previousOutcome),
    previousOutputCommit: incStr(d.previousOutputCommit),
    mismatchFields: incMismatchFields(d.mismatchFields),
  };
}

function incRelatedHistory(raw) {
  if (raw === undefined || raw === null) return null;
  const d = incObj(raw);
  const jobId = incStr(d.jobId);
  const outcome = incStr(d.outcome);
  const outputCommit = incStr(d.outputCommit);
  if (!jobId && !outcome && !outputCommit) return null;
  // Related history is by contract always inferred; it never presents as
  // observed regardless of a malformed server value.
  return { provenance: "inferred", jobId, outcome, outputCommit };
}

function incDatum(raw) {
  const d = incObj(raw);
  const provenance = incStr(d.provenance);
  return {
    datumId: incStr(d.datumId),
    outcome: incStr(d.outcome),
    reasonCode: incStr(d.reasonCode),
    source: incStr(d.source),
    provenance: PROVENANCE_VALUES.includes(provenance) ? provenance : "",
    inputHash: incStr(d.inputHash),
    previousJobId: incStr(d.previousJobId),
    previousOutcome: incStr(d.previousOutcome),
    previousOutputCommit: incStr(d.previousOutputCommit),
    carriedFromJob: incStr(d.carriedFromJob),
    carriedFromOutputCommit: incStr(d.carriedFromOutputCommit),
    mismatchFields: incMismatchFields(d.mismatchFields),
    evidence: incEvidence(d.evidence),
    observedDecision: incObservedDecision(d.observedDecision),
    relatedHistory: incRelatedHistory(d.relatedHistory),
  };
}

// incrementalDatumModel normalizes one per-datum incremental reason (the
// `incremental` object on DatumInfo). Returns null when the daemon did not
// include a usable explanation.
export function incrementalDatumModel(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const d = incObj(raw);
  if (!incStr(d.datumId) && !incStr(d.reasonCode) && !incStr(d.outcome)) return null;
  return incDatum(d);
}

// incrementalModel normalizes the job-level incremental explanation. Returns
// null when the block is absent or uses an unsupported schema version; a
// supported block with available:false is preserved so the view can show the
// explicit unavailable state and gaps.
export function incrementalModel(job) {
  const raw = job && job.incremental;
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  if (incNum(raw.schemaVersion, 0) !== INCREMENTAL_SCHEMA_VERSION) return null;

  const policy = incObj(raw.cachePolicy);
  const identity = incObj(raw.executionIdentity);
  const counts = incObj(raw.counts);
  const transfer = incObj(raw.transferCache);

  const datums = [];
  for (const item of incArr(raw.datums)) {
    const d = incDatum(item);
    if (!d.datumId && !d.reasonCode && !d.outcome) continue;
    datums.push(d);
  }
  const gaps = incGaps(raw.gaps);
  const truncated = incBool(raw.datumsTruncated);
  const complete = raw.complete === undefined ? gaps.length === 0 && !truncated : incBool(raw.complete);

  return {
    schemaVersion: INCREMENTAL_SCHEMA_VERSION,
    available: incBool(raw.available),
    cachePolicy: {
      mode: incStr(policy.mode),
      namespace: incStr(policy.namespace),
    },
    executionIdentity: {
      pipelineVersion: incNum(identity.pipelineVersion),
      specCommit: incStr(identity.specCommit),
      transformHash: incStr(identity.transformHash),
      imageDigest: incStr(identity.imageDigest),
      execConfigHash: incStr(identity.execConfigHash),
      complete: incBool(identity.complete),
    },
    counts: {
      total: incNum(counts.total),
      processed: incNum(counts.processed),
      recovered: incNum(counts.recovered),
      failed: incNum(counts.failed),
      skipped: incNum(counts.skipped),
      remaining: incNum(counts.remaining),
      byReason: incReasonCounts(counts.byReason),
    },
    datums,
    datumsTruncated: truncated,
    historyScanTruncated: incBool(raw.historyScanTruncated),
    historyScanUsed: incBool(raw.historyScanUsed),
    historyScanNotNeeded: incBool(raw.historyScanNotNeeded),
    historyScanRecordsRead: incNum(raw.historyScanRecordsRead),
    transferCache: {
      available: incBool(transfer.available),
      known: incBool(transfer.known),
      source: incStr(transfer.source),
      hits: incNullableNum(transfer.hits),
      misses: incNullableNum(transfer.misses),
      bytesSaved: incNullableNum(transfer.bytesSaved),
      corruptions: incNullableNum(transfer.corruptions),
      evictions: incNullableNum(transfer.evictions),
      gaps: incGaps(transfer.gaps),
    },
    gaps,
    complete,
  };
}

// incrementalDisplayDatums returns the bounded datum rows the dashboard
// renders; counts and the truncated flags still cover the full server set.
export function incrementalDisplayDatums(model, limit = INCREMENTAL_DISPLAY_LIMIT) {
  if (!model || !Array.isArray(model.datums)) return [];
  const max = Number.isFinite(Number(limit)) && Number(limit) > 0 ? Math.floor(Number(limit)) : INCREMENTAL_DISPLAY_LIMIT;
  return model.datums.slice(0, max);
}

export function incrementalEvidenceText(evidence) {
  return incArr(evidence)
    .map((e) => {
      const ev = incObj(e);
      const kind = incStr(ev.kind);
      const id = incStr(ev.id);
      const target = incStr(ev.target);
      return kind + (id ? ":" + id : "") + (target ? "@" + target : "");
    })
    .filter(Boolean)
    .join(", ");
}
