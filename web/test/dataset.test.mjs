import test from "node:test";
import assert from "node:assert/strict";
import {
  DATASET_ROUTE_RE,
  datasetHref,
  datasetRouteProps,
  datasetComponentProps,
  datasetTab,
  datasetFileHref,
  parseDatasetQuery,
  encodeDatasetQuery,
  newIdempotencyKey,
  promotionPlanPayload,
  promotionApplyPayload,
  promotionCliCommand,
  INVESTIGATE_ROUTE_RE,
  investigateHref,
  investigateRouteProps,
  investigateComponentProps,
  journeyQueryPath,
  journeyStatusState,
  journeyAnswerState,
  journeyIncidentSummary,
  journeyIncidentText,
  journeyBaseRelationship,
  journeyObservedHeads,
  journeyHeadWarnings,
  journeySnapshotSummary,
  journeyNavigation,
  journeyReproducible,
  journeyFocus,
  investigationShareLink,
  journeyCLICommand,
  journeyConnectionAddr,
  journeyLiveDestination,
  journeyLinkMode,
  journeyLinkIsLive,
  journeySnapshotDatasetHref,
  journeyLiveDatasetHref,
  JOURNEY_LINK_MODE_SNAPSHOT,
  JOURNEY_LINK_MODE_LIVE,
  sortedCountEntries,
  DATASET_TABS,
} from "../dataset.js";
import { api, promotionPost } from "../shared.js";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

const read = (rel) => readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), rel), "utf8");

test("dataset hash routes round-trip repo, encoded ref, tab, and query state", () => {
  const href = datasetHref("data", "feature/one", "preview", { path: "dir/a b.csv", rev: "0123456789abcdef" });
  const m = DATASET_ROUTE_RE.exec(href);
  assert.ok(m, "route regex must match built href: " + href);
  const props = datasetRouteProps(m);
  assert.equal(props.repo, "data");
  assert.equal(props.ref, "feature/one");
  assert.equal(props.tab, "preview");
  assert.deepEqual(parseDatasetQuery(props.qs), { path: "dir/a b.csv", rev: "0123456789abcdef" });
});

test("dataset routes default unknown tabs to browse and preserve deep-link path query", () => {
  const m = DATASET_ROUTE_RE.exec("#/datasets/data/master/not-a-tab");
  assert.equal(datasetRouteProps(m).tab, "browse");
  assert.equal(datasetTab("quality"), "quality");
  assert.equal(datasetTab("bogus"), "browse");
  const file = datasetFileHref("data", "master", "nested/orders.csv", "abcdef0123456789");
  assert.equal(parseDatasetQuery(DATASET_ROUTE_RE.exec(file)[4]).path, "nested/orders.csv");
  assert.equal(encodeDatasetQuery({ path: "a b", rev: "", offset: 0 }), "path=a%20b&offset=0");
});

test("investigation route round-trips repo, encoded ref, and focus query", () => {
  const href = investigateHref("data", "feature/one", { base: "master", destination: "data@prod", job: "job-1", pipeline: "pipe" });
  const m = INVESTIGATE_ROUTE_RE.exec(href);
  assert.ok(m, "route regex must match built href: " + href);
  assert.deepEqual(investigateRouteProps(m), {
    repo: "data",
    ref: "feature/one",
    qs: "base=master&destination=data%40prod&job=job-1&pipeline=pipe",
  });
  assert.equal(investigateHref("data", "master"), "#/investigate/data/master");
  const query = investigateRouteProps(INVESTIGATE_ROUTE_RE.exec("#/investigate?repo=docs&ref=v1"));
  assert.equal(query.repo, "docs");
  assert.equal(query.ref, "v1");
  assert.deepEqual(investigateComponentProps(INVESTIGATE_ROUTE_RE.exec("#/investigate/docs/v1?job=j1")), {
    repo: "docs", revision: "v1", qs: "job=j1",
  });
  assert.equal("ref" in investigateComponentProps(INVESTIGATE_ROUTE_RE.exec("#/investigate/docs/v1")), false);
  assert.ok(DATASET_TABS.some((t) => t.value === "investigation"), "dataset page includes an Investigation tab");
});

