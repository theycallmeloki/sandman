import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { recoveryModel } from "../recovery.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function recoveryJob() {
  return {
    id: "job-1",
    pipeline: "train",
    state: "failure",
    recovery: {
      schemaVersion: 1,
      jobId: "job-1",
      pipeline: "train",
      pipelineVersion: 2,
      state: "failure",
      failure: {
        category: "datum_failure",
        reason: "datum b.csv failed: exited with status 1",
        categorySource: "derived",
      },
      counts: { total: 4, processed: 2, recovered: 0, failed: 1, skipped: 1, remaining: 0 },
      output: {
        state: "partial",
        commit: "out-1",
        branch: "master",
        lifecycle: "retained",
        publication: "retained",
        partial: true,
        empty: false,
        reason: "partial output retained by policy",
      },
      promotion: {
        status: "blocked",
        classification: "execution_failed",
        productionEligible: false,
        policy: "require",
        destinationEvaluated: false,
        reasons: [
          { code: "producer_failed", blocking: true, message: "datum b.csv failed: exited with status 1" },
          { code: "partial_output", blocking: true, message: "partial output revision" },
          { code: "not_published", blocking: true, message: "output revision was not published" },
        ],
        warnings: [
          { code: "z_warn", message: "second" },
          { code: "a_warn", message: "first" },
        ],
      },
      preserved: {
        datumResults: true,
        successfulDatums: 2,
        outputCommit: "out-1",
        outputLifecycle: "retained",
        quarantine: {
          repository: "quarantine",
          branch: "q-branch",
          pathPrefix: ".quarantine",
          commit: "q-commit",
        },
        manifestId: "man-1",
        logsAvailable: true,
      },
      suggestedActions: [
        { kind: "inspect_inputs", label: "Inspect inputs and job evidence", command: "sandman explain job job-1" },
        { kind: "inspect_logs", label: "Inspect logs", command: "sandman logs job-1" },
        { kind: "inspect_failed_datums", label: "Inspect failed datums", command: "sandman datum list job-1" },
        { kind: "inspect_partial_output", label: "Inspect partial output", command: "sandman explain commit out-1" },
        {
          kind: "retry_failed",
          label: "Retry failed datums with a failed-only replay",
          command: "sandman job replay job-1 --failed-only",
          safetyNote: "replay preflight may refuse with unreplayable items",
        },
      ],
    },
  };
}

test("recovery model normalizes the failed-job summary deterministically", () => {
  const model = recoveryModel(recoveryJob());
  assert.equal(model.schemaVersion, 1);
  assert.equal(model.jobId, "job-1");
  assert.equal(model.pipelineVersion, 2);
  assert.equal(model.state, "failure");
  assert.equal(model.failure.category, "datum_failure");
  assert.equal(model.failure.categorySource, "derived");
  assert.deepEqual(model.counts, { total: 4, processed: 2, recovered: 0, failed: 1, skipped: 1, remaining: 0 });
  assert.equal(model.output.state, "partial");
  assert.equal(model.output.commit, "out-1");
  assert.equal(model.output.lifecycle, "retained");
  assert.equal(model.output.publication, "retained");
  assert.equal(model.output.partial, true);
  assert.equal(model.output.empty, false);
  assert.equal(model.promotion.status, "blocked");
  assert.equal(model.promotion.classification, "execution_failed");
  assert.equal(model.promotion.productionEligible, false);
  assert.equal(model.promotion.policy, "require");
  assert.equal(model.promotion.destinationEvaluated, false);
  assert.deepEqual(model.promotion.reasons.map((r) => r.code), ["not_published", "partial_output", "producer_failed"]);
  assert.deepEqual(model.promotion.warnings.map((w) => w.code), ["a_warn", "z_warn"]);
  assert.deepEqual(model.preserved, {
    datumResults: true,
    successfulDatums: 2,
    outputCommit: "out-1",
    outputLifecycle: "retained",
    quarantine: {
      repository: "quarantine",
      branch: "q-branch",
      pathPrefix: ".quarantine",
      commit: "q-commit",
      error: "",
    },
    manifestId: "man-1",
    logsAvailable: true,
  });
  assert.deepEqual(model.suggestedActions.map((a) => a.kind), [
    "inspect_inputs",
    "inspect_logs",
    "inspect_failed_datums",
    "inspect_partial_output",
    "retry_failed",
  ]);
  assert.equal(model.suggestedActions[4].safetyNote, "replay preflight may refuse with unreplayable items");
  assert.deepEqual(model, recoveryModel(recoveryJob()));
});

test("recovery model fails closed on missing, unsupported, or non-terminal summaries", () => {
  assert.equal(recoveryModel(null), null);
  assert.equal(recoveryModel({}), null);
  assert.equal(recoveryModel({ recovery: { schemaVersion: 2, state: "failure" } }), null);
  assert.equal(recoveryModel({ recovery: { schemaVersion: 1, state: "success" } }), null);
  assert.equal(recoveryModel({ recovery: [] }), null);

  const sparse = recoveryModel({
    id: "job-2",
    state: "killed",
    recovery: {
      schemaVersion: 1,
      jobId: "job-2",
      state: "killed",
      failure: {},
      counts: {},
      output: {},
      promotion: {},
      preserved: {},
      suggestedActions: null,
    },
  });
  assert.equal(sparse.failure.category, "unknown");
  assert.equal(sparse.failure.categorySource, "unknown");
  assert.equal(sparse.output.state, "unknown");
  assert.equal(sparse.promotion.status, "unknown");
  assert.equal(sparse.promotion.classification, "unverified");
  assert.deepEqual(sparse.promotion.reasons, []);
  assert.deepEqual(sparse.promotion.warnings, []);
  assert.equal(sparse.preserved.quarantine, null);
  assert.deepEqual(sparse.suggestedActions, []);
});

test("job view renders the recovery block and never executes actions", () => {
  const src = readFileSync(path.join(ROOT, "web/views/Job.js"), "utf8");
  assert.match(src, /recoveryModel\(/);
  assert.match(src, /v-if="recovery"/);
  assert.match(src, /recovery\.suggestedActions/);
  assert.match(src, /safetyNote/);
  assert.doesNotMatch(src, /v-html\s*=/);
});
