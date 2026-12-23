import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  COMPARISON_SECTION_KEYS,
  comparisonQueryPath,
  comparisonModel,
  isUnifiedComparison,
} from "../dataset.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function unifiedComparison() {
  const base = { repo: "data", ref: "master", kind: "branch", commit: "fedcba9876543210", branch: "master" };
  const head = { repo: "data", ref: "staging", kind: "branch", commit: "0123456789abcdef", branch: "staging" };
  const gap = { code: "missing_input_commit", subject: "deadbeefdeadbeef", message: "input commit is not in the store" };
  const assessmentHead = {
    available: true,
    origin: "persisted",
    persisted: true,
    id: "assess-1",
    rulesVersion: 1,
    classification: "execution_failed",
    productionEligible: false,
    reasons: [
      { code: "producer_failed", blocking: true, message: "producer job failed" },
      { code: "quality_failed", blocking: true, message: "quality report failed" },
    ],
    warnings: [{ code: "legacy_producer", message: "older producer record" }],
  };
  const assessmentBase = {
    available: true,
    origin: "persisted",
    persisted: true,
    id: "assess-0",
    rulesVersion: 1,
    classification: "production_ready",
    productionEligible: true,
    reasons: [],
    warnings: [],
  };
  return {
    schemaVersion: 1,
    base,
    head,
    baseSource: "parent",
    bounds: { jobsLimit: 100, maxFiles: 50, maxRows: 500, maxBytes: 1048576 },
    assessment: { base: assessmentBase, head: assessmentHead },
    answers: {
      whatChanged: {
        status: "changed",
        reasons: [
          { code: "z_last", message: "second" },
          { code: "a_first", message: "first" },
          { code: "a_first", message: "first" },
        ],
        evidence: [
          { kind: "diff", id: "fedcba9876543210..0123456789abcdef", target: "http://example.invalid/diff" },
          { kind: "changed-files", id: "0123456789abcdef", target: "http://example.invalid/changed-files" },
        ],
        gaps: [gap, gap],
        truncated: false,
        complete: true,
        renameDetection: "none",
        summary: {
          added: 1, modified: 1, deleted: 1, unchanged: 4, totalChanges: 3,
          addedBytes: 5, modifiedOldBytes: 2, modifiedNewBytes: 3, deletedBytes: 1,
        },
      },
      inputs: {
        status: "changed",
        reasons: [{ code: "inputs_changed", message: "input bindings changed" }],
        evidence: [{ kind: "provenance", id: head.commit, target: "/api/v1/repos/data/commits/" + head.commit + "/provenance" }],
        gaps: [gap],
        truncated: false,
        complete: false,
        base: {
          producers: [{
            origin: "job", jobId: "job-base", pipeline: "data", pipelineVersion: 2,
            state: "success", manifestId: "manifest-base", manifestAvailable: true,
            sourceCommitments: [{ kind: "repo", repo: "raw", branch: "master", commit: "aaaaaaaaaaaaaaaa" }],
            inputCommits: ["aaaaaaaaaaaaaaaa"],
          }],
          inputCommits: ["aaaaaaaaaaaaaaaa"],
        },
        head: {
          producers: [{
            origin: "connector", pipeline: "data", pipelineVersion: 3, state: "success",
            manifestId: "manifest-head", manifestAvailable: false,
            sourceCommitments: [{ kind: "connector", connector: "s3", runId: "run-1" }],
            inputCommits: [],
          }],
          inputCommits: [],
        },
        changes: [
          {
            pipeline: "data", kind: "binding", key: "raw", repo: "raw", branch: "master",
            change: "changed", changedFields: ["commit"],
            base: { kind: "repo", repo: "raw", branch: "master", commit: "aaaaaaaaaaaaaaaa" },
            head: { kind: "repo", repo: "raw", branch: "master", commit: "bbbbbbbbbbbbbbbb" },
          },
          { pipeline: "data", kind: "producer", change: "added", changedFields: [] },
        ],
        changedCommits: [{ commit: "aaaaaaaaaaaaaaaa", change: "removed" }, { commit: "bbbbbbbbbbbbbbbb", change: "added" }],
        missingCommits: ["deadbeefdeadbeef"],
      },
      pipeline: {
        status: "changed",
        reasons: [],
        evidence: [{ kind: "job", id: "job-head", target: "/api/v1/jobs/job-head" }],
        gaps: [],
        truncated: false,
        complete: true,
        base: { producers: [{ origin: "job", jobId: "job-base", pipeline: "data", pipelineVersion: 2, executionPlanHash: "plan-base" }] },
        head: { producers: [{ origin: "job", jobId: "job-head", pipeline: "data", pipelineVersion: 3, executionPlanHash: "plan-head" }] },
        changes: [{
          pipeline: "data", origin: "job", change: "changed", changedFields: ["pipelineVersion", "executionPlanHash"],
          fields: [
            { field: "pipelineVersion", base: "2", head: "3", changed: true },
            { field: "image", base: "alpine:3.21", head: "alpine:3.21", changed: false },
          ],
          base: { pipeline: "data", pipelineVersion: 2, executionPlanHash: "plan-base" },
          head: { pipeline: "data", pipelineVersion: 3, executionPlanHash: "plan-head" },
        }],
      },
      schema: {
        status: "changed",
        reasons: [],
        evidence: [{ kind: "profile", id: head.commit, target: "/api/v1/datasets/profile?repo=data&ref=" + head.commit }],
        gaps: [],
        truncated: false,
        complete: true,
        scope: "csv_tsv_only",
        base: {
          summary: { totalFiles: 3, totalBytes: 100, filesProfiled: 1, bytesRead: 20, tabularFiles: 1 },
          formats: [{ format: "csv", files: 1, bytes: 20 }],
          limits: { maxFiles: 50, maxRows: 500, maxBytes: 1048576 },
        },
        head: {
          summary: { totalFiles: 4, totalBytes: 140, filesProfiled: 2, bytesRead: 60, tabularFiles: 2 },
          formats: [{ format: "csv", files: 2, bytes: 60 }],
          limits: { maxFiles: 50, maxRows: 500, maxBytes: 1048576 },
        },
        delta: {
          schemaChanges: [{ path: "t.csv", kind: "added_column", column: "extra", from: "", to: "int" }],
          formats: [{ format: "csv", baseFiles: 1, headFiles: 2, baseBytes: 20, headBytes: 60, filesDelta: 1, bytesDelta: 40 }],
          totalFilesDelta: 1, totalBytesDelta: 40, tabularFilesDelta: 1, filesProfiledDelta: 1,
        },
      },
      quality: {
        status: "changed",
        reasons: [],
        evidence: [{ kind: "quality", id: head.commit, target: "/api/v1/datasets/quality?repo=data&ref=" + head.commit }],
        gaps: [],
        truncated: false,
        complete: true,
        base: {
          schemaVersion: 1, revision: base, outcome: "passed",
          producerJobs: [{ jobId: "job-base", pipeline: "data", quality: { state: "passed", checks: { passed: 4, failed: 0, skipped: 0 } } }],
          contractBindings: [], contractEvaluations: [], gaps: [], complete: true, truncated: false,
        },
        head: {
          schemaVersion: 1, revision: head, outcome: "failed",
          producerJobs: [{ jobId: "job-head", pipeline: "data", quality: { state: "failed", checks: { passed: 3, failed: 1, skipped: 0 } } }],
          contractBindings: [], contractEvaluations: [],
          gaps: [{ code: "quality_evidence_mismatched_hash", subject: "job-head", message: "hash mismatch" }],
          complete: false, truncated: false,
        },
        delta: {
          outcomeChanged: true, baseOutcome: "passed", headOutcome: "failed",
          producerChanges: [{
            pipeline: "data", baseJobId: "job-base", headJobId: "job-head", change: "changed",
            changedFields: ["state", "checks"], baseState: "passed", headState: "failed",
            baseChecks: { passed: 4, failed: 0, skipped: 0 }, headChecks: { passed: 3, failed: 1, skipped: 0 },
          }],
          contractChanges: [{
            contract: { name: "extract-contract", version: 2, hash: "c".repeat(64) }, pathGlob: "/*.csv",
            change: "changed", changedFields: ["outcome"], baseOutcome: "pass", headOutcome: "fail",
          }],
          findingsDelta: { breaking: 1, warning: 0, info: 0 },
        },
      },
      cost: {
        status: "changed",
        reasons: [],
        evidence: [{ kind: "cost-estimate", id: "job-head", target: "/api/v1/cost/estimate?target=job%3Ajob-head" }],
        gaps: [],
        truncated: false,
        complete: true,
        assumptions: {
          currency: "EUR", electricityPerKWh: 0.2, cpuHour: 0.25, gpuHour: 0.5, storageGBMonth: 0.01,
          wattsPerCPU: 10, wattsPerGPU: 100, baseWatts: 5, source: "configured",
          defaulted: ["wattsPerCPU", "currency"],
        },
        notes: ["reference rates; measured usage stays separate", "no generatedAt timestamp"],
        base: {
          items: [{ kind: "job", id: "job-base", jobId: "job-base", pipeline: "data", usageKnown: true }],
          measuredUsage: { usageJobs: 1, cpuSeconds: 1, executionSeconds: 10, wallSeconds: 11, incrementalStorageBytes: 1000 },
          estimate: { total: { available: true, amount: 0.5 } },
          missingUsageJobs: [], unavailableProducers: [], truncated: false, complete: true,
        },
        head: {
          items: [{ kind: "job", id: "job-head", jobId: "job-head", pipeline: "data", usageKnown: false, missingReason: "usage_missing" }],
          measuredUsage: { usageJobs: 0, cpuSeconds: 0, executionSeconds: 0, wallSeconds: 0, incrementalStorageBytes: 0 },
          estimate: { total: { available: false, amount: 0, reason: "usage_missing" } },
          missingUsageJobs: ["job-head"],
          unavailableProducers: [{ kind: "connector", id: "conn-1", pipeline: "data", reason: "connectors have no job usage" }],
          truncated: false, complete: false,
        },
        delta: {
          currency: "EUR",
          total: { available: false, amount: 0, reason: "head usage is incomplete" },
          cpuCompute: { available: false, amount: 0, reason: "head usage is incomplete" },
          measuredUsage: { available: false, reason: "head usage is incomplete" },
        },
      },
      promotion: {
        status: "blocked",
        reasons: [
          { code: "destination_blocked", message: "destination promotion plan is not applyable" },
          { code: "assessment_unavailable", message: "revision assessment evidence is unavailable" },
        ],
        evidence: [
          { kind: "provenance", id: head.commit, target: "/api/v1/repos/data/commits/" + head.commit + "/provenance" },
          { kind: "promotion-plan", id: "planhash1234", target: "/api/v1/promotions/plan" },
        ],
        gaps: [],
        truncated: false,
        complete: true,
        assessment: { base: assessmentBase, head: assessmentHead },
        assessmentChanges: [
          { field: "classification", base: "production_ready", head: "execution_failed" },
          { field: "productionEligible", base: "true", head: "false" },
        ],
        headClassification: "execution_failed",
        headProductionEligible: false,
        destination: {
          ref: "data@production", repo: "data", branch: "production",
          destinationPolicySource: "destination_default", validationPolicy: "require", allowEmpty: false,
          expectedDestinationHead: "1111222233334444", resultRevision: head.commit,
          rollbackRevision: "1111222233334444", noChanges: false, planHash: "planhash1234",
          applyable: false,
          blocking: [{ code: "validation_failed", message: "required validation failed" }],
          warnings: ["destination has open commits"],
          validation: { policy: "require", outcome: "failed", revision: head.commit, overridden: false, checks: [{ id: "quality", kind: "quality", status: "failed", required: true }] },
          delivery: { key: "promo-key", existing: false, notify: true, action: "deliver", reason: "configured" },
          downstreamSummary: { direct: 1, downstream: 2, willTrigger: 2, estimatedJobs: 3, inconsistent: 0 },
        },
      },
      downstream: {
        status: "affected",
        reasons: [],
        evidence: [
          { kind: "impact", id: head.commit, target: "/api/v1/datasets/impact?repo=data&ref=" + head.commit },
          { kind: "consumers", id: head.commit, target: "/api/v1/datasets/consumers?repo=data&ref=" + head.commit },
        ],
        gaps: [],
        truncated: false,
        complete: true,
        head: {
          revision: head, effectiveBranch: "staging",
          summary: { direct: 1, downstream: 1, total: 2, stopped: 0, blocked: 1, affectedJobs: 2 },
          affectedPipelines: [
            { pipeline: "consumer-staging", role: "direct", hop: 0, state: "running", branches: ["staging"], jobCount: 1, blockedBy: [] },
            { pipeline: "consumer-downstream", role: "downstream", hop: 1, state: "blocked", branches: ["staging"], jobCount: 1, blockedBy: ["consumer-staging"] },
          ],
          affectedBranches: ["staging"], warnings: [], truncated: false,
        },
        base: {
          revision: base, effectiveBranch: "master",
          summary: { direct: 1, downstream: 0, total: 1, stopped: 0, blocked: 0, affectedJobs: 1 },
          affectedPipelines: [
            { pipeline: "consumer-master", role: "direct", hop: 0, state: "running", branches: ["master"], jobCount: 1, blockedBy: [] },
          ],
          affectedBranches: ["master"], warnings: [], truncated: false,
        },
        delta: {
          pipelinesAdded: ["consumer-staging", "consumer-downstream"], pipelinesRemoved: ["consumer-master"],
          pipelinesRetained: [], branchesAdded: ["staging"], branchesRemoved: ["master"], branchesRetained: [],
          affectedJobsDelta: 1, sameEffectiveBranch: false, staticPipelineSetsEqual: false, note: "",
        },
        destination: {
          repo: "data", branch: "production",
          summary: { direct: 1, downstream: 2, willTrigger: 2, estimatedJobs: 3, inconsistent: 0 },
          deliveryAction: "deliver", deliveryReason: "configured", notify: true,
        },
      },
    },
    gaps: [gap],
    truncated: false,
    complete: false,
  };
}

