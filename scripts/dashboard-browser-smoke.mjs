#!/usr/bin/env node
// Bounded offline browser smoke for the embedded dashboard.
//
// Dependency-free harness: builds/uses a sandman binary, starts a loopback
// daemon with isolated state, drives headless Chrome/Chromium over the
// DevTools protocol pipe (--remote-debugging-pipe), and blocks every
// non-dashboard request through CDP Fetch interception plus host-resolver
// rules. It then asserts the Vue app mounts, renders the Flow view from the
// local API, and loads the vendored Vue module and local webfonts with no
// external network traffic. It seeds a deterministic fixture through the real
// process-runner daemon and drives pipeline navigation plus dataset Browse,
// Preview, and Compare-tab rendering in the browser. It also exercises a
// deterministically failed job's read-only recovery summary/actions, explicit
// revision comparison selection, guarded promotion preview/confirmation/apply,
// and bounded keyboard-navigation plus core accessibility checks.
//
// The reusable harness, fixtures, navigation, investigation, comparison,
// recovery, promotion, and accessibility modules live under scripts/browser/.
// This file remains the single CI/Make entrypoint.
//
// Usage:
//   node scripts/dashboard-browser-smoke.mjs [--bin PATH] [--chrome PATH]
//        [--timeout-ms N] [--keep]
//
// Environment:
//   SANDMAN_BIN  daemon binary (default: build a temporary binary with go)
//   CHROME_BIN   Chrome/Chromium executable (default: search PATH)
//
// Exit codes: 0 pass, 1 smoke failure, 2 missing prerequisite/bad usage.

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

import {
  CDP,
  SmokeEnvironmentError,
  cleanDaemonEnv,
  evaluate,
  findChrome,
  freePort,
  httpGetJSON,
  isLocalDashboardURL,
  parseArgs,
  parseCDPBuffer,
  pathnameOf,
  resolveDaemonBinary,
  runStep,
  sleep,
  spawnProcess,
  stopChild,
  tail,
  usage,
  waitFor,
  waitForSpawn,
} from "./browser/harness.mjs";
import { BROWSER_FIXTURE } from "./browser/fixtures.mjs";
import { exerciseDashboardFlow, exerciseHistoricalProducerFocusFlow, exerciseQualityFailureFlow } from "./browser/investigation.mjs";
import { exerciseRevisionComparisonFlow } from "./browser/comparison.mjs";
import { exerciseRecoveryFlow } from "./browser/recovery.mjs";
import { exercisePromotionFlow } from "./browser/promotion.mjs";
import { exerciseKeyboardNavigationAndAccessibility } from "./browser/accessibility.mjs";
import { exerciseRouteFlow } from "./browser/navigation.mjs";

export { BROWSER_FIXTURE, isLocalDashboardURL, parseCDPBuffer };

