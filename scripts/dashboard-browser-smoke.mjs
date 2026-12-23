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
// Preview, and Compare-tab rendering in the browser.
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
external requests, verifies the embedded dashboard initializes with local Vue
and font assets, then navigates a seeded pipeline and dataset revision through
Flow, pipeline/job detail, Browse, Preview, and the Compare tab.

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
};

function httpRequest(port, method, requestPath, body = null, contentType = "", timeoutMs = 5000) {
  const payload = body === null ? null : Buffer.isBuffer(body) ? body : Buffer.from(String(body), "utf8");
  return new Promise((resolve, reject) => {
    const headers = { accept: "application/json" };
    if (payload !== null) {
      headers["content-type"] = contentType || "application/octet-stream";
      headers["content-length"] = String(payload.length);
    }
    const req = http.request(
      { host: "127.0.0.1", port, path: requestPath, method, headers, timeout: timeoutMs },
      (res) => {
        let raw = "";
        res.setEncoding("utf8");
        res.on("data", (d) => (raw += d));
        res.on("end", () => resolve({ status: res.statusCode, body: raw }));
      },
    );
    req.on("timeout", () => req.destroy(new Error(`${method} ${requestPath} timed out after ${timeoutMs} ms`)));
    req.on("error", reject);
    if (payload !== null) req.write(payload);
    req.end();
  });
}

async function seedJSON(port, method, requestPath, body, timeoutMs = 5000) {
  const payload = body === undefined ? null : JSON.stringify(body);
  const res = await httpRequest(port, method, requestPath, payload, payload === null ? "" : "application/json", timeoutMs);
  if (res.status < 200 || res.status >= 300) {
    throw new Error(`${method} ${requestPath} -> HTTP ${res.status}: ${tail(res.body, 1000)}`);
  }
  if (!res.body.trim()) return null;
  try {
    return JSON.parse(res.body);
  } catch (err) {
    throw new Error(`${method} ${requestPath}: invalid JSON response: ${err.message}`);
  }
}

async function seedFile(port, commitId, filePath, content) {
  const requestPath = `/api/v1/commits/${encodeURIComponent(commitId)}/files/${encodeURIComponent(filePath)}`;
  const res = await httpRequest(port, "PUT", requestPath, content, "text/plain; charset=utf-8");
  if (res.status < 200 || res.status >= 300) {
    throw new Error(`PUT ${requestPath} -> HTTP ${res.status}: ${tail(res.body, 1000)}`);
  }
}

