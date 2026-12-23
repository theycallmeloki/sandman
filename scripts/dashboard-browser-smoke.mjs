#!/usr/bin/env node
// Bounded offline browser smoke for the embedded dashboard.
//
// Dependency-free harness: builds/uses a sandman binary, starts a loopback
// daemon with isolated state, drives headless Chrome/Chromium over the
// DevTools protocol pipe (--remote-debugging-pipe), and blocks every
// non-dashboard request through CDP Fetch interception plus host-resolver
// rules. It then asserts the Vue app mounts, renders the Flow view from the
// local API, and loads the vendored Vue module and local webfonts with no
// external network traffic.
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

import { spawn, execFileSync } from "node:child_process";
import { accessSync, constants, mkdtempSync, rmSync, statSync } from "node:fs";
import http from "node:http";
import net from "node:net";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

export class SmokeEnvironmentError extends Error {}

// isLocalDashboardURL accepts only the exact loopback origin the smoke daemon
// serves on. Everything else (external hosts, other local ports, https,
// non-http schemes) is an external request and must be blocked.
export function isLocalDashboardURL(raw, port) {
  let u;
  try {
    u = new URL(raw);
  } catch {
    return false;
  }
  if (u.protocol !== "http:") return false;
  if (u.hostname !== "127.0.0.1") return false;
  if (Number(u.port) !== Number(port)) return false;
  return true;
}

// parseCDPBuffer decodes NUL-delimited JSON messages from a Chrome DevTools
// pipe, preserving any incomplete trailing message for the next chunk.
export function parseCDPBuffer(buffer, chunk) {
  const combined = buffer && buffer.length ? Buffer.concat([buffer, chunk]) : chunk;
  const messages = [];
  let start = 0;
  for (;;) {
    const end = combined.indexOf(0, start);
    if (end < 0) break;
    const raw = combined.subarray(start, end).toString("utf8");
    start = end + 1;
    if (raw.trim()) messages.push(JSON.parse(raw));
  }
  return { messages, rest: combined.subarray(start) };
}

function usage() {
  return `Usage: node scripts/dashboard-browser-smoke.mjs [flags]

Starts an isolated loopback daemon and headless Chrome/Chromium, blocks all
external requests, and verifies the embedded dashboard initializes with local
Vue and font assets.

Flags:
  --bin PATH        daemon binary (default $SANDMAN_BIN, else temporary go build)
  --chrome PATH     Chrome/Chromium binary (default $CHROME_BIN, else PATH search)
  --timeout-ms N    overall smoke deadline in milliseconds (default 45000)
  --keep            keep the temporary state/profile directory for diagnosis
  -h, --help        print this help

Prerequisites: Go (when building the binary), Node 18+, and Chrome/Chromium.`;
}

function parseArgs(argv) {
  const opts = { bin: process.env.SANDMAN_BIN || "", chrome: process.env.CHROME_BIN || "", timeoutMs: 45000, keep: false };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    switch (arg) {
      case "-h":
      case "--help":
        process.stdout.write(usage() + "\n");
        process.exit(0);
      case "--bin":
        opts.bin = String(argv[++i] || "");
        break;
      case "--chrome":
        opts.chrome = String(argv[++i] || "");
        break;
      case "--timeout-ms": {
        const n = Number(argv[++i]);
        if (!Number.isFinite(n) || n <= 0) throw new SmokeEnvironmentError("--timeout-ms requires a positive number");
        opts.timeoutMs = Math.floor(n);
        break;
      }
      case "--keep":
        opts.keep = true;
        break;
      default:
        throw new SmokeEnvironmentError(`unknown argument: ${arg}`);
    }
  }
  return opts;
}

