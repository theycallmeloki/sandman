import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  assessmentLabel,
  assessmentTone,
  comparisonModel,
  comparisonRequestPaths,
  qualityTone,
} from "../dataset.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const read = (rel) => readFileSync(path.join(ROOT, rel), "utf8");
const VIEW_FILES = [
  "web/views/Dataset.js",
  "web/views/DatasetShell.js",
  "web/views/DatasetInvestigation.js",
  "web/views/DatasetComparison.js",
  "web/views/DatasetPromotion.js",
  "web/views/DatasetQuality.js",
];
const sources = Object.fromEntries(VIEW_FILES.map((f) => [f, read(f)]));

function fixtureComparison() {
  return JSON.parse(read("web/test/fixtures/revision-comparison-api.json"));
}

test("dataset components stay build-free ES modules with runtime templates", () => {
  for (const file of VIEW_FILES) {
    const src = sources[file];
    assert.match(src, /template:\s*`/, `${file} must keep a runtime template (no SFC/build step)`);
    assert.doesNotMatch(src, /\.vue["']/, `${file} must not depend on a single-file component compiler`);
    assert.doesNotMatch(src, /<script\s+setup/, `${file} must not use SFC script setup`);
    assert.doesNotMatch(src, /v-html\s*=/, `${file} must not render raw HTML`);
  }
  const view = sources["web/views/Dataset.js"];
  for (const component of [
    "DatasetShell",
    "DatasetInvestigation",
    "DatasetComparison",
    "DatasetPromotion",
    "DatasetQuality",
  ]) {
    assert.match(view, new RegExp(`<${component}\\b`), `Dataset view must compose ${component}`);
  }
});

test("decomposed templates preserve dataset forms, routes, and tabs", () => {
  const all = VIEW_FILES.map((f) => sources[f]).join("\n");
  for (const label of [
    "dataset revision",
    "browse files filter",
    "preview file",
    "compare revisions",
    "promote options",
    "rollback options",
  ]) {
    assert.match(all, new RegExp(`aria-label="${label}"`), `missing form aria-label: ${label}`);
  }
  assert.match(sources["web/views/DatasetShell.js"], /<EvaTabs\b/, "tab switcher must remain in the shell");
  assert.match(sources["web/views/DatasetShell.js"], /datasetHref\(/, "shell navigation must use dataset routes");
  assert.match(sources["web/views/DatasetShell.js"], /overview\.quality\.state/, "overview quality must render daemon state directly");
  assert.match(sources["web/views/Dataset.js"], /parseDatasetQuery\(/, "route query parsing must be preserved");
  assert.match(sources["web/views/DatasetComparison.js"], /parseDatasetQuery\(/, "compare query state must be preserved");
  assert.match(sources["web/views/DatasetComparison.js"], /comparisonRequestPaths\(/);
  assert.match(sources["web/views/DatasetInvestigation.js"], /journeyQueryPath\(/, "investigation must use the daemon journey query");
  const investigation = read("web/views/Investigation.js");
  assert.match(investigation, /subj\.commit \|\| subj\.ref/, "investigation browse must prefer resolved commit over mutable ref");
  assert.match(investigation, /latest branch head \(live\)/, "investigation must label live branch navigation");
  assert.match(sources["web/views/DatasetShell.js"], /subjectCommit/, "shell must accept the resolved subject commit");
  assert.match(sources["web/views/DatasetComparison.js"], /subjectCommit/, "comparison must propagate the resolved subject commit");
  assert.match(sources["web/views/DatasetQuality.js"], /subjectCommit/, "quality must propagate the resolved subject commit");
  assert.match(sources["web/views/DatasetPromotion.js"], /subjectCommit/, "promotion must propagate the resolved subject commit");
  assert.match(sources["web/views/Dataset.js"], /subject-commit="resolvedCommit"/, "dataset view must pass resolved commit to shell/components");
  const journeyReport = read("web/views/JourneyReport.js");
  assert.match(journeyReport, /journeyLinkMode\(/, "journey report must label snapshot vs live links");
  assert.match(journeyReport, /InvestigationSummary/, "journey report must render the concise summary");
  assert.ok(
    journeyReport.indexOf("<InvestigationSummary") < journeyReport.indexOf('class="journey-stages"'),
    "summary card must render before detailed journey stages",
  );
  const investigationView = read("web/views/Investigation.js");
  assert.match(investigationView, /InvestigationSummary/, "primary investigation view must render the concise summary");
  assert.ok(
    investigationView.indexOf("<InvestigationSummary") < investigationView.indexOf('class="pulse"'),
    "primary investigation summary must render at the top before stats/stages",
  );
  assert.match(investigationView, /Copy investigation link/, "investigation view must expose the copy-link action");
  assert.match(investigationView, /investigationShareLink\(/, "investigation view must copy the server-owned reproducible route");
  assert.match(investigationView, /snapshot:\s*this\.sharedSnapshot/, "investigation query must carry the shared findings snapshot");
  assert.match(investigationView, /journeyCLICommand\(/, "investigation view must supplement the server CLI command with the browser connection address");
  assert.match(investigationView, /liveDestination/, "investigation view must show the live destination observation separately");
  const summaryView = read("web/views/InvestigationSummary.js");
  assert.match(summaryView, /summary\.whatHappened/);
  assert.match(summaryView, /summary\.dataChanged/);
  assert.match(summaryView, /summary\.trust/);
  assert.match(summaryView, /summary\.nextSteps/);
  assert.match(summaryView, /summary\.execution/, "summary must render execution outcome separately");
  assert.match(summaryView, /summary\.promotion/, "summary must render promotion eligibility separately");
  assert.match(summaryView, /summary\.evidence/, "summary must render evidence completeness separately");
  assert.match(summaryView, /Copy incident summary/, "summary must expose the copy incident summary action");
  assert.match(summaryView, /journeyIncidentText\(/, "summary must use the server incident text with pinned link");
  assert.match(read("web/views/DatasetInvestigation.js"), /JourneyReport/, "dataset investigation view must render the shared journey report");
  assert.doesNotMatch(summaryView, /v-html\s*=/);
  assert.match(sources["web/views/DatasetPromotion.js"], /promotionPlanPayload\(/);
  assert.match(sources["web/views/DatasetPromotion.js"], /promotionApplyPayload\(/);
  assert.match(sources["web/views/DatasetPromotion.js"], /openPromoteConfirm\(\)/, "promotion confirmation gate must be preserved");
  assert.match(sources["web/views/DatasetPromotion.js"], /openRollbackConfirm\(\)/, "rollback confirmation gate must be preserved");
  assert.match(sources["web/views/DatasetQuality.js"], /quality\.outcome/, "quality must render the daemon outcome");
  assert.match(sources["web/views/DatasetQuality.js"], /quality\.gaps/, "quality gaps must stay visible");
});

test("comparison request paths preserve unified and legacy fallback wiring", () => {
  const parent = comparisonRequestPaths({ repo: "data", to: "staging", destination: "data@prod", offset: 0 });
  assert.equal(parent.mode, "changed");
  assert.equal(parent.unifiedPath, "/datasets/compare?repo=data&ref=staging&destination=data%40prod");
  assert.equal(parent.legacyPath, "/datasets/changed-files?limit=100&repo=data&ref=staging");

  const diff = comparisonRequestPaths({ repo: "data", from: "v1", to: "staging", offset: 100 });
  assert.equal(diff.mode, "diff");
  assert.equal(diff.unifiedPath, "/datasets/compare?repo=data&ref=staging&base=v1");
  assert.equal(diff.legacyPath, "/datasets/diff?limit=100&offset=100&fromRepo=data&fromRef=v1&toRepo=data&toRef=staging");
});

test("dashboard renders daemon-authoritative assessment fields without re-deriving them", () => {
  const doc = fixtureComparison();
  const model = comparisonModel(doc);
  assert.equal(model.assessment.head.classification, doc.assessment.head.classification);
  assert.equal(model.assessment.head.productionEligible, doc.assessment.head.productionEligible);
  assert.equal(assessmentLabel(model.assessment.head), doc.assessment.head.classification);
  assert.equal(assessmentTone(model.assessment.head), doc.assessment.head.productionEligible ? "success" : "failure");

  // The server classification is rendered verbatim even when it does not
  // match a client-side inference from reasons or eligibility.
  const contradictory = {
    available: true,
    origin: "persisted",
    classification: "server_named_classification",
    productionEligible: false,
    reasons: [{ code: "producer_failed", blocking: true, message: "failed" }],
    warnings: [],
  };
  assert.equal(assessmentLabel(contradictory), "server_named_classification");
  assert.equal(assessmentTone(contradictory), "failure");

  const unavailable = { available: false, origin: "missing", productionEligible: true, classification: "production_ready", reasons: [], warnings: [] };
  assert.equal(assessmentLabel(unavailable), "missing", "unavailable assessments must show the daemon origin, not infer a verdict");
  assert.equal(assessmentTone(unavailable), "skipped");

  const readable = assessmentLabel({ available: true, productionEligible: true, classification: "production_ready" });
  assert.equal(readable, "production_ready");
});

test("comparison model preserves daemon-owned producer, quality, and history assessment", () => {
  const doc = fixtureComparison();
  // Make server evidence intentionally disagree with any naive client
  // re-derivation from producer job/quality rows.
  doc.answers.quality.head.outcome = "unavailable";
  doc.answers.quality.head.complete = false;
  doc.answers.quality.head.producerJobs = [{
    jobId: "job-head", pipeline: "data",
    quality: { state: "passed", checks: { passed: 3, failed: 0, skipped: 0 } },
  }];
  doc.answers.inputs.gaps = [{ code: "provenance_gap", subject: "job-head", message: "missing provenance" }];
  doc.answers.inputs.complete = false;
  doc.answers.inputs.missingCommits = ["deadbeefdeadbeef"];
  doc.answers.promotion.headClassification = "execution_failed";
  doc.answers.promotion.headProductionEligible = false;
  delete doc.complete;

  const model = comparisonModel(doc);
  assert.equal(model.answers.quality.head.outcome, "unavailable");
  assert.equal(model.answers.quality.head.complete, false);
  assert.equal(model.answers.quality.head.producerJobs[0].quality.state, "passed");
  assert.equal(qualityTone(model.answers.quality.head.outcome), "failure");
  assert.equal(model.answers.inputs.complete, false);
  assert.deepEqual(model.answers.inputs.gaps.map((g) => g.code), ["provenance_gap"]);
  assert.deepEqual(model.answers.inputs.missingCommits, ["deadbeefdeadbeef"]);
  assert.equal(model.answers.promotion.headClassification, "execution_failed");
  assert.equal(model.answers.promotion.headProductionEligible, false);
});

test("dataset components never derive producer eligibility or history meaning client-side", () => {
  const comparison = sources["web/views/DatasetComparison.js"];
  const quality = sources["web/views/DatasetQuality.js"];
  const promotion = sources["web/views/DatasetPromotion.js"];
  const shell = sources["web/views/DatasetShell.js"];
  const view = sources["web/views/Dataset.js"];

  for (const src of [comparison, quality, promotion, shell, view]) {
    assert.doesNotMatch(src, /productionEligible\s*(?::|=)\s*[^,\n]*(?:\bsome\b|\bevery\b)/);
    assert.doesNotMatch(src, /\.eligible\s*=/);
  }
  assert.match(comparison, /review\.assessment\.head/);
  assert.match(comparison, /assessmentLabel\(review\.assessment\.head\)/);
  assert.match(comparison, /section\.answer\.headClassification/);
  assert.match(comparison, /section\.answer\.headProductionEligible/);
  assert.match(comparison, /section\.answer\.assessment\.head/);
  assert.doesNotMatch(comparison, /\.(some|every)\(\s*\(?\s*(producer|row|job)/, "do not aggregate producer rows into a verdict");
  assert.match(quality, /qualityTone\(quality\.outcome\)/);
  assert.doesNotMatch(quality, /quality\.outcome\s*===?\s*["']passed["']\s*\?/, "quality outcome must not be recomputed");
  assert.match(promotion, /row\.eligible/, "promotion provenance must render the plan's eligibility field");
  assert.match(promotion, /row\.blockingReasons/, "promotion provenance must render the plan's blocking reasons");
  assert.match(promotion, /plan\.applyable/, "apply gates must use daemon plan applyability");
  assert.match(view, /row\.finished/);
  assert.match(view, /key:\s*"lifecycle"/, "history lifecycle must come from the history table field");
  assert.doesNotMatch(view, /row\.lifecycle\s*===?\s*["']finished["']/, "history lifecycle must not be inferred");
  assert.doesNotMatch(view, /row\.finished\s*\?/, "finished state must render daemon value directly");
});
