// Failed-job recovery browser scenario.

import { BROWSER_FIXTURE, seedRecoveryFixture } from "./fixtures.mjs";
import { assertIncludes, evaluate, seedJSON, sleep, waitFor } from "./harness.mjs";
import { assertViewAccessibility } from "./accessibility.mjs";

// exerciseRecoveryFlow seeds a deterministic datum-failure job, opens its job
// detail page in the browser, and asserts the read-only recovery summary and
// advisory suggested actions against the daemon's own recovery document.
export async function exerciseRecoveryFlow(cdp, sessionId, deadline, port, baseURL) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const fixture = await seedRecoveryFixture(port, deadline);
  const rec = fixture.recovery;
  const jobHref = `#/pipelines/${encodeURIComponent(f.recoveryPipelineName)}/jobs/${encodeURIComponent(fixture.job.id)}`;
  const nav = await cdp.send("Page.navigate", { url: baseURL + "/" + jobHref }, sessionId);
  if (nav.errorText) throw new Error(`recovery job navigation failed: ${nav.errorText}`);

  const recovery = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const sections = Array.from(document.querySelectorAll("main .eu-section"));
          const section = sections.find((s) => {
            const title = s.querySelector(".eu-section__title");
            return title && title.innerText.replace(/\\s+/g, " ").trim().toLowerCase() === "recovery";
          });
          if (!section) return { ready: false, hash: location.hash };
          const text = (section.innerText || "").replace(/\\s+/g, " ").trim();
          const items = Array.from(section.querySelectorAll(".recovery-actions li")).map((li) => (li.textContent || "").replace(/\\s+/g, " ").trim());
          const buttons = section.querySelectorAll("button").length;
          const interactive = section.querySelectorAll(".recovery-actions button, .recovery-actions a[href], .recovery-actions input, .recovery-actions [role='button']").length;
          const ready = location.hash === ${JSON.stringify(jobHref)} && text.toLowerCase().includes("suggested actions");
          return { ready, hash: location.hash, text, items, buttons, interactive };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "failed job recovery summary",
  );

  assertIncludes(recovery.text, rec.failure.category, "recovery failure category");
  assertIncludes(recovery.text, rec.failure.reason, "recovery failure reason");
  assertIncludes(recovery.text, `source ${rec.failure.categorySource}`, "recovery category source");
  assertIncludes(
    recovery.text,
    `total ${rec.counts.total} · processed ${rec.counts.processed} · recovered ${rec.counts.recovered} · failed ${rec.counts.failed} · skipped ${rec.counts.skipped} · remaining ${rec.counts.remaining}`,
    "recovery counts",
  );
  assertIncludes(recovery.text, rec.output.state, "recovery output state");
  if (rec.output.commit) assertIncludes(recovery.text, rec.output.commit, "recovery output commit");
  if (rec.output.lifecycle) assertIncludes(recovery.text, `lifecycle ${rec.output.lifecycle}`, "recovery output lifecycle");
  if (rec.output.publication) assertIncludes(recovery.text, `publication ${rec.output.publication}`, "recovery output publication");
  assertIncludes(recovery.text, rec.promotion.status, "recovery promotion status");
  assertIncludes(recovery.text, `classification ${rec.promotion.classification}`, "recovery promotion classification");
  assertIncludes(recovery.text, `production eligible ${rec.promotion.productionEligible}`, "recovery production eligibility");
  assertIncludes(recovery.text, `policy ${rec.promotion.policy}`, "recovery promotion policy");
  assertIncludes(recovery.text, `destination evaluated ${rec.promotion.destinationEvaluated}`, "recovery destination evaluated");
  assertIncludes(recovery.text, `successful datums ${rec.preserved.successfulDatums}`, "recovery preserved datums");
  assertIncludes(recovery.text, `datum results ${rec.preserved.datumResults}`, "recovery datum results");
  assertIncludes(recovery.text, `logs ${rec.preserved.logsAvailable ? "available" : "unavailable"}`, "recovery logs availability");
  if (rec.preserved.manifestId) assertIncludes(recovery.text, rec.preserved.manifestId, "recovery manifest id");
  for (const reason of rec.promotion.reasons || []) {
    assertIncludes(recovery.text, reason.code, "recovery promotion reason code");
    if (reason.message) assertIncludes(recovery.text, reason.message, "recovery promotion reason message");
  }
  for (const warning of rec.promotion.warnings || []) {
    assertIncludes(recovery.text, warning.code, "recovery warning code");
    if (warning.message) assertIncludes(recovery.text, warning.message, "recovery warning message");
  }
  assertIncludes(recovery.text, "advisory; this page never executes them", "recovery advisory notice");
  if (recovery.items.length !== rec.suggestedActions.length) {
    throw new Error(`recovery suggested action items = ${recovery.items.length}, want ${rec.suggestedActions.length}: ${JSON.stringify(recovery.items)}`);
  }
  for (let i = 0; i < rec.suggestedActions.length; i++) {
    const action = rec.suggestedActions[i];
    const item = recovery.items[i] || "";
    assertIncludes(item, action.label, `recovery action ${i} label`);
    assertIncludes(item, action.command, `recovery action ${i} command`);
    if (action.safetyNote) assertIncludes(item, action.safetyNote, `recovery action ${i} safety note`);
  }
  if (recovery.buttons !== 0 || recovery.interactive !== 0) {
    throw new Error(`recovery section must be read-only, found buttons=${recovery.buttons} interactive action children=${recovery.interactive}`);
  }

  // Rendering the recovery view must not execute any suggested action.
  await sleep(150);
  const jobs = await seedJSON(
    port,
    "GET",
    `/api/v1/jobs?pipeline=${encodeURIComponent(f.recoveryPipelineName)}&history=0`,
    undefined,
    2000,
  );
  const forPipeline = Array.isArray(jobs) ? jobs : [];
  if (forPipeline.length !== 1 || forPipeline[0].id !== fixture.job.id || forPipeline[0].state !== "failure") {
    throw new Error(`recovery view changed failed job state: ${JSON.stringify(forPipeline.map((j) => ({ id: j.id, state: j.state })).slice(0, 10))}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "failed job recovery view"));
  return { fixture, recovery, a11y };
}