function reverseKeys(value) {
  if (Array.isArray(value)) return value.map(reverseKeys);
  if (!value || typeof value !== "object") return value;
  const out = {};
  for (const key of Object.keys(value).reverse()) out[key] = reverseKeys(value[key]);
  return out;
}

function scrambleEnvelopeArrays(value) {
  if (Array.isArray(value)) return value.map(scrambleEnvelopeArrays);
  if (!value || typeof value !== "object") return value;
  const out = {};
  for (const [key, item] of Object.entries(value)) {
    if (["reasons", "gaps", "evidence", "warnings", "defaulted"].includes(key) && Array.isArray(item)) {
      out[key] = item.slice().reverse().map(scrambleEnvelopeArrays);
    } else {
      out[key] = scrambleEnvelopeArrays(item);
    }
  }
  return out;
}

test("comparison query path is deterministic and omits empty optional fields", () => {
  assert.equal(
    comparisonQueryPath({ repo: "data", ref: "feature/one", base: "master", destination: "data@production" }),
    "/datasets/compare?repo=data&ref=feature%2Fone&base=master&destination=data%40production",
  );
  assert.equal(
    comparisonQueryPath({ repo: " data ", ref: " staging ", base: "", destination: "  " }),
    "/datasets/compare?repo=data&ref=staging",
  );
});