async function runSmoke(opts) {
  const tempRoot = mkdtempSync(path.join(tmpdir(), "sandman-dashboard-smoke-"));
  const stateDir = path.join(tempRoot, "state");
  const chromeProfile = path.join(tempRoot, "chrome-profile");
  let daemon = null;
  let daemonLog = "";
  let chrome = null;
  let chromeLog = "";
  let cdp = null;
  let sessionId = "";

  try {
    const chromeBin = findChrome(opts.chrome);
    if (!chromeBin) {
      throw new SmokeEnvironmentError(
        "Chrome/Chromium not found; install google-chrome/chromium or set CHROME_BIN (see docs/contributing/test-environment.md)",
      );
    }
    const daemonBin = resolveDaemonBinary(opts, tempRoot);
    // Start the bounded smoke window after the optional build: a cold Go
    // build must not consume the daemon/browser deadline or the outer timeout.
    const started = Date.now();
    const deadline = started + opts.timeoutMs;
    const port = await freePort();
    const baseURL = `http://127.0.0.1:${port}`;

    daemon = spawnProcess(
      daemonBin,
      ["daemon", "-port", String(port), "-bind", "127.0.0.1", "-name", "dashboard-browser-smoke", "-state", stateDir, "-runner", "process", "-no-mdns"],
      { env: cleanDaemonEnv(), stdio: ["ignore", "ignore", "pipe"] },
      "daemon",
      (err) => (daemonLog = tail(daemonLog + `\n${err.message}`, 12000)),
    );
    daemon.stderr.setEncoding("utf8");
    daemon.stderr.on("data", (d) => (daemonLog = tail(daemonLog + d, 12000)));
    await waitForSpawn(daemon, Math.min(opts.timeoutMs, 5000), "daemon");

    let version = "";
    await waitFor(
      async () => {
        if (daemon.spawnError) throw daemon.spawnError;
        if (daemon.exitCode !== null || daemon.signalCode !== null) {
          const err = new Error(`daemon exited early (code=${daemon.exitCode}, signal=${daemon.signalCode}): ${tail(daemonLog, 2000)}`);
          err.fatal = true;
          throw err;
        }
        const res = await httpGetJSON(port, "/api/v1/version");
        if (res.status !== 200) return { ready: false, status: res.status };
        const parsed = JSON.parse(res.body);
        version = typeof parsed.version === "string" ? parsed.version : "";
        return { ready: Boolean(version), value: version };
      },
      Math.min(deadline, started + 20000),
      "daemon /api/v1/version",
    );

    const chromeArgs = [
      "--headless=new",
      "--remote-debugging-pipe",
      `--user-data-dir=${chromeProfile}`,
      "--disable-gpu",
      "--disable-dev-shm-usage",
      "--no-first-run",
      "--no-default-browser-check",
      "--disable-background-networking",
      "--disable-component-update",
      "--disable-sync",
      "--disable-default-apps",
      "--disable-extensions",
      "--disable-features=Translate,BackForwardCache,MediaRouter,OptimizationHints",
      "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
      "--no-proxy-server",
      "--mute-audio",
      "--metrics-recording-only",
      "about:blank",
    ];
    if (typeof process.getuid === "function" && process.getuid() === 0) chromeArgs.unshift("--no-sandbox");

    chrome = spawnProcess(
      chromeBin,
      chromeArgs,
      { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"], env: cleanDaemonEnv() },
      "Chrome/Chromium",
      (err) => (chromeLog = tail(chromeLog + `\n${err.message}`, 8000)),
    );
    chrome.stderr.setEncoding("utf8");
    chrome.stderr.on("data", (d) => (chromeLog = tail(chromeLog + d, 8000)));
    await waitForSpawn(chrome, Math.min(opts.timeoutMs, 5000), "Chrome/Chromium");
    // Use the full smoke budget for DevTools commands: cold Chrome start on a
    // loaded CI runner can exceed a short per-command timeout.
    cdp = new CDP(chrome, opts.timeoutMs);

    const browserVersion = await cdp.send("Browser.getVersion");
    const { targetId } = await cdp.send("Target.createTarget", { url: "about:blank" });
    const attached = await cdp.send("Target.attachToTarget", { targetId, flatten: true });
    sessionId = attached.sessionId;

    const state = {
      blocked: [],
      localRequests: [],
      requests: new Map(),
      responses: new Map(),
      failedLoads: [],
      pageErrors: [],
      consoleErrors: [],
    };
    cdp.on((msg) => {
      if (msg.sessionId !== sessionId || !msg.method) return;
      switch (msg.method) {
        case "Fetch.requestPaused": {
          const { requestId, request, resourceType } = msg.params;
          const url = request.url;
          if (isLocalDashboardURL(url, port)) {
            state.localRequests.push(url);
            cdp.send("Fetch.continueRequest", { requestId }, sessionId).catch(() => {});
          } else {
            state.blocked.push({ url, resourceType });
            cdp.send("Fetch.failRequest", { requestId, errorReason: "BlockedByClient" }, sessionId).catch(() => {});
          }
          break;
        }
        case "Network.requestWillBeSent":
          state.requests.set(msg.params.requestId, msg.params.request.url);
          break;
        case "Network.responseReceived":
          state.responses.set(msg.params.requestId, {
            url: msg.params.response.url,
            status: msg.params.response.status,
            mimeType: msg.params.response.mimeType || "",
            type: msg.params.type || "",
          });
          break;
        case "Network.loadingFailed": {
          const url = state.requests.get(msg.params.requestId) || "";
          state.failedLoads.push({ url, errorText: msg.params.errorText || "", canceled: Boolean(msg.params.canceled) });
          break;
        }
        case "Runtime.exceptionThrown": {
          const details = msg.params.exceptionDetails || {};
          state.pageErrors.push(details.exception?.description || details.text || "uncaught exception");
          break;
        }
        case "Runtime.consoleAPICalled":
          if (msg.params.type === "error") {
            const text = (msg.params.args || []).map((a) => a.value ?? a.description ?? "").join(" ").trim();
            state.consoleErrors.push(text || "console.error");
          }
          break;
      }
    });

    await cdp.send("Page.enable", {}, sessionId);
    await cdp.send("Runtime.enable", {}, sessionId);
    await cdp.send("Network.enable", {}, sessionId);
    await cdp.send("Fetch.enable", { patterns: [{ urlPattern: "*", requestStage: "Request" }] }, sessionId);

    const nav = await cdp.send("Page.navigate", { url: baseURL + "/" }, sessionId);
    if (nav.errorText) throw new Error(`navigate failed: ${nav.errorText}`);

    const buildLabel = `build ${version}`;
    const readyExpression = `(() => {
      const app = document.getElementById("app");
      if (!app) return { ready: false, reason: "missing #app" };
      const header = app.querySelector("header.top");
      const nav = header ? Array.from(header.querySelectorAll("nav.tabs a")).map((a) => a.textContent.trim().split(/\\s+/)[0]) : [];
      const main = app.querySelector("main");
      const mainText = main ? main.textContent.replace(/\\s+/g, " ").trim() : "";
      const footer = app.querySelector("footer.foot");
      const footerText = footer ? footer.textContent.replace(/\\s+/g, " ").trim() : "";
      const ready = Boolean(header) && nav.length === 6 && mainText.toLowerCase().includes("choose a dataset revision") && footerText.includes("LIVE") && footerText.includes(${JSON.stringify(buildLabel)}) && document.fonts.status === "loaded";
      return { ready, nav, mainText: mainText.slice(0, 200), footerText: footerText.slice(0, 240), fontsStatus: document.fonts.status, href: location.href };
    })()`;

    const dom = await waitFor(
      async () => {
        const value = await evaluate(cdp, sessionId, readyExpression);
        return { ready: Boolean(value && value.ready), value };
      },
      deadline,
      "dashboard DOM mount and local API render",
    );

    const expectedTabs = ["Investigate", "Flow", "DAG", "Attention", "Jobs", "Fleet"];
    for (const tab of expectedTabs) {
      if (!dom.nav.includes(tab)) throw new Error(`dashboard nav missing tab ${tab}: ${JSON.stringify(dom.nav)}`);
    }

    const fontExpression = `(async () => {
      const faces = Array.from(document.fonts);
      const loaded = await Promise.all(faces.map((f) => f.load().then(() => ({
        family: f.family, weight: f.weight, status: f.status, loaded: f.status === "loaded",
      })).catch((e) => ({ family: f.family, weight: f.weight, status: f.status, loaded: false, error: String(e) }))));
      await document.fonts.ready;
      return { status: document.fonts.status, faces: loaded };
    })()`;
    const fontState = await evaluate(cdp, sessionId, fontExpression, { awaitPromise: true });
    if (!fontState || fontState.status !== "loaded") {
      throw new Error(`document.fonts.status = ${JSON.stringify(fontState && fontState.status)}, want loaded`);
    }
    if (!fontState.faces || fontState.faces.length === 0) {
      throw new Error("document.fonts has no @font-face entries");
    }
    const unloaded = fontState.faces.filter((f) => f.status !== "loaded" || !f.loaded);
    if (unloaded.length) {
      throw new Error(`local webfonts failed to load: ${JSON.stringify(unloaded)}`);
    }
    if (!fontState.faces.some((f) => /Share Tech Mono/i.test(f.family))) {
      throw new Error(`Share Tech Mono face missing from document.fonts: ${JSON.stringify(fontState.faces.map((f) => f.family))}`);
    }

    // Prove the interception is active: an explicit external probe must reject
    // and surface in the blocked list, while the dashboard itself never
    // attempted one.
    const probeURL = `https://offline-probe.invalid/sandman-dashboard-smoke-${process.pid}`;
    const probeOutcome = await evaluate(
      cdp,
      sessionId,
      `fetch(${JSON.stringify(probeURL)}, { cache: "no-store" }).then(() => "resolved", () => "rejected")`,
      { awaitPromise: true },
    );
    if (probeOutcome !== "rejected") throw new Error("external network probe was not blocked");
    await waitFor(
      async () => ({ ready: state.blocked.some((b) => b.url === probeURL), value: true }),
      Math.min(deadline, Date.now() + 2000),
      "external probe interception record",
      50,
    );

    // Real-browser navigation over a deterministic local process-daemon
    // fixture: Flow -> pipeline -> job -> dataset Browse/Preview/Compare.
    const flowResult = await runStep("dashboard flow", () => exerciseDashboardFlow(cdp, sessionId, deadline, port, baseURL));
    const compareResult = await runStep("revision comparison", () =>
      exerciseRevisionComparisonFlow(cdp, sessionId, deadline, baseURL, flowResult.fixture, state),
    );
    const recoveryResult = await runStep("failed-job recovery", () =>
      exerciseRecoveryFlow(cdp, sessionId, deadline, port, baseURL),
    );
    const routeResult = await runStep("hash route coverage", () =>
      exerciseRouteFlow(cdp, sessionId, deadline, port, baseURL, {
        ...flowResult.fixture,
        recoveryJobId: recoveryResult.fixture.job.id,
      }),
    );
    const promotionResult = await runStep("promotion confirmation", () =>
      exercisePromotionFlow(cdp, sessionId, deadline, port, baseURL, flowResult.fixture),
    );
    const keyboardResult = await runStep("keyboard navigation and accessibility", () =>
      exerciseKeyboardNavigationAndAccessibility(cdp, sessionId, deadline, baseURL),
    );
    const qualityFailureResult = await runStep("failed-quality investigation presentation", () =>
      exerciseQualityFailureFlow(cdp, sessionId, deadline, port, baseURL, flowResult.fixture),
    );
    const historicalFocusResult = await runStep("historical producer focus after job deletion", () =>
      exerciseHistoricalProducerFocusFlow(cdp, sessionId, deadline, port, baseURL, flowResult.fixture),
    );
    const a11yChecks = [
      ...flowResult.a11y,
      ...compareResult.a11y,
      ...recoveryResult.a11y,
      ...routeResult.a11y,
      ...promotionResult.a11y,
      ...keyboardResult.a11y,
      ...qualityFailureResult.a11y,
      ...historicalFocusResult.a11y,
    ];

    const unexpectedBlocked = state.blocked.filter((b) => b.url !== probeURL);
    if (unexpectedBlocked.length) {
      throw new Error(`dashboard attempted external requests: ${JSON.stringify(unexpectedBlocked)}`);
    }

    const responses = Array.from(state.responses.values());
    const localResponses = responses.filter((r) => isLocalDashboardURL(r.url, port));
    const externalResponses = responses.filter((r) => /^https?:/i.test(r.url) && !isLocalDashboardURL(r.url, port));
    if (externalResponses.length) {
      throw new Error(`external responses observed: ${JSON.stringify(externalResponses)}`);
    }
    const localFailures = state.failedLoads.filter((f) => isLocalDashboardURL(f.url, port));
    if (localFailures.length) {
      throw new Error(`local asset requests failed: ${JSON.stringify(localFailures)}`);
    }
    const insecureLocal = localResponses.filter((r) => r.status >= 400);
    if (insecureLocal.length) {
      throw new Error(`local requests returned errors: ${JSON.stringify(insecureLocal)}`);
    }

    const findResponse = (predicate, label) => {
      const match = localResponses.find(predicate);
      if (!match) throw new Error(`missing expected local response: ${label}`);
      return match;
    };
    findResponse((r) => r.url === baseURL + "/" && r.status === 200 && /text\/html/i.test(r.mimeType), "GET / (text/html)");
    findResponse((r) => pathnameOf(r.url) === "/ui/app.js" && r.status === 200 && /javascript/i.test(r.mimeType), "GET /ui/app.js");
    findResponse(
      (r) => pathnameOf(r.url) === "/ui/vendor/vue/vue.esm-browser.prod.js" && r.status === 200 && /javascript/i.test(r.mimeType),
      "GET /ui/vendor/vue/vue.esm-browser.prod.js",
    );
    findResponse(
      (r) => pathnameOf(r.url) === "/ui/vendor/fonts/fonts.css" && r.status === 200 && /text\/css/i.test(r.mimeType),
      "GET /ui/vendor/fonts/fonts.css",
    );
    findResponse(
      (r) => pathnameOf(r.url) === "/api/v1/version" && r.status === 200 && /application\/json/i.test(r.mimeType),
      "GET /api/v1/version",
    );
    const fontResponses = localResponses.filter(
      (r) => pathnameOf(r.url).endsWith(".woff2") && r.status === 200 && /font\/woff2/i.test(r.mimeType),
    );
    if (fontResponses.length === 0) throw new Error("no local woff2 webfont response observed");

    if (state.pageErrors.length) throw new Error(`page exceptions: ${JSON.stringify(state.pageErrors)}`);
    if (state.consoleErrors.length) throw new Error(`console errors: ${JSON.stringify(state.consoleErrors)}`);

    const naturalRequests = Array.from(state.requests.values()).filter((u) => /^https?:/i.test(u) && u !== probeURL);
    const externalAttempts = naturalRequests.filter((u) => !isLocalDashboardURL(u, port));
    if (externalAttempts.length) throw new Error(`external page requests observed: ${JSON.stringify(externalAttempts)}`);

    const elapsed = Date.now() - started;
    console.log(`browser-smoke: daemon ${version} ready at ${baseURL} (${browserVersion.product})`);
    console.log(
      `browser-smoke: PASS offline dashboard initialized: ${fontState.faces.length} webfont faces loaded, ` +
        `${fontResponses.length} woff2 responses, ${localResponses.length} local responses, 0 external attempts, probe blocked (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS pipeline/dataset flow: pipeline ${flowResult.fixture.pipeline.name} -> ` +
        `job ${flowResult.fixture.headJob.id} -> dataset ${BROWSER_FIXTURE.datasetRepo}@${BROWSER_FIXTURE.datasetRef} ` +
        `(${flowResult.fixture.datasetHead}) Browse/Preview ${BROWSER_FIXTURE.outputFile} -> Compare ` +
        `${flowResult.compare.cards.length} cards (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS revision comparison: explicit ${compareResult.base} -> ${compareResult.head} ` +
        `(${compareResult.hash}) rendered review + changed files (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS failed-job recovery: job ${recoveryResult.fixture.job.id} ` +
        `category ${recoveryResult.fixture.recovery.failure.category} -> ` +
        `${recoveryResult.fixture.recovery.suggestedActions.length} advisory action(s), read-only (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS hash routes: ${routeResult.routes.join(", ")} rendered locally (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS promotion confirmation: plan ${promotionResult.plan.planHash.slice(0, 12)}… ` +
        `to ${promotionResult.destination} canceled then confirmed -> record ${promotionResult.record.id} ` +
        `(${promotionResult.record.status}) (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS keyboard/accessibility: ${keyboardResult.tabStops} bounded tab stop(s), ` +
        `tabs ${keyboardResult.tabs.join(" -> ")}, ${a11yChecks.length} accessible view checks ` +
        `(${a11yChecks.reduce((n, c) => n + c.controls, 0)} controls, ${a11yChecks.reduce((n, c) => n + c.tables, 0)} tables) (${elapsed} ms)`,
    );
    console.log(
      `browser-smoke: PASS failed-quality investigation presentation: execution ${qualityFailureResult.view.executionStatus}, ` +
        `evidence ${qualityFailureResult.view.evidenceStatus}, next ${qualityFailureResult.view.nextHref}, ` +
        `incident summary with pinned link (${elapsed} ms)`,
    );
  } catch (err) {
    console.error(`browser-smoke: ${err instanceof SmokeEnvironmentError ? "" : "FAIL "}${err.message}`);
    if (!(err instanceof SmokeEnvironmentError)) {
      if (daemonLog) console.error(`--- daemon stderr ---\n${tail(daemonLog)}`);
      if (chromeLog) console.error(`--- chrome stderr ---\n${tail(chromeLog)}`);
    }
    process.exitCode = err instanceof SmokeEnvironmentError ? 2 : 1;
  } finally {
    if (cdp) {
      try {
        await Promise.race([cdp.send("Browser.close"), sleep(1000)]);
      } catch {}
      cdp.failAll(new Error("smoke complete"));
    }
    await stopChild(chrome, "SIGTERM");
    await stopChild(daemon, "SIGTERM");
    if (opts.keep) {
      console.error(`browser-smoke: kept temp directory ${tempRoot}`);
    } else {
      try {
        rmSync(tempRoot, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
      } catch (err) {
        console.error(`browser-smoke: cleanup warning: ${err.message}`);
      }
    }
  }
}

async function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    console.error(`browser-smoke: ${err.message}`);
    console.error(usage());
    process.exit(2);
  }
  try {
    await runSmoke(opts);
  } catch (err) {
    if (err instanceof SmokeEnvironmentError) {
      console.error(`browser-smoke: ${err.message}`);
      process.exit(2);
    }
    console.error(`browser-smoke: ${err.stack || err.message}`);
    process.exit(1);
  }
  if (process.exitCode) process.exit(process.exitCode);
}

const invokedDirectly = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (invokedDirectly) main();
