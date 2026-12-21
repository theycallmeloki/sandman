// Pure dataset-page helpers shared by the routed view, the app shell, and
// node tests. No Vue imports and no DOM access: hash construction/parsing,
// query-state encoding, idempotency keys, and the promotion request payloads
// reviewed by the Promote/Rollback tabs live here so the action boundary stays
// deterministic and testable without a browser.

export const DATASET_TABS = [
  { value: "browse", label: "Browse" },
  { value: "preview", label: "Preview" },
  { value: "compare", label: "Compare" },
  { value: "lineage", label: "Lineage" },
  { value: "quality", label: "Quality" },
  { value: "history", label: "History" },
  { value: "consumers", label: "Consumers" },
  { value: "promote", label: "Promote" },
  { value: "rollback", label: "Rollback" },
];

const TAB_VALUES = new Set(DATASET_TABS.map((t) => t.value));

export function datasetTab(raw) {
  const t = String(raw || "").toLowerCase();
  return TAB_VALUES.has(t) ? t : "browse";
}

function safeDecode(s) {
  try {
    return decodeURIComponent(String(s || "").replace(/\+/g, " "));
  } catch {
    return String(s || "");
  }
}

export function parseDatasetQuery(qs) {
  const out = {};
  const raw = String(qs || "").replace(/^\?/, "");
  if (!raw) return out;
  for (const part of raw.split("&")) {
    if (!part) continue;
    const i = part.indexOf("=");
    const k = safeDecode(i < 0 ? part : part.slice(0, i));
    const v = safeDecode(i < 0 ? "" : part.slice(i + 1));
    if (k) out[k] = v;
  }
  return out;
}

export function encodeDatasetQuery(query) {
  const parts = [];
  for (const [k, v] of Object.entries(query || {})) {
    if (v === undefined || v === null || v === "") continue;
    parts.push(encodeURIComponent(k) + "=" + encodeURIComponent(String(v)));
  }
  return parts.join("&");
}

export function datasetHref(repo, ref, tab = "browse", query = {}) {
  const t = datasetTab(tab);
  let href = "#/datasets/" + encodeURIComponent(repo) + "/" + encodeURIComponent(ref) + "/" + t;
  const qs = encodeDatasetQuery(query);
  if (qs) href += "?" + qs;
  return href;
}

// DATASET_ROUTE_RE matches the hash-router path for a dataset page. The ref
// is percent-encoded by datasetHref so branch/tag names containing "/" stay
// inside one path segment.
export const DATASET_ROUTE_RE = /^#\/datasets\/([^/?#]+)\/([^/?#]+)(?:\/([^/?#]+))?(?:\?(.*))?$/;

export function datasetRouteProps(m) {
  return {
    repo: safeDecode(m[1]),
    ref: safeDecode(m[2]),
    tab: datasetTab(m[3]),
    qs: m[4] || "",
  };
}

export function datasetFileHref(repo, ref, path, rev) {
  const q = { path };
  if (rev) q.rev = rev;
  return datasetHref(repo, ref, "preview", q);
}

export function formatBytes(n) {
  const v = Number(n) || 0;
  if (v < 1024) return v + " B";
  if (v < 1024 * 1024) return (v / 1024).toFixed(1) + " KiB";
  if (v < 1024 * 1024 * 1024) return (v / (1024 * 1024)).toFixed(1) + " MiB";
  return (v / (1024 * 1024 * 1024)).toFixed(2) + " GiB";
}

