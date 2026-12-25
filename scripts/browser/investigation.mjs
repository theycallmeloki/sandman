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
            Boolean(shareInput && copyBtn && nextCompare);
          return {
            ready, stages: cards.map((c) => c.dataset.stage), hrefs, evidence: evidence.length,
            modes: modes.slice(0, 12), text: text.slice(0, 500), summaryBefore, summaryText: summaryText.slice(0, 1200),
            shareLink: shareInput ? shareInput.value : "", nextStep: nextCompare ? nextCompare.getAttribute("href") : "",
            qualityText,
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