test("journey query path carries optional focus, snapshot, and only positive bounds", () => {
  assert.equal(
    journeyQueryPath({ repo: "data", ref: "master", base: "v1", destination: "data@prod", job: "j1", pipeline: "p", snapshot: "abc123", jobsLimit: 10, maxRows: 0, maxBytes: 2048 }),
    "/datasets/journey?repo=data&ref=master&base=v1&destination=data%40prod&job=j1&pipeline=p&snapshot=abc123&jobsLimit=10&maxBytes=2048",
  );
  assert.equal(journeyQueryPath({ repo: "data", ref: "master", jobsLimit: -1, maxFiles: "not-a-number" }), "/datasets/journey?repo=data&ref=master");
});

test("three-question answer states keep success, failure, unknown, and incomplete distinct", () => {
  assert.equal(journeyAnswerState("succeeded"), "success");
  assert.equal(journeyAnswerState("eligible"), "success");
  assert.equal(journeyAnswerState("complete"), "success");
  assert.equal(journeyAnswerState("failed"), "failure");
  assert.equal(journeyAnswerState("blocked"), "failure");
  assert.equal(journeyAnswerState("incomplete"), "queued");
  assert.equal(journeyAnswerState("in_progress"), "queued");
  assert.equal(journeyAnswerState("unknown"), "skipped");
  assert.equal(journeyAnswerState("not_applicable"), "stopped");
});

