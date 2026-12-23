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
Flow, pipeline/job detail, Browse, Preview, and the Compare tab. It also drives
a failed-job recovery view, explicit revision comparison, promotion
confirmation/apply, and bounded keyboard and accessibility checks.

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

async function waitForFailedFixtureJob(port, deadline, label) {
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

async function seedRecoveryFixture(port, deadline) {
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

async function seedPromotionFixture(port, fixture) {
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

async function runStep(name, fn) {
  try {
    return await fn();
  } catch (err) {
    const message = err && err.message ? err.message : String(err);
    const wrapped = new Error(`[${name}] ${message}`);
    wrapped.cause = err;
    throw wrapped;
  }
}

async function fillInput(cdp, sessionId, selector, value, label) {
  const focused = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      if (!el) return { ok: false, reason: "missing" };
      el.focus();
      if (typeof el.select === "function") el.select();
      else if (typeof el.setSelectionRange === "function") el.setSelectionRange(0, String(el.value || "").length);
      return { ok: document.activeElement === el, tag: el.tagName, value: el.value };
    })()`,
  );
  if (!focused || !focused.ok) {
    throw new Error(`${label}: could not focus input ${selector}: ${JSON.stringify(focused)}`);
  }
  await cdp.send("Input.insertText", { text: String(value) }, sessionId);
  await sleep(20);
  const current = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const el = document.querySelector(${JSON.stringify(selector)});
      return el ? { value: el.value, active: document.activeElement === el } : null;
    })()`,
  );
  if (!current || current.value !== String(value)) {
    throw new Error(
      `${label}: input ${selector} value = ${JSON.stringify(current && current.value)}, want ${JSON.stringify(String(value))}`,
    );
  }
}