test("unified comparison trusts server top-level summary instead of reconstructing it", () => {
  const doc = unifiedComparison();
  doc.gaps = [{ code: "server_authoritative", subject: "head", message: "top-level gap" }];
  doc.truncated = false;
  doc.complete = false;
  doc.answers.whatChanged.truncated = true;
  doc.answers.whatChanged.gaps = [{ code: "answer_only", subject: "head", message: "answer gap" }];
  const model = comparisonModel(doc);
  assert.deepEqual(model.gaps.map((g) => g.code), ["server_authoritative"]);
  assert.equal(model.truncated, false);
  assert.equal(model.complete, false);
});

test("unified comparison model maps all eight answers in fixed order", () => {
  const doc = unifiedComparison();
  assert.equal(isUnifiedComparison(doc), true);
  assert.equal(isUnifiedComparison({ summary: {}, changes: [] }), false);
  assert.equal(comparisonModel(null), null);

  const model = comparisonModel(doc);
  assert.equal(model.unified, true);
  assert.equal(model.legacy, false);
  assert.equal(model.base.commit, "fedcba9876543210");
  assert.equal(model.head.commit, "0123456789abcdef");
  assert.equal(model.baseSource, "parent");
  assert.deepEqual(model.sections.map((s) => s.key), COMPARISON_SECTION_KEYS);
  assert.deepEqual(model.sections.map((s) => s.title), [
    "changes", "provenance / inputs", "pipeline identity", "schema",
    "quality", "cost", "promotion eligibility", "downstream impact",
  ]);
  for (const section of model.sections) assert.equal(section.answer, model.answers[section.key]);

  assert.equal(model.assessment.head.classification, "execution_failed");
  assert.equal(model.assessment.head.productionEligible, false);
  assert.deepEqual(model.assessment.head.reasons.map((r) => r.code), ["producer_failed", "quality_failed"]);
  assert.deepEqual(model.assessment.head.warnings.map((w) => w.code), ["legacy_producer"]);

  assert.deepEqual(model.answers.whatChanged.reasons.map((r) => r.code), ["a_first", "z_last"]);
  assert.deepEqual(model.answers.whatChanged.evidence.map((e) => e.kind), ["changed-files", "diff"]);
  assert.equal(model.answers.whatChanged.summary.totalChanges, 3);
  assert.deepEqual(model.gaps.map((g) => g.code), ["missing_input_commit"]);
  assert.equal(model.complete, false);

  const inputs = model.answers.inputs;
  assert.equal(inputs.base.producers[0].origin, "job");
  assert.equal(inputs.head.producers[0].origin, "connector");
  assert.equal(inputs.head.producers[0].manifestAvailable, false);
  assert.equal(inputs.changes[0].bindingLabel, "raw@master raw");
  assert.ok(inputs.changes[0]._key);
  assert.deepEqual(inputs.changedCommits.map((c) => c.commit), ["aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"]);
  assert.deepEqual(inputs.missingCommits, ["deadbeefdeadbeef"]);

  const pipeline = model.answers.pipeline;
  assert.deepEqual(pipeline.changes[0].fieldDiffs.map((f) => f.field), ["pipelineVersion"]);
  assert.equal(pipeline.changes[0].fields[1].changed, false);

  const schema = model.answers.schema;
  assert.equal(schema.scope, "csv_tsv_only");
  assert.equal(schema.delta.schemaChanges[0].column, "extra");
  assert.equal(schema.delta.formats[0].bytesDelta, 40);

  const quality = model.answers.quality;
  assert.equal(quality.delta.outcomeChanged, true);
  assert.equal(quality.delta.producerChanges[0].headState, "failed");
  assert.equal(quality.delta.contractChanges[0].contractName, "extract-contract");
  assert.equal(quality.delta.findingsDelta.breaking, 1);

  const cost = model.answers.cost;
  assert.equal(cost.assumptions.currency, "EUR");
  assert.deepEqual(cost.assumptions.defaulted, ["currency", "wattsPerCPU"]);
  assert.equal(cost.base.estimate.total.available, true);
  assert.equal(cost.head.estimate.total.available, false);
  assert.equal(cost.delta.total.available, false);
  assert.equal(cost.delta.measuredUsage.available, false);
  assert.deepEqual(cost.head.missingUsageJobs, ["job-head"]);
  assert.equal(cost.head.unavailableProducers[0].kind, "connector");

  const promo = model.answers.promotion;
  assert.equal(promo.status, "blocked");
  assert.equal(promo.headClassification, "execution_failed");
  assert.equal(promo.headProductionEligible, false);
  assert.equal(promo.assessmentChanges[0].field, "classification");
  assert.equal(promo.destination.applyable, false);
  assert.equal(promo.destination.blocking[0].code, "validation_failed");
  assert.ok(promo.destination.blocking[0]._key);
  assert.equal(promo.destination.validation.checks[0]._key, "check:quality");
  assert.equal(promo.destination.rollbackRevision, "1111222233334444");

  const down = model.answers.downstream;
  assert.equal(down.head.effectiveBranch, "staging");
  assert.equal(down.base.effectiveBranch, "master");
  assert.equal(down.head.affectedPipelines.length, 2);
  assert.ok(down.head.affectedPipelines[0]._key);
  assert.deepEqual(down.delta.pipelinesRemoved, ["consumer-master"]);
  assert.equal(down.destination.deliveryAction, "deliver");
});