test("incident summary text is verbatim, relationship-labelled, and pins the investigation link", () => {
  const route = "#/investigate/data/2222222222222222?base=1111111111111111&snapshot=abc123";
  const incident = {
    dataset: "data@master at commit 2222222222222222",
    execution: "succeeded — producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)",
    causeKind: "none",
    cause: "no execution failure identified",
    limitations: ["Quality policy not configured", "Cost estimate unavailable"],
    output: "data@2222222222222222: 2 file(s), 12 bytes; 2 changed file(s) vs comparison base 1111111111111111",
    promotion: "eligible for data@prod — eligible under destination policy: destination data@prod: applyable=true blocking=0 warnings=0",
    baseRelationship: "comparison_base",
    baseLabel: "Comparison base",
    base: "data@main at commit 1111111111111111",
    evidence: "incomplete — Quality policy not configured; Cost estimate unavailable",
    investigationLink: route,
    investigationCommand: "sandman investigate data@2222222222222222 --base 1111111111111111 --snapshot abc123",
    snapshotAvailable: true,
    snapshotStatus: "available; matches shared snapshot",
    findingsSnapshot: "abc123",
    text: [
      "Sandman incident investigation summary",
      "Dataset: data@master at commit 2222222222222222",
      "Execution: succeeded — producer job execution succeeded (1 producer job(s): success=1 failed/killed=0)",
      "Cause: no execution failure identified",
      "Limitations: Quality policy not configured; Cost estimate unavailable",
      "Output: data@2222222222222222: 2 file(s), 12 bytes; 2 changed file(s) vs comparison base 1111111111111111",
      "Promotion: eligible for data@prod — eligible under destination policy: destination data@prod: applyable=true blocking=0 warnings=0",
      "Comparison base: data@main at commit 1111111111111111",
      "Evidence: incomplete — Quality policy not configured; Cost estimate unavailable",
      "Investigation link: " + route,
      "Snapshot: available; matches shared snapshot (findings snapshot abc123)",
      "Note: read-only summary copied from authoritative investigation stages; no actions were inferred.",
    ].join("\n"),
  };
  const journey = {
    incidentSummary: incident,
    baseRelationship: { kind: "comparison_base", label: "Comparison base", source: "explicit", repo: "data", ref: "main", commit: "1111111111111111" },
  };
  const parsed = journeyIncidentSummary(journey);
  assert.equal(parsed.investigationLink, route);
  assert.equal(parsed.causeKind, "none");
  assert.equal(parsed.baseLabel, "Comparison base");
  assert.deepEqual(parsed.limitations, ["Quality policy not configured", "Cost estimate unavailable"]);
  assert.equal(parsed.snapshotAvailable, true);
  assert.equal(parsed.snapshotStatus, "available; matches shared snapshot");
  assert.equal(parsed.text, incident.text);
  // Unknown origin keeps the relative route and emits the reproducible CLI
  // command alongside it without mutating the server document.
  const noOrigin = journeyIncidentText(journey);
  assert.ok(noOrigin.includes("Investigation link: " + route), noOrigin);
  assert.ok(noOrigin.includes("Investigation command: " + incident.investigationCommand), noOrigin);
  assert.equal(journey.incidentSummary.text, incident.text, "journey document must not be mutated");
  // Known origin qualifies the route and removes the command fallback.
  const withOrigin = journeyIncidentText(journey, "http://127.0.0.1:14242/");
  assert.ok(withOrigin.includes("Investigation link: http://127.0.0.1:14242/" + route), withOrigin);
  assert.ok(!withOrigin.includes("Investigation command:"), withOrigin);
  assert.equal(journey.incidentSummary.text, incident.text, "origin-qualified copy must not mutate server text");
  // Calling again without an origin restores the relative-route/command copy.
  const restored = journeyIncidentText(journey);
  assert.equal(restored, noOrigin, "copied text restoration must return the unknown-origin fallback");
  assert.equal(journey.incidentSummary.text, incident.text, "restored copy must still not mutate server text");
  // Credentialed origins are rejected as link origins and never leak secrets.
  const credentialOrigin = journeyIncidentText(journey, "http://alice:super-secret@127.0.0.1:14242/");
  assert.ok(credentialOrigin.includes("Investigation link: " + route), credentialOrigin);
  assert.ok(!credentialOrigin.includes("super-secret") && !credentialOrigin.includes("alice"), credentialOrigin);
  assert.ok(credentialOrigin.includes("Investigation command: sandman investigate"), credentialOrigin);
  // A journey without an embedded incident command derives the fallback from
  // its reproducible identity.
  const derived = journeyIncidentText({
    incidentSummary: { investigationLink: route, text: "Investigation link: " + route },
    reproducible: { route, cliCommand: "sandman investigate data@2222222222222222 --base 1111111111111111 --snapshot abc123" },
  });
  assert.ok(derived.includes("Investigation command: sandman investigate data@2222222222222222"), derived);
  assert.equal(journeyIncidentSummary({}), null);
  assert.equal(journeyIncidentText({}), "");
  // Unavailable link/snapshot and unknown evidence stay explicit and verbatim.
  const unavailable = {
    incidentSummary: {
      investigationLink: "unavailable",
      snapshotAvailable: false,
      snapshotStatus: "unavailable",
      text: "Evidence: incomplete — Evidence gap (provenance_unavailable)\nInvestigation link: unavailable\nSnapshot: unavailable (findings snapshot is unavailable)",
    },
  };
  const kept = journeyIncidentText(unavailable, "http://127.0.0.1:14242");
  assert.equal(kept, unavailable.incidentSummary.text);
  assert.ok(kept.includes("Investigation link: unavailable"));
  assert.ok(kept.includes("Snapshot: unavailable"));
});

test("base relationship labels distinguish verified parent from comparison base", () => {
  const parent = journeyBaseRelationship({
    baseRelationship: { kind: "parent", label: "Parent revision", source: "parent", repo: "data", ref: "1111111111111111", commit: "1111111111111111" },
  });
  assert.deepEqual(parent, {
    kind: "parent", label: "Parent revision", source: "parent",
    repo: "data", ref: "1111111111111111", commit: "1111111111111111",
  });
  const newer = journeyBaseRelationship({
    baseRelationship: { kind: "comparison_base", label: "Comparison base", source: "explicit", repo: "data", ref: "2222222222222222", commit: "2222222222222222" },
  });
  assert.equal(newer.label, "Comparison base");
  assert.equal(newer.kind, "comparison_base");
  assert.equal(journeyBaseRelationship({}), null);
  // The summary data-changed display uses the server-owned relationship label.
  const src = read("../views/InvestigationSummary.js");
  assert.match(src, /changed\.baseLabel \|\| "comparison base"/, "summary must render explicit parent/comparison base label");
  const inv = read("../views/Investigation.js");
  assert.match(inv, /baseRelationship \? baseRelationship\.label/, "investigation subject must render relationship label");
});

