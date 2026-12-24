import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import {
  incrementalModel,
  incrementalDatumModel,
  incrementalDisplayDatums,
  incrementalEvidenceText,
  INCREMENTAL_DISPLAY_LIMIT,
} from "../incremental.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

function incrementalJob() {
  return {
    id: "job-1",
    incremental: {
      schemaVersion: 1,
      available: true,
      cachePolicy: { mode: "live", namespace: "build" },
      executionIdentity: {
        pipelineVersion: 2,
        specCommit: "spec-1",
        transformHash: "trans-1",
        imageDigest: "sha256:abc",
        execConfigHash: "cfg-1",
        complete: true,
      },
      counts: {
        total: 3,
        processed: 2,
        recovered: 0,
        failed: 0,
        skipped: 1,
        remaining: 0,
        byReason: [
          { code: "new_datum", count: 2 },
          { code: "live_dedup_hit", count: 1 },
          { code: "zero_code", count: 0 },
        ],
      },
      datums: [
        {
          datumId: "b.txt",
          outcome: "processed",
          reasonCode: "new_datum",
          source: "cache",
          inputHash: "hash-b",
          previousOutcome: "",
          previousOutputCommit: "",
          carriedFromJob: "",
          carriedFromOutputCommit: "",
          mismatchFields: ["execConfigHash", "specCommit", "transformHash"],
          evidence: [
            { kind: "job", id: "job-1", target: "/api/v1/explain/job/job-1" },
            { kind: "datum", id: "b.txt", target: "/api/v1/jobs/job-1/datums/b.txt" },
            { kind: "job", id: "job-1", target: "/api/v1/explain/job/job-1" },
          ],
        },
        {
          datumId: "a.txt",
          outcome: "skipped",
          reasonCode: "live_dedup_hit",
          source: "live_dedup",
          provenance: "observed",
          previousJobId: "job-0",
          inputHash: "hash-a",
          previousOutcome: "success",
          previousOutputCommit: "out-1",
          mismatchFields: [],
          evidence: [],
        },
      ],
      datumsTruncated: false,
      historyScanTruncated: true,
      transferCache: {
        available: false,
        known: false,
        source: "none",
        hits: null,
        misses: null,
        bytesSaved: null,
        corruptions: null,
        evictions: null,
        gaps: [
          { code: "worker_cache_evidence_unavailable", subject: "transferCache", message: "no per-job evidence" },
        ],
      },
      gaps: [
        { code: "z_gap", subject: "s", message: "second" },
        { code: "a_gap", subject: "s", message: "first" },
        { code: "z_gap", subject: "s", message: "second" },
      ],
      complete: false,
    },
  };
}

test("incremental model normalizes counts, reasons, evidence, fields, and gaps deterministically", () => {
  const model = incrementalModel(incrementalJob());
  assert.equal(model.schemaVersion, 1);
  assert.equal(model.available, true);
  assert.equal(model.complete, false);
  assert.equal(model.datumsTruncated, false);
  assert.equal(model.historyScanTruncated, true);
  assert.deepEqual(model.cachePolicy, { mode: "live", namespace: "build" });
  assert.equal(model.executionIdentity.pipelineVersion, 2);
  assert.equal(model.executionIdentity.complete, true);
  assert.equal(model.counts.total, 3);
  assert.equal(model.counts.processed, 2);
  assert.equal(model.counts.skipped, 1);
  assert.deepEqual(model.counts.byReason, [
    { code: "live_dedup_hit", count: 1 },
    { code: "new_datum", count: 2 },
  ]);
  assert.deepEqual(model.gaps.map((g) => g.code), ["a_gap", "z_gap"]);
  assert.equal(model.transferCache.hits, null);
  assert.equal(model.transferCache.known, false);
  assert.deepEqual(model.transferCache.gaps.map((g) => g.code), ["worker_cache_evidence_unavailable"]);

  const b = model.datums[0];
  assert.equal(b.datumId, "b.txt");
  assert.equal(b.provenance, "");
  assert.equal(model.datums[1].provenance, "observed");
  assert.equal(model.datums[1].previousJobId, "job-0");
  assert.deepEqual(b.mismatchFields, ["specCommit", "transformHash", "execConfigHash"]);
  assert.deepEqual(b.evidence, [
    { kind: "datum", id: "b.txt", target: "/api/v1/jobs/job-1/datums/b.txt" },
    { kind: "job", id: "job-1", target: "/api/v1/explain/job/job-1" },
  ]);
  assert.equal(incrementalEvidenceText(b.evidence), "datum:b.txt@/api/v1/jobs/job-1/datums/b.txt, job:job-1@/api/v1/explain/job/job-1");
  assert.deepEqual(model, incrementalModel(incrementalJob()));
});