test("comparison normalization is deterministic across key order and array order", () => {
  const doc = unifiedComparison();
  const a = comparisonModel(doc);
  const b = comparisonModel(scrambleEnvelopeArrays(reverseKeys(doc)));
  assert.deepEqual(a, b);
  assert.deepEqual(a.sections.map((s) => s.key), b.sections.map((s) => s.key));
  const c = comparisonModel(doc);
  assert.equal(JSON.stringify(a), JSON.stringify(c));
});

test("missing, null, and gap states fail closed without throwing", () => {
  const sparse = comparisonModel({
    schemaVersion: 1,
    base: null,
    head: { repo: "data", ref: "root", kind: "commit", commit: "1111222233334444" },
    baseSource: "none",
    bounds: null,
    assessment: { base: null, head: null },
    answers: {},
    gaps: null,
    truncated: true,
  });
  assert.equal(sparse.unified, true);
  assert.equal(sparse.base, null);
  assert.equal(sparse.baseSource, "none");
  assert.equal(sparse.assessment.head, null);
  assert.equal(sparse.sections.length, 8);
  for (const section of sparse.sections) {
    assert.equal(section.status, "unknown");
    assert.equal(section.complete, false);
    assert.deepEqual(section.gaps, []);
    assert.deepEqual(section.reasons, []);
    assert.deepEqual(section.evidence, []);
  }
  assert.deepEqual(sparse.gaps, []);
  assert.equal(sparse.truncated, true);
  assert.equal(sparse.complete, false);
  assert.equal(sparse.answers.cost.delta.total.available, false);
  assert.equal(sparse.answers.promotion.destination, null);

  const gapDoc = comparisonModel({
    schemaVersion: 1,
    base: null,
    head: { repo: "data", ref: "root", kind: "commit", commit: "1111222233334444" },
    baseSource: "none",
    bounds: {},
    assessment: {
      base: null,
      head: { available: false, origin: "absent", classification: "unverified", productionEligible: false, reasons: [{ code: "assessment_unavailable", blocking: true }], warnings: [] },
    },
    answers: {
      whatChanged: { status: "not_applicable", reasons: [{ code: "no_base", message: "no base revision was resolved" }], evidence: [], gaps: [], truncated: false, complete: true, summary: {} },
      promotion: {
        status: "unknown",
        reasons: [{ code: "assessment_unavailable", message: "revision assessment evidence is unavailable" }],
        evidence: [],
        gaps: [{ code: "assessment_unavailable", subject: "1111222233334444", message: "head revision assessment evidence is unavailable" }],
        truncated: false,
        complete: false,
        assessment: { base: null, head: null },
        assessmentChanges: [],
        headClassification: "",
        headProductionEligible: false,
        destination: null,
      },
      downstream: {
        status: "none",
        reasons: [],
        evidence: [],
        gaps: [],
        truncated: false,
        complete: true,
        head: { revision: { repo: "data", ref: "root", kind: "commit", commit: "1111222233334444" }, effectiveBranch: "master", summary: {}, affectedPipelines: [], affectedBranches: [], warnings: [], truncated: false },
        base: null,
        delta: {},
        destination: null,
      },
    },
    gaps: [{ code: "assessment_unavailable", subject: "1111222233334444", message: "head revision assessment evidence is unavailable" }],
    truncated: false,
    complete: false,
  });
  assert.equal(gapDoc.base, null);
  assert.equal(gapDoc.complete, false);
  assert.equal(gapDoc.answers.whatChanged.status, "not_applicable");
  assert.equal(gapDoc.answers.promotion.status, "unknown");
  assert.equal(gapDoc.answers.promotion.destination, null);
  assert.equal(gapDoc.answers.promotion.gaps[0].code, "assessment_unavailable");
  assert.equal(gapDoc.answers.downstream.base, null);
  assert.equal(gapDoc.answers.downstream.delta.pipelinesAdded.length, 0);
  assert.equal(gapDoc.gaps[0].code, "assessment_unavailable");
});