test("journey status vocabulary maps to Eva states and counts sort deterministically", () => {
  assert.equal(journeyStatusState("ok"), "success");
  assert.equal(journeyStatusState("blocked"), "failure");
  assert.equal(journeyStatusState("attention"), "queued");
  assert.equal(journeyStatusState("unknown"), "skipped");
  assert.equal(journeyStatusState("not_applicable"), "stopped");
  assert.deepEqual(sortedCountEntries({ files: 2, bytes: 9 }), [{ key: "bytes", value: 9 }, { key: "files", value: 2 }]);
});

test("journey snapshot model separates immutable subject/base from server-owned head observations", () => {
  const journey = {
    requested: { repo: "data", ref: "release", base: "v1", destination: "data@prod" },
    subject: { repo: "data", ref: "release", kind: "branch", commit: "2222222222222222", branch: "release" },
    base: { repo: "data", ref: "v1", kind: "tag", commit: "1111111111111111", branch: "master", tag: "data@v1" },
    destination: { repo: "data", ref: "data@prod", commit: "4444444444444444" },
    observed: {
      subjectHead: {
        repo: "data", branch: "release", commit: "3333333333333333", snapshotCommit: "2222222222222222",
        available: true, moved: true, changedDuringRequest: true,
      },
      destinationHead: {
        repo: "data", branch: "prod", commit: "", snapshotCommit: "4444444444444444",
        available: false, moved: false, changedDuringRequest: true,
      },
    },
  };
  const summary = journeySnapshotSummary(journey);
  assert.equal(summary.subject.commit, "2222222222222222");
  assert.equal(summary.subject.ref, "release");
  assert.equal(summary.base.commit, "1111111111111111");
  assert.equal(summary.destination.commit, "4444444444444444");
  assert.equal(summary.requested.ref, "release");
  assert.equal(summary.requested.base, "v1");
  const heads = journeyObservedHeads(journey);
  assert.deepEqual(heads.map((h) => [h.role, h.warning]), [
    ["subjectHead", "branch_moved"],
    ["destinationHead", "branch_unavailable"],
  ]);
  assert.equal(heads[0].snapshotCommit, "2222222222222222");
  assert.equal(heads[0].commit, "3333333333333333");
  const warnings = journeyHeadWarnings(journey);
  assert.deepEqual(warnings.map((w) => w.code), ["branch_moved", "branch_unavailable"]);
  assert.match(warnings[0].message, /data@release moved to 3333333333333333 \(snapshot 2222222222222222\)/);
  assert.match(warnings[1].message, /data@prod no longer resolves \(snapshot 4444444444444444\)/);

  const clean = journeySnapshotSummary({ subject: { repo: "data", ref: "main", commit: "aaaaaaaaaaaaaaaa" } });
  assert.equal(clean.requested.ref, "main");
  assert.deepEqual(clean.observedHeads, []);
  assert.deepEqual(clean.warnings, []);
  assert.equal(journeySnapshotSummary(null), null);
});

test("dataset component binding renames the revision prop off Vue's reserved ref key", () => {
  const m = DATASET_ROUTE_RE.exec(datasetHref("data", "feature/one", "compare", { from: "v1" }));
  const props = datasetComponentProps(m);
  assert.deepEqual(props, { repo: "data", revision: "feature/one", tab: "compare", qs: "from=v1" });
  assert.equal("ref" in props, false, "v-bind must not carry the reserved ref key");
});