test("incremental model preserves unavailable legacy blocks and fails closed on unsupported schema", () => {
  assert.equal(incrementalModel(null), null);
  assert.equal(incrementalModel({}), null);
  assert.equal(incrementalModel({ incremental: {} }), null);
  assert.equal(incrementalModel({ incremental: { schemaVersion: 2, available: true } }), null);
  assert.equal(incrementalModel({ incremental: [] }), null);

  const legacy = incrementalModel({
    incremental: {
      schemaVersion: 1,
      available: false,
      complete: false,
      counts: { total: 3, processed: 2, failed: 1, byReason: [{ code: "unknown", count: 3 }] },
      datums: [],
      gaps: [{ code: "datum_evidence_unavailable", subject: "job-legacy", message: "no per-datum evidence" }],
    },
  });
  assert.equal(legacy.available, false);
  assert.equal(legacy.complete, false);
  assert.equal(legacy.counts.total, 3);
  assert.deepEqual(legacy.counts.byReason, [{ code: "unknown", count: 3 }]);
  assert.deepEqual(legacy.gaps.map((g) => g.code), ["datum_evidence_unavailable"]);
  assert.equal(legacy.transferCache.available, false);
  assert.equal(legacy.transferCache.hits, null);
});

test("incremental model marks truncation and bounds only the displayed datum rows", () => {
  const datums = Array.from({ length: INCREMENTAL_DISPLAY_LIMIT + 5 }, (_, i) => ({
    datumId: "d" + String(i).padStart(3, "0"),
    outcome: "processed",
    reasonCode: "new_datum",
    source: "cache",
    mismatchFields: [],
    evidence: [],
  }));
  const model = incrementalModel({
    incremental: {
      schemaVersion: 1,
      available: true,
      counts: { total: datums.length, processed: datums.length, byReason: [{ code: "new_datum", count: datums.length }] },
      datums,
      datumsTruncated: true,
      gaps: [{ code: "datums_truncated", subject: "datums", message: "bounded" }],
      complete: false,
    },
  });
  assert.equal(model.datums.length, datums.length);
  assert.equal(model.datumsTruncated, true);
  assert.equal(incrementalDisplayDatums(model).length, INCREMENTAL_DISPLAY_LIMIT);
  assert.deepEqual(incrementalDisplayDatums(model, 2).map((d) => d.datumId), ["d000", "d001"]);
  assert.equal(model.counts.total, datums.length);
});

test("datum incremental model normalizes one datum reason and fails closed when absent", () => {
  assert.equal(incrementalDatumModel(null), null);
  assert.equal(incrementalDatumModel({}), null);
  assert.equal(incrementalDatumModel([]), null);

  const d = incrementalDatumModel({
    datumId: "a.txt",
    outcome: "skipped",
    reasonCode: "carried_replay_result",
    source: "carried_replay",
    provenance: "inferred",
    previousJobId: "job-orig",
    inputHash: "hash-a",
    previousOutcome: "success",
    previousOutputCommit: "out-1",
    carriedFromJob: "job-orig",
    carriedFromOutputCommit: "out-orig",
    mismatchFields: ["imageDigest", "pipelineVersion"],
    evidence: [{ kind: "job", id: "job-orig", target: "/api/v1/explain/job/job-orig" }],
  });
  assert.equal(d.outcome, "skipped");
  assert.equal(d.reasonCode, "carried_replay_result");
  assert.equal(d.provenance, "inferred");
  assert.equal(d.previousJobId, "job-orig");
  assert.equal(d.carriedFromJob, "job-orig");
  assert.equal(incrementalDatumModel({ datumId: "x", provenance: "bogus" }).provenance, "");
  assert.deepEqual(d.mismatchFields, ["pipelineVersion", "imageDigest"]);
  assert.equal(d.evidence.length, 1);
});