function isExecutable(p) {
  try {
    if (!statSync(p).isFile()) return false;
    accessSync(p, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function findChrome(explicit) {
  const requested = explicit || process.env.CHROME_BIN || "";
  if (requested) return isExecutable(requested) ? requested : "";
  const names = ["google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome"];
  const candidates = [];
  for (const dir of (process.env.PATH || "").split(path.delimiter)) {
    if (!dir) continue;
    for (const name of names) candidates.push(path.join(dir, name));
  }
  candidates.push(
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
    "/Applications/Chromium.app/Contents/MacOS/Chromium",
  );
  for (const c of candidates) {
    if (c && isExecutable(c)) return c;
  }
  return "";
}

function resolveDaemonBinary(opts, tempRoot) {
  if (opts.bin) {
    if (!isExecutable(opts.bin)) throw new SmokeEnvironmentError(`daemon binary is not executable: ${opts.bin}`);
    return opts.bin;
  }
  const built = path.join(tempRoot, "sandman");
  try {
    execFileSync(process.env.GO || "go", ["build", "-trimpath", "-o", built, "."], {
      cwd: REPO_ROOT,
      env: { ...process.env, CGO_ENABLED: "0" },
      stdio: ["ignore", "pipe", "pipe"],
    });
  } catch (err) {
    const detail = err && err.stderr ? String(err.stderr).trim() : err.message;
    throw new SmokeEnvironmentError(`go build failed (set SANDMAN_BIN to reuse a binary): ${detail}`);
  }
  return built;
}

function cleanDaemonEnv() {
  const env = { ...process.env };
  for (const key of [
    "SANDMAN_ADDR",
    "SANDMAN_AUTH_MODE",
    "SANDMAN_AUTH_USER",
    "SANDMAN_AUTH_PASSWORD",
    "SANDMAN_AUTH_PASSWORD_FILE",
    "SANDMAN_WORKER_TOKEN",
  ]) {
    delete env[key];
  }
  return env;
}

function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const port = srv.address().port;
      srv.close(() => resolve(port));
    });
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function httpGetJSON(port, requestPath, timeoutMs = 1000) {
  return new Promise((resolve, reject) => {
    const req = http.get(
      { host: "127.0.0.1", port, path: requestPath, timeout: timeoutMs, headers: { accept: "application/json" } },
      (res) => {
        let body = "";
        res.setEncoding("utf8");
        res.on("data", (d) => (body += d));
        res.on("end", () => resolve({ status: res.statusCode, body }));
      },
    );
    req.on("timeout", () => req.destroy(new Error("request timeout")));
    req.on("error", reject);
  });
}

function tail(text, limit = 6000) {
  if (!text) return "";
  return text.length > limit ? "…" + text.slice(-limit) : text;
}

class CDP {
  constructor(child, timeoutMs, onChange) {
    this.child = child;
    this.timeoutMs = timeoutMs;
    this.nextId = 1;
    this.pending = new Map();
    this.handlers = new Set();
    this.buffer = Buffer.alloc(0);
    this.closed = false;
    this.onChange = onChange;
    child.stdio[4].on("data", (chunk) => {
      let parsed;
      try {
        parsed = parseCDPBuffer(this.buffer, chunk);
      } catch (err) {
        this.failAll(new Error(`invalid DevTools message: ${err.message}`));
        return;
      }
      this.buffer = parsed.rest;
      for (const msg of parsed.messages) this.dispatch(msg);
    });
    child.stdio[4].on("error", (err) => this.failAll(err));
    child.stdio[3].on("error", (err) => this.failAll(err));
    child.on("exit", (code, signal) => this.failAll(new Error(`Chrome exited (code=${code}, signal=${signal})`)));
  }

  on(handler) {
    this.handlers.add(handler);
    return () => this.handlers.delete(handler);
  }

  dispatch(msg) {
    if (msg.id !== undefined) {
      const pending = this.pending.get(msg.id);
      if (!pending) return;
      this.pending.delete(msg.id);
      clearTimeout(pending.timer);
      if (msg.error) pending.reject(new Error(`${pending.method}: ${msg.error.message || JSON.stringify(msg.error)}`));
      else pending.resolve(msg.result || {});
      return;
    }
    for (const h of this.handlers) h(msg);
    if (this.onChange) this.onChange(msg);
  }

  send(method, params, sessionId) {
    if (this.closed) return Promise.reject(new Error(`DevTools connection closed before ${method}`));
    const id = this.nextId++;
    const payload = { id, method };
    if (params && Object.keys(params).length) payload.params = params;
    if (sessionId) payload.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`${method} timed out after ${this.timeoutMs} ms`));
      }, this.timeoutMs);
      timer.unref?.();
      this.pending.set(id, { resolve, reject, timer, method });
      try {
        this.child.stdio[3].write(JSON.stringify(payload) + "\0");
      } catch (err) {
        this.pending.delete(id);
        clearTimeout(timer);
        reject(err);
      }
    });
  }

  failAll(err) {
    if (this.closed) return;
    this.closed = true;
    for (const pending of this.pending.values()) {
      clearTimeout(pending.timer);
      pending.reject(err);
    }
    this.pending.clear();
  }
}