test("legacy changed-files and diff payloads remain compatible", () => {
  const revision = { repo: "data", ref: "master", kind: "branch", commit: "0123456789abcdef", branch: "master" };
  const changed = comparisonModel({
    schemaVersion: 1,
    revision,
    hasBase: false,
    base: null,
    baseSource: "none",
    renameDetection: "none",
    summary: { added: 0, modified: 0, deleted: 0, unchanged: 0, totalChanges: 0 },
    changes: [],
    total: 0,
    limit: 100,
    offset: 0,
    hasMore: false,
  }, { mode: "changed" });
  assert.equal(changed.unified, false);
  assert.equal(changed.legacy, true);
  assert.equal(changed.legacyMode, "changed");
  assert.equal(changed.base, null);
  assert.equal(changed.head.commit, revision.commit);
  assert.equal(changed.baseSource, "none");
  assert.equal(changed.answers.whatChanged.status, "not_applicable");
  assert.deepEqual(changed.sections, []);

  const diff = comparisonModel({
    schemaVersion: 1,
    from: { repo: "data", ref: "master", kind: "branch", commit: "fedcba9876543210", branch: "master" },
    to: revision,
    renameDetection: "none",
    summary: { added: 1, modified: 0, deleted: 0, unchanged: 0, totalChanges: 1, addedBytes: 5 },
    changes: [{ path: "a.txt", status: "added", newHash: "abc", newSize: 5 }],
    total: 1,
    limit: 100,
    offset: 0,
    hasMore: false,
  }, { mode: "diff" });
  assert.equal(diff.unified, false);
  assert.equal(diff.legacyMode, "diff");
  assert.equal(diff.base.commit, "fedcba9876543210");
  assert.equal(diff.head.commit, revision.commit);
  assert.equal(diff.summary.totalChanges, 1);
  assert.equal(diff.changes[0]._key, "a.txt");
  assert.equal(diff.answers.whatChanged.status, "changed");
});