test("promotion plan payload omits defaults and includes reviewed explicit options", () => {
  assert.deepEqual(
    promotionPlanPayload({ action: "promote", source: "data@abc", destination: "data@master", validationPolicy: "", maxDiffFiles: "" }),
    { action: "promote", source: "data@abc", destination: "data@master" },
  );
  assert.deepEqual(
    promotionPlanPayload({
      action: "promote", source: "data@abc", destination: "data@master",
      validationPolicy: "advisory", allowEmpty: true, maxDiffFiles: "25",
      override: { actor: " alice ", reason: " incident " },
    }),
    {
      action: "promote", source: "data@abc", destination: "data@master",
      validationPolicy: "advisory", allowEmpty: true, maxDiffFiles: 25,
      override: { actor: "alice", reason: "incident" },
    },
  );
  assert.deepEqual(
    promotionPlanPayload({ action: "rollback", destination: "data@master", promotionId: "promo-1", downstreamPolicy: "recompute" }),
    { action: "rollback", destination: "data@master", promotionId: "promo-1", downstreamPolicy: "recompute" },
  );
});

test("promotion apply payload pins reviewed plan fields and reuses the key", () => {
  const plan = {
    action: "promote",
    planHash: "a".repeat(64),
    expectedDestinationHead: "1111222233334444",
    resultRevision: "5555666677778888",
    validationPolicy: "require",
    allowEmpty: true,
    source: { repo: "data", ref: "candidate", commit: "5555666677778888" },
    destination: { ref: "data@master", repo: "data", branch: "master" },
  };
  const body = promotionApplyPayload(plan, "k".repeat(32), {
    source: "data@5555666677778888",
    override: { actor: "alice", reason: "" },
  });
  assert.equal(body.action, "promote");
  assert.equal(body.source, "data@5555666677778888");
  assert.equal(body.expectedDestinationHead, "1111222233334444");
  assert.equal(body.expectedSourceCommit, "5555666677778888");
  assert.equal(body.expectedPlanHash, "a".repeat(64));
  assert.equal(body.validationPolicy, "require");
  assert.equal(body.allowEmpty, true);
  assert.equal(body.idempotencyKey, "k".repeat(32));
  assert.deepEqual(body.override, { actor: "alice", reason: "" });

  const rollbackBody = promotionApplyPayload({ ...plan, action: "rollback", downstreamPolicy: "restore" }, "r".repeat(32), {
    promotionId: "promo-xyz",
  });
  assert.equal(rollbackBody.action, "rollback");
  assert.equal(rollbackBody.source, undefined);
  assert.equal(rollbackBody.expectedSourceCommit, undefined);
  assert.equal(rollbackBody.promotionId, "promo-xyz");
  assert.equal(rollbackBody.downstreamPolicy, "restore");
  assert.equal(rollbackBody.idempotencyKey, "r".repeat(32));
});

test("idempotency keys are 32 hex and unique; CLI fallback names the pins", () => {
  const a = newIdempotencyKey();
  const b = newIdempotencyKey();
  assert.match(a, /^[0-9a-f]{32}$/);
  assert.match(b, /^[0-9a-f]{32}$/);
  assert.notEqual(a, b);

  const plan = {
    action: "promote", planHash: "b".repeat(64), expectedDestinationHead: "1111222233334444",
    validationPolicy: "require", allowEmpty: false,
    source: { commit: "5555666677778888" }, destination: { ref: "data@master" },
  };
  const cmd = promotionCliCommand(plan, "key123", { source: "data@5555666677778888" });
  assert.match(cmd, /^sandman promote apply data@5555666677778888 --to data@master --expect-source 5555666677778888 --expect-head 1111222233334444 --expect-plan b{64} --validation-policy require --idempotency-key key123$/);

  const rb = promotionCliCommand(
    { ...plan, action: "rollback", destination: { ref: "data@master" } },
    "rk",
    { promotionId: "promo-1" },
  );
  assert.match(rb, /^sandman promote rollback data@master --promotion promo-1 --expect-head 1111222233334444/);
  assert.match(rb, /--idempotency-key rk$/);
});

