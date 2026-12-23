// Hash-route navigation scenarios for the shell router.

import { BROWSER_FIXTURE } from "./fixtures.mjs";
import { assertIncludes, browserShortID, evaluate, seedJSON, waitFor } from "./harness.mjs";
import { assertViewAccessibility } from "./accessibility.mjs";

// exerciseRouteFlow renders the remaining hash-routed views (bare Flow
// fallback, DAG, Attention, Fleet, datum detail, and unknown-route error)
// against the already-seeded local fixtures, so every route in the shell
// router is covered by the offline browser smoke.
export async function exerciseRouteFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const navigate = async (hash, label) => {
    const res = await cdp.send("Page.navigate", { url: baseURL + "/" + hash }, sessionId);
    if (res.errorText) throw new Error(`${label} navigation failed: ${res.errorText}`);
  };

  // bare "#/" falls back to Flow (fresh tab / old bookmark).
  await navigate("#/", "bare investigation fallback");
  const fallback = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const view = main && main.querySelector(".investigation-view");
          const ready = location.hash === "#/" && Boolean(view) && Boolean(view.querySelector(".eu-section"));
          return { ready, hash: location.hash };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "bare #/ investigation fallback",
  );
  if (fallback.hash !== "#/") throw new Error(`bare investigation fallback hash = ${fallback.hash}, want #/`);

  await navigate("#/dag", "dag route");
  const dag = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const nodes = Array.from(document.querySelectorAll("main .dag-node")).map((el) => (el.innerText || "").replace(/\\s+/g, " ").trim());
          const pipe = document.querySelector("main .dag-node.pipeline");
          const paths = document.querySelectorAll("main svg.dag-edges path").length;
          const ready = location.hash === "#/dag" && nodes.length >= 2 && Boolean(pipe) && paths > 0;
          return { ready, hash: location.hash, nodes: nodes.map((n) => n.slice(0, 120)), paths };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "DAG route graph",
  );
  if (!dag.nodes.some((n) => n.toLowerCase().includes(f.pipelineName))) {
    throw new Error(`DAG route nodes missing pipeline ${f.pipelineName}: ${JSON.stringify(dag.nodes)}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "DAG view"));

  const selected = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const nodes = Array.from(document.querySelectorAll("main .dag-node.pipeline"));
      const target = nodes.find((el) => (el.innerText || "").toLowerCase().includes(${JSON.stringify(f.pipelineName)}));
      if (!target) return false;
      target.click();
      return true;
    })()`,
  );
  if (!selected) throw new Error("DAG route: could not click pipeline node");
  const dagSelection = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const sections = Array.from(document.querySelectorAll("main .eu-section"));
          const sel = sections.find((s) => {
            const eyebrow = s.querySelector(".eu-section__eyebrow");
            return eyebrow && eyebrow.innerText.trim().toLowerCase() === "selection";
          });
          if (!sel) return { ready: false };
          const text = (sel.innerText || "").replace(/\\s+/g, " ").trim();
          const lower = text.toLowerCase();
          const ready = lower.includes(${JSON.stringify(f.pipelineName.toLowerCase())}) &&
            lower.includes(${JSON.stringify(f.pipelineTransform.image.toLowerCase())}) &&
            lower.includes(${JSON.stringify(f.pipelineTransform.cmd[2].toLowerCase())}) &&
            lower.includes(${JSON.stringify(f.pipelineDescription.toLowerCase())});
          return { ready, text: text.slice(0, 500) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "DAG pipeline selection spec",
  );
  assertIncludes(dagSelection.text, f.pipelineDescription, "DAG selection description");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "DAG pipeline selection"));

  await navigate("#/attention", "attention route");
  const attention = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const ready = location.hash === "#/attention" &&
            lower.includes("recovery health") &&
            lower.includes("failed jobs") &&
            lower.includes(${JSON.stringify(browserShortID(fixture.recoveryJobId).toLowerCase())});
          return { ready, hash: location.hash, text: text.slice(0, 900) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "Attention route failed-job summary",
  );
  assertIncludes(attention.text, f.recoveryPipelineName, "Attention failing pipeline");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "Attention view"));

  await navigate("#/fleet", "fleet route");
  const fleet = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const ready = location.hash === "#/fleet" &&
            lower.includes("hosts") &&
            lower.includes("services") &&
            lower.includes("sandman console") &&
            Boolean(main && main.querySelector("table.eu-table"));
          return { ready, hash: location.hash, text: text.slice(0, 800) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "Fleet route inventory",
  );
  assertIncludes(fleet.text, "Hosts", "Fleet hosts section");
  assertIncludes(fleet.text, "Services", "Fleet services section");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "Fleet view"));

  const datumPage = await seedJSON(
    port,
    "GET",
    `/api/v1/jobs/${encodeURIComponent(fixture.headJob.id)}/datums?limit=10&page=0`,
    undefined,
    2000,
  );
  const datumId = datumPage && Array.isArray(datumPage.datums) && datumPage.datums[0] && datumPage.datums[0].id;
  if (!datumId) throw new Error(`fixture head job has no datums: ${JSON.stringify(datumPage).slice(0, 400)}`);
  const datumHref = `#/pipelines/${encodeURIComponent(f.pipelineName)}/jobs/${encodeURIComponent(fixture.headJob.id)}/datums/${encodeURIComponent(datumId)}`;
  await navigate(datumHref, "datum route");
  const datum = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const pre = main ? main.querySelector("pre.json") : null;
          const outputText = pre ? pre.innerText.trim() : "";
          const ready = location.hash === ${JSON.stringify(datumHref)} &&
            lower.includes(${JSON.stringify(browserShortID(datumId).toLowerCase())}) &&
            lower.includes("process time") &&
            lower.includes("input files") &&
            lower.includes("output files") &&
            outputText.includes(${JSON.stringify(f.outputHead.trim())});
          return { ready, hash: location.hash, outputText, text: text.slice(0, 700) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "datum detail route and output viewer",
  );
  assertIncludes(datum.outputText, f.outputHead.trim(), "datum output viewer");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "datum detail view"));

  const unknownHref = "#/no-such-route";
  await navigate(unknownHref, "unknown route");
  const unknown = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const err = main ? main.querySelector("p.error") : null;
          const text = err ? err.innerText.replace(/\\s+/g, " ").trim() : "";
          const ready = location.hash === ${JSON.stringify(unknownHref)} && text === ${JSON.stringify("unknown route: " + unknownHref)};
          return { ready, hash: location.hash, text };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "unknown route error",
  );
  assertIncludes(unknown.text, "unknown route", "unknown route diagnostic");

  return { routes: ["#/", "#/dag", "#/attention", "#/fleet", datumHref, unknownHref], a11y };
}

