// Deterministic local daemon fixtures seeded through the real HTTP API.

import { seedFile, seedJSON, sleep } from "./harness.mjs";

// BROWSER_FIXTURE is the deterministic local daemon fixture the browser flow
// checks seed through the real HTTP API before navigating. Commit ids vary by
// daemon, but repositories, branches, pipeline shape, file contents, and
// output bytes are fixed so DOM assertions can be exact.
export const BROWSER_FIXTURE = {
  inputRepo: "raw",
  inputFile: "input.txt",
  inputBase: "alpha-v1\n",
  inputHead: "beta-v2\n",
  pipelineName: "data",
  pipelineDescription: "browser fixture uppercase",
  pipelineTransform: {
    image: "alpine",
    cmd: ["sh", "-c", "tr a-z A-Z < /sandman/view/raw/input.txt > /sandman/out/result.txt"],
  },
  pipelineInput: { name: "raw", repo: "raw", branch: "master", glob: "/*" },
  datasetRepo: "data",
  datasetRef: "staging",
  outputFile: "result.txt",
  outputBase: "ALPHA-V1\n",
  outputHead: "BETA-V2\n",
  recoveryRepo: "broken",
  recoveryFile: "bad.txt",
  recoveryFileContent: "bad\n",
  recoveryPipelineName: "failing",
  recoveryPipelineDescription: "browser fixture failing datum",
  recoveryTransform: {
    image: "alpine",
    cmd: ["sh", "-c", "echo boom >&2; exit 3"],
  },
  recoveryOutputBranch: "failed",
  promotionDestinationRef: "production",
};


export async function waitForFixtureJobs(port, deadline, expected, label) {
  const until = Math.min(deadline, Date.now() + 15000);
  let last = null;
  while (Date.now() < until) {
    const jobs = await seedJSON(port, "GET", `/api/v1/jobs?pipeline=${encodeURIComponent(BROWSER_FIXTURE.pipelineName)}`, undefined, 2000);
    if (!Array.isArray(jobs)) throw new Error(`${label}: jobs response was not an array: ${JSON.stringify(jobs).slice(0, 300)}`);
    const failed = jobs.find((j) => j && ["failure", "failed", "crashed", "killed"].includes(j.state));
    if (failed) {
      let detail = "";
      try {
        const insp = await seedJSON(port, "GET", `/api/v1/jobs/${encodeURIComponent(failed.id)}`, undefined, 2000);
        if (insp && insp.reason) detail = ` (${insp.reason})`;
      } catch {}
      throw new Error(`${label}: fixture job ${failed.id} ended in state ${failed.state}${detail}`);
    }
    const success = jobs.filter((j) => j && j.state === "success").length;
    if (success >= expected) return jobs;
    last = jobs.map((j) => ({ id: j.id, state: j.state }));
    await sleep(100);
  }
  throw new Error(`${label}: timed out waiting for ${expected} successful fixture job(s); last=${JSON.stringify(last)}`);
}

export async function waitForFailedFixtureJob(port, deadline, label) {
  const until = Math.min(deadline, Date.now() + 15000);
  let last = null;
  while (Date.now() < until) {
    const jobs = await seedJSON(
      port,
      "GET",
      `/api/v1/jobs?pipeline=${encodeURIComponent(BROWSER_FIXTURE.recoveryPipelineName)}&history=0`,
      undefined,
      2000,
    );
    if (!Array.isArray(jobs)) throw new Error(`${label}: jobs response was not an array: ${JSON.stringify(jobs).slice(0, 300)}`);
    const failed = jobs.find((j) => j && j.state === "failure");
    if (failed) {
      const inspect = await seedJSON(port, "GET", `/api/v1/jobs/${encodeURIComponent(failed.id)}`, undefined, 2000);
      if (!inspect || !inspect.recovery || inspect.recovery.schemaVersion !== 1) {
        throw new Error(`${label}: failed job ${failed.id} has no schema v1 recovery summary: ${JSON.stringify(inspect && inspect.recovery).slice(0, 400)}`);
      }
      return { job: failed, inspect };
    }
    const terminalOther = jobs.find((j) => j && ["crashed", "killed"].includes(j.state));
    if (terminalOther) {
      throw new Error(`${label}: fixture job ${terminalOther.id} ended in state ${terminalOther.state}, want failure`);
    }
    last = jobs.map((j) => ({ id: j.id, state: j.state }));
    await sleep(100);
  }
  throw new Error(`${label}: timed out waiting for failed fixture job; last=${JSON.stringify(last)}`);
}