async function waitForFixtureJobs(port, deadline, expected, label) {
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

async function seedDashboardFixture(port, deadline) {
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

function browserShortHash(value) {
  const s = String(value || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s;
}

function browserShortID(value) {
  const s = String(value || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s;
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

function assertIncludes(actual, needle, label) {
  if (!String(actual).toLowerCase().includes(String(needle).toLowerCase())) {
    throw new Error(`${label}: expected text to include ${JSON.stringify(needle)}, got ${JSON.stringify(String(actual).slice(0, 600))}`);
  }
}

async function clickSelector(cdp, sessionId, selector, label) {
  const clicked = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return false;
      el.click();
      return true;
    })()`,
  );
  if (!clicked) throw new Error(`${label}: missing click target ${selector}`);
}

// exerciseDashboardFlow seeds a deterministic local fixture through the real
// daemon API, then walks the browser through pipeline navigation and dataset
// revision inspection: Flow -> pipeline detail -> job detail -> pipeline
// dataset link -> Browse -> Preview -> Compare tab. It asserts the rendered
// DOM against the daemon's own overview/compare documents so data rendering
// (not just mounting) is verified.
async function exerciseDashboardFlow(cdp, sessionId, deadline, port, baseURL) {
  const f = BROWSER_FIXTURE;
  const fixture = await seedDashboardFixture(port, deadline);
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

  await clickSelector(cdp, sessionId, '[role="tab"][data-eu-value="compare"]', "dataset Compare tab");

  const expectedSections = [
    "revision review",
    "changes",
    "provenance / inputs",
    "pipeline identity",
    "schema",
    "quality",
    "cost",
    "promotion eligibility",
    "downstream impact",
  ];
  const compare = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const cards = Array.from(document.querySelectorAll("main .eu-card")).map((el) => {
            const head = el.querySelector(".eu-card__title");
            const stats = Array.from(el.querySelectorAll(".eu-stat")).map((s) => ({
              label: (s.querySelector(".eu-stat__label")?.innerText || "").replace(/\\s+/g, " ").trim().replace(/\\s+·.*$/, "").toLowerCase(),
              value: (s.querySelector(".eu-stat__num")?.innerText || "").replace(/\\s+/g, " ").trim(),
            }));
            return {
              title: head ? head.innerText.replace(/\\s+/g, " ").trim().toLowerCase() : "",
              text: (el.innerText || "").replace(/\\s+/g, " ").trim(),
              stats,
            };
          });
          const titles = cards.map((c) => c.title);
          const want = ${JSON.stringify(expectedSections)};
          const start = titles.indexOf(want[0]);
          const found = start >= 0 ? titles.slice(start, start + want.length) : [];
          const changedCard = cards.find((c) => c.title === "changed files");
          const ready = location.hash === ${JSON.stringify(datasetCompareHref)} &&
            start >= 0 &&
            JSON.stringify(found) === JSON.stringify(want);
          return {
            ready,
            hash: location.hash,
            titles,
            changedFiles: changedCard ? changedCard.text.slice(0, 500) : "",
            cards: start >= 0 ? cards.slice(start, start + want.length).map((c) => ({ title: c.title, text: c.text.slice(0, 900), stats: c.stats })) : [],
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "dataset Compare tab unified review",
  );

  const cardsByTitle = new Map(compare.cards.map((c) => [c.title, c]));
  for (const title of expectedSections) {
    if (!cardsByTitle.has(title)) throw new Error(`Compare tab missing card ${JSON.stringify(title)}: ${JSON.stringify(compare.titles)}`);
  }
  const compareDoc = fixture.compare;
  const sectionTitles = {
    whatChanged: "changes",
    inputs: "provenance / inputs",
    pipeline: "pipeline identity",
    schema: "schema",
    quality: "quality",
    cost: "cost",
    promotion: "promotion eligibility",
    downstream: "downstream impact",
  };
  for (const [key, title] of Object.entries(sectionTitles)) {
    const status = compareDoc.answers && compareDoc.answers[key] && compareDoc.answers[key].status;
    if (!status) throw new Error(`fixture comparison answer ${key} has no status`);
    assertIncludes(cardsByTitle.get(title).text, status, `Compare ${key} status`);
  }

  const review = cardsByTitle.get("revision review");
  assertIncludes(review.text, `${compareDoc.base.repo}@${compareDoc.base.ref}`, "Compare review base");
  assertIncludes(review.text, `${compareDoc.head.repo}@${compareDoc.head.ref}`, "Compare review head");
  assertIncludes(review.text, browserShortHash(compareDoc.base.commit), "Compare review base commit");
  assertIncludes(review.text, browserShortHash(compareDoc.head.commit), "Compare review head commit");
  assertIncludes(review.text, `source ${compareDoc.baseSource}`, "Compare review base source");
  if (compareDoc.assessment && compareDoc.assessment.head && compareDoc.assessment.head.classification) {
    assertIncludes(review.text, compareDoc.assessment.head.classification, "Compare review head assessment");
  }
  const destination = compareDoc.answers.promotion && compareDoc.answers.promotion.destination;
  if (destination && destination.ref) assertIncludes(review.text, destination.ref, "Compare review destination");
  else assertIncludes(review.text, "no destination plan", "Compare review destination");

  const summary = compareDoc.answers.whatChanged.summary;
  const changes = cardsByTitle.get("changes");
  const statByLabel = new Map((changes.stats || []).map((s) => [s.label, s.value]));
  for (const [label, value] of Object.entries({
    added: summary.added,
    modified: summary.modified,
    deleted: summary.deleted,
    "total changes": summary.totalChanges,
    unchanged: summary.unchanged,
  })) {
    if (statByLabel.get(label) !== String(value)) {
      throw new Error(`Compare changes card stat ${JSON.stringify(label)} = ${JSON.stringify(statByLabel.get(label))}, want ${JSON.stringify(String(value))} (stats=${JSON.stringify(changes.stats)})`);
    }
  }
  assertIncludes(
    changes.text,
    `bytes: added ${summary.addedBytes} B · modified ${summary.modifiedOldBytes} → ${summary.modifiedNewBytes} B · deleted ${summary.deletedBytes} B`,
    "Compare changes bytes summary",
  );

  const inputs = cardsByTitle.get("provenance / inputs");
  const inputsAnswer = compareDoc.answers.inputs || {};
  for (const side of ["base", "head"]) {
    const producers = inputsAnswer[side] && Array.isArray(inputsAnswer[side].producers) ? inputsAnswer[side].producers : [];
    for (const producer of producers) {
      if (producer.jobId) assertIncludes(inputs.text, producer.jobId, `Compare inputs ${side} producer job`);
    }
  }
  const pipelineCard = cardsByTitle.get("pipeline identity");
  const pipelineChanges = compareDoc.answers.pipeline && compareDoc.answers.pipeline.changes;
  if (Array.isArray(pipelineChanges)) {
    for (const change of pipelineChanges) {
      if (change.pipeline) assertIncludes(pipelineCard.text, change.pipeline, "Compare pipeline card pipeline");
    }
  }
  const promotionCard = cardsByTitle.get("promotion eligibility");
  const promotionAnswer = compareDoc.answers.promotion || {};
  if (promotionAnswer.headClassification) {
    assertIncludes(promotionCard.text, `classification ${promotionAnswer.headClassification}`, "Compare promotion classification");
  }
  if (promotionAnswer.headProductionEligible !== undefined) {
    assertIncludes(promotionCard.text, `production eligible ${Boolean(promotionAnswer.headProductionEligible)}`, "Compare promotion eligibility");
  }
  if (!compare.changedFiles) throw new Error("Compare tab missing changed files card");
  assertIncludes(compare.changedFiles, f.outputFile, "Compare changed files path");
  assertIncludes(compare.changedFiles, "modified", "Compare changed files status");

  return { fixture, flow, pipelineDetail, jobDetail, browse, preview, compare };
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

    // Real-browser navigation over a deterministic local process-daemon
    // fixture: Flow -> pipeline -> job -> dataset Browse/Preview/Compare.
    const flowResult = await exerciseDashboardFlow(cdp, sessionId, deadline, port, baseURL);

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