test("dashboard POST helper is restricted to promotion endpoints and surfaces refusal fields", async () => {
  await assert.rejects(() => promotionPost("/jobs/prune", {}), /only promotion endpoints/);

  const calls = [];
  globalThis.fetch = async (url, init) => {
    calls.push({ url, init });
    if (url === "/api/v1/promotions") {
      return new Response(JSON.stringify({
        error: "cross-origin promotion apply is not allowed",
        code: "forbidden",
        blocking: [{ code: "stale_head", message: "head moved" }],
      }), { status: 403, headers: { "Content-Type": "application/json" } });
    }
    return new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } });
  };

  const ok = await promotionPost("/promotions/plan", { action: "promote" });
  assert.deepEqual(ok, { ok: true });
  assert.equal(calls[0].url, "/api/v1/promotions/plan");
  assert.equal(calls[0].init.method, "POST");
  assert.equal(calls[0].init.headers["Content-Type"], "application/json");

  await assert.rejects(
    () => promotionPost("/promotions", { action: "promote", idempotencyKey: "k" }),
    (err) => {
      assert.equal(err.status, 403);
      assert.equal(err.code, "forbidden");
      assert.match(err.message, /cross-origin/);
      assert.equal(err.detail.blocking[0].code, "stale_head");
      return true;
    },
  );

  globalThis.fetch = async () => new Response(JSON.stringify({ error: "unauthorized", code: "unauthorized" }), {
    status: 401,
    headers: { "Content-Type": "application/json" },
  });
  await assert.rejects(() => api("/datasets/overview?repo=data&ref=master"), (err) => {
    assert.equal(err.status, 401);
    assert.equal(err.code, "unauthorized");
    return true;
  });
});


test("journey navigation identity separates snapshot commits from live branch heads", () => {
  const journey = {
    requested: { repo: "data", ref: "release", base: "v1", destination: "data@prod" },
    subject: { repo: "data", ref: "release", kind: "branch", commit: "2222222222222222", branch: "release" },
    base: { repo: "data", ref: "v1", kind: "tag", commit: "1111111111111111" },
    destination: { repo: "data", ref: "data@prod", commit: "4444444444444444" },
    observed: {
      subjectHead: { repo: "data", branch: "release", commit: "3333333333333333", snapshotCommit: "2222222222222222", available: true, moved: true },
      destinationHead: { repo: "data", branch: "prod", commit: "5555555555555555", snapshotCommit: "4444444444444444", available: true, moved: true },
    },
    navigation: {
      requestedRepo: "data", requestedRef: "release", subjectCommit: "2222222222222222",
      currentBranch: "release", currentHead: "3333333333333333", currentHeadAvailable: true,
      comparisonBaseRef: "v1", comparisonBaseCommit: "1111111111111111",
      promotionDestination: "data@prod", promotionDestinationCommit: "4444444444444444",
      promotionDestinationHead: "5555555555555555", promotionDestinationHeadAvailable: true,
    },
  };
  const nav = journeyNavigation(journey);
  assert.equal(nav.snapshotMode, JOURNEY_LINK_MODE_SNAPSHOT);
  assert.equal(nav.liveMode, JOURNEY_LINK_MODE_LIVE);
  assert.equal(nav.requestedRef, "release");
  assert.equal(nav.subjectCommit, "2222222222222222");
  assert.equal(nav.source, "data@2222222222222222");
  assert.equal(nav.currentHead, "3333333333333333");
  assert.equal(nav.currentHeadAvailable, true);
  assert.equal(nav.comparisonBaseRef, "v1");
  assert.equal(nav.comparisonBaseCommit, "1111111111111111");
  assert.equal(nav.promotionDestination, "data@prod");
  assert.equal(nav.promotionDestinationCommit, "4444444444444444");
  assert.equal(nav.promotionDestinationHead, "5555555555555555");
  assert.equal(journeySnapshotDatasetHref(journey, "browse"), "#/datasets/data/2222222222222222/browse");
  assert.equal(journeySnapshotDatasetHref(journey, "compare", { base: "1111111111111111" }), "#/datasets/data/2222222222222222/compare?base=1111111111111111");
  assert.equal(journeyLiveDatasetHref(journey, "browse"), "#/datasets/data/release/browse");
  assert.equal(journeySnapshotDatasetHref(null, "browse"), "");
  assert.equal(journeyLiveDatasetHref({ subject: { repo: "data", ref: "1111111111111111", kind: "commit", commit: "1111111111111111" } }, "browse"), "");
  assert.equal(journeyNavigation(null), null);
});

