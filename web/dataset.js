// Pure dataset-page helpers shared by the routed view, the app shell, and
// node tests. No Vue imports and no DOM access: hash construction/parsing,
// query-state encoding, idempotency keys, and the promotion request payloads
// reviewed by the Promote/Rollback tabs live here so the action boundary stays
// deterministic and testable without a browser.

export const DATASET_TABS = [
  { value: "investigation", label: "Investigation" },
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

// datasetComponentProps maps a route match to the Dataset view's v-bind
// object. Vue reserves the `ref` key on vnode props (it is the template-ref
// channel), so a prop named `ref` is silently dropped by <component
// v-bind="...">; the view receives the revision branch as `revision`.
export function datasetComponentProps(m) {
  const p = datasetRouteProps(m);
  return { repo: p.repo, revision: p.ref, tab: p.tab, qs: p.qs };
}

export function datasetFileHref(repo, ref, path, rev) {
  const q = { path };
  if (rev) q.rev = rev;
  return datasetHref(repo, ref, "preview", q);
}

// ---- dataset investigation (journey) ----
//
// The investigation view is the dashboard's primary entry point and also a
// dataset-page tab. Its route mirrors datasetHref: repo/ref are path segments
// so a revision deep link is shareable, while optional focus/base/destination
// inputs live in the hash query. Unknown/empty routes open the repo chooser.
export const INVESTIGATE_ROUTE_RE = /^#\/investigate(?:\/([^/?#]+)\/([^/?#]+))?(?:\?(.*))?$/;

export function investigateHref(repo, ref, query = {}) {
  let href = "#/investigate";
  const q = { ...(query || {}) };
  if (repo && ref) {
    href += "/" + encodeURIComponent(repo) + "/" + encodeURIComponent(ref);
  } else {
    if (repo) q.repo = repo;
    if (ref) q.ref = ref;
  }
  const qs = encodeDatasetQuery(q);
  return qs ? href + "?" + qs : href;
}

export function investigateRouteProps(m) {
  const qs = (m && m[3]) || "";
  const q = parseDatasetQuery(qs);
  return {
    repo: safeDecode((m && m[1]) || q.repo || ""),
    ref: safeDecode((m && m[2]) || q.ref || ""),
    qs,
  };
}

// Vue reserves the `ref` vnode prop key; the view receives the revision as
// `revision` through this mapping (same convention as datasetComponentProps).
export function investigateComponentProps(m) {
  const p = investigateRouteProps(m);
  return { repo: p.repo, revision: p.ref, qs: p.qs };
}

// journeyQueryPath builds the deterministic read-only GET
// /api/v1/datasets/journey query. Optional values are omitted; numeric bounds
// are only sent when positive so the server default applies for 0/empty.
export function journeyQueryPath(opts) {
  const o = opts || {};
  const parts = [];
  const add = (k, v) => {
    const s = v === undefined || v === null ? "" : String(v).trim();
    if (s !== "") parts.push(encodeURIComponent(k) + "=" + encodeURIComponent(s));
  };
  add("repo", o.repo);
  add("ref", o.ref);
  add("base", o.base);
  add("destination", o.destination);
  add("destinationCommit", o.destinationCommit);
  add("job", o.job);
  add("pipeline", o.pipeline);
  add("snapshot", o.snapshot);
  for (const k of ["jobsLimit", "evaluationsLimit", "maxFiles", "maxRows", "maxBytes"]) {
    const n = Number(o[k]);
    if (Number.isFinite(n) && n > 0) add(k, Math.trunc(n));
  }
  return "/datasets/journey?" + parts.join("&");
}

// journeyReproducible exposes the server-owned reproducible identity (pinned
// commits, focus, bounds, findings snapshot, deterministic because route, CLI
// command, and separate live destination observation). The browser never
// computes a snapshot digest or substitutes a mutable ref for a pinned commit.
export function journeyReproducible(journey) {
  if (!journey || typeof journey !== "object") return null;
  const rep = journey.reproducible && typeof journey.reproducible === "object" ? journey.reproducible : null;
  const obs = rep && rep.liveDestination && typeof rep.liveDestination === "object" ? rep.liveDestination : null;
  const liveDestination = obs ? {
    repo: String(obs.repo || ""),
    branch: String(obs.branch || ""),
    commit: String(obs.commit || ""),
    snapshotCommit: String(obs.snapshotCommit || ""),
    available: obs.available === true,
    moved: obs.moved === true,
    changedDuringRequest: obs.changedDuringRequest === true,
    status: !obs.available ? "unavailable" : (obs.moved || obs.changedDuringRequest ? "changed" : "unchanged"),
  } : null;
  return {
    repo: String(rep && rep.repo || ""),
    subjectCommit: String(rep && rep.subjectCommit || ""),
    comparisonBaseCommit: String(rep && rep.comparisonBaseCommit || ""),
    jobId: String(rep && rep.jobId || ""),
    pipeline: String(rep && rep.pipeline || ""),
    destination: String(rep && rep.destination || ""),
    destinationCommit: String(rep && rep.destinationCommit || ""),
    findingsSnapshot: String(rep && rep.findingsSnapshot || ""),
    route: String(rep && rep.route || ""),
    cliCommand: String(rep && rep.cliCommand || ""),
    requestedSnapshot: String(rep && rep.requestedSnapshot || ""),
    snapshotMatch: typeof (rep && rep.snapshotMatch) === "boolean" ? rep.snapshotMatch : null,
    liveDestination,
  };
}

// journeyConnectionAddr sanitizes a browser-supplied connection address
// (typically window.location.host) into a credential-free --addr supplement.
export function journeyConnectionAddr(raw) {
  const s = String(raw || "").trim();
  if (!s || s.length > 255) return "";
  return /^[A-Za-z0-9._:\-\[\]]+$/.test(s) ? s : "";
}

// journeyCLICommand returns the server-owned canonical reproducible CLI
// command supplemented with the known effective control-plane --addr. The
// server owns investigation arguments (subject/base/snapshot/destination/
// focus/limits); the browser only adds its connection address and never
// credentials. opts may be a string address or { addr }.
export function journeyCLICommand(journey, opts) {
  const rep = journeyReproducible(journey);
  if (!rep || !rep.cliCommand) return "";
  let rawAddr = "";
  if (typeof opts === "string") rawAddr = opts;
  else if (opts && typeof opts === "object" && opts.addr) rawAddr = opts.addr;
  else if (typeof globalThis !== "undefined" && globalThis.location) rawAddr = globalThis.location.host || "";
  const addr = journeyConnectionAddr(rawAddr);
  if (!addr) return rep.cliCommand;
  let cmd = rep.cliCommand.trim().replace(/ --addr [^ \t]+/g, "").trim();
  return cmd + " --addr " + addr;
}

// journeyFocus exposes the server-owned requested vs resolved focus
// distinction. Requested focus is display metadata only; resolved focus is the
// validated stage/job/pipeline (a focused job derives its pipeline from the
// producing job). Inconsistent combinations are rejected by the daemon and
// never enter shared links.
export function journeyFocus(journey) {
  if (!journey || typeof journey !== "object") return null;
  const req = journey.requested && typeof journey.requested === "object" ? journey.requested : {};
  const f = journey.focus && typeof journey.focus === "object" ? journey.focus : {};
  return {
    requested: {
      jobId: String(req.job || ""),
      pipeline: String(req.pipeline || ""),
    },
    resolved: {
      stage: String(f.stage || "dataset"),
      jobId: String(f.jobId || ""),
      pipeline: String(f.pipeline || ""),
      available: f.available !== false,
      historical: f.historical === true,
      unavailableReason: String(f.unavailableReason || ""),
    },
  };
}

// investigationShareLink joins the server-owned hash route with the current
// dashboard origin/path so the copied URL is copyable and shareable. The route
// itself is deterministic and carries the pinned subject/base, focus, and
// findings snapshot.
export function investigationShareLink(journey, originAndPath = "") {
  const rep = journeyReproducible(journey);
  if (!rep || !rep.route) return "";
  const base = String(originAndPath || "").replace(/[#?].*$/, "").replace(/\/+$/, "");
  return base ? base + "/" + rep.route : rep.route;
}

// journeyAnswerState maps the three-question answer vocabulary (execution,
// promotion eligibility, evidence completeness) onto Eva states without
// conflating incomplete evidence or unknown answers with success.
export function journeyAnswerState(status) {
  switch (String(status || "")) {
    case "succeeded":
    case "eligible":
    case "complete":
      return "success";
    case "failed":
    case "blocked":
      return "failure";
    case "in_progress":
    case "incomplete":
      return "queued";
    case "not_applicable":
      return "stopped";
    default:
      return "skipped";
  }
}

// journeyIncidentSummary exposes the server-derived copyable incident summary
// fields verbatim. The browser never recomputes cause/evidence facts or
// fabricates fields when the server omitted the additive object.
export function journeyIncidentSummary(journey) {
  const raw = journey && journey.incidentSummary && typeof journey.incidentSummary === "object" ? journey.incidentSummary : null;
  if (!raw) return null;
  const limitations = Array.isArray(raw.limitations)
    ? raw.limitations.map((v) => String(v || "")).filter((v) => v !== "")
    : [];
  return {
    dataset: String(raw.dataset || ""),
    execution: String(raw.execution || ""),
    causeKind: String(raw.causeKind || ""),
    cause: String(raw.cause || ""),
    limitations,
    output: String(raw.output || ""),
    promotion: String(raw.promotion || ""),
    baseRelationship: String(raw.baseRelationship || ""),
    baseLabel: String(raw.baseLabel || ""),
    base: String(raw.base || ""),
    evidence: String(raw.evidence || ""),
    investigationLink: String(raw.investigationLink || ""),
    investigationCommand: String(raw.investigationCommand || ""),
    snapshotAvailable: raw.snapshotAvailable === true,
    snapshotStatus: String(raw.snapshotStatus || ""),
    findingsSnapshot: String(raw.findingsSnapshot || ""),
    text: String(raw.text || ""),
  };
}

// journeyBaseRelationship exposes the explicit parent-vs-comparison-base
// relationship model without inferring chronology from argument order.
export function journeyBaseRelationship(journey) {
  const rel = journey && journey.baseRelationship && typeof journey.baseRelationship === "object"
    ? journey.baseRelationship
    : null;
  if (!rel) return null;
  const kind = String(rel.kind || "none");
  return {
    kind,
    label: String(rel.label || (kind === "parent" ? "Parent revision" : "Comparison base")),
    source: String(rel.source || "none"),
    repo: String(rel.repo || ""),
    ref: String(rel.ref || ""),
    commit: String(rel.commit || ""),
  };
}

function setIncidentTextLine(lines, prefix, replacement) {
  let found = false;
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].startsWith(prefix)) {
      lines[i] = replacement;
      found = true;
      break;
    }
  }
  return { lines, found };
}