async function clickButtonText(cdp, sessionId, text, label, scopeSelector = "main") {
  const clicked = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const norm = (s) => String(s || "").replace(/\\s+/g, " ").trim();
      const scope = document.querySelector(${JSON.stringify(scopeSelector)}) || document;
      const buttons = Array.from(scope.querySelectorAll("button"));
      const el = buttons.find((b) => norm(b.textContent) === ${JSON.stringify(text)});
      if (!el) return { ok: false, reason: "missing", buttons: buttons.map((b) => norm(b.textContent)).slice(0, 20) };
      if (el.disabled) return { ok: false, reason: "disabled", text: norm(el.textContent) };
      el.click();
      return { ok: true, text: norm(el.textContent) };
    })()`,
  );
  if (!clicked || !clicked.ok) {
    throw new Error(`${label}: could not click button ${JSON.stringify(text)}: ${JSON.stringify(clicked)}`);
  }
  return clicked;
}

const KEY_CODES = {
  Tab: { code: "Tab", vk: 9 },
  Enter: { code: "Enter", vk: 13 },
  Escape: { code: "Escape", vk: 27 },
  ArrowRight: { code: "ArrowRight", vk: 39 },
  ArrowLeft: { code: "ArrowLeft", vk: 37 },
  Home: { code: "Home", vk: 36 },
  End: { code: "End", vk: 35 },
  " ": { code: "Space", vk: 32 },
};

async function pressKey(cdp, sessionId, key) {
  const info = KEY_CODES[key];
  if (!info) throw new Error(`unsupported key ${JSON.stringify(key)}`);
  const params = {
    key,
    code: info.code,
    windowsVirtualKeyCode: info.vk,
    nativeVirtualKeyCode: info.vk,
  };
  await cdp.send("Input.dispatchKeyEvent", { type: "rawKeyDown", ...params }, sessionId);
  await cdp.send("Input.dispatchKeyEvent", { type: "keyUp", ...params }, sessionId);
}

const FOCUS_PROBE = `(() => {
  const el = document.activeElement;
  if (!el || el === document.body || el === document.documentElement) {
    return { tag: "BODY", text: "", href: "", name: "", tabindex: null, focused: false };
  }
  const norm = (s) => String(s || "").replace(/\\s+/g, " ").trim();
  const text = norm(el.innerText || el.textContent);
  const style = getComputedStyle(el);
  return {
    tag: el.tagName,
    text,
    href: el.getAttribute("href") || "",
    role: el.getAttribute("role") || "",
    euValue: el.dataset ? (el.dataset.euValue || "") : "",
    selected: el.getAttribute("aria-selected") || "",
    ariaLabel: el.getAttribute("aria-label") || "",
    tabindex: el.getAttribute("tabindex"),
    focused: true,
    outlineStyle: style.outlineStyle,
    outlineWidth: style.outlineWidth,
    boxShadow: style.boxShadow,
  };
})()`;

function hasVisibleFocusRing(focus) {
  if (!focus || !focus.focused) return false;
  const outline = !(focus.outlineStyle === "none" || parseFloat(focus.outlineWidth) === 0);
  const shadow = focus.boxShadow && focus.boxShadow !== "none";
  return Boolean(outline || shadow);
}

async function assertViewAccessibility(cdp, sessionId, label) {
  const result = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const issues = [];
      const add = (msg) => { if (issues.length < 40) issues.push(msg); };
      const norm = (s) => String(s || "").replace(/\\s+/g, " ").trim();
      const visible = (el) => {
        const r = el.getBoundingClientRect();
        if (r.width <= 0 || r.height <= 0) return false;
        const st = getComputedStyle(el);
        return st.display !== "none" && st.visibility !== "hidden";
      };
      const textOf = (el) => norm(el.innerText || el.textContent);
      const nameOf = (el) => {
        const aria = norm(el.getAttribute("aria-label"));
        if (aria) return aria;
        const labelledby = norm(el.getAttribute("aria-labelledby"));
        if (labelledby) {
          const t = labelledby.split(/\\s+/).map((id) => {
            const n = document.getElementById(id);
            return n ? textOf(n) : "";
          }).join(" ");
          if (norm(t)) return norm(t);
        }
        if (el.labels && el.labels.length) {
          const t = Array.from(el.labels).map((l) => textOf(l)).join(" ");
          if (norm(t)) return norm(t);
        }
        const title = norm(el.getAttribute("title"));
        if (title) return title;
        const alt = norm(el.getAttribute("alt"));
        if (alt) return alt;
        const txt = textOf(el);
        if (txt) return txt;
        return "";
      };

      if (!norm(document.documentElement.getAttribute("lang"))) add("html lang missing");
      if (!norm(document.title)) add("document title missing");
      const mains = document.querySelectorAll("main");
      if (mains.length !== 1) add("expected exactly 1 main landmark, got " + mains.length);
      const nav = document.querySelector("header.top nav.tabs");
      if (!nav) add("primary header nav missing");
      if (nav && nav.querySelectorAll("a").length === 0) add("primary header nav has no links");
      const h1s = document.querySelectorAll("h1");
      if (h1s.length !== 1) add("expected exactly 1 h1, got " + h1s.length);
      const main = mains[0];
      if (main && !main.querySelector("h1, h2, h3")) add("main has no heading");

      const ids = new Map();
      for (const el of document.querySelectorAll("[id]")) {
        if (!el.id) continue;
        if (ids.has(el.id)) add("duplicate id " + el.id);
        ids.set(el.id, true);
      }
      for (const el of document.querySelectorAll("[tabindex]")) {
        const ti = Number(el.getAttribute("tabindex"));
        if (Number.isFinite(ti) && ti > 0) add("positive tabindex on " + el.tagName + " (" + ti + ")");
      }

      let controls = 0;
      for (const el of document.querySelectorAll("button, a[href], input, select, textarea")) {
        if (!visible(el) || el.closest('[aria-hidden="true"]')) continue;
        controls++;
        if (!nameOf(el)) {
          const cls = el.className && typeof el.className === "string" ? "." + el.className.split(/\\s+/)[0] : "";
          add("control lacks accessible name: " + el.tagName.toLowerCase() + cls + (el.getAttribute("type") ? "[type=" + el.getAttribute("type") + "]" : ""));
        }
      }

      let images = 0;
      for (const img of document.querySelectorAll("img")) {
        images++;
        if (!img.hasAttribute("alt")) add("image lacks alt attribute: " + (img.getAttribute("src") || "(no src)"));
      }

      let tables = 0;
      for (const table of document.querySelectorAll("table")) {
        tables++;
        const caption = norm(table.querySelector("caption") ? textOf(table.querySelector("caption")) : "");
        const tableName = norm(table.getAttribute("aria-label")) || norm(table.getAttribute("aria-labelledby")) || caption;
        const headers = Array.from(table.querySelectorAll("th"));
        const scoped = headers.length > 0 && headers.every((th) => (th.getAttribute("scope") || "") !== "");
        if (!tableName && !scoped) add("table lacks accessible name or scoped headers");
      }

      let tabsCount = 0;
      for (const list of document.querySelectorAll('[role="tablist"]')) {
        if (!nameOf(list)) add("tablist lacks accessible name");
        const tabs = Array.from(list.querySelectorAll('[role="tab"]'));
        if (!tabs.length) add("tablist has no role=tab controls");
        tabsCount += tabs.length;
        for (const tab of tabs) {
          const selected = tab.getAttribute("aria-selected");
          if (selected !== "true" && selected !== "false") add("tab missing aria-selected true/false");
          const ti = tab.getAttribute("tabindex");
          if (selected === "true" && ti !== "0") add("selected tab is not in the tab order (tabindex=" + ti + ")");
          if (selected === "false" && ti !== "-1") add("unselected tab must have tabindex=-1 (got " + ti + ")");
          const controlsId = tab.getAttribute("aria-controls");
          if (controlsId && !document.getElementById(controlsId)) add("tab aria-controls target missing: " + controlsId);
        }
      }
      for (const panel of document.querySelectorAll('[role="tabpanel"]')) {
        const lb = panel.getAttribute("aria-labelledby");
        if (!lb || !document.getElementById(lb)) add("tabpanel lacks valid aria-labelledby");
      }

      for (const el of document.querySelectorAll('[role="alert"], [role="status"]')) {
        if (!el.hasAttribute("aria-live")) add((el.getAttribute("role") || "status") + " region missing aria-live");
      }
      for (const el of document.querySelectorAll('[role="progressbar"], [role="meter"]')) {
        if (!nameOf(el)) add((el.getAttribute("role") || "meter") + " lacks accessible name");
      }
      for (const form of document.querySelectorAll("form")) {
        const explicit = norm(form.getAttribute("aria-label")) || norm(form.getAttribute("aria-labelledby")) || norm(form.getAttribute("title"));
        if (!explicit) add("form lacks explicit accessible name");
      }
      for (const a of document.querySelectorAll('a[target="_blank"]')) {
        if (!/\\bnoopener\\b/.test(a.getAttribute("rel") || "")) add("target=_blank link lacks rel=noopener");
      }

      return { issues, controls, images, tables, tabs: tabsCount, href: location.hash };
    })()`,
  );
  if (!result || !Array.isArray(result.issues)) {
    throw new Error(`accessibility check (${label}): evaluation returned unexpected result`);
  }
  if (result.issues.length) {
    throw new Error(`accessibility check (${label}) found ${result.issues.length} issue(s): ${result.issues.join("; ")}`);
  }
  return { label, controls: result.controls, images: result.images, tables: result.tables, tabs: result.tabs };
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
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Compare tab"));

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