test("reproducible investigation identity exposes pinned route, snapshot, and separate live destination", () => {
  const journey = {
    reproducible: {
      repo: "data",
      subjectCommit: "2222222222222222",
      comparisonBaseCommit: "1111111111111111",
      jobId: "job-1",
      pipeline: "pipe",
      destination: "data@prod",
      findingsSnapshot: "abc123",
      route: "#/investigate/data/2222222222222222?base=1111111111111111&destination=data%40prod&job=job-1&pipeline=pipe&snapshot=abc123",
      cliCommand: "sandman investigate data@2222222222222222 --base 1111111111111111 --destination data@prod --job job-1 --pipeline pipe",
      requestedSnapshot: "abc123",
      snapshotMatch: false,
      liveDestination: {
        repo: "data", branch: "prod", commit: "5555555555555555", snapshotCommit: "4444444444444444",
        available: true, moved: true, changedDuringRequest: false,
      },
    },
  };
  const rep = journeyReproducible(journey);
  assert.equal(rep.subjectCommit, "2222222222222222");
  assert.equal(rep.comparisonBaseCommit, "1111111111111111");
  assert.equal(rep.jobId, "job-1");
  assert.equal(rep.findingsSnapshot, "abc123");
  assert.equal(rep.route, journey.reproducible.route);
  assert.equal(rep.snapshotMatch, false);
  assert.equal(rep.liveDestination.status, "changed");
  assert.equal(
    investigationShareLink(journey, "http://127.0.0.1:8080/"),
    "http://127.0.0.1:8080/#/investigate/data/2222222222222222?base=1111111111111111&destination=data%40prod&job=job-1&pipeline=pipe&snapshot=abc123",
  );
  assert.equal(investigationShareLink(journey, "http://127.0.0.1:8080/dashboard?x=1#/old"), "http://127.0.0.1:8080/dashboard/#/investigate/data/2222222222222222?base=1111111111111111&destination=data%40prod&job=job-1&pipeline=pipe&snapshot=abc123");
  assert.equal(investigationShareLink(journey, ""), journey.reproducible.route);
  const live = journeyLiveDestination(journey);
  assert.equal(live.status, "changed");
  assert.equal(live.label, "data@prod");

  const unchanged = {
    reproducible: {
      ...journey.reproducible,
      snapshotMatch: true,
      liveDestination: { repo: "data", branch: "prod", commit: "4444444444444444", snapshotCommit: "4444444444444444", available: true, moved: false, changedDuringRequest: false },
    },
  };
  assert.equal(journeyLiveDestination(unchanged).status, "unchanged");
  const unavailable = {
    reproducible: {
      ...journey.reproducible,
      liveDestination: { repo: "data", branch: "prod", commit: "", snapshotCommit: "4444444444444444", available: false, moved: false, changedDuringRequest: false },
    },
  };
  assert.equal(journeyLiveDestination(unavailable).status, "unavailable");
  assert.equal(journeyLiveDestination({ reproducible: { ...journey.reproducible, liveDestination: undefined } }), null);
  assert.equal(journeyReproducible(null), null);
  assert.equal(investigationShareLink({ reproducible: { route: "" } }, "http://x/"), "");

  // The browser supplements the server-owned canonical command with its
  // effective connection address, preserves snapshot verification/focus/
  // limits, replaces a stale --addr, and never emits credentials.
  const canonical = "sandman investigate data@2222222222222222 --base 1111111111111111 --destination data@prod --destination-commit 4444444444444444 --job job-1 --pipeline pipe --snapshot abc123 --jobs-limit 10";
  const withCommand = { reproducible: { ...journey.reproducible, cliCommand: canonical } };
  assert.equal(
    journeyCLICommand(withCommand, { addr: "127.0.0.1:14242" }),
    canonical + " --addr 127.0.0.1:14242",
  );
  assert.equal(
    journeyCLICommand(withCommand, "127.0.0.1:4242"),
    canonical + " --addr 127.0.0.1:4242",
  );
  assert.equal(
    journeyCLICommand({ reproducible: { ...journey.reproducible, cliCommand: canonical + " --addr 127.0.0.1:14242" } }, { addr: "127.0.0.1:4343" }),
    canonical + " --addr 127.0.0.1:4343",
  );
  assert.equal(journeyCLICommand(withCommand, { addr: "alice:secret@127.0.0.1:14242" }), canonical);
  assert.equal(journeyCLICommand(withCommand, { addr: "http://127.0.0.1:14242/path" }), canonical);
  assert.equal(journeyCLICommand({ reproducible: { ...journey.reproducible, cliCommand: "" } }, { addr: "127.0.0.1:14242" }), "");
  assert.equal(journeyConnectionAddr("alice@host:1"), "");
  assert.equal(journeyConnectionAddr("127.0.0.1:14242"), "127.0.0.1:14242");
});

