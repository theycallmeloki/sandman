// Dataset investigation browser scenario: flow, pipeline/job detail, browse, preview, investigation.

import { BROWSER_FIXTURE, seedDashboardFixture } from "./fixtures.mjs";
import { assertIncludes, browserShortHash, browserShortID, clickSelector, evaluate, seedFile, seedJSON, waitFor } from "./harness.mjs";
import { assertViewAccessibility } from "./accessibility.mjs";
import { assertCompareTab } from "./comparison.mjs";

// exerciseDashboardFlow seeds a deterministic local fixture through the real
// daemon API, then walks the browser through pipeline navigation and dataset
// revision inspection: Flow -> pipeline detail -> job detail -> pipeline
// dataset link -> Browse -> Preview -> Compare tab -> Investigation. It
// asserts the rendered DOM against the daemon's own overview/compare documents
// so data rendering (not just mounting) is verified.
export async function exerciseDashboardFlow(cdp, sessionId, deadline, port, baseURL) {
  const f = BROWSER_FIXTURE;
  const fixture = await seedDashboardFixture(port, deadline);
  const a11y = [];
  const pipelineHref = `#/pipelines/${encodeURIComponent(f.pipelineName)}`;
  const pipelineLinkSelector = `a[href="${pipelineHref}"]`;
  const datasetBrowseHref = `#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/browse`;
  const datasetCompareHref = datasetBrowseHref.replace(/\/browse$/, "/compare");
  const datasetLinkSelector = `a[href="${datasetBrowseHref}"]`;
  const jobHref = `#/pipelines/${encodeURIComponent(f.pipelineName)}/jobs/${encodeURIComponent(fixture.headJob.id)}`;

  const reload = await cdp.send("Page.navigate", { url: baseURL + "/#/flow" }, sessionId);
  if (reload.errorText) throw new Error(`flow reload failed: ${reload.errorText}`);

  const flow = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const link = document.querySelector(${JSON.stringify(pipelineLinkSelector)});
          const card = link ? link.closest(".eu-card") : null;
          const cardText = card ? card.innerText.replace(/\\s+/g, " ").trim() : "";
          const mainText = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const cardLower = cardText.toLowerCase();
          const mainLower = mainText.toLowerCase();
          const ready = Boolean(link) &&
            cardLower.includes(${JSON.stringify(f.pipelineInput.repo.toLowerCase())}) &&
            cardLower.includes(${JSON.stringify((fixture.successCount + " success").toLowerCase())}) &&
            mainLower.includes(${JSON.stringify(f.pipelineDescription.toLowerCase())});
          return { ready, hash: location.hash, cardText: cardText.slice(0, 300), mainText: mainText.slice(0, 400) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "flow view with seeded pipeline",
  );
  assertIncludes(flow.cardText, f.pipelineInput.repo, "Flow pipeline card input");
  assertIncludes(flow.cardText, `${fixture.successCount} success`, "Flow pipeline card job state");
  assertIncludes(flow.mainText, f.pipelineDescription, "Flow pipeline description");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "Flow view"));

  await clickSelector(cdp, sessionId, pipelineLinkSelector, "Flow pipeline link");
  const pipelineDetail = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const links = Array.from(document.querySelectorAll("main a[href]")).map((a) => a.getAttribute("href") || "");
          const ready = location.hash === ${JSON.stringify(pipelineHref)} &&
            text.includes(${JSON.stringify(f.pipelineTransform.image)}) &&
            text.includes(${JSON.stringify(f.pipelineTransform.cmd[2])}) &&
            text.includes(${JSON.stringify(f.pipelineInput.repo)}) &&
            links.includes(${JSON.stringify(jobHref)}) &&
            links.includes(${JSON.stringify(datasetBrowseHref)});
          return { ready, hash: location.hash, links: links.slice(0, 12), text: text.slice(0, 800) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "pipeline detail view",
  );
  assertIncludes(pipelineDetail.text, f.pipelineTransform.cmd[2], "pipeline detail command");
  assertIncludes(pipelineDetail.text, f.pipelineInput.repo, "pipeline detail input");
  assertIncludes(pipelineDetail.text, "success", "pipeline detail job state");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "pipeline detail view"));

  await clickSelector(cdp, sessionId, `main a[href="${jobHref}"]`, "pipeline job link");
  const jobDetail = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const datumLinks = Array.from(document.querySelectorAll("main a[href*='/datums/']")).map((a) => a.getAttribute("href") || "");
          const lower = text.toLowerCase();
          const ready = location.hash === ${JSON.stringify(jobHref)} &&
            lower.includes(${JSON.stringify(browserShortID(fixture.headJob.id).toLowerCase())}) &&
            lower.includes("datums") &&
            Boolean(main && main.querySelector("table.eu-table")) &&
            datumLinks.length > 0;
          return { ready, hash: location.hash, datumLinks: datumLinks.length, text: text.slice(0, 700) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "job detail view",
  );
  assertIncludes(jobDetail.text, "success", "job detail state");
  assertIncludes(jobDetail.text, browserShortID(fixture.headJob.outputCommit), "job detail output commit");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "job detail view"));

  await clickSelector(cdp, sessionId, `main .breadcrumb a[href="${pipelineHref}"]`, "job breadcrumb pipeline link");
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const link = document.querySelector(${JSON.stringify(datasetLinkSelector)});
          return { ready: location.hash === ${JSON.stringify(pipelineHref)} && Boolean(link), hash: location.hash };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "return to pipeline detail",
  );

  await clickSelector(cdp, sessionId, datasetLinkSelector, "pipeline dataset link");
  const browse = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const fileLink = main ? main.querySelector('a[href*="/preview?"]') : null;
          const lower = text.toLowerCase();
          const ready = location.hash === ${JSON.stringify(datasetBrowseHref)} &&
            lower.includes(${JSON.stringify((f.datasetRepo + "@" + f.datasetRef).toLowerCase())}) &&
            lower.includes(${JSON.stringify(fixture.datasetHead.toLowerCase())}) &&
            lower.includes("browse files") &&
            lower.includes(${JSON.stringify(f.outputFile.toLowerCase())}) &&
            Boolean(fileLink);
          return { ready, hash: location.hash, fileHref: fileLink ? fileLink.getAttribute("href") : "", text: text.slice(0, 900) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "dataset Browse tab",
  );
  assertIncludes(browse.text, fixture.datasetHead, "dataset overview commit");
  assertIncludes(browse.text, f.outputFile, "dataset browse file row");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Browse tab"));

  await clickSelector(cdp, sessionId, 'main a[href*="/preview?"]', "dataset file preview link");
  const preview = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const logEl = main ? main.querySelector(".logs") : null;
          const logText = logEl ? logEl.innerText.trim() : "";
          const lower = text.toLowerCase();
          const logLower = logText.toLowerCase();
          const ready = location.hash.startsWith(${JSON.stringify(`#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(fixture.datasetHead)}/preview?`)}) &&
            lower.includes("file preview") &&
            lower.includes(${JSON.stringify(f.outputFile.toLowerCase())}) &&
            logLower.includes(${JSON.stringify(f.outputHead.trim().toLowerCase())});
          return { ready, hash: location.hash, logText, text: text.slice(0, 700) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "dataset Preview tab file content",
  );
  assertIncludes(preview.logText, f.outputHead.trim(), "dataset preview text");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Preview tab"));

  const { compare, a11y: compareA11y } = await assertCompareTab(cdp, sessionId, deadline, fixture);
  a11y.push(...compareA11y);

  const investigateHref = `#/investigate/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}`;
  const investigateNav = await cdp.send("Page.navigate", { url: baseURL + "/" + investigateHref }, sessionId);
  if (investigateNav.errorText) throw new Error(`investigation navigation failed: ${investigateNav.errorText}`);
  const investigation = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const cards = Array.from(document.querySelectorAll(".journey-stages [data-stage]"));
          const hrefs = Array.from(document.querySelectorAll("main a[href]")).map((a) => a.getAttribute("href") || "");
          const evidence = Array.from(document.querySelectorAll('main a[target="_blank"]')).filter((a) => /^\\/api\\/v1\\//.test(a.getAttribute("href") || ""));
          const modes = Array.from(document.querySelectorAll(".journey-link-mode")).map((el) => (el.textContent || "").trim());
          const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const summaryEl = document.querySelector('[data-investigation-summary]');
          const stagesEl = document.querySelector('.journey-stages');
          const pulseEl = document.querySelector('.pulse');
          const summaryBefore = Boolean(summaryEl && stagesEl && pulseEl &&
            (summaryEl.compareDocumentPosition(pulseEl) & Node.DOCUMENT_POSITION_FOLLOWING) &&
            (summaryEl.compareDocumentPosition(stagesEl) & Node.DOCUMENT_POSITION_FOLLOWING));
          const summaryText = summaryEl ? summaryEl.innerText.replace(/\\s+/g, " ").trim() : "";
          const shareInput = document.querySelector('input[aria-label="reproducible investigation link"]');
          const copyBtn = document.querySelector('button[aria-label="Copy investigation link"]');
          const nextCompare = document.querySelector('[data-next-step="compare-changes"]');
          const qualityCard = document.querySelector('.journey-stages [data-stage="quality"]');
          const qualityText = qualityCard ? qualityCard.innerText.replace(/\\s+/g, " ").trim() : "";
          const execEl = document.querySelector('[data-execution-status]');
          const promEl = document.querySelector('[data-promotion-status]');
          const evidEl = document.querySelector('[data-evidence-status]');
          const incidentArea = document.querySelector('textarea[aria-label="incident investigation summary"]');
          const copyIncidentBtn = document.querySelector('button[aria-label="Copy incident summary"]');
          const ready = location.hash === ${JSON.stringify(investigateHref)} &&
            cards.length === 9 &&
            cards.some((c) => c.dataset.stage === "dataset") &&
            hrefs.includes(${JSON.stringify(datasetBrowseHref)}) &&
            modes.includes("snapshot") &&
            modes.includes("live") &&
            evidence.length > 0 &&
            text.includes(${JSON.stringify(f.datasetRepo + "@" + f.datasetRef)}) &&
            summaryBefore &&
            summaryText.includes("what happened") &&
            summaryText.includes("trust / quality") &&
            summaryText.includes("execution") &&
            summaryText.includes("promotion eligibility") &&
            summaryText.includes("evidence completeness") &&
            Boolean(execEl && promEl && evidEl && incidentArea && incidentArea.value && copyIncidentBtn) &&
            Boolean(shareInput && copyBtn && nextCompare);
          return {
            ready, stages: cards.map((c) => c.dataset.stage), hrefs, evidence: evidence.length,
            modes: modes.slice(0, 12), text: text.slice(0, 500), summaryBefore, summaryText: summaryText.slice(0, 1600),
            shareLink: shareInput ? shareInput.value : "", nextStep: nextCompare ? nextCompare.getAttribute("href") : "",
            qualityText,
            executionStatus: execEl ? execEl.getAttribute("data-execution-status") || "" : "",
            promotionStatus: promEl ? promEl.getAttribute("data-promotion-status") || "" : "",
            evidenceStatus: evidEl ? evidEl.getAttribute("data-evidence-status") || "" : "",
            incidentText: incidentArea ? incidentArea.value : "",
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "dataset investigation journey view",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Investigation view"));

  // Snapshot navigation identity: every revision-specific link is pinned to
  // the resolved commit, while live-branch links explicitly target staging.
  const enc = encodeURIComponent;
  const pinnedBrowseHref = `#/datasets/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}/browse`;
  const pinnedCompareHref = `#/datasets/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}/compare?base=${enc(fixture.baseDatasetCommit)}`;
  const pinnedPromoteHref = `#/datasets/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}/promote?destination=${enc(f.datasetRepo + "@" + f.datasetRef)}`;
  if (!investigation.hrefs.includes(pinnedBrowseHref)) {
    throw new Error(`investigation missing commit-pinned browse link ${pinnedBrowseHref}: ${JSON.stringify(investigation.hrefs)}`);
  }
  if (!investigation.hrefs.includes(pinnedCompareHref)) {
    throw new Error(`investigation missing commit-pinned compare link ${pinnedCompareHref}: ${JSON.stringify(investigation.hrefs)}`);
  }
  if (!investigation.hrefs.includes(pinnedPromoteHref)) {
    throw new Error(`investigation missing commit-pinned promote link ${pinnedPromoteHref}: ${JSON.stringify(investigation.hrefs)}`);
  }
  if (!investigation.hrefs.includes(datasetBrowseHref)) {
    throw new Error(`investigation missing explicit live branch browse link ${datasetBrowseHref}: ${JSON.stringify(investigation.hrefs)}`);
  }
  const evidenceCheck = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const hrefs = Array.from(document.querySelectorAll('main a[target="_blank"]')).map((a) => a.getAttribute("href") || "");
      const datasetEvidence = hrefs.filter((h) => h.startsWith("/api/v1/datasets/"));
      return {
        count: datasetEvidence.length,
        pinned: datasetEvidence.filter((h) => h.includes(${JSON.stringify("ref=" + enc(fixture.datasetHead))})).length,
        mutable: datasetEvidence.filter((h) => h.includes(${JSON.stringify("ref=" + enc(f.datasetRef))})).length,
      };
    })()`,
  );
  if (!evidenceCheck || evidenceCheck.count === 0 || evidenceCheck.mutable !== 0 || evidenceCheck.pinned === 0) {
    throw new Error(`investigation evidence URLs not commit-pinned: ${JSON.stringify(evidenceCheck)}`);
  }
  if (!investigation.summaryBefore) {
    throw new Error(`investigation summary card did not render before stats/stages: ${investigation.summaryText}`);
  }
  assertIncludes(investigation.summaryText, "what happened", "investigation summary what happened");
  assertIncludes(investigation.summaryText, "trust / quality", "investigation summary trust/quality");
  assertIncludes(investigation.summaryText.toLowerCase(), "quality", "investigation summary quality fact");
  assertIncludes(investigation.summaryText, f.datasetRepo + "@" + f.datasetRef, "investigation summary subject");
  // Successful-incomplete presentation: the producer execution succeeded while
  // optional evidence (cost estimate and/or quality evidence) is explicitly
  // incomplete; evidence never overrides the execution answer.
  if (investigation.executionStatus !== "succeeded") {
    throw new Error(`successful fixture execution status = ${JSON.stringify(investigation.executionStatus)}, want succeeded: ${investigation.summaryText}`);
  }
  assertIncludes(investigation.summaryText.toLowerCase(), "succeeded", "execution headline success");
  if (investigation.evidenceStatus !== "incomplete") {
    throw new Error(`fixture evidence status = ${JSON.stringify(investigation.evidenceStatus)}, want incomplete: ${investigation.summaryText}`);
  }
  assertIncludes(investigation.summaryText.toLowerCase(), "incomplete", "evidence completeness explicitly incomplete");
  assertIncludes(investigation.summaryText.toLowerCase(), "missing evidence", "missing evidence items listed without overriding success");
  if (!investigation.promotionStatus) {
    throw new Error(`promotion eligibility status missing: ${investigation.summaryText}`);
  }
  assertIncludes(investigation.incidentText, "Sandman incident investigation summary", "incident summary heading");
  assertIncludes(investigation.incidentText, "Dataset: " + f.datasetRepo + "@" + f.datasetRef, "incident summary dataset");
  assertIncludes(investigation.incidentText, "Execution: succeeded", "incident summary execution");
  assertIncludes(investigation.incidentText, "Cause: ", "incident summary cause");
  assertIncludes(investigation.incidentText, "Output: ", "incident summary output");
  assertIncludes(investigation.incidentText, "Promotion: ", "incident summary promotion");
  assertIncludes(investigation.incidentText, "Parent revision: ", "incident summary verified parent relationship");
  assertIncludes(investigation.incidentText, "Limitations: ", "incident summary explicit limitations");
  assertIncludes(investigation.summaryText, "Parent revision", "investigation renders verified parent relationship label");
  assertIncludes(investigation.incidentText, "Evidence: incomplete", "incident summary evidence classification");
  assertIncludes(investigation.incidentText, "Investigation link: " + baseURL + "/#/investigate/", "incident summary pinned link");
  assertIncludes(investigation.incidentText, "Snapshot: available", "incident summary snapshot availability");
  try {
    await cdp.send("Browser.grantPermissions", {
      origin: baseURL,
      permissions: ["clipboardReadWrite", "clipboardSanitizedWrite"],
    });
  } catch {
    // The copy action also falls back to selection/copy when clipboard
    // permission is unavailable.
  }
  await clickSelector(cdp, sessionId, 'button[aria-label="Copy incident summary"]', "copy incident summary action");
  const incidentCopyState = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const text = (document.querySelector('[data-investigation-summary]')?.innerText || "").replace(/\\s+/g, " ").trim();
          const btn = document.querySelector('button[aria-label="Copy incident summary"]');
          return {
            ready: text.includes("copied incident summary"),
            status: text.includes("copied incident summary") ? "copied" : (text.includes("copy unavailable") ? "unavailable" : "pending"),
            btnText: btn ? btn.innerText.trim() : "",
            tail: text.slice(-400),
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "copy incident summary confirmation",
  );
  if (incidentCopyState.status !== "copied") {
    throw new Error(`copy incident summary status = ${JSON.stringify(incidentCopyState)}, want copied`);
  }

  // Next-step navigation from the summary opens the intended evidence.
  const expectedNextCompare = `#/datasets/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}/compare?base=${enc(fixture.baseDatasetCommit)}`;
  if (investigation.nextStep !== expectedNextCompare) {
    throw new Error(`summary compare next step = ${JSON.stringify(investigation.nextStep)}, want ${expectedNextCompare}`);
  }
  const nextStepNav = await cdp.send("Page.navigate", { url: baseURL + "/" + investigation.nextStep }, sessionId);
  if (nextStepNav.errorText) throw new Error(`summary next-step navigation failed: ${nextStepNav.errorText}`);
  const nextStepView = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const ready = location.hash === ${JSON.stringify(investigation.nextStep)} &&
            text.toLowerCase().includes("revision review") &&
            text.includes(${JSON.stringify(browserShortHash(fixture.datasetHead))}) &&
            text.includes(${JSON.stringify(browserShortHash(fixture.baseDatasetCommit))});
          return { ready, hash: location.hash, text: text.slice(0, 3000) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "summary next-step comparison evidence",
  );
  assertIncludes(nextStepView.text.toLowerCase(), "revision review", "summary next-step opened compare review");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "summary next-step comparison view"));

  // Return to the investigation view to copy and open the reproducible link.
  const backNav = await cdp.send("Page.navigate", { url: baseURL + "/" + investigateHref }, sessionId);
  if (backNav.errorText) throw new Error(`investigation return navigation failed: ${backNav.errorText}`);
  const investigationReady = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const cards = Array.from(document.querySelectorAll(".journey-stages [data-stage]"));
          const input = document.querySelector('input[aria-label="reproducible investigation link"]');
          const summary = document.querySelector('[data-investigation-summary]');
          const ready = location.hash === ${JSON.stringify(investigateHref)} &&
            cards.length === 9 && Boolean(input && input.value && summary);
          return { ready, shareLink: input ? input.value : "" };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "investigation view ready for shared link",
  );
  const shareLink = investigationReady.shareLink || investigation.shareLink;
  const expectedSharePrefix = `${baseURL}/#/investigate/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}?`;
  if (!shareLink.startsWith(expectedSharePrefix)) {
    throw new Error(`reproducible investigation link not pinned to subject commit: ${shareLink}`);
  }
  for (const needle of [
    `base=${enc(fixture.baseDatasetCommit)}`,
    `destination=${enc(f.datasetRepo + "@" + f.datasetRef)}`,
    `destinationCommit=${enc(fixture.datasetHead)}`,
  ]) {
    if (!shareLink.includes(needle)) {
      throw new Error(`reproducible investigation link missing ${needle}: ${shareLink}`);
    }
  }
  if (!/[?&]snapshot=[0-9a-f]{64}(?:&|$)/.test(shareLink)) {
    throw new Error(`reproducible investigation link missing findings snapshot: ${shareLink}`);
  }
  try {
    await cdp.send("Browser.grantPermissions", {
      origin: baseURL,
      permissions: ["clipboardReadWrite", "clipboardSanitizedWrite"],
    });
  } catch {
    // The copy action also falls back to selection/copy when clipboard
    // permission is unavailable.
  }
  await clickSelector(cdp, sessionId, 'button[aria-label="Copy investigation link"]', "copy investigation link action");
  const copyState = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const ready = text.includes("copied investigation link");
          return { ready, text: text.slice(0, 6000) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "copy investigation link confirmation",
  );
  assertIncludes(copyState.text, "copied investigation link", "copy investigation link status");

  // Opening the copied link restores the same pinned commit/base/focus,
  // summary, quality findings, and findings snapshot; live destination is
  // shown explicitly and remains separate from the snapshot.
  const openShared = async (label, reset = false, shareUrl = shareLink) => {
    if (reset) {
      const away = await cdp.send("Page.navigate", { url: baseURL + "/#/investigate" }, sessionId);
      if (away.errorText) throw new Error(`${label} reset navigation failed: ${away.errorText}`);
    }
    const sharedRoute = shareUrl.slice(baseURL.length).replace(/^\//, "");
    const nav = await cdp.send("Page.navigate", { url: shareUrl }, sessionId);
    if (nav.errorText) throw new Error(`${label} navigation failed: ${nav.errorText}`);
    return waitFor(
      async () => {
        const value = await evaluate(
          cdp,
          sessionId,
          `(() => {
            const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
            const summary = document.querySelector('[data-investigation-summary]');
            const input = document.querySelector('input[aria-label="reproducible investigation link"]');
            const quality = document.querySelector('.journey-stages [data-stage="quality"]');
            const live = document.querySelector('[data-live-destination]');
            const qualityText = quality ? quality.innerText.replace(/\\s+/g, " ").trim() : "";
            const cards = Array.from(document.querySelectorAll(".journey-stages [data-stage]"));
            const ready = location.hash === ${JSON.stringify(sharedRoute)} &&
              Boolean(summary) &&
              text.includes("findings snapshot matches") &&
              Boolean(input && input.value === ${JSON.stringify(shareUrl)}) &&
              Boolean(live);
            return {
              ready, hash: location.hash, text: text.slice(0, 8000), qualityText,
              liveStatus: live ? (live.getAttribute("data-live-destination") || "") : "",
              stageCount: cards.length,
            };
          })()`,
        );
        return { ready: Boolean(value && value.ready), value };
      },
      deadline,
      label,
    );
  };
  const shared = await openShared("shared investigation link view");
  assertIncludes(shared.text, fixture.datasetHead, "shared link restored subject commit");
  assertIncludes(shared.text, "findings snapshot matches", "shared link findings snapshot match");
  if (shared.qualityText !== investigation.qualityText) {
    throw new Error(`shared link changed quality findings:\nbefore=${investigation.qualityText}\nafter=${shared.qualityText}`);
  }
  if (shared.liveStatus !== "unchanged") {
    throw new Error(`shared link initial live destination status = ${JSON.stringify(shared.liveStatus)}, want unchanged`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "shared investigation link view"));

  // Advance the requested branch through the real API after the investigation
  // was rendered; the already-rendered pinned links must still open the
  // original revision while the explicit live link opens the newer head.
  const advance = await seedJSON(port, "POST", `/api/v1/repos/${enc(f.datasetRepo)}/commits`, {
    branch: f.datasetRef,
    description: "browser branch advance",
  });
  if (!advance || !advance.id) throw new Error("branch advance commit was not created");
  await seedFile(port, advance.id, "extra.txt", "advanced after investigation\n");
  await seedJSON(port, "POST", `/api/v1/commits/${enc(advance.id)}/finish`, {});
  const headed = await seedJSON(port, "GET", `/api/v1/repos/${enc(f.datasetRepo)}/branches/${enc(f.datasetRef)}`, undefined, 2000);
  const advancedHead = headed && headed.head;
  if (!advancedHead || advancedHead === fixture.datasetHead) {
    throw new Error(`branch advance did not move ${f.datasetRepo}@${f.datasetRef}: ${JSON.stringify(headed)}`);
  }

  // Re-opening the shared link after the branch/destination advanced keeps
  // the original findings snapshot matching while explicitly reporting the
  // live destination head change separate from the snapshot.
  const sharedMoved = await openShared("shared investigation link after destination advance", true);
  assertIncludes(sharedMoved.text, fixture.datasetHead, "shared link keeps pinned subject commit after advance");
  assertIncludes(sharedMoved.text, "findings snapshot matches", "shared link snapshot match after advance");
  if (sharedMoved.qualityText !== investigation.qualityText) {
    throw new Error(`shared link quality findings changed after advance:\nbefore=${investigation.qualityText}\nafter=${sharedMoved.qualityText}`);
  }
  if (sharedMoved.liveStatus !== "changed") {
    throw new Error(`shared link live destination status after advance = ${JSON.stringify(sharedMoved.liveStatus)}, want changed`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "shared investigation link after destination advance"));

  // Delete a populated non-default destination branch entirely. Reopening a
  // pinned shared link captured while it existed must still render the
  // historical evidence with the matching findings snapshot, explicit
  // promotion unavailability, and the recovery-target limitation — no live
  // destination branch or 404 is required.
  const retireBranch = "retire-destination";
  await seedJSON(port, "POST", `/api/v1/repos/${enc(f.datasetRepo)}/branches/${enc(retireBranch)}`, { head: fixture.baseDatasetCommit });
  const retireHref = `#/investigate/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}?base=${enc(fixture.baseDatasetCommit)}&destination=${enc(f.datasetRepo + "@" + retireBranch)}`;
  const retireNav = await cdp.send("Page.navigate", { url: baseURL + "/" + retireHref }, sessionId);
  if (retireNav.errorText) throw new Error(`retire destination investigation navigation failed: ${retireNav.errorText}`);
  const retireReady = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const input = document.querySelector('input[aria-label="reproducible investigation link"]');
          const cards = Array.from(document.querySelectorAll(".journey-stages [data-stage]"));
          const ready = location.hash === ${JSON.stringify(retireHref)} &&
            cards.length === 9 && Boolean(input && input.value) &&
            input.value.includes(${JSON.stringify(`destination=${enc(f.datasetRepo + "@" + retireBranch)}`)});
          return { ready, shareLink: input ? input.value : "" };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "retire destination investigation ready",
  );
  const retireShare = retireReady.shareLink;
  await seedJSON(port, "DELETE", `/api/v1/repos/${enc(f.datasetRepo)}/branches/${enc(retireBranch)}`);
  const sharedDeleted = await openShared("shared investigation link after destination deletion", true, retireShare);
  assertIncludes(sharedDeleted.text, fixture.datasetHead, "deleted destination shared link keeps pinned subject commit");
  assertIncludes(sharedDeleted.text, "findings snapshot matches", "deleted destination shared link snapshot match");
  if (sharedDeleted.stageCount !== 9) {
    throw new Error(`deleted destination shared link stages = ${sharedDeleted.stageCount}, want 9`);
  }
  if (sharedDeleted.qualityText !== investigation.qualityText) {
    throw new Error(`deleted destination shared link changed quality findings:\nbefore=${investigation.qualityText}\nafter=${sharedDeleted.qualityText}`);
  }
  if (!retireShare.includes(`destination=${enc(f.datasetRepo + "@" + retireBranch)}`)) {
    throw new Error(`retire destination shared link missing destination pin: ${retireShare}`);
  }
  if (sharedDeleted.liveStatus !== "unavailable") {
    throw new Error(`shared link live destination status after deletion = ${JSON.stringify(sharedDeleted.liveStatus)}, want unavailable`);
  }
  assertIncludes(sharedDeleted.text, "promotion_plan_unavailable", "deleted destination promotion unavailable gap");
  assertIncludes(sharedDeleted.text, "recovery_target_unavailable", "deleted destination recovery target limitation");
  if (sharedDeleted.text.includes("revision not found")) {
    throw new Error(`deleted destination shared link rendered revision-not-found error: ${sharedDeleted.text}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "shared investigation link after destination deletion"));

  const followPinned = async (href, label, needle) => {
    const nav = await cdp.send("Page.navigate", { url: baseURL + "/" + href }, sessionId);
    if (nav.errorText) throw new Error(`${label} navigation failed: ${nav.errorText}`);
    return waitFor(
      async () => {
        const value = await evaluate(
          cdp,
          sessionId,
          `(() => {
            const main = document.querySelector("main");
            const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
            const ready = location.hash === ${JSON.stringify(href)} && text.toLowerCase().includes(${JSON.stringify(String(needle).toLowerCase())});
            return { ready, hash: location.hash, text: text.slice(0, 4000) };
          })()`,
        );
        return { ready: Boolean(value && value.ready), value };
      },
      deadline,
      label,
    );
  };

  const pinnedBrowse = await followPinned(pinnedBrowseHref, "pinned browse view", f.outputFile);
  assertIncludes(pinnedBrowse.text, fixture.datasetHead, "pinned browse original commit");
  assertIncludes(pinnedBrowse.text, f.outputFile, "pinned browse original file");
  if (pinnedBrowse.text.includes("extra.txt")) {
    throw new Error(`pinned browse opened the advanced head instead of ${fixture.datasetHead}: ${pinnedBrowse.text}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "pinned browse view after branch advance"));

  const pinnedCompare = await followPinned(pinnedCompareHref, "pinned compare view", "revision review");
  assertIncludes(pinnedCompare.text.toLowerCase(), "revision review", "pinned compare review");
  assertIncludes(pinnedCompare.text, browserShortHash(fixture.datasetHead), "pinned compare original head commit");
  assertIncludes(pinnedCompare.text, browserShortHash(fixture.baseDatasetCommit), "pinned compare original base commit");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "pinned compare view after branch advance"));

  const pinnedPromote = await followPinned(pinnedPromoteHref, "pinned promotion review", "Promote revision");
  assertIncludes(pinnedPromote.text.toLowerCase(), "promote revision", "pinned promote view");
  assertIncludes(pinnedPromote.text, fixture.datasetHead, "pinned promote original source commit");
  assertIncludes(pinnedPromote.text.toLowerCase(), "source (pinned)", "pinned promote source label");
  assertIncludes(pinnedPromote.text.toLowerCase(), "destination (live observation)", "promote live destination label");
  if (pinnedPromote.text.includes("advanced after investigation")) {
    throw new Error(`pinned promotion review mixed in the advanced destination content: ${pinnedPromote.text}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "pinned promotion view after branch advance"));

  // Explicitly request the latest branch: the journey now resolves the newer
  // head while still pinning its own snapshot and exposing a live link.
  const latestPinnedBrowseHref = `#/datasets/${enc(f.datasetRepo)}/${enc(advancedHead)}/browse`;
  const latestNav = await cdp.send("Page.navigate", { url: baseURL + "/" + investigateHref }, sessionId);
  if (latestNav.errorText) throw new Error(`latest branch investigation navigation failed: ${latestNav.errorText}`);
  const latest = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const links = Array.from(document.querySelectorAll("main a[href]")).map((a) => a.getAttribute("href") || "");
          const ready = location.hash === ${JSON.stringify(investigateHref)} &&
            text.includes(${JSON.stringify(advancedHead)}) &&
            links.includes(${JSON.stringify(latestPinnedBrowseHref)}) &&
            links.includes(${JSON.stringify(datasetBrowseHref)});
          return { ready, hash: location.hash, links: links.slice(0, 24), text: text.slice(0, 900) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "latest branch investigation view",
  );
  assertIncludes(latest.text, advancedHead, "latest branch investigation newer head");
  if (!latest.text.toLowerCase().includes("latest branch head (live)")) {
    throw new Error(`latest branch investigation missing explicit live label: ${latest.text}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "latest branch investigation view"));

  // Restore the shared fixture branch so later smoke scenarios see the
  // deterministic two-job history they assert against.
  await seedJSON(port, "POST", `/api/v1/repos/${enc(f.datasetRepo)}/branches/${enc(f.datasetRef)}`, { head: fixture.datasetHead });
  const restored = await seedJSON(port, "GET", `/api/v1/repos/${enc(f.datasetRepo)}/branches/${enc(f.datasetRef)}`, undefined, 2000);
  if (!restored || restored.head !== fixture.datasetHead) {
    throw new Error(`failed to restore ${f.datasetRepo}@${f.datasetRef} after branch-advance scenario: ${JSON.stringify(restored)}`);
  }

  return {
    fixture,
    flow,
    pipelineDetail,
    jobDetail,
    browse,
    preview,
    compare,
    investigation,
    advancedHead,
    pinnedBrowse,
    pinnedCompare,
    pinnedPromote,
    latest,
    a11y,
  };
}


// exerciseQualityFailureFlow seeds a failing dataset contract evaluation on
// the fixture revision and asserts the three-question presentation keeps the
// successful producer execution separate from the failed quality outcome and
// exposes the failed-quality cause and inspect-quality next step (including in
// the copyable incident summary).
export async function exerciseQualityFailureFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
  const f = BROWSER_FIXTURE;
  const contract = {
    apiVersion: "sandman.contracts/v1",
    kind: "DatasetContract",
    name: "incident-quality",
    format: { type: "csv" },
    schema: { fields: [{ name: "id", type: "int64" }], primaryKey: ["id"] },
    compatibility: { mode: "backward" },
    expectations: { recordCount: { min: 1, max: 100 } },
  };
  await seedJSON(port, "PUT", "/api/v1/contracts/incident-quality", contract);
  const evaluation = await seedJSON(port, "POST", "/api/v1/contracts/evaluate", {
    repo: f.datasetRepo,
    ref: fixture.datasetHead,
    contract: "incident-quality@1",
    evaluationTime: "2026-12-25T00:00:00Z",
  });
  if (!evaluation || !evaluation.outcome || !["fail", "failed"].includes(evaluation.outcome)) {
    throw new Error(`failed-quality contract evaluation outcome = ${JSON.stringify(evaluation && evaluation.outcome)}, want failed: ${JSON.stringify(evaluation).slice(0, 500)}`);
  }
  const enc = encodeURIComponent;
  const href = `#/investigate/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}?base=${enc(fixture.baseDatasetCommit)}`;
  const nav = await cdp.send("Page.navigate", { url: baseURL + "/" + href }, sessionId);
  if (nav.errorText) throw new Error(`failed-quality investigation navigation failed: ${nav.errorText}`);
  const view = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const summary = document.querySelector('[data-investigation-summary]');
          const summaryText = summary ? summary.innerText.replace(/\\s+/g, " ").trim() : "";
          const execEl = document.querySelector('[data-execution-status]');
          const evidEl = document.querySelector('[data-evidence-status]');
          const next = document.querySelector('[data-next-step="inspect-quality"]');
          const incidentArea = document.querySelector('textarea[aria-label="incident investigation summary"]');
          const incidentText = incidentArea ? incidentArea.value : "";
          const qualityCard = document.querySelector('.journey-stages [data-stage="quality"]');
          const qualityText = qualityCard ? qualityCard.innerText.replace(/\\s+/g, " ").trim() : "";
          const ready = location.hash === ${JSON.stringify(href)} &&
            Boolean(summary && execEl && evidEl && next && incidentText) &&
            execEl.getAttribute("data-execution-status") === "succeeded" &&
            summaryText.includes("quality outcome failed") &&
            incidentText.includes("Cause: [quality/quality_failed]");
          return {
            ready, summaryText: summaryText.slice(0, 1800), qualityText,
            executionStatus: execEl ? execEl.getAttribute("data-execution-status") || "" : "",
            evidenceStatus: evidEl ? evidEl.getAttribute("data-evidence-status") || "" : "",
            nextHref: next ? next.getAttribute("href") || "" : "",
            incidentText,
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "failed-quality investigation presentation",
  );
  if (view.executionStatus !== "succeeded") {
    throw new Error(`failed-quality view changed successful execution: ${view.summaryText}`);
  }
  assertIncludes(view.summaryText.toLowerCase(), "failed", "failed-quality summary outcome");
  assertIncludes(view.summaryText, "quality outcome failed", "failed-quality fact visible");
  assertIncludes(view.qualityText, "quality_failed", "failed-quality stage reason");
  assertIncludes(view.nextHref, `/datasets/${enc(f.datasetRepo)}/${enc(fixture.datasetHead)}/quality`, "inspect-quality next step target");
  assertIncludes(view.incidentText, "Execution: succeeded", "failed-quality incident execution");
  assertIncludes(view.incidentText, "Cause: [quality/quality_failed] quality reports or contract evaluations failed", "failed-quality incident cause");
  assertIncludes(view.incidentText, "Evidence: ", "failed-quality incident evidence classification");
  assertIncludes(view.incidentText, "Investigation link: " + baseURL + "/#/investigate/", "failed-quality incident pinned link");
  assertIncludes(view.incidentText, "Snapshot: available", "failed-quality incident snapshot availability");
  const a11y = [await assertViewAccessibility(cdp, sessionId, "failed-quality investigation view")];
  return { view, a11y };
}

// exerciseHistoricalProducerFocusFlow reproduces the shared focused-link
// regression in the real browser: capture a focused investigation link while
// the producing job exists, delete the job record through the API, then
// reopen the shared link. Durable producer disposition evidence proves the
// historical relationship, so the page stays 200 with an explicit unavailable
// focus indicator, an honest findings-snapshot mismatch, and no fabricated
// execution details; the unfocused revision remains available.
export async function exerciseHistoricalProducerFocusFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
  const f = BROWSER_FIXTURE;
  const enc = encodeURIComponent;
  const baseJob = (fixture.jobs || []).find((j) => j && j.state === "success" && j.outputCommit === fixture.baseDatasetCommit);
  if (!baseJob || !baseJob.id) {
    throw new Error(`historical focus fixture base job not found for ${fixture.baseDatasetCommit}: ${JSON.stringify((fixture.jobs || []).map((j) => ({ id: j.id, state: j.state, outputCommit: j.outputCommit })))}`);
  }
  const focusHref = `#/investigate/${enc(f.datasetRepo)}/${enc(fixture.baseDatasetCommit)}?job=${enc(baseJob.id)}`;
  const nav = await cdp.send("Page.navigate", { url: baseURL + "/" + focusHref }, sessionId);
  if (nav.errorText) throw new Error(`historical producer focus navigation failed: ${nav.errorText}`);
  const captured = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const input = document.querySelector('input[aria-label="reproducible investigation link"]');
          const incident = document.querySelector('textarea[aria-label="incident investigation summary"]');
          const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const ready = location.hash === ${JSON.stringify(focusHref)} &&
            Boolean(input && input.value) && Boolean(incident && incident.value) &&
            text.includes(${JSON.stringify(baseJob.id)});
          return { ready, shareLink: input ? input.value : "", incidentText: incident ? incident.value : "", text: text.slice(0, 1200) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "focused historical investigation page",
  );
  if (!captured.shareLink.includes(`job=${enc(baseJob.id)}`)) {
    throw new Error(`captured focus share link missing job focus: ${captured.shareLink}`);
  }
  const deleted = await seedJSON(port, "DELETE", `/api/v1/jobs/${enc(baseJob.id)}`);
  if (!deleted || deleted.ok !== "true") {
    throw new Error(`delete producing job ${baseJob.id} failed: ${JSON.stringify(deleted)}`);
  }
  // Reopen the same shared link: historical findings remain available, with
  // explicit unavailable focus and snapshot mismatch.
  const reopen = await cdp.send("Page.navigate", { url: captured.shareLink }, sessionId);
  if (reopen.errorText) throw new Error(`historical producer focus reopen failed: ${reopen.errorText}`);
  const historical = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = (main?.innerText || "").replace(/\\s+/g, " ").trim();
          const incident = document.querySelector('textarea[aria-label="incident investigation summary"]');
          const cards = Array.from(document.querySelectorAll(".journey-stages [data-stage]"));
          const ready = cards.length === 9 &&
            text.includes("historical focus; producer record unavailable") &&
            Boolean(incident && incident.value.includes("historical focus; producer record unavailable") &&
              incident.value.includes("differs from shared snapshot"));
          return {
            ready, text: text.slice(0, 3000),
            incidentText: incident ? incident.value : "",
            stageCount: cards.length,
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "historical producer focus after job deletion",
  );
  assertIncludes(historical.incidentText, "Investigation link: " + baseURL + "/#/investigate/", "historical focus incident link");
  assertIncludes(historical.incidentText, "Snapshot: available; differs from shared snapshot", "historical focus honest snapshot mismatch");
  assertIncludes(historical.text, "producer_job_unreadable", "historical focus evidence gap");
  if (historical.text.includes("revision not found")) {
    throw new Error(`historical focus rendered revision-not-found error: ${historical.text}`);
  }
  const unfocusedNav = await cdp.send("Page.navigate", { url: baseURL + "/#/investigate/" + enc(f.datasetRepo) + "/" + enc(fixture.baseDatasetCommit) }, sessionId);
  if (unfocusedNav.errorText) throw new Error(`unfocused revision navigation failed: ${unfocusedNav.errorText}`);
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const cards = document.querySelectorAll(".journey-stages [data-stage]");
          return { ready: cards.length === 9, count: cards.length };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "unfocused historical revision after job deletion",
  );
  const a11y = [await assertViewAccessibility(cdp, sessionId, "historical producer focus view")];
  return { baseJob, shareLink: captured.shareLink, historical, a11y };
}