// exerciseRevisionComparisonFlow re-selects the comparison revisions through
// the Compare form (from/to inputs) and waits for the daemon response carrying
// the explicit base ref before asserting the rendered review again.
async function exerciseRevisionComparisonFlow(cdp, sessionId, deadline, baseURL, fixture, state) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const base = fixture.baseDatasetCommit;
  const head = fixture.datasetHead;
  const compareURL =
    baseURL + `/#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/compare`;
  const nav = await cdp.send("Page.navigate", { url: compareURL }, sessionId);
  if (nav.errorText) throw new Error(`compare reload failed: ${nav.errorText}`);

  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const titles = Array.from(document.querySelectorAll("main .eu-card__title")).map((el) => el.innerText.replace(/\\s+/g, " ").trim().toLowerCase());
          const form = document.querySelector('form[aria-label="compare revisions"]');
          return {
            ready: location.hash === ${JSON.stringify(`#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/compare`)} &&
              Boolean(form) && titles.includes("revision review"),
            titles,
            form: Boolean(form),
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "compare view before explicit revision selection",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Compare tab (explicit selection start)"));

  await fillInput(
    cdp,
    sessionId,
    'form[aria-label="compare revisions"] input[aria-label="from revision"]',
    base,
    "compare from revision",
  );
  await fillInput(
    cdp,
    sessionId,
    'form[aria-label="compare revisions"] input[aria-label="to revision"]',
    head,
    "compare to revision",
  );
  await clickSelector(
    cdp,
    sessionId,
    'form[aria-label="compare revisions"] button[type="submit"]',
    "compare revisions submit",
  );

  await waitFor(
    async () => {
      const responses = Array.from(state.responses.values());
      const found = responses.some((r) => {
        if (pathnameOf(r.url) !== "/api/v1/datasets/compare" || r.status !== 200) return false;
        try {
          const u = new URL(r.url);
          return (
            u.searchParams.get("repo") === f.datasetRepo &&
            u.searchParams.get("ref") === head &&
            u.searchParams.get("base") === base
          );
        } catch {
          return false;
        }
      });
      return { ready: found, value: found };
    },
    deadline,
    "compare response for selected from/to revisions",
  );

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
  const selected = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const cards = Array.from(document.querySelectorAll("main .eu-card")).map((el) => ({
            title: (el.querySelector(".eu-card__title")?.innerText || "").replace(/\\s+/g, " ").trim().toLowerCase(),
            text: (el.innerText || "").replace(/\\s+/g, " ").trim(),
          }));
          const titles = cards.map((c) => c.title);
          const start = titles.indexOf("revision review");
          const want = ${JSON.stringify(expectedSections)};
          const found = start >= 0 ? titles.slice(start, start + want.length) : [];
          const hash = location.hash;
          const queryOK = hash.includes("from=" + ${JSON.stringify(base)}) && hash.includes("to=" + ${JSON.stringify(head)});
          const review = cards.find((c) => c.title === "revision review");
          const changed = cards.find((c) => c.title === "changed files");
          const ready = queryOK && start >= 0 && JSON.stringify(found) === JSON.stringify(want);
          return { ready, hash, titles, review: review ? review.text : "", changedFiles: changed ? changed.text.slice(0, 500) : "" };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "explicit revision comparison review",
  );
  assertIncludes(selected.hash, `from=${base}`, "explicit comparison from query");
  assertIncludes(selected.hash, `to=${head}`, "explicit comparison to query");
  assertIncludes(selected.review, browserShortHash(base), "explicit comparison base commit");
  assertIncludes(selected.review, browserShortHash(head), "explicit comparison head commit");
  assertIncludes(selected.changedFiles, f.outputFile, "explicit comparison changed file");
  assertIncludes(selected.changedFiles, "modified", "explicit comparison changed status");
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Compare tab (explicit revisions)"));
  return { base, head, hash: selected.hash, a11y };
}