test("dataset view wires the unified compare endpoint and renders sections in model order", () => {
  const view = readFileSync(path.join(ROOT, "web/views/Dataset.js"), "utf8");
  const src = readFileSync(path.join(ROOT, "web/views/DatasetComparison.js"), "utf8");
  assert.match(view, /DatasetComparison/);
  assert.match(src, /comparisonRequestPaths\(/);
  assert.match(src, /comparisonModel\(/);
  assert.match(src, /v-for="section in review\.sections"/);
  assert.match(src, /section\.gaps/);
});
test("checked-in API comparison fixture maps losslessly through the dashboard model", () => {
  const raw = readFileSync(path.join(ROOT, "web/test/fixtures/revision-comparison-api.json"), "utf8");
  const doc = JSON.parse(raw);
  assert.equal(isUnifiedComparison(doc), true);
  const model = comparisonModel(doc);
  assert.equal(model.unified, true);
  assert.equal(model.legacy, false);
  assert.equal(model.schemaVersion, 1);
  assert.equal(model.baseSource, "explicit");
  assert.equal(model.base.commit, doc.base.commit);
  assert.equal(model.head.commit, doc.head.commit);
  assert.equal(model.complete, true);
  assert.equal(model.truncated, false);
  assert.deepEqual(model.gaps, []);
  assert.deepEqual(model.bounds, doc.bounds);
  assert.deepEqual(model.sections.map((s) => s.key), COMPARISON_SECTION_KEYS);
  assert.deepEqual(model.sections.map((s) => s.status), [
    "changed", "changed", "changed", "changed", "changed", "changed", "blocked", "affected",
  ]);
  for (const section of model.sections) {
    assert.equal(section.complete, true);
    assert.equal(section.truncated, false);
    assert.equal(section.answer, model.answers[section.key]);
  }

  assert.equal(model.assessment.head.classification, "execution_failed");
  assert.equal(model.assessment.head.productionEligible, false);

  const what = model.answers.whatChanged;
  assert.equal(what.renameDetection, "none");
  assert.equal(what.summary.added, 1);
  assert.equal(what.summary.modified, 1);
  assert.equal(what.summary.totalChanges, 2);
  assert.equal(what.summary.addedBytes, 4);

  const inputs = model.answers.inputs;
  assert.equal(inputs.base.producers.length, 1);
  assert.equal(inputs.head.producers.length, 2);
  assert.equal(inputs.head.producers[0].sourceCommitments.length, 1);
  assert.equal(inputs.changes.length, 3);
  assert.equal(inputs.changes[0].bindingLabel.includes("raw@master"), true);
  assert.deepEqual(inputs.changedCommits.map((c) => c.change), ["added"]);
  assert.deepEqual(inputs.missingCommits, []);

  const pipeline = model.answers.pipeline;
  assert.equal(pipeline.changes.length, 2);
  assert.equal(pipeline.changes[0].pipeline, "data");
  assert.deepEqual(pipeline.changes[0].fieldDiffs.map((f) => f.field), [
    "pipelineVersion", "pipelineVersionRef", "specCommit", "pipelineVersionDigest",
    "executionPlanHash", "manifestId", "manifestDigest",
  ]);
  assert.equal(pipeline.changes[1].change, "added");

  const schema = model.answers.schema;
  assert.equal(schema.scope, "csv_tsv_only");
  assert.equal(schema.base.summary.tabularFiles, 1);
  assert.equal(schema.head.summary.tabularFiles, 2);
  assert.deepEqual(schema.delta.schemaChanges.map((c) => c.kind), ["added_file", "added_column"]);
  assert.equal(schema.delta.schemaChanges[1].column, "extra");
  assert.equal(schema.delta.totalFilesDelta, 1);

  const quality = model.answers.quality;
  assert.equal(quality.base.outcome, "passed");
  assert.equal(quality.head.outcome, "failed");
  assert.equal(quality.delta.outcomeChanged, true);
  assert.equal(quality.delta.producerChanges.length, 2);
  assert.equal(quality.delta.producerChanges[0].change, "changed");
  assert.deepEqual(quality.delta.producerChanges[0].changedFields, ["reportHash"]);
  assert.equal(quality.delta.producerChanges[0].baseState, "passed");
  assert.equal(quality.delta.producerChanges[0].headState, "passed");
  assert.equal(quality.delta.producerChanges[1].change, "added");
  assert.equal(quality.delta.producerChanges[1].headState, "failed");
  assert.deepEqual(quality.delta.findingsDelta, { breaking: 0, warning: 0, info: 0 });

  const cost = model.answers.cost;
  assert.equal(cost.assumptions.currency, "EUR");
  assert.equal(cost.assumptions.source, "mixed");
  assert.equal(cost.assumptions.cpuHour, 0.25);
  assert.equal(cost.base.complete, true);
  assert.equal(cost.head.complete, true);
  assert.equal(cost.delta.total.available, true);
  assert.equal(cost.delta.measuredUsage.available, true);
  assert.equal(cost.delta.measuredUsage.cpuSeconds, 2);
  assert.equal(cost.delta.measuredUsage.executionSeconds, 25);
  assert.deepEqual(cost.head.missingUsageJobs, []);
  assert.equal(cost.notes.length > 0, true);

  const promo = model.answers.promotion;
  assert.equal(promo.status, "blocked");
  assert.equal(promo.headClassification, "execution_failed");
  assert.equal(promo.headProductionEligible, false);
  assert.deepEqual(promo.assessmentChanges.map((c) => c.field), [
    "classification", "productionEligible", "reasons",
  ]);
  assert.equal(promo.destination.ref, "data@production");
  assert.equal(promo.destination.applyable, false);
  assert.equal(promo.destination.planHash.length, 64);
  assert.equal(promo.destination.rollbackRevision, doc.base.commit);
  assert.equal(promo.destination.blocking.length, 1);
  assert.equal(promo.destination.blocking[0].code, "validation_failed");
  assert.deepEqual(promo.destination.blocking[0].checkIds, ["requiredPaths"]);
  assert.deepEqual(promo.destination.blocking[0].reasons, ["quality check failed"]);
  assert.equal(promo.destination.blocking[0].producerJobId, "job-parity-head-b");
  assert.equal(promo.destination.validation.outcome, "failed");
  assert.equal(promo.destination.validation.checks.length, 2);

  const down = model.answers.downstream;
  assert.equal(down.base.effectiveBranch, "master");
  assert.equal(down.head.effectiveBranch, "staging");
  assert.deepEqual(down.head.affectedPipelines.map((p) => p.pipeline), ["consumer-staging"]);
  assert.deepEqual(down.base.affectedPipelines.map((p) => p.pipeline), ["consumer-master"]);
  assert.deepEqual(down.delta.pipelinesAdded, ["consumer-staging"]);
  assert.deepEqual(down.delta.pipelinesRemoved, ["consumer-master"]);
  assert.equal(down.delta.sameEffectiveBranch, false);
  assert.equal(down.delta.staticPipelineSetsEqual, false);
  assert.equal(down.destination.repo, "data");
  assert.equal(down.destination.branch, "production");
  assert.equal(down.destination.deliveryAction, "create");
  assert.equal(down.destination.notify, true);
});

test("dashboard model over the checked-in API fixture is order-independent", () => {
  const raw = readFileSync(path.join(ROOT, "web/test/fixtures/revision-comparison-api.json"), "utf8");
  const doc = JSON.parse(raw);
  const baseline = comparisonModel(doc);
  const scrambled = comparisonModel(scrambleEnvelopeArrays(reverseKeys(doc)));
  assert.deepEqual(scrambled, baseline);
  assert.equal(JSON.stringify(comparisonModel(doc)), JSON.stringify(baseline));
});