test("job and datum views render incremental panels with bounds, gaps, and evidence", () => {
  const jobSrc = readFileSync(path.join(ROOT, "web/views/Job.js"), "utf8");
  assert.match(jobSrc, /incrementalModel\(/);
  assert.match(jobSrc, /incrementalDisplayDatums\(/);
  assert.match(jobSrc, /Incremental execution/);
  assert.match(jobSrc, /incremental\.gaps/);
  assert.match(jobSrc, /incremental\.datumsTruncated/);
  assert.match(jobSrc, /incremental\.historyScanTruncated/);
  assert.match(jobSrc, /row\.provenance/);
  assert.match(jobSrc, /row\.evidence/);
  assert.doesNotMatch(jobSrc, /v-html\s*=/);

  const datumSrc = readFileSync(path.join(ROOT, "web/views/Datum.js"), "utf8");
  assert.match(datumSrc, /incrementalDatumModel\(/);
  assert.match(datumSrc, /Incremental execution/);
  assert.match(datumSrc, /incremental\.reasonCode/);
  assert.match(datumSrc, /incremental\.provenance/);
  assert.match(datumSrc, /incremental\.evidence/);
  assert.doesNotMatch(datumSrc, /v-html\s*=/);
});


test("incremental unknown history and provenance render without overclaiming", () => {
  const model = incrementalModel({
    incremental: {
      schemaVersion: 1,
      available: true,
      historyScanTruncated: true,
      counts: {
        total: 1,
        processed: 1,
        byReason: [{ code: "insufficient_history", count: 1 }],
      },
      datums: [{
        datumId: "a.txt",
        outcome: "processed",
        reasonCode: "insufficient_history",
        source: "history",
        provenance: "unknown",
        evidence: [],
      }],
      gaps: [{ code: "history_scan_truncated", subject: "history", message: "cut off" }],
      complete: false,
    },
  });
  assert.equal(model.historyScanTruncated, true);
  assert.equal(model.complete, false);
  assert.equal(model.datums[0].provenance, "unknown");
  assert.notEqual(model.datums[0].reasonCode, "new_datum");
  assert.deepEqual(model.gaps.map((g) => g.code), ["history_scan_truncated"]);
  assert.deepEqual(model.counts.byReason, [{ code: "insufficient_history", count: 1 }]);
});

test("incremental model separates observed decision from inferred related history and exposes scan status", () => {
  const model = incrementalModel({
    incremental: {
      schemaVersion: 1,
      available: true,
      historyScanUsed: true,
      historyScanNotNeeded: false,
      historyScanRecordsRead: 2,
      counts: { total: 3, processed: 3, byReason: [{ code: "cache_miss_input_changed", count: 3 }] },
      datums: [
        {
          datumId: "a.txt",
          outcome: "processed",
          reasonCode: "new_datum",
          source: "cache",
          provenance: "observed",
          previousJobId: "",
          previousOutcome: "",
          previousOutputCommit: "",
          mismatchFields: [],
          evidence: [],
          observedDecision: {
            recorded: true,
            reason: "new_datum",
            source: "cache",
            priorJobId: "",
            previousOutcome: "",
            previousOutputCommit: "",
            mismatchFields: [],
          },
        },
        {
          datumId: "b.txt",
          outcome: "processed",
          reasonCode: "cache_miss_input_changed",
          source: "cache",
          provenance: "observed",
          previousJobId: "",
          previousOutcome: "success",
          previousOutputCommit: "out-old",
          mismatchFields: [],
          evidence: [],
          observedDecision: {
            recorded: true,
            reason: "cache_miss_input_changed",
            source: "cache",
            previousOutcome: "success",
            previousOutputCommit: "out-old",
            mismatchFields: [],
          },
          relatedHistory: {
            provenance: "observed",
            jobId: "job-old",
            outcome: "success",
            outputCommit: "out-old",
          },
        },
        {
          datumId: "c.txt",
          outcome: "processed",
          reasonCode: "cache_miss_input_changed",
          source: "cache",
          provenance: "inferred",
          previousJobId: "job-old",
          previousOutcome: "success",
          previousOutputCommit: "out-old",
          mismatchFields: [],
          evidence: [],
          relatedHistory: { provenance: "inferred", jobId: "job-old", outcome: "success", outputCommit: "out-old" },
        },
      ],
      gaps: [],
      complete: false,
    },
  });
  assert.equal(model.historyScanUsed, true);
  assert.equal(model.historyScanNotNeeded, false);
  assert.equal(model.historyScanRecordsRead, 2);
  assert.equal(model.datums[0].observedDecision.recorded, true);
  assert.equal(model.datums[0].observedDecision.reason, "new_datum");
  assert.equal(model.datums[0].relatedHistory, null);
  assert.equal(model.datums[1].relatedHistory.provenance, "inferred");
  assert.equal(model.datums[1].relatedHistory.jobId, "job-old");
  assert.equal(model.datums[1].previousJobId, "");
  assert.equal(model.datums[2].observedDecision, null);
  assert.equal(model.datums[2].relatedHistory.provenance, "inferred");

  const jobSrc = readFileSync(path.join(ROOT, "web/views/Job.js"), "utf8");
  assert.match(jobSrc, /historyScanNotNeeded/);
  assert.match(jobSrc, /historyScanRecordsRead/);
  assert.match(jobSrc, /relatedHistory=inferred/);
  assert.match(jobSrc, /decision=/);
  const datumSrc = readFileSync(path.join(ROOT, "web/views/Datum.js"), "utf8");
  assert.match(datumSrc, /observed decision/);
  assert.match(datumSrc, /related history/);
  assert.match(datumSrc, /observedDecision/);
  assert.match(datumSrc, /relatedHistory/);
});