// exerciseRecoveryFlow seeds a deterministic datum-failure job, opens its job
// detail page in the browser, and asserts the read-only recovery summary and
// advisory suggested actions against the daemon's own recovery document.
async function exerciseRecoveryFlow(cdp, sessionId, deadline, port, baseURL) {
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

// exercisePromotionFlow drives the guarded Promote tab through preview,
// confirmation cancel, and confirmed apply against the local daemon fixture.
async function exercisePromotionFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const { destination, plan } = await seedPromotionFixture(port, fixture);
  const listPromotions = async () =>
    seedJSON(
      port,
      "GET",
      `/api/v1/promotions?destination=${encodeURIComponent(destination)}&limit=50`,
      undefined,
      2000,
    );
  const branchHead = async () => {
    const branch = await seedJSON(
      port,
      "GET",
      `/api/v1/repos/${encodeURIComponent(f.datasetRepo)}/branches/${encodeURIComponent(f.promotionDestinationRef)}`,
      undefined,
      2000,
    );
    return branch && branch.head;
  };

  const promoteHref = `#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/promote`;
  const nav = await cdp.send("Page.navigate", { url: baseURL + "/" + promoteHref }, sessionId);
  if (nav.errorText) throw new Error(`promote tab navigation failed: ${nav.errorText}`);

  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const form = document.querySelector('form[aria-label="promote options"]');
          const ready = location.hash === ${JSON.stringify(promoteHref)} &&
            Boolean(form) && lower.includes("promote revision") && lower.includes(${JSON.stringify(fixture.datasetHead.toLowerCase())});
          return { ready, hash: location.hash, text: text.slice(0, 700) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "promote tab ready",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Promote tab"));

  await fillInput(
    cdp,
    sessionId,
    'form[aria-label="promote options"] input[aria-label="destination"]',
    destination,
    "promote destination",
  );
  await clickSelector(
    cdp,
    sessionId,
    'form[aria-label="promote options"] button[type="submit"]',
    "promote preview plan",
  );

  const planView = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const ready = lower.includes("review and apply") && lower.includes("plan applyable") &&
            lower.includes(${JSON.stringify(plan.planHash.toLowerCase())}) &&
            lower.includes(${JSON.stringify(plan.source.commit.toLowerCase())});
          const alerts = Array.from(document.querySelectorAll("main .eu-alert")).map((a) => (a.innerText || "").replace(/\\s+/g, " ").trim()).slice(-4);
          const formValues = {};
          for (const el of document.querySelectorAll('form[aria-label="promote options"] input, form[aria-label="promote options"] select')) {
            formValues[el.getAttribute("aria-label") || el.name || el.type] = el.type === "checkbox" ? el.checked : el.value;
          }
          return {
            ready,
            hash: location.hash,
            alerts,
            formValues,
            text: text.slice(-2500),
            tail: text.slice(-900),
            applyDisabled: (() => {
              const btn = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.replace(/\\s+/g, " ").trim() === "Apply promotion…");
              return btn ? btn.disabled : null;
            })(),
          };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "promotion plan review",
  );
  assertIncludes(planView.text, plan.source.repo + "@" + plan.source.ref, "promotion plan source ref");
  assertIncludes(planView.text, plan.source.commit, "promotion plan source commit");
  assertIncludes(planView.text, plan.destination.ref, "promotion plan destination ref");
  assertIncludes(planView.text, plan.expectedDestinationHead, "promotion plan expected destination head");
  assertIncludes(planView.text, plan.resultRevision, "promotion plan result revision");
  assertIncludes(planView.text, plan.planHash, "promotion plan hash");
  assertIncludes(planView.text, `total changes`, "promotion plan diff summary");
  if (planView.applyDisabled !== false) throw new Error("promotion plan apply button is not enabled");
  const beforeConfirm = await listPromotions();
  if (Array.isArray(beforeConfirm.promotions) && beforeConfirm.promotions.length !== 0) {
    throw new Error(`promotion preview unexpectedly created records: ${JSON.stringify(beforeConfirm.promotions)}`);
  }

  await clickButtonText(cdp, sessionId, "Apply promotion…", "open promotion confirmation");
  const confirm = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const box = document.querySelector("main .ds-confirm");
          const text = box ? box.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const ready = Boolean(box) && lower.includes("confirm promotion apply") &&
            lower.includes(${JSON.stringify((plan.source.repo + "@" + plan.source.ref + " (" + plan.source.commit + ")").toLowerCase())}) &&
            lower.includes(${JSON.stringify(("destination " + plan.destination.ref).toLowerCase())}) &&
            lower.includes(${JSON.stringify(("expected head " + plan.expectedDestinationHead + " → result " + plan.resultRevision).toLowerCase())});
          return { ready, text: text.slice(0, 900), confirmButton: Boolean(Array.from(document.querySelectorAll("button")).find((b) => b.textContent.replace(/\\s+/g, " ").trim() === "Confirm apply")) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "promotion confirmation gate",
  );
  assertIncludes(confirm.text, `expected head ${plan.expectedDestinationHead} → result ${plan.resultRevision}`, "confirmation head/revision");
  assertIncludes(
    confirm.text,
    `diff: +${plan.diff.counts.added} ~${plan.diff.counts.modified} -${plan.diff.counts.deleted} (${plan.diff.totalChanges} changes)`,
    "confirmation diff counts",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "promotion confirmation gate"));

  // Opening the confirmation must not mutate the destination.
  const afterOpen = await listPromotions();
  if (Array.isArray(afterOpen.promotions) && afterOpen.promotions.length !== 0) {
    throw new Error(`opening promotion confirmation unexpectedly applied: ${JSON.stringify(afterOpen.promotions)}`);
  }
  if ((await branchHead()) !== fixture.baseDatasetCommit) {
    throw new Error(`destination branch moved before confirmation: ${await branchHead()}`);
  }

  await clickButtonText(cdp, sessionId, "Cancel", "cancel promotion confirmation");
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const hasConfirm = Boolean(document.querySelector("main .ds-confirm"));
          const applyButton = Array.from(document.querySelectorAll("button")).find((b) => b.textContent.replace(/\\s+/g, " ").trim() === "Apply promotion…");
          return { ready: !hasConfirm && Boolean(applyButton), hasConfirm, applyButton: Boolean(applyButton) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "promotion confirmation cancel",
  );
  const afterCancel = await listPromotions();
  if (Array.isArray(afterCancel.promotions) && afterCancel.promotions.length !== 0) {
    throw new Error(`cancelled promotion confirmation still applied: ${JSON.stringify(afterCancel.promotions)}`);
  }
  if ((await branchHead()) !== fixture.baseDatasetCommit) {
    throw new Error(`destination branch moved after cancel: ${await branchHead()}`);
  }

  await clickButtonText(cdp, sessionId, "Apply promotion…", "reopen promotion confirmation");
  await waitFor(
    async () => {
      const value = await evaluate(cdp, sessionId, `Boolean(document.querySelector("main .ds-confirm"))`);
      return { ready: Boolean(value), value };
    },
    deadline,
    "promotion confirmation reopened",
  );
  await clickButtonText(cdp, sessionId, "Confirm apply", "confirm promotion apply");

  const applied = await waitFor(
    async () => {
      const list = await listPromotions();
      const records = list && Array.isArray(list.promotions) ? list.promotions : [];
      const rec = records.find((r) => r && r.status === "completed");
      if (!rec) return { ready: false, records: records.map((r) => ({ id: r.id, status: r.status })) };
      return { ready: true, value: rec };
    },
    deadline,
    "promotion apply completed record",
    150,
  );

  const resultView = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const lower = text.toLowerCase();
          const ready = lower.includes("promotion result") && lower.includes(${JSON.stringify(applied.id.toLowerCase())}) &&
            lower.includes("completed") && lower.includes("applied true") && lower.includes("branch moved true") &&
            !document.querySelector("main .ds-confirm");
          return { ready, text: text.slice(-1800) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "promotion apply result view",
  );
  assertIncludes(resultView.text, applied.id, "promotion record id");
  assertIncludes(resultView.text, "completed", "promotion status");
  assertIncludes(resultView.text, "applied true", "promotion applied flag");
  assertIncludes(resultView.text, "branch moved true", "promotion branch moved flag");
  if ((await branchHead()) !== fixture.datasetHead) {
    throw new Error(`production branch head = ${await branchHead()}, want ${fixture.datasetHead}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "promotion result view"));
  return { destination, plan, record: applied, a11y };
}

// exerciseKeyboardNavigationAndAccessibility checks bounded keyboard focus
// travel through the header nav (including Enter activation), EvaTabs roving
// arrow-key focus/selection, visible focus rings, and Jobs-view semantics.
async function exerciseKeyboardNavigationAndAccessibility(cdp, sessionId, deadline, baseURL) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const flowURL = baseURL + "/#/flow";
  // Navigate through about:blank so the keyboard sequence starts from a fresh
  // document and the natural first tab stop instead of a prior focus point.
  await cdp.send("Page.navigate", { url: "about:blank" }, sessionId);
  const nav = await cdp.send("Page.navigate", { url: flowURL }, sessionId);
  if (nav.errorText) throw new Error(`keyboard flow navigation failed: ${nav.errorText}`);
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const link = document.querySelector(${JSON.stringify(`a[href="#/pipelines/${encodeURIComponent(f.pipelineName)}"]`)});
          return { ready: location.hash === "#/flow" && Boolean(link), hash: location.hash };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "flow view for keyboard navigation",
  );
  try {
    await cdp.send("Page.bringToFront", {}, sessionId);
  } catch {}
  await evaluate(cdp, sessionId, `(() => { window.focus(); if (document.activeElement && document.activeElement.blur) document.activeElement.blur(); return true; })()`);

  const MAX_TAB_STOPS = 10;
  const stops = [];
  let jobsStop = null;
  for (let i = 0; i < MAX_TAB_STOPS; i++) {
    await pressKey(cdp, sessionId, "Tab");
    await sleep(25);
    const focus = await evaluate(cdp, sessionId, FOCUS_PROBE);
    stops.push(focus);
    if (focus && focus.tag === "A" && focus.href === "#/jobs") {
      jobsStop = focus;
      break;
    }
  }
  if (!jobsStop) {
    throw new Error(`keyboard Tab did not reach Jobs nav link within ${MAX_TAB_STOPS} stops: ${JSON.stringify(stops.map((s) => ({ tag: s.tag, text: s.text, href: s.href })))}`);
  }
  const headerNames = stops.map((s) => (s.text || s.name || "").toLowerCase());
  for (const expected of ["sandman console", "flow", "dag", "attention", "jobs"]) {
    if (!headerNames.some((n) => n.includes(expected))) {
      throw new Error(`keyboard Tab header sequence missing ${JSON.stringify(expected)}: ${JSON.stringify(headerNames)}`);
    }
  }
  if (!hasVisibleFocusRing(jobsStop)) {
    throw new Error(`focused Jobs nav link lacks a visible focus ring: ${JSON.stringify({ outlineStyle: jobsStop.outlineStyle, outlineWidth: jobsStop.outlineWidth, boxShadow: jobsStop.boxShadow })}`);
  }

  await pressKey(cdp, sessionId, "Enter");
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const main = document.querySelector("main");
          const text = main ? main.innerText.replace(/\\s+/g, " ").trim() : "";
          const select = main ? main.querySelector("select") : null;
          const ready = location.hash === "#/jobs" && text.toLowerCase().includes("jobs") && Boolean(select);
          return { ready, hash: location.hash, text: text.slice(0, 400) };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "keyboard Enter navigation to Jobs view",
  );
  a11y.push(await assertViewAccessibility(cdp, sessionId, "Jobs view after keyboard Enter"));

  const compareHref = `#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(f.datasetRef)}/compare`;
  const nav2 = await cdp.send("Page.navigate", { url: baseURL + "/" + compareHref }, sessionId);
  if (nav2.errorText) throw new Error(`keyboard compare navigation failed: ${nav2.errorText}`);
  await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const tab = document.querySelector('[role="tab"][aria-selected="true"]');
          const cards = Array.from(document.querySelectorAll("main .eu-card__title")).map((el) => el.innerText.trim().toLowerCase());
          const ready = location.hash === ${JSON.stringify(compareHref)} && Boolean(tab) && tab.dataset.euValue === "compare" && cards.includes("revision review");
          return { ready, hash: location.hash, value: tab ? tab.dataset.euValue : "" };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "compare view for keyboard tab navigation",
  );

  const focusTab = await evaluate(
    cdp,
    sessionId,
    `(() => {
      const tab = document.querySelector('[role="tab"][aria-selected="true"]');
      if (!tab) return { ok: false, reason: "missing active tab" };
      tab.focus();
      return { ok: document.activeElement === tab, value: tab.dataset.euValue };
    })()`,
  );
  if (!focusTab || !focusTab.ok) throw new Error(`could not focus active dataset tab: ${JSON.stringify(focusTab)}`);

  await pressKey(cdp, sessionId, "ArrowRight");
  const afterRight = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const focus = ${FOCUS_PROBE};
          const selected = document.querySelector('[role="tab"][aria-selected="true"]');
          const ready = location.hash.includes("/lineage") && focus.euValue === "lineage" &&
            focus.selected === "true" && Boolean(selected) && selected.dataset.euValue === "lineage";
          return { ready, hash: location.hash, focus };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "ArrowRight dataset tab selection/focus",
  );
  if (!hasVisibleFocusRing(afterRight.focus)) {
    throw new Error(`keyboard-focused dataset tab lacks a visible focus ring: ${JSON.stringify({ outlineStyle: afterRight.focus.outlineStyle, outlineWidth: afterRight.focus.outlineWidth, boxShadow: afterRight.focus.boxShadow })}`);
  }

  await pressKey(cdp, sessionId, "ArrowLeft");
  const afterLeft = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const focus = ${FOCUS_PROBE};
          const selected = document.querySelector('[role="tab"][aria-selected="true"]');
          const ready = location.hash === ${JSON.stringify(compareHref)} && focus.euValue === "compare" &&
            focus.selected === "true" && Boolean(selected) && selected.dataset.euValue === "compare";
          return { ready, hash: location.hash, focus };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "ArrowLeft dataset tab selection/focus",
  );
  if (!hasVisibleFocusRing(afterLeft.focus)) {
    throw new Error(`keyboard-restored dataset tab lacks a visible focus ring: ${JSON.stringify({ outlineStyle: afterLeft.focus.outlineStyle, outlineWidth: afterLeft.focus.outlineWidth, boxShadow: afterLeft.focus.boxShadow })}`);
  }
  a11y.push(await assertViewAccessibility(cdp, sessionId, "dataset Compare tab after keyboard tab navigation"));
  return { tabStops: stops.length, tabs: ["compare", "lineage", "compare"], a11y };
}