test("journey link modes label snapshot links and explicit live links", () => {
  assert.equal(JOURNEY_LINK_MODE_SNAPSHOT, "snapshot");
  assert.equal(JOURNEY_LINK_MODE_LIVE, "live");
  assert.equal(journeyLinkMode({ rel: "browse", mode: "snapshot", commit: "abc" }), "snapshot");
  assert.equal(journeyLinkMode({ rel: "latest-browse", mode: "live" }), "live");
  assert.equal(journeyLinkMode({ rel: "browse" }), "snapshot");
  assert.equal(journeyLinkIsLive({ rel: "latest-browse", mode: "live" }), true);
  assert.equal(journeyLinkIsLive({ rel: "browse", mode: "snapshot" }), false);
});

test("journey query path carries focus, snapshot verification, and bounds", () => {
  const path = journeyQueryPath({
    repo: "data",
    ref: "c222222222222222",
    base: "c111111111111111",
    destination: "data@prod",
    destinationCommit: "c333333333333333",
    job: "job-1",
    pipeline: "pipe",
    snapshot: "abc123",
    jobsLimit: 10,
    evaluationsLimit: 5,
    maxFiles: 20,
    maxRows: 100,
    maxBytes: 2048,
  });
  for (const needle of [
    "repo=data",
    "ref=c222222222222222",
    "base=c111111111111111",
    "destination=data%40prod",
    "destinationCommit=c333333333333333",
    "job=job-1",
    "pipeline=pipe",
    "snapshot=abc123",
    "jobsLimit=10",
    "evaluationsLimit=5",
    "maxFiles=20",
    "maxRows=100",
    "maxBytes=2048",
  ]) {
    assert.ok(path.includes(needle), `journey query path missing ${needle}: ${path}`);
  }
});

test("journey focus separates requested metadata from validated resolved focus", () => {
  const resolvedFromJob = journeyFocus({
    requested: { job: "job-1", pipeline: "" },
    focus: { stage: "job", jobId: "job-1", pipeline: "producer" },
  });
  assert.deepEqual(resolvedFromJob.requested, { jobId: "job-1", pipeline: "" });
  assert.deepEqual(resolvedFromJob.resolved, { stage: "job", jobId: "job-1", pipeline: "producer", available: true, historical: false, unavailableReason: "" });
  const standalone = journeyFocus({
    requested: { pipeline: "producer" },
    focus: { stage: "pipeline", pipeline: "producer" },
  });
  assert.deepEqual(standalone.requested, { jobId: "", pipeline: "producer" });
  assert.deepEqual(standalone.resolved, { stage: "pipeline", jobId: "", pipeline: "producer", available: true, historical: false, unavailableReason: "" });
  assert.equal(journeyFocus(null), null);
});