export async function seedRecoveryFixture(port, deadline) {
  const f = BROWSER_FIXTURE;
  await seedJSON(port, "POST", "/api/v1/repos", { name: f.recoveryRepo });
  const base = await seedJSON(port, "POST", `/api/v1/repos/${encodeURIComponent(f.recoveryRepo)}/commits`, {
    branch: "master",
    description: "recovery fixture base",
  });
  if (!base || !base.id) throw new Error("recovery fixture base commit was not created");
  await seedFile(port, base.id, f.recoveryFile, f.recoveryFileContent);
  await seedJSON(port, "POST", `/api/v1/commits/${encodeURIComponent(base.id)}/finish`, {});
  await seedJSON(port, "POST", "/api/v1/pipelines", {
    name: f.recoveryPipelineName,
    description: f.recoveryPipelineDescription,
    transform: f.recoveryTransform,
    input: { name: f.recoveryRepo, repo: f.recoveryRepo, branch: "master", glob: "/*" },
    outputBranch: f.recoveryOutputBranch,
  });
  const { job, inspect } = await waitForFailedFixtureJob(port, deadline, "recovery fixture");
  const rec = inspect.recovery;
  if (rec.state !== "failure" || !rec.failure || rec.failure.category !== "datum_failure") {
    throw new Error(`recovery fixture summary is not a datum failure: ${JSON.stringify(rec.failure)}`);
  }
  if (!rec.counts || rec.counts.failed < 1 || !rec.promotion || rec.promotion.status !== "blocked") {
    throw new Error(`recovery fixture summary lacks failed counts/blocked promotion: ${JSON.stringify({ counts: rec.counts, promotion: rec.promotion }).slice(0, 500)}`);
  }
  if (!Array.isArray(rec.suggestedActions) || rec.suggestedActions.length === 0) {
    throw new Error("recovery fixture summary has no suggestedActions");
  }
  return { baseCommit: base, job, inspect, recovery: rec };
}

export async function seedPromotionFixture(port, fixture) {
  const f = BROWSER_FIXTURE;
  const destination = `${f.datasetRepo}@${f.promotionDestinationRef}`;
  await seedJSON(
    port,
    "POST",
    `/api/v1/repos/${encodeURIComponent(f.datasetRepo)}/branches/${encodeURIComponent(f.promotionDestinationRef)}`,
    { head: fixture.baseDatasetCommit },
  );
  // The Promote tab pins the source to the resolved commit (repo@commit),
  // so request the plan with the same source pin the browser will submit.
  const plan = await seedJSON(port, "POST", "/api/v1/promotions/plan", {
    action: "promote",
    source: `${f.datasetRepo}@${fixture.datasetHead}`,
    destination,
    validationPolicy: "require",
  });
  if (!plan || plan.applyable !== true || plan.noChanges === true) {
    throw new Error(`promotion fixture plan is not applyable: ${JSON.stringify(plan && { applyable: plan.applyable, noChanges: plan.noChanges, blocking: plan.blocking }).slice(0, 500)}`);
  }
  if (plan.expectedDestinationHead !== fixture.baseDatasetCommit || plan.resultRevision !== fixture.datasetHead) {
    throw new Error(
      `promotion fixture plan moved unexpected revisions: expectedHead=${plan.expectedDestinationHead} ` +
        `result=${plan.resultRevision} want ${fixture.baseDatasetCommit}->${fixture.datasetHead}`,
    );
  }
  if (!plan.source || plan.source.commit !== fixture.datasetHead) {
    throw new Error(`promotion fixture plan source commit = ${plan.source && plan.source.commit}, want ${fixture.datasetHead}`);
  }
  return { destination, plan };
}