async function evaluate(cdp, sessionId, expression, { awaitPromise = false } = {}) {
  const res = await cdp.send(
    "Runtime.evaluate",
    { expression, awaitPromise, returnByValue: true },
    sessionId,
  );
  if (res.exceptionDetails) {
    const detail = res.exceptionDetails.exception?.description || res.exceptionDetails.text || "evaluation failed";
    throw new Error(`page evaluation failed: ${detail}`);
  }
  return res.result ? res.result.value : undefined;
}

async function waitFor(predicate, deadline, label, intervalMs = 100) {
  let last;
  while (Date.now() < deadline) {
    try {
      last = await predicate();
      if (last && last.ready) return last.value !== undefined ? last.value : last;
    } catch (err) {
      last = { ready: false, error: err.message };
    }
    await sleep(intervalMs);
  }
  throw new Error(`timed out waiting for ${label}${last ? ` (last: ${JSON.stringify(last).slice(0, 500)})` : ""}`);
}

async function stopChild(child, signal = "SIGTERM") {
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  await new Promise((resolve) => {
    const timer = setTimeout(() => {
      try {
        child.kill("SIGKILL");
      } catch {}
      resolve();
    }, 5000);
    timer.unref?.();
    child.once("exit", () => {
      clearTimeout(timer);
      resolve();
    });
    try {
      child.kill(signal);
    } catch {
      clearTimeout(timer);
      resolve();
    }
  });
}

function pathnameOf(raw) {
  try {
    return new URL(raw).pathname;
  } catch {
    return "";
  }
}

async function runSmoke(opts) {
  const started = Date.now();
  const deadline = started + opts.timeoutMs;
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
    const port = await freePort();
    const baseURL = `http://127.0.0.1:${port}`;

    daemon = spawn(
      daemonBin,
      ["daemon", "-port", String(port), "-bind", "127.0.0.1", "-name", "dashboard-browser-smoke", "-state", stateDir, "-runner", "process", "-no-mdns"],
      { env: cleanDaemonEnv(), stdio: ["ignore", "ignore", "pipe"] },
    );
    daemon.stderr.setEncoding("utf8");
    daemon.stderr.on("data", (d) => (daemonLog = tail(daemonLog + d, 12000)));
    daemon.on("error", (err) => (daemonLog = tail(daemonLog + `\ndaemon spawn error: ${err.message}`, 12000)));

    let version = "";
    await waitFor(
      async () => {
        if (daemon.exitCode !== null || daemon.signalCode !== null) {
          throw new Error(`daemon exited early (code=${daemon.exitCode}, signal=${daemon.signalCode}): ${tail(daemonLog, 2000)}`);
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

    chrome = spawn(chromeBin, chromeArgs, { stdio: ["ignore", "ignore", "pipe", "pipe", "pipe"], env: cleanDaemonEnv() });
    chrome.stderr.setEncoding("utf8");
    chrome.stderr.on("data", (d) => (chromeLog = tail(chromeLog + d, 8000)));
    cdp = new CDP(chrome, Math.min(opts.timeoutMs, 15000));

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
      const ready = Boolean(header) && nav.length === 5 && mainText.includes("no pipelines yet") && footerText.includes("LIVE") && footerText.includes(${JSON.stringify(buildLabel)}) && document.fonts.status === "loaded";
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

    const expectedTabs = ["Flow", "DAG", "Attention", "Jobs", "Fleet"];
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
      rmSync(tempRoot, { recursive: true, force: true });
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
