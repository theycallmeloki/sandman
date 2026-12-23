// Dataset investigation browser scenario: flow, pipeline/job detail, browse, preview, investigation.

import { BROWSER_FIXTURE, seedDashboardFixture } from "./fixtures.mjs";
import { assertIncludes, browserShortID, clickSelector, evaluate, waitFor } from "./harness.mjs";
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
          const ready = location.hash.startsWith(${JSON.stringify(`#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/preview?`)}) &&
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
          const text = (document.querySelector("main")?.innerText || "").replace(/\\s+/g, " ").trim();
          const ready = location.hash === ${JSON.stringify(investigateHref)} &&
            cards.length === 9 &&
            cards.some((c) => c.dataset.stage === "dataset") &&
            hrefs.includes(${JSON.stringify(datasetBrowseHref)}) &&
            evidence.length > 0 &&
            text.includes(${JSON.stringify(f.datasetRepo + "@" + f.datasetRef)});
          return { ready, stages: cards.map((c) => c.dataset.stage), hrefs: hrefs.slice(0, 20), evidence: evidence.length, text: text.slice(0, 500) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "dataset investigation journey view",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Investigation view"));
  return { fixture, flow, pipelineDetail, jobDetail, browse, preview, compare, investigation, a11y };
}