export async function seedDashboardFixture(port, deadline) {
  const fixture = BROWSER_FIXTURE;

  await seedJSON(port, "POST", "/api/v1/repos", { name: fixture.inputRepo });
  const baseInput = await seedJSON(port, "POST", `/api/v1/repos/${encodeURIComponent(fixture.inputRepo)}/commits`, {
    branch: "master",
    description: "fixture base",
  });
  if (!baseInput || !baseInput.id) throw new Error("fixture base input commit was not created");
  await seedFile(port, baseInput.id, fixture.inputFile, fixture.inputBase);
  await seedJSON(port, "POST", `/api/v1/commits/${encodeURIComponent(baseInput.id)}/finish`, {});

  await seedJSON(port, "POST", "/api/v1/pipelines", {
    name: fixture.pipelineName,
    description: fixture.pipelineDescription,
    transform: fixture.pipelineTransform,
    input: fixture.pipelineInput,
    outputBranch: fixture.datasetRef,
    // Per-datum statistics make the job's datum rows inspectable, so the
    // hash-route flow can open a datum detail page and its output viewer.
    enableStats: true,
  });
  await waitForFixtureJobs(port, deadline, 1, "base pipeline job");

  const headInput = await seedJSON(port, "POST", `/api/v1/repos/${encodeURIComponent(fixture.inputRepo)}/commits`, {
    branch: "master",
    description: "fixture head",
  });
  if (!headInput || !headInput.id) throw new Error("fixture head input commit was not created");
  await seedFile(port, headInput.id, fixture.inputFile, fixture.inputHead);
  await seedJSON(port, "POST", `/api/v1/commits/${encodeURIComponent(headInput.id)}/finish`, {});

  const jobs = await waitForFixtureJobs(port, deadline, 2, "head pipeline job");
  const overview = await seedJSON(
    port,
    "GET",
    `/api/v1/datasets/overview?repo=${encodeURIComponent(fixture.datasetRepo)}&ref=${encodeURIComponent(fixture.datasetRef)}`,
  );
  // The Compare tab defaults `to` to the page revision's resolved commit, so
  // request the same document shape the browser fetches.
  const compare = await seedJSON(
    port,
    "GET",
    `/api/v1/datasets/compare?repo=${encodeURIComponent(fixture.datasetRepo)}&ref=${encodeURIComponent(overview.revision.commit)}`,
  );
  const file = await seedJSON(
    port,
    "GET",
    `/api/v1/datasets/file?repo=${encodeURIComponent(fixture.datasetRepo)}&ref=${encodeURIComponent(fixture.datasetRef)}&path=${encodeURIComponent(fixture.outputFile)}`,
  );
  const pipelines = await seedJSON(port, "GET", `/api/v1/pipelines?name=${encodeURIComponent(fixture.pipelineName)}`);
  const pipeline = Array.isArray(pipelines) ? pipelines.find((p) => p && p.name === fixture.pipelineName) : null;
  if (!pipeline) throw new Error(`fixture pipeline ${fixture.pipelineName} was not listed`);
  if (!overview || !overview.revision || !overview.revision.commit) throw new Error("fixture dataset overview has no revision commit");
  if (!compare || !compare.base || !compare.head || compare.complete !== true) {
    throw new Error(`fixture comparison was not complete: ${JSON.stringify(compare && { base: compare.base, head: compare.head, complete: compare.complete, gaps: compare.gaps }).slice(0, 600)}`);
  }
  const previewText = file && file.preview && file.preview.text;
  if (previewText !== fixture.outputHead) {
    throw new Error(`fixture output preview mismatch: got ${JSON.stringify(previewText)}, want ${JSON.stringify(fixture.outputHead)}`);
  }
  const headJob = jobs.find((j) => j && j.state === "success" && j.outputCommit === overview.revision.commit);
  if (!headJob) {
    throw new Error(`fixture head job for ${overview.revision.commit} not found among ${JSON.stringify(jobs.map((j) => ({ id: j.id, state: j.state, outputCommit: j.outputCommit })))}`);
  }
  return {
    baseInput,
    headInput,
    jobs,
    pipeline,
    headJob,
    overview,
    compare,
    datasetHead: overview.revision.commit,
    baseDatasetCommit: compare.base.commit,
    successCount: jobs.filter((j) => j && j.state === "success").length,
  };
}