// exerciseRouteFlow renders the remaining hash-routed views (bare Flow
// fallback, DAG, Attention, Fleet, datum detail, and unknown-route error)
// against the already-seeded local fixtures, so every route in the shell
// router is covered by the offline browser smoke.
async function exerciseRouteFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const navigate = async (hash, label) => {
    const res = await cdp.send("Page.navigate", { url: baseURL + "/" + hash }, sessionId);
    if (res.errorText) throw new Error(`${label} navigation failed: ${res.errorText}`);
  };

  // bare "#/" falls back to Flow (fresh tab / old bookmark).
  await navigate("#/", "bare flow fallback");
  const fallback = await waitFor(
    async () => {
      const value = await evaluate(
        cdp,
        sessionId,
        `(() => {
          const link = document.querySelector(${JSON.stringify(`a[href="#/pipelines/${encodeURIComponent(f.pipelineName)}"]`)});
          const main = document.querySelector("main");
          const ready = location.hash === "#/" && Boolean(link) && Boolean(main && main.querySelector(".eu-section"));
          return { ready, hash: location.hash };
        })()`,
      );
      return { ready: Boolean(value && value.ready), value };
    },
    deadline,
    "bare #/ flow fallback",
  );
  if (fallback.hash !== "#/") throw new Error(`bare flow fallback hash = ${fallback.hash}, want #/`);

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
    const a11yChecks = [
      ...flowResult.a11y,
      ...compareResult.a11y,
      ...recoveryResult.a11y,
      ...routeResult.a11y,
      ...promotionResult.a11y,
      ...keyboardResult.a11y,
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