function insertAfterIncidentLine(lines, prefix, line) {
  let at = -1;
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].startsWith(prefix)) {
      at = i;
      break;
    }
  }
  if (at >= 0) {
    lines.splice(at + 1, 0, line);
  } else {
    lines.push(line);
  }
  return lines;
}

function journeyAbsoluteIncidentLink(link, base) {
  const raw = String(link || "").trim();
  if (!raw || raw === "unavailable") return raw;
  if (/^https?:\/\//.test(raw)) return raw;
  if (!base) return raw;
  return base + "/" + raw.replace(/^\/+/, "");
}

// journeyIncidentText returns the copyable incident summary text without
// mutating the server document. When a dashboard origin is known the pinned
// investigation link is made absolute (and any CLI-command fallback line is
// removed); when the origin is unknown the relative route stays and the
// reproducible CLI command is included alongside it. Credentials never enter
// the origin (journeyConnectionAddr rejects userinfo).
export function journeyIncidentText(journey, originAndPath = "") {
  const inc = journeyIncidentSummary(journey);
  if (!inc || !inc.text) return "";
  for (const line of inc.text.split("\n")) {
    if (line.startsWith("Investigation command:")) {
      inc.investigationCommand = inc.investigationCommand || line.slice("Investigation command:".length).trim();
      break;
    }
  }
  let base = "";
  if (originAndPath) {
    const raw = String(originAndPath).replace(/\/+$/, "");
    // Only a credential-free origin (no userinfo) qualifies the link.
    const schemeAt = raw.indexOf("://");
    if (schemeAt > 0) {
      const scheme = raw.slice(0, schemeAt);
      const rest = raw.slice(schemeAt + 3).replace(/[#?].*$/, "").replace(/\/+$/, "");
      const host = rest.split("/")[0];
      if ((scheme === "http" || scheme === "https") && host && !host.includes("@") && journeyConnectionAddr(host)) {
        base = scheme + "://" + host;
      }
    }
  }
  let lines = inc.text.split("\n");
  if (inc.investigationLink && inc.investigationLink !== "unavailable") {
    const target = journeyAbsoluteIncidentLink(inc.investigationLink, base);
    const updated = setIncidentTextLine(lines, "Investigation link:", "Investigation link: " + target);
    if (updated.found) lines = updated.lines;
    if (base) {
      lines = lines.filter((line) => !line.startsWith("Investigation command:"));
    } else {
      const command = inc.investigationCommand || journeyCLICommand(journey, "");
      if (command) {
        const line = "Investigation command: " + command;
        const updatedCmd = setIncidentTextLine(lines, "Investigation command:", line);
        lines = updatedCmd.found ? updatedCmd.lines : insertAfterIncidentLine(lines, "Investigation link:", line);
      }
    }
  }
  return lines.join("\n");
}

// journeyStatusState maps the closed journey status vocabulary onto the Eva
// status states/tone vocabulary without inventing a passing state.
export function journeyStatusState(status) {
  switch (String(status || "")) {
    case "ok": return "success";
    case "blocked": return "failure";
    case "attention": return "queued";
    case "unknown": return "skipped";
    case "not_applicable": return "stopped";
    default: return "unknown";
  }
}

export function sortedCountEntries(counts) {
  const c = counts && typeof counts === "object" && !Array.isArray(counts) ? counts : {};
  return Object.entries(c)
    .map(([key, value]) => ({ key, value: Number(value) || 0 }))
    .sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
}

// journeyObservedHeads returns the server-owned mutable branch-head
// observations in a fixed role order. The dashboard renders these values
// directly and never derives history or head state in the browser.
export function journeyObservedHeads(journey) {
  const obs = journey && journey.observed && typeof journey.observed === "object" ? journey.observed : {};
  const out = [];
  const add = (role, label, h) => {
    if (!h || typeof h !== "object") return;
    const available = h.available === true;
    const moved = h.moved === true;
    const changedDuringRequest = h.changedDuringRequest === true;
    let warning = "";
    if (!available) warning = "branch_unavailable";
    else if (moved) warning = "branch_moved";
    else if (changedDuringRequest) warning = "branch_moved_during_request";
    out.push({
      role,
      label,
      repo: String(h.repo || ""),
      branch: String(h.branch || ""),
      commit: String(h.commit || ""),
      snapshotCommit: String(h.snapshotCommit || ""),
      available,
      moved,
      changedDuringRequest,
      warning,
    });
  };
  add("subjectHead", "subject head", obs.subjectHead);
  add("destinationHead", "destination head", obs.destinationHead);
  return out;
}

// journeyHeadWarnings maps server-owned head observations to display
// warnings without reinterpreting commits or re-deriving branch history.
export function journeyHeadWarnings(journey) {
  return journeyObservedHeads(journey)
    .filter((h) => h.warning)
    .map((h) => {
      const where = h.repo + "@" + h.branch;
      if (h.warning === "branch_unavailable") {
        return { role: h.role, code: h.warning, message: where + " no longer resolves (snapshot " + h.snapshotCommit + ")" };
      }
      if (h.warning === "branch_moved") {
        return { role: h.role, code: h.warning, message: where + " moved to " + h.commit + " (snapshot " + h.snapshotCommit + ")" };
      }
      return { role: h.role, code: h.warning, message: where + " moved during the request (snapshot " + h.snapshotCommit + ")" };
    });
}

// journeySnapshotSummary exposes the immutable subject/base snapshot and the
// separate mutable head observations as server-owned display fields.
export function journeySnapshotSummary(journey) {
  if (!journey || typeof journey !== "object") return null;
  const req = journey.requested && typeof journey.requested === "object" ? journey.requested : {};
  const subj = journey.subject && typeof journey.subject === "object" ? journey.subject : {};
  const base = journey.base && typeof journey.base === "object" ? journey.base : null;
  const dest = journey.destination && typeof journey.destination === "object" ? journey.destination : null;
  return {
    requested: {
      repo: String(req.repo || subj.repo || ""),
      ref: String(req.ref || subj.ref || ""),
      base: String(req.base || ""),
      destination: String(req.destination || ""),
    },
    subject: {
      repo: String(subj.repo || ""),
      ref: String(subj.ref || ""),
      kind: String(subj.kind || ""),
      commit: String(subj.commit || ""),
      branch: String(subj.branch || ""),
      tag: String(subj.tag || ""),
    },
    base: base ? { repo: String(base.repo || ""), ref: String(base.ref || ""), commit: String(base.commit || "") } : null,
    destination: dest ? { repo: String(dest.repo || ""), ref: String(dest.ref || ""), commit: String(dest.commit || "") } : null,
    observedHeads: journeyObservedHeads(journey),
    warnings: journeyHeadWarnings(journey),
  };
}

// Navigation link modes mirror the wire contract: snapshot links are pinned
// to immutable resolved commits; live links intentionally follow a mutable
// branch ref and must be labelled as live.
export const JOURNEY_LINK_MODE_SNAPSHOT = "snapshot";
export const JOURNEY_LINK_MODE_LIVE = "live";

export function journeyLinkMode(link) {
  return link && link.mode === JOURNEY_LINK_MODE_LIVE ? JOURNEY_LINK_MODE_LIVE : JOURNEY_LINK_MODE_SNAPSHOT;
}

export function journeyLinkIsLive(link) {
  return journeyLinkMode(link) === JOURNEY_LINK_MODE_LIVE;
}

// journeyNavigation exposes the explicit navigation identity model: requested
// ref, resolved subject commit, separately observed current branch head,
// resolved comparison base commit, and promotion destination with its plan
// snapshot commit and separately observed current head. Snapshot actions pin
// to the resolved commits; only explicit live actions use mutable refs.
export function journeyNavigation(journey) {
  if (!journey || typeof journey !== "object") return null;
  const nav = journey.navigation && typeof journey.navigation === "object" ? journey.navigation : {};
  const req = journey.requested && typeof journey.requested === "object" ? journey.requested : {};
  const subj = journey.subject && typeof journey.subject === "object" ? journey.subject : {};
  const base = journey.base && typeof journey.base === "object" ? journey.base : null;
  const dest = journey.destination && typeof journey.destination === "object" ? journey.destination : null;
  const obs = journey.observed && typeof journey.observed === "object" ? journey.observed : {};
  const subjectHead = obs.subjectHead || null;
  const destObservation = obs.destinationHead || null;
  const subjectRepo = String(nav.requestedRepo || req.repo || subj.repo || "");
  const subjectRef = String(nav.subjectRef || subj.ref || req.ref || "");
  const subjectCommit = String(nav.subjectCommit || subj.commit || "");
  const currentBranch = String(nav.currentBranch || (subj.kind === "branch" ? subj.branch || subj.ref || "" : ""));
  const currentHead = String(nav.currentHead || (subjectHead && subjectHead.commit) || "");
  const currentHeadAvailable = nav.currentHeadAvailable !== undefined
    ? nav.currentHeadAvailable === true
    : !!currentHead;
  const baseRef = String(nav.comparisonBaseRef || (base && base.ref) || "");
  const baseCommit = String(nav.comparisonBaseCommit || (base && base.commit) || "");
  const destRef = String(nav.promotionDestination || (dest && dest.ref) || "");
  const destCommit = String(nav.promotionDestinationCommit || (dest && dest.commit) || "");
  const destHead = String(nav.promotionDestinationHead || (destObservation && destObservation.commit) || "");
  const destHeadAvailable = nav.promotionDestinationHeadAvailable !== undefined
    ? nav.promotionDestinationHeadAvailable === true
    : !!destHead;
  return {
    snapshotMode: JOURNEY_LINK_MODE_SNAPSHOT,
    liveMode: JOURNEY_LINK_MODE_LIVE,
    requestedRepo: subjectRepo,
    requestedRef: String(nav.requestedRef || req.ref || subj.ref || ""),
    requestedBase: String(nav.requestedBase || req.base || ""),
    requestedDestination: String(nav.requestedDestination || req.destination || ""),
    subjectRepo,
    subjectRef,
    subjectCommit,
    source: subjectRepo + "@" + subjectCommit,
    currentBranch,
    currentHead,
    currentHeadAvailable,
    comparisonBaseRef: baseRef,
    comparisonBaseCommit: baseCommit,
    promotionDestination: destRef,
    promotionDestinationCommit: destCommit,
    promotionDestinationHead: destHead,
    promotionDestinationHeadAvailable: destHeadAvailable,
  };
}

// journeySnapshotDatasetHref builds a commit-pinned dataset hash route for a
// snapshot navigation action. It never falls back to a mutable branch ref when
// a resolved subject commit is available.
export function journeySnapshotDatasetHref(journey, tab = "browse", query = {}) {
  const nav = journeyNavigation(journey);
  if (!nav || !nav.subjectRepo || !nav.subjectCommit) return "";
  return datasetHref(nav.subjectRepo, nav.subjectCommit, tab, query);
}

// journeyLiveDatasetHref builds an explicitly live branch hash route for the
// requested mutable branch ref. Callers must label this action as live.
export function journeyLiveDatasetHref(journey, tab = "browse", query = {}) {
  const nav = journeyNavigation(journey);
  if (!nav || !nav.subjectRepo || !nav.currentBranch) return "";
  return datasetHref(nav.subjectRepo, nav.requestedRef || nav.currentBranch, tab, query);
}

// journeyLiveDestination returns the server-observed destination head status
// explicitly separate from the immutable findings snapshot. Returns null when
// the journey has no destination plan observation.
export function journeyLiveDestination(journey) {
  const rep = journeyReproducible(journey);
  if (!rep || !rep.liveDestination) return null;
  return { ...rep.liveDestination, label: rep.destination || (rep.liveDestination.repo + "@" + rep.liveDestination.branch) };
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

// ---- unified revision comparison view model ----
//
// The Compare tab consumes GET /api/v1/datasets/compare and renders its
// eight answers in fixed order. These pure helpers normalize the wire
// document into deterministic, render-ready shapes, keep legacy
// changed-files/diff payloads working when the unified endpoint is absent,
// and fail closed on missing arrays/objects so a partial or older server
// never turns missing evidence into fabricated zeros.

export const COMPARISON_SECTION_KEYS = [
  "whatChanged",
  "inputs",
  "pipeline",
  "schema",
  "quality",
  "cost",
  "promotion",
  "downstream",
];

export const COMPARISON_SECTION_TITLES = {
  whatChanged: "changes",
  inputs: "provenance / inputs",
  pipeline: "pipeline identity",
  schema: "schema",
  quality: "quality",
  cost: "cost",
  promotion: "promotion eligibility",
  downstream: "downstream impact",
};

function cmpNum(v, fallback = 0) {
  const n = Number(v);
  return Number.isFinite(n) ? n : fallback;
}

function cmpStr(v) {
  return v === undefined || v === null ? "" : String(v);
}

function cmpOrder(a, b) {
  const x = cmpStr(a);
  const y = cmpStr(b);
  return x < y ? -1 : x > y ? 1 : 0;
}

function cmpObj(v) {
  return v && typeof v === "object" && !Array.isArray(v) ? v : {};
}

function cmpArr(v) {
  return Array.isArray(v) ? v : [];
}

function cmpBool(v) {
  return v === true;
}

function cmpStrList(v) {
  return cmpArr(v).map(cmpStr);
}

function cmpReasons(v) {
  const seen = new Set();
  const out = [];
  for (const raw of cmpArr(v)) {
    const r = cmpObj(raw);
    const code = cmpStr(r.code);
    const message = cmpStr(r.message);
    if (!code && !message) continue;
    const key = code + "\u0000" + message;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push({ code, message });
  }
  out.sort((a, b) => cmpOrder(a.code, b.code) || cmpOrder(a.message, b.message));
  return out;
}

function cmpGaps(v) {
  const seen = new Set();
  const out = [];
  for (const raw of cmpArr(v)) {
    const g = cmpObj(raw);
    const gap = { code: cmpStr(g.code), subject: cmpStr(g.subject), message: cmpStr(g.message) };
    if (!gap.code && !gap.subject && !gap.message) continue;
    const key = gap.code + "\u0000" + gap.subject + "\u0000" + gap.message;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(gap);
  }
  out.sort((a, b) => cmpOrder(a.code, b.code) || cmpOrder(a.subject, b.subject) || cmpOrder(a.message, b.message));
  return out;
}

function cmpEvidence(v) {
  const seen = new Set();
  const out = [];
  for (const raw of cmpArr(v)) {
    const e = cmpObj(raw);
    const ev = { kind: cmpStr(e.kind), id: cmpStr(e.id), target: cmpStr(e.target) };
    if (!ev.kind && !ev.id && !ev.target) continue;
    const key = ev.kind + "\u0000" + ev.id + "\u0000" + ev.target;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(ev);
  }
  out.sort((a, b) => cmpOrder(a.kind, b.kind) || cmpOrder(a.id, b.id) || cmpOrder(a.target, b.target));
  return out;
}

function cmpAnswer(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    return { status: "unknown", reasons: [], evidence: [], gaps: [], truncated: false, complete: false };
  }
  const a = cmpObj(raw);
  const reasons = cmpReasons(a.reasons);
  const evidence = cmpEvidence(a.evidence);
  const gaps = cmpGaps(a.gaps);
  const truncated = cmpBool(a.truncated);
  return {
    ...a,
    status: cmpStr(a.status) || "unknown",
    reasons,
    evidence,
    gaps,
    truncated,
    complete: a.complete === undefined ? gaps.length === 0 && !truncated : cmpBool(a.complete),
  };
}

function cmpSummary(raw) {
  const s = cmpObj(raw);
  return {
    added: cmpNum(s.added),
    modified: cmpNum(s.modified),
    deleted: cmpNum(s.deleted),
    unchanged: cmpNum(s.unchanged),
    totalChanges: cmpNum(s.totalChanges),
    addedBytes: cmpNum(s.addedBytes),
    modifiedOldBytes: cmpNum(s.modifiedOldBytes),
    modifiedNewBytes: cmpNum(s.modifiedNewBytes),
    deletedBytes: cmpNum(s.deletedBytes),
  };
}

function cmpAssessment(raw) {
  if (!raw || typeof raw !== "object") return null;
  const a = cmpObj(raw);
  const warnings = cmpArr(a.warnings)
    .map((w) => ({ code: cmpStr(cmpObj(w).code), message: cmpStr(cmpObj(w).message) }))
    .filter((w) => w.code || w.message);
  warnings.sort((x, y) => cmpOrder(x.code, y.code) || cmpOrder(x.message, y.message));
  return {
    ...a,
    available: cmpBool(a.available),
    origin: cmpStr(a.origin),
    persisted: cmpBool(a.persisted),
    classification: cmpStr(a.classification),
    productionEligible: cmpBool(a.productionEligible),
    reasons: cmpReasons(a.reasons),
    warnings,
  };
}

function cmpChecks(raw) {
  const c = cmpObj(raw);
  return { passed: cmpNum(c.passed), failed: cmpNum(c.failed), skipped: cmpNum(c.skipped) };
}

function cmpCommitment(raw) {
  const c = cmpObj(raw);
  return {
    ...c,
    kind: cmpStr(c.kind),
    path: cmpArr(c.path).map((p) => cmpNum(p)),
    key: cmpStr(c.key),
    name: cmpStr(c.name),
    repo: cmpStr(c.repo),
    branch: cmpStr(c.branch),
    commit: cmpStr(c.commit),
    connector: cmpStr(c.connector),
    version: cmpStr(c.version),
  };
}

function cmpInputProducer(raw, index, side) {
  const p = cmpObj(raw);
  return {
    ...p,
    _key: `${side}:producer:${cmpStr(p.jobId) || cmpStr(p.origin) || index}:${index}`,
    origin: cmpStr(p.origin) || "job",
    jobId: cmpStr(p.jobId),
    pipeline: cmpStr(p.pipeline),
    pipelineVersion: cmpNum(p.pipelineVersion),
    pipelineVersionRef: cmpStr(p.pipelineVersionRef),
    specCommit: cmpStr(p.specCommit),
    outputCommit: cmpStr(p.outputCommit),
    state: cmpStr(p.state),
    manifestId: cmpStr(p.manifestId),
    manifestAvailable: cmpBool(p.manifestAvailable),
    sourceCommitments: cmpArr(p.sourceCommitments).map(cmpCommitment),
    inputCommits: cmpStrList(p.inputCommits),
  };
}

function cmpInputSide(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const s = cmpObj(raw);
  return {
    ...s,
    producers: cmpArr(s.producers).map((p, i) => cmpInputProducer(p, i, side)),
    inputCommits: cmpStrList(s.inputCommits),
  };
}

function cmpCommitmentLabel(raw) {
  const c = cmpObj(raw);
  if (c.kind === "producer") return "producer";
  const parts = [];
  if (c.repo) parts.push(cmpStr(c.repo) + (c.branch ? "@" + cmpStr(c.branch) : ""));
  if (c.connector) parts.push("connector " + cmpStr(c.connector));
  const name = cmpStr(c.key || c.name);
  if (name) parts.push(name);
  if (!parts.length && cmpArr(c.path).length) parts.push(cmpArr(c.path).join("."));
  return parts.join(" ") || "input";
}

function cmpInputChange(raw, index) {
  const ch = cmpObj(raw);
  return {
    ...ch,
    _key: `input:${cmpStr(ch.pipeline)}:${cmpStr(ch.kind)}:${index}`,
    pipeline: cmpStr(ch.pipeline),
    kind: cmpStr(ch.kind),
    path: cmpArr(ch.path).map((p) => cmpNum(p)),
    key: cmpStr(ch.key),
    name: cmpStr(ch.name),
    repo: cmpStr(ch.repo),
    branch: cmpStr(ch.branch),
    connector: cmpStr(ch.connector),
    change: cmpStr(ch.change) || "unknown",
    changedFields: cmpStrList(ch.changedFields),
    bindingLabel: cmpCommitmentLabel(ch),
    base: ch.base ? cmpCommitment(ch.base) : null,
    head: ch.head ? cmpCommitment(ch.head) : null,
  };
}

function cmpInputs(raw) {
  const a = cmpObj(raw);
  return {
    ...cmpAnswer(raw),
    base: cmpInputSide(a.base, "base"),
    head: cmpInputSide(a.head, "head"),
    changes: cmpArr(a.changes).map(cmpInputChange),
    changedCommits: cmpArr(a.changedCommits).map((c, i) => ({
      ...cmpObj(c),
      _key: cmpStr(cmpObj(c).commit) || `commit:${i}`,
      commit: cmpStr(cmpObj(c).commit),
      change: cmpStr(cmpObj(c).change),
    })),
    missingCommits: cmpStrList(a.missingCommits),
  };
}

function cmpPipelineProducer(raw, index, side) {
  const p = cmpObj(raw);
  return {
    ...p,
    _key: `${side}:pipeline:${cmpStr(p.jobId) || cmpStr(p.pipeline) || index}:${index}`,
    origin: cmpStr(p.origin),
    jobId: cmpStr(p.jobId),
    pipeline: cmpStr(p.pipeline),
    pipelineVersion: cmpNum(p.pipelineVersion),
    pipelineVersionRef: cmpStr(p.pipelineVersionRef),
    specCommit: cmpStr(p.specCommit),
    outputCommit: cmpStr(p.outputCommit),
    pipelineVersionAvailable: cmpBool(p.pipelineVersionAvailable),
    executionPlanHash: cmpStr(p.executionPlanHash),
    executionPlanAvailable: cmpBool(p.executionPlanAvailable),
    executionPlanMode: cmpStr(p.executionPlanMode),
    image: cmpStr(p.image),
    imageDigest: cmpStr(p.imageDigest),
    manifestId: cmpStr(p.manifestId),
    manifestAvailable: cmpBool(p.manifestAvailable),
    manifestDigest: cmpStr(p.manifestDigest),
    worker: cmpStr(p.worker),
    workerKind: cmpStr(p.workerKind),
    workerLabels: cmpStrList(p.workerLabels),
  };
}

function cmpPipelineSide(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const s = cmpObj(raw);
  return {
    ...s,
    producers: cmpArr(s.producers).map((p, i) => cmpPipelineProducer(p, i, side)),
  };
}

function cmpPipelineChange(raw, index) {
  const ch = cmpObj(raw);
  const fields = cmpArr(ch.fields).map((f) => {
    const o = cmpObj(f);
    return { field: cmpStr(o.field), base: cmpStr(o.base), head: cmpStr(o.head), changed: cmpBool(o.changed) };
  });
  return {
    ...ch,
    _key: `pipeline:${cmpStr(ch.pipeline)}:${cmpStr(ch.origin)}:${index}`,
    origin: cmpStr(ch.origin),
    pipeline: cmpStr(ch.pipeline),
    change: cmpStr(ch.change) || "unknown",
    changedFields: cmpStrList(ch.changedFields),
    fields,
    fieldDiffs: fields.filter((f) => f.changed),
    base: ch.base ? cmpPipelineProducer(ch.base, index, "base") : null,
    head: ch.head ? cmpPipelineProducer(ch.head, index, "head") : null,
  };
}

function cmpPipeline(raw) {
  const a = cmpObj(raw);
  return {
    ...cmpAnswer(raw),
    base: cmpPipelineSide(a.base, "base"),
    head: cmpPipelineSide(a.head, "head"),
    changes: cmpArr(a.changes).map(cmpPipelineChange),
  };
}

function cmpProfileSummary(raw) {
  const s = cmpObj(raw);
  return {
    totalFiles: cmpNum(s.totalFiles),
    totalBytes: cmpNum(s.totalBytes),
    filesProfiled: cmpNum(s.filesProfiled),
    bytesRead: cmpNum(s.bytesRead),
    tabularFiles: cmpNum(s.tabularFiles),
  };
}

function cmpSchemaSide(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const s = cmpObj(raw);
  const limits = cmpObj(s.limits);
  return {
    ...s,
    summary: cmpProfileSummary(s.summary),
    formats: cmpArr(s.formats).map((f, i) => ({
      ...cmpObj(f),
      _key: `${side}:format:${cmpStr(cmpObj(f).format) || i}`,
      format: cmpStr(cmpObj(f).format),
      files: cmpNum(cmpObj(f).files),
      bytes: cmpNum(cmpObj(f).bytes),
    })),
    limits: {
      maxFiles: cmpNum(limits.maxFiles),
      maxRows: cmpNum(limits.maxRows),
      maxBytes: cmpNum(limits.maxBytes),
    },
  };
}

function cmpSchemaDelta(raw) {
  const d = cmpObj(raw);
  return {
    ...d,
    schemaChanges: cmpArr(d.schemaChanges).map((c, i) => {
      const o = cmpObj(c);
      return {
        ...o,
        _key: `schema:${cmpStr(o.path)}:${cmpStr(o.kind)}:${cmpStr(o.column)}:${i}`,
        path: cmpStr(o.path),
        kind: cmpStr(o.kind),
        column: cmpStr(o.column),
        from: cmpStr(o.from),
        to: cmpStr(o.to),
      };
    }),
    formats: cmpArr(d.formats).map((f, i) => {
      const o = cmpObj(f);
      return {
        ...o,
        _key: `format:${cmpStr(o.format) || i}`,
        format: cmpStr(o.format),
        baseFiles: cmpNum(o.baseFiles),
        headFiles: cmpNum(o.headFiles),
        baseBytes: cmpNum(o.baseBytes),
        headBytes: cmpNum(o.headBytes),
        filesDelta: cmpNum(o.filesDelta),
        bytesDelta: cmpNum(o.bytesDelta),
      };
    }),
    totalFilesDelta: cmpNum(d.totalFilesDelta),
    totalBytesDelta: cmpNum(d.totalBytesDelta),
    tabularFilesDelta: cmpNum(d.tabularFilesDelta),
    filesProfiledDelta: cmpNum(d.filesProfiledDelta),
  };
}

function cmpSchema(raw) {
  const a = cmpObj(raw);
  return {
    ...cmpAnswer(raw),
    scope: cmpStr(a.scope) || "csv_tsv_only",
    base: cmpSchemaSide(a.base, "base"),
    head: cmpSchemaSide(a.head, "head"),
    delta: cmpSchemaDelta(a.delta),
  };
}

function cmpQualityDoc(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const d = cmpObj(raw);
  const gaps = cmpGaps(d.gaps);
  const truncated = cmpBool(d.truncated);
  return {
    ...d,
    schemaVersion: cmpNum(d.schemaVersion),
    revision: d.revision || null,
    outcome: cmpStr(d.outcome) || "unavailable",
    producerJobs: cmpArr(d.producerJobs).map((pj, i) => {
      const o = cmpObj(pj);
      const q = cmpObj(o.quality);
      return {
        ...o,
        _key: `${side}:producer:${cmpStr(o.jobId) || i}`,
        jobId: cmpStr(o.jobId),
        pipeline: cmpStr(o.pipeline),
        pipelineVersion: cmpNum(o.pipelineVersion),
        state: cmpStr(o.state),
        outputCommit: cmpStr(o.outputCommit),
        quality: {
          ...q,
          state: cmpStr(q.state),
          reportAvailable: cmpBool(q.reportAvailable),
          quarantined: cmpBool(q.quarantined),
          checks: cmpChecks(q.checks),
        },
      };
    }),
    jobsTruncated: cmpBool(d.jobsTruncated),
    contractBindings: cmpArr(d.contractBindings).map((b, i) => {
      const o = cmpObj(b);
      const c = cmpObj(o.contract);
      return {
        ...o,
        _key: `${side}:binding:${i}`,
        contract: { name: cmpStr(c.name), version: cmpNum(c.version), hash: cmpStr(c.hash) },
        pathGlob: cmpStr(o.pathGlob),
        enforcement: cmpStr(o.enforcement),
        bindingSource: cmpStr(o.bindingSource),
        baseline: cmpStr(o.baseline),
      };
    }),
    contractEvaluations: cmpArr(d.contractEvaluations).map((ev, i) => {
      const o = cmpObj(ev);
      const c = cmpObj(o.contract);
      return {
        ...o,
        _key: `${side}:eval:${cmpStr(o.evaluationId) || i}`,
        evaluationId: cmpStr(o.evaluationId),
        contract: { name: cmpStr(c.name), version: cmpNum(c.version), hash: cmpStr(c.hash) },
        pathGlob: cmpStr(o.pathGlob),
        outcome: cmpStr(o.outcome),
        findings: {
          breaking: cmpNum(cmpObj(o.findings).breaking),
          warning: cmpNum(cmpObj(o.findings).warning),
          info: cmpNum(cmpObj(o.findings).info),
        },
        complete: cmpBool(o.complete),
        truncated: cmpBool(o.truncated),
      };
    }),
    gaps,
    complete: d.complete === undefined ? gaps.length === 0 && !truncated : cmpBool(d.complete),
    truncated,
  };
}

function cmpQuality(raw) {
  const a = cmpObj(raw);
  const d = cmpObj(a.delta);
  return {
    ...cmpAnswer(raw),
    base: cmpQualityDoc(a.base, "base"),
    head: cmpQualityDoc(a.head, "head"),
    delta: {
      ...d,
      outcomeChanged: cmpBool(d.outcomeChanged),
      baseOutcome: cmpStr(d.baseOutcome),
      headOutcome: cmpStr(d.headOutcome),
      producerChanges: cmpArr(d.producerChanges).map((ch, i) => {
        const o = cmpObj(ch);
        return {
          ...o,
          _key: `quality-producer:${cmpStr(o.pipeline)}:${i}`,
          pipeline: cmpStr(o.pipeline),
          baseJobId: cmpStr(o.baseJobId),
          headJobId: cmpStr(o.headJobId),
          change: cmpStr(o.change) || "unknown",
          changedFields: cmpStrList(o.changedFields),
          baseState: cmpStr(o.baseState),
          headState: cmpStr(o.headState),
          baseChecks: o.baseChecks ? cmpChecks(o.baseChecks) : null,
          headChecks: o.headChecks ? cmpChecks(o.headChecks) : null,
        };
      }),
      contractChanges: cmpArr(d.contractChanges).map((ch, i) => {
        const o = cmpObj(ch);
        const c = cmpObj(o.contract);
        return {
          ...o,
          _key: `quality-contract:${cmpStr(c.name)}:${cmpStr(o.pathGlob)}:${i}`,
          contractName: cmpStr(c.name),
          contractVersion: cmpNum(c.version),
          pathGlob: cmpStr(o.pathGlob),
          change: cmpStr(o.change) || "unknown",
          changedFields: cmpStrList(o.changedFields),
          baseOutcome: cmpStr(o.baseOutcome),
          headOutcome: cmpStr(o.headOutcome),
        };
      }),
      findingsDelta: {
        breaking: cmpNum(cmpObj(d.findingsDelta).breaking),
        warning: cmpNum(cmpObj(d.findingsDelta).warning),
        info: cmpNum(cmpObj(d.findingsDelta).info),
      },
    },
  };
}

function cmpCostLine(raw) {
  const l = cmpObj(raw);
  return { available: cmpBool(l.available), amount: cmpNum(l.amount), basis: cmpStr(l.basis), reason: cmpStr(l.reason) };
}

function cmpCostBreakdown(raw) {
  const b = cmpObj(raw);
  return {
    cpuCompute: cmpCostLine(b.cpuCompute),
    gpuCompute: cmpCostLine(b.gpuCompute),
    electricity: cmpCostLine(b.electricity),
    storage: cmpCostLine(b.storage),
    total: cmpCostLine(b.total),
  };
}

function cmpMeasuredUsage(raw) {
  const m = cmpObj(raw);
  return {
    usageJobs: cmpNum(m.usageJobs),
    cpuSeconds: cmpNum(m.cpuSeconds),
    cpuKnownJobs: cmpNum(m.cpuKnownJobs),
    cpuUnknownJobs: cmpNum(m.cpuUnknownJobs),
    gpuSeconds: cmpNum(m.gpuSeconds),
    gpuAllocatedJobs: cmpNum(m.gpuAllocatedJobs),
    executionSeconds: cmpNum(m.executionSeconds),
    wallSeconds: cmpNum(m.wallSeconds),
    incrementalStorageBytes: cmpNum(m.incrementalStorageBytes),
  };
}

function cmpCostSide(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const s = cmpObj(raw);
  return {
    ...s,
    items: cmpArr(s.items).map((it, i) => {
      const o = cmpObj(it);
      return {
        ...o,
        _key: `${side}:cost:${cmpStr(o.jobId) || cmpStr(o.id) || i}`,
        kind: cmpStr(o.kind),
        id: cmpStr(o.id),
        jobId: cmpStr(o.jobId),
        pipeline: cmpStr(o.pipeline),
        state: cmpStr(o.state),
        usageKnown: cmpBool(o.usageKnown),
        missingReason: cmpStr(o.missingReason),
        measuredUsage: cmpMeasuredUsage(o.measuredUsage),
        estimate: cmpCostBreakdown(o.estimate),
      };
    }),
    measuredUsage: cmpMeasuredUsage(s.measuredUsage),
    estimate: cmpCostBreakdown(s.estimate),
    missingUsageJobs: cmpStrList(s.missingUsageJobs),
    unavailableProducers: cmpArr(s.unavailableProducers).map((u, i) => {
      const o = cmpObj(u);
      return {
        ...o,
        _key: `${side}:unavailable:${cmpStr(o.id) || i}`,
        kind: cmpStr(o.kind),
        id: cmpStr(o.id),
        pipeline: cmpStr(o.pipeline),
        reason: cmpStr(o.reason),
      };
    }),
    truncated: cmpBool(s.truncated),
    complete: cmpBool(s.complete),
  };
}

function cmpCostDelta(raw) {
  const d = cmpObj(raw);
  const m = cmpObj(d.measuredUsage);
  return {
    ...d,
    currency: cmpStr(d.currency),
    total: cmpCostLine(d.total),
    cpuCompute: cmpCostLine(d.cpuCompute),
    gpuCompute: cmpCostLine(d.gpuCompute),
    electricity: cmpCostLine(d.electricity),
    storage: cmpCostLine(d.storage),
    measuredUsage: {
      available: cmpBool(m.available),
      cpuSeconds: cmpNum(m.cpuSeconds),
      gpuSeconds: cmpNum(m.gpuSeconds),
      executionSeconds: cmpNum(m.executionSeconds),
      wallSeconds: cmpNum(m.wallSeconds),
      incrementalStorageBytes: cmpNum(m.incrementalStorageBytes),
      reason: cmpStr(m.reason),
    },
  };
}

function cmpCost(raw) {
  const a = cmpObj(raw);
  const assumptions = cmpObj(a.assumptions);
  return {
    ...cmpAnswer(raw),
    assumptions: {
      ...assumptions,
      currency: cmpStr(assumptions.currency),
      electricityPerKWh: cmpNum(assumptions.electricityPerKWh),
      cpuHour: cmpNum(assumptions.cpuHour),
      gpuHour: cmpNum(assumptions.gpuHour),
      storageGBMonth: cmpNum(assumptions.storageGBMonth),
      wattsPerCPU: cmpNum(assumptions.wattsPerCPU),
      wattsPerGPU: cmpNum(assumptions.wattsPerGPU),
      baseWatts: cmpNum(assumptions.baseWatts),
      source: cmpStr(assumptions.source),
      defaulted: cmpStrList(assumptions.defaulted).sort(),
    },
    base: cmpCostSide(a.base, "base"),
    head: cmpCostSide(a.head, "head"),
    delta: cmpCostDelta(a.delta),
    notes: cmpStrList(a.notes),
  };
}

function cmpDownstreamDestination(raw) {
  if (!raw || typeof raw !== "object") return null;
  const d = cmpObj(raw);
  const summary = cmpObj(d.summary);
  return {
    ...d,
    repo: cmpStr(d.repo),
    branch: cmpStr(d.branch),
    summary: {
      direct: cmpNum(summary.direct),
      downstream: cmpNum(summary.downstream),
      willTrigger: cmpNum(summary.willTrigger),
      estimatedJobs: cmpNum(summary.estimatedJobs),
      inconsistent: cmpNum(summary.inconsistent),
      recompute: cmpNum(summary.recompute),
      restore: cmpNum(summary.restore),
    },
    deliveryAction: cmpStr(d.deliveryAction),
    deliveryReason: cmpStr(d.deliveryReason),
    notify: cmpBool(d.notify),
  };
}

function cmpDownstreamSide(raw, side) {
  if (!raw || typeof raw !== "object") return null;
  const s = cmpObj(raw);
  return {
    ...s,
    revision: s.revision || null,
    effectiveBranch: cmpStr(s.effectiveBranch),
    summary: {
      direct: cmpNum(cmpObj(s.summary).direct),
      downstream: cmpNum(cmpObj(s.summary).downstream),
      total: cmpNum(cmpObj(s.summary).total),
      stopped: cmpNum(cmpObj(s.summary).stopped),
      blocked: cmpNum(cmpObj(s.summary).blocked),
      affectedJobs: cmpNum(cmpObj(s.summary).affectedJobs),
    },
    affectedPipelines: cmpArr(s.affectedPipelines).map((p, i) => {
      const o = cmpObj(p);
      return {
        ...o,
        _key: `${side}:pipeline:${cmpStr(o.pipeline) || i}:${i}`,
        pipeline: cmpStr(o.pipeline),
        role: cmpStr(o.role),
        hop: cmpNum(o.hop),
        branches: cmpStrList(o.branches),
        via: cmpStrList(o.via),
        bindings: cmpArr(o.bindings),
        stopped: cmpBool(o.stopped),
        state: cmpStr(o.state),
        version: cmpNum(o.version),
        outputBranch: cmpStr(o.outputBranch),
        blockedBy: cmpStrList(o.blockedBy),
        jobs: cmpArr(o.jobs),
        jobCount: cmpNum(o.jobCount),
        jobsTruncated: cmpBool(o.jobsTruncated),
      };
    }),
    affectedBranches: cmpStrList(s.affectedBranches),
    warnings: cmpStrList(s.warnings),
    truncated: cmpBool(s.truncated),
  };
}

function cmpDownstreamDelta(raw) {
  const d = cmpObj(raw);
  return {
    ...d,
    pipelinesAdded: cmpStrList(d.pipelinesAdded),
    pipelinesRemoved: cmpStrList(d.pipelinesRemoved),
    pipelinesRetained: cmpStrList(d.pipelinesRetained),
    branchesAdded: cmpStrList(d.branchesAdded),
    branchesRemoved: cmpStrList(d.branchesRemoved),
    branchesRetained: cmpStrList(d.branchesRetained),
    affectedJobsDelta: cmpNum(d.affectedJobsDelta),
    sameEffectiveBranch: cmpBool(d.sameEffectiveBranch),
    staticPipelineSetsEqual: cmpBool(d.staticPipelineSetsEqual),
    note: cmpStr(d.note),
  };
}

function cmpDownstream(raw) {
  const a = cmpObj(raw);
  return {
    ...cmpAnswer(raw),
    head: cmpDownstreamSide(a.head, "head"),
    base: cmpDownstreamSide(a.base, "base"),
    delta: cmpDownstreamDelta(a.delta),
    destination: cmpDownstreamDestination(a.destination),
  };
}

function cmpDestinationPlan(raw) {
  if (!raw || typeof raw !== "object") return null;
  const d = cmpObj(raw);
  const v = cmpObj(d.validation);
  const delivery = cmpObj(d.delivery);
  const ds = cmpObj(d.downstreamSummary);
  return {
    ...d,
    ref: cmpStr(d.ref),
    repo: cmpStr(d.repo),
    branch: cmpStr(d.branch),
    destinationPolicySource: cmpStr(d.destinationPolicySource),
    validationPolicy: cmpStr(d.validationPolicy),
    allowEmpty: cmpBool(d.allowEmpty),
    expectedDestinationHead: cmpStr(d.expectedDestinationHead),
    resultRevision: cmpStr(d.resultRevision),
    rollbackRevision: d.rollbackRevision === undefined || d.rollbackRevision === null ? null : cmpStr(d.rollbackRevision),
    noChanges: cmpBool(d.noChanges),
    planHash: cmpStr(d.planHash),
    applyable: cmpBool(d.applyable),
    blocking: cmpArr(d.blocking).map((b, i) => {
      const o = cmpObj(b);
      return { ...o, _key: `blocking:${i}`, code: cmpStr(o.code), message: cmpStr(o.message) };
    }),
    warnings: cmpStrList(d.warnings),
    validation: {
      ...v,
      policy: cmpStr(v.policy),
      outcome: cmpStr(v.outcome),
      revision: cmpStr(v.revision),
      overridden: cmpBool(v.overridden),
      checks: cmpArr(v.checks).map((c, i) => {
        const o = cmpObj(c);
        return {
          ...o,
          _key: `check:${cmpStr(o.id) || i}`,
          id: cmpStr(o.id),
          kind: cmpStr(o.kind),
          pipeline: cmpStr(o.pipeline),
          required: cmpBool(o.required),
          status: cmpStr(o.status),
          reason: cmpStr(o.reason),
        };
      }),
      override: v.override || null,
    },
    delivery: {
      ...delivery,
      key: cmpStr(delivery.key),
      existing: cmpBool(delivery.existing),
      existingState: cmpStr(delivery.existingState),
      notify: cmpBool(delivery.notify),
      action: cmpStr(delivery.action),
      reason: cmpStr(delivery.reason),
    },
    downstreamSummary: {
      ...ds,
      direct: cmpNum(ds.direct),
      downstream: cmpNum(ds.downstream),
      willTrigger: cmpNum(ds.willTrigger),
      estimatedJobs: cmpNum(ds.estimatedJobs),
      inconsistent: cmpNum(ds.inconsistent),
      recompute: cmpNum(ds.recompute),
      restore: cmpNum(ds.restore),
    },
  };
}

function cmpPromotion(raw) {
  const a = cmpObj(raw);
  const assessment = cmpObj(a.assessment);
  return {
    ...cmpAnswer(raw),
    assessment: {
      base: cmpAssessment(assessment.base),
      head: cmpAssessment(assessment.head),
    },
    assessmentChanges: cmpArr(a.assessmentChanges).map((ch, i) => {
      const o = cmpObj(ch);
      return {
        ...o,
        _key: `assessment:${cmpStr(o.field) || i}`,
        field: cmpStr(o.field),
        base: cmpStr(o.base),
        head: cmpStr(o.head),
      };
    }),
    headClassification: cmpStr(a.headClassification),
    headProductionEligible: cmpBool(a.headProductionEligible),
    destination: cmpDestinationPlan(a.destination),
  };
}

function cmpWhatChanged(raw) {
  const a = cmpObj(raw);
  return {
    ...cmpAnswer(raw),
    renameDetection: cmpStr(a.renameDetection) || "none",
    summary: cmpSummary(a.summary),
  };
}

function cmpLegacyModel(doc, opts) {
  const d = cmpObj(doc);
  const mode = opts && opts.mode === "diff" ? "diff" : "changed";
  const changed = mode !== "diff";
  const base = changed ? (d.hasBase === false ? null : (d.base || null)) : (d.from || null);
  const head = changed ? (d.revision || d.to || null) : (d.to || null);
  const summary = cmpSummary(d.summary);
  const changes = cmpArr(d.changes).map((ch, i) => {
    const o = cmpObj(ch);
    return { ...o, _key: cmpStr(o.path) || `change:${i}` };
  });
  const gaps = cmpGaps(d.gaps);
  const truncated = cmpBool(d.truncated);
  const complete = d.complete === undefined ? !truncated : cmpBool(d.complete);
  const status = summary.totalChanges > 0 ? "changed" : (changed && d.hasBase === false ? "not_applicable" : "unchanged");
  return {
    unified: false,
    legacy: true,
    legacyMode: mode,
    schemaVersion: cmpNum(d.schemaVersion),
    base,
    head,
    baseSource: changed ? (cmpStr(d.baseSource) || (d.hasBase === false ? "none" : "explicit")) : "explicit",
    bounds: {},
    assessment: { base: null, head: null },
    summary,
    changes,
    total: cmpNum(d.total),
    limit: cmpNum(d.limit),
    offset: cmpNum(d.offset),
    hasMore: cmpBool(d.hasMore),
    nextOffset: d.nextOffset === undefined ? null : d.nextOffset,
    gaps,
    truncated,
    complete,
    answers: {
      whatChanged: {
        status,
        reasons: [],
        evidence: [],
        gaps,
        truncated,
        complete,
        renameDetection: cmpStr(d.renameDetection) || "none",
        summary,
      },
    },
    sections: [],
  };
}

// isUnifiedComparison distinguishes the unified compare document from the
// legacy changed-files/diff payloads kept for old-server fallback.
export function isUnifiedComparison(doc) {
  return !!(doc && typeof doc === "object" && !Array.isArray(doc) &&
    doc.answers && typeof doc.answers === "object" && !Array.isArray(doc.answers));
}

// comparisonQueryPath builds the deterministic GET /api/v1/datasets/compare
// query. Empty optional fields are omitted so server defaults apply.
export function comparisonQueryPath(opts) {
  const o = opts || {};
  const p = new URLSearchParams();
  p.set("repo", String(o.repo || "").trim());
  p.set("ref", String(o.ref || "").trim());
  const base = String(o.base || "").trim();
  if (base !== "") p.set("base", base);
  const destination = String(o.destination || "").trim();
  if (destination !== "") p.set("destination", destination);
  return "/datasets/compare?" + p.toString();
}

// comparisonModel normalizes the unified comparison document — or a legacy
// changed-files/diff payload when the unified endpoint is unavailable — into
// deterministic render-ready answers and fixed-order sections.
export function comparisonModel(doc, opts) {
  if (!doc || typeof doc !== "object" || Array.isArray(doc)) return null;
  if (!isUnifiedComparison(doc)) return cmpLegacyModel(doc, opts);
  const raw = cmpObj(doc.answers);
  const answers = {
    whatChanged: cmpWhatChanged(raw.whatChanged),
    inputs: cmpInputs(raw.inputs),
    pipeline: cmpPipeline(raw.pipeline),
    schema: cmpSchema(raw.schema),
    quality: cmpQuality(raw.quality),
    cost: cmpCost(raw.cost),
    promotion: cmpPromotion(raw.promotion),
    downstream: cmpDownstream(raw.downstream),
  };
  // The server owns top-level gaps/truncated/complete; only synthesize them
  // for partial or older payloads that omit the field. This keeps the
  // dashboard from reconstructing the shared comparison model differently.
  let gaps;
  if (Array.isArray(doc.gaps)) {
    gaps = cmpGaps(doc.gaps);
  } else {
    const allGaps = [];
    for (const key of COMPARISON_SECTION_KEYS) allGaps.push(...answers[key].gaps);
    gaps = cmpGaps(allGaps);
  }
  const truncated = doc.truncated === undefined || doc.truncated === null
    ? COMPARISON_SECTION_KEYS.some((key) => answers[key].truncated)
    : cmpBool(doc.truncated);
  const complete = doc.complete === undefined ? gaps.length === 0 && !truncated : cmpBool(doc.complete);
  const assessment = cmpObj(doc.assessment);
  const base = doc.base && typeof doc.base === "object" ? doc.base : null;
  const head = doc.head && typeof doc.head === "object" ? doc.head : null;
  const sections = COMPARISON_SECTION_KEYS.map((key) => ({
    key,
    title: COMPARISON_SECTION_TITLES[key],
    status: answers[key].status,
    complete: answers[key].complete,
    truncated: answers[key].truncated,
    gaps: answers[key].gaps,
    reasons: answers[key].reasons,
    evidence: answers[key].evidence,
    answer: answers[key],
  }));
  return {
    unified: true,
    legacy: false,
    schemaVersion: cmpNum(doc.schemaVersion),
    base,
    head,
    baseSource: cmpStr(doc.baseSource) || (base ? "explicit" : "none"),
    bounds: cmpObj(doc.bounds),
    assessment: {
      base: cmpAssessment(assessment.base),
      head: cmpAssessment(assessment.head),
    },
    answers,
    sections,
    summary: answers.whatChanged.summary,
    gaps,
    truncated,
    complete,
  };
}

// comparisonRequestPaths builds both read-only compare requests used by the
// Compare tab: the unified review endpoint and the legacy changed-files/diff
// fallback. The fallback stays wired so old servers remain usable.
export function comparisonRequestPaths(opts) {
  const o = opts || {};
  const repo = String(o.repo || "");
  const from = String(o.from || "").trim();
  const to = String(o.to || o.defaultTo || "").trim();
  const destination = String(o.destination || "").trim();
  const offset = Math.max(0, parseInt(o.offset || "0", 10) || 0);
  const mode = from ? "diff" : "changed";
  const legacy = new URLSearchParams();
  legacy.set("limit", "100");
  if (offset > 0) legacy.set("offset", String(offset));
  if (mode === "diff") {
    legacy.set("fromRepo", repo);
    legacy.set("fromRef", from);
    legacy.set("toRepo", repo);
    legacy.set("toRef", to);
  } else {
    legacy.set("repo", repo);
    legacy.set("ref", to);
  }
  return {
    mode,
    legacyPath: (mode === "diff" ? "/datasets/diff?" : "/datasets/changed-files?") + legacy.toString(),
    unifiedPath: comparisonQueryPath({ repo, ref: to, base: from, destination }),
  };
}

// Presentation mappings live here so the decomposed dataset components share
// one vocabulary. They map daemon-owned state/classification values to Eva
// display states; they never derive producer eligibility, quality outcomes,
// or history meaning from other evidence.
export function qualityTone(outcome) {
  switch (outcome) {
    case "passed": return "success";
    case "failed": case "quarantined": case "quarantine_failed": case "unavailable": return "failure";
    case "warned": return "queued";
    default: return "skipped";
  }
}

export function reviewTone(status) {
  switch (status) {
    case "eligible": case "affected": return "success";
    case "changed": return "queued";
    case "unchanged": case "none": case "not_applicable": return "skipped";
    case "blocked": case "unknown": return "failure";
    default: return "queued";
  }
}

export function reviewCardTone(status) {
  switch (status) {
    case "eligible": case "affected": case "unchanged": return "mint";
    case "blocked": case "unknown": return "alert";
    case "changed": return "amber";
    default: return "default";
  }
}

export function changeTone(change) {
  switch (change) {
    case "added": return "success";
    case "removed": return "failure";
    case "changed": return "queued";
    case "unchanged": return "skipped";
    default: return "queued";
  }
}

export function assessmentTone(assessment) {
  if (!assessment || !assessment.available) return "skipped";
  return assessment.productionEligible ? "success" : "failure";
}

export function assessmentLabel(assessment) {
  if (!assessment) return "unavailable";
  if (!assessment.available) return assessment.origin || "unavailable";
  return assessment.classification || "assessed";
}

export function recordTone(rec) {
  if (!rec) return "queued";
  if (rec.status === "completed") return "success";
  if (rec.status === "noop") return "queued";
  return "failure";
}