export function shortHash(h) {
  const s = String(h || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s;
}

// newIdempotencyKey returns a random 32-hex key. It is generated once when a
// confirmed apply is opened and reused verbatim for retries.
export function newIdempotencyKey() {
  const b = new Uint8Array(16);
  if (globalThis.crypto && globalThis.crypto.getRandomValues) {
    globalThis.crypto.getRandomValues(b);
  } else {
    for (let i = 0; i < b.length; i++) b[i] = Math.floor(Math.random() * 256);
  }
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

function cleanOverride(override) {
  if (!override) return null;
  const actor = String(override.actor || "").trim();
  const reason = String(override.reason || "").trim();
  if (!actor && !reason) return null;
  return { actor, reason };
}

// promotionPlanPayload builds the read-only POST /promotions/plan body from
// the reviewed form options. Empty optional values are omitted so server
// defaults/inheritance apply.
export function promotionPlanPayload(opts) {
  const o = opts || {};
  const action = o.action === "rollback" ? "rollback" : "promote";
  const body = {
    action,
    destination: String(o.destination || "").trim(),
  };
  if (action === "promote") {
    body.source = String(o.source || "").trim();
  } else if (String(o.promotionId || "").trim() !== "") {
    body.promotionId = String(o.promotionId).trim();
  }
  const policy = String(o.validationPolicy || "").trim();
  if (policy !== "") body.validationPolicy = policy;
  const downstream = String(o.downstreamPolicy || "").trim();
  if (action === "rollback" && downstream !== "") body.downstreamPolicy = downstream;
  if (o.allowEmpty) body.allowEmpty = true;
  const maxDiffFiles = Number(o.maxDiffFiles);
  if (action === "promote" && Number.isFinite(maxDiffFiles) && maxDiffFiles > 0) {
    body.maxDiffFiles = Math.trunc(maxDiffFiles);
  }
  const override = cleanOverride(o.override);
  if (override) body.override = override;
  return body;
}

// promotionApplyPayload pins every reviewed field to the plan used for apply.
// The idempotency key is caller-owned and never regenerated here. Rollback
// omits source; promote includes it plus the source commit pin.
export function promotionApplyPayload(plan, idempotencyKey, opts) {
  if (!plan) throw new Error("a reviewed plan is required before apply");
  const o = opts || {};
  const action = plan.action === "rollback" ? "rollback" : "promote";
  const body = {
    action,
    destination: plan.destination && plan.destination.ref ? plan.destination.ref : String(o.destination || ""),
    expectedDestinationHead: plan.expectedDestinationHead || "",
    expectedPlanHash: plan.planHash || "",
    validationPolicy: plan.validationPolicy || "",
    idempotencyKey: String(idempotencyKey || ""),
  };
  if (action === "promote") {
    body.source = String(o.source || "").trim();
    if (plan.source && plan.source.commit) body.expectedSourceCommit = plan.source.commit;
  } else {
    const promotionId = String(o.promotionId || "").trim();
    if (promotionId) body.promotionId = promotionId;
    if (plan.downstreamPolicy) body.downstreamPolicy = plan.downstreamPolicy;
  }
  if (plan.allowEmpty) body.allowEmpty = true;
  const override = cleanOverride(o.override);
  if (override) body.override = override;
  return body;
}

function shellQuote(s) {
  const v = String(s == null ? "" : s);
  if (v === "") return "''";
  if (/^[A-Za-z0-9_@%+=:,./-]+$/.test(v)) return v;
  return "'" + v.replace(/'/g, "'\\''") + "'";
}

// promotionCliCommand renders the equivalent CLI command for the read-only
// fallback when browser apply is unavailable or refused.
export function promotionCliCommand(plan, idempotencyKey, opts) {
  if (!plan) return "";
  const o = opts || {};
  const parts = ["sandman", "promote"];
  if (plan.action === "rollback") {
    parts.push("rollback", shellQuote(plan.destination && plan.destination.ref));
    if (o.promotionId) parts.push("--promotion", shellQuote(o.promotionId));
    if (plan.downstreamPolicy && plan.downstreamPolicy !== "none") {
      parts.push("--downstream", shellQuote(plan.downstreamPolicy));
    }
  } else {
    parts.push("apply", shellQuote(o.source || ""));
    parts.push("--to", shellQuote(plan.destination && plan.destination.ref));
    if (plan.source && plan.source.commit) {
      parts.push("--expect-source", shellQuote(plan.source.commit));
    }
  }
  if (plan.expectedDestinationHead) parts.push("--expect-head", shellQuote(plan.expectedDestinationHead));
  if (plan.planHash) parts.push("--expect-plan", shellQuote(plan.planHash));
  if (plan.validationPolicy) parts.push("--validation-policy", shellQuote(plan.validationPolicy));
  if (plan.allowEmpty) parts.push("--allow-empty");
  const override = cleanOverride(o.override);
  if (override) {
    if (override.actor) parts.push("--override-actor", shellQuote(override.actor));
    if (override.reason) parts.push("--override-reason", shellQuote(override.reason));
  }
  if (idempotencyKey) parts.push("--idempotency-key", shellQuote(idempotencyKey));
  return parts.join(" ");
}
