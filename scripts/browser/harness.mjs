// Browser smoke harness: process/CDP/offline infrastructure and helpers.

import { spawn, execFileSync } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import http from "node:http";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");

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

export function usage() {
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

export function parseArgs(argv) {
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

export function findChrome(explicit) {
  const requested = explicit || process.env.CHROME_BIN || "";
  if (requested) {
    if (isExecutable(requested)) return requested;
    throw new SmokeEnvironmentError(
      `Chrome/Chromium not found or not executable: ${requested}; install google-chrome/chromium or set CHROME_BIN (see docs/contributing/test-environment.md)`,
    );
  }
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

export function resolveDaemonBinary(opts, tempRoot) {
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
    const stderr = err && err.stderr ? String(err.stderr).trim() : "";
    const code = err && (err.code || err.status !== undefined) ? err.code || `exit ${err.status}` : "";
    const detail = stderr || formatSpawnError(err);
    throw new SmokeEnvironmentError(
      `go build failed${code ? ` (${code})` : ""} (set SANDMAN_BIN to reuse a binary): ${detail}`,
    );
  }
  return built;
}

export function cleanDaemonEnv() {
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

export function freePort() {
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

export function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// formatSpawnError renders the underlying errno/signal from a failed spawn or
// exec instead of a generic shell/help failure.
export function formatSpawnError(err) {
  if (!err) return "unknown spawn error";
  const prefix = err.code ? `${err.code}: ` : "";
  return `${prefix}${err.message || String(err)}`;
}

// spawnProcess starts a prerequisite process and records its spawn/denial
// error (ENOENT, EACCES, bad interpreter) on the child so callers can surface
// the real failure directly rather than waiting for a misleading assertion.
export function spawnProcess(command, args, options, label, onError) {
  const child = spawn(command, args, options);
  child.spawnError = null;
  child.on("error", (err) => {
    const wrapped = new SmokeEnvironmentError(
      `${label} spawn failed: ${command}: ${formatSpawnError(err)}`,
    );
    child.spawnError = wrapped;
    if (onError) onError(wrapped);
  });
  return child;
}

// waitForSpawn resolves once the child process has actually spawned and
// rejects immediately with the recorded spawn error otherwise.
export function waitForSpawn(child, timeoutMs = 5000, label = "process") {
  if (child.spawnError) return Promise.reject(child.spawnError);
  if (child.pid) return Promise.resolve(child);
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      cleanup();
      reject(new SmokeEnvironmentError(`${label} spawn timed out after ${timeoutMs} ms`));
    }, timeoutMs);
    timer.unref?.();
    const cleanup = () => {
      clearTimeout(timer);
      child.off("spawn", onSpawn);
      child.off("error", onError);
    };
    const onSpawn = () => {
      cleanup();
      resolve(child);
    };
    const onError = (err) => {
      cleanup();
      reject(child.spawnError || new SmokeEnvironmentError(`${label} spawn failed: ${formatSpawnError(err)}`));
    };
    child.once("spawn", onSpawn);
    child.once("error", onError);
  });
}

export function httpGetJSON(port, requestPath, timeoutMs = 1000) {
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

export function tail(text, limit = 6000) {
  if (!text) return "";
  return text.length > limit ? "…" + text.slice(-limit) : text;
}

export function httpRequest(port, method, requestPath, body = null, contentType = "", timeoutMs = 5000) {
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

export async function seedJSON(port, method, requestPath, body, timeoutMs = 5000) {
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

export async function seedFile(port, commitId, filePath, content) {
  const requestPath = `/api/v1/commits/${encodeURIComponent(commitId)}/files/${encodeURIComponent(filePath)}`;
  const res = await httpRequest(port, "PUT", requestPath, content, "text/plain; charset=utf-8");
  if (res.status < 200 || res.status >= 300) {
    throw new Error(`PUT ${requestPath} -> HTTP ${res.status}: ${tail(res.body, 1000)}`);
  }
}
export function browserShortHash(value) {
  const s = String(value || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s;
}

export function browserShortID(value) {
  const s = String(value || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s;
}

export class CDP {
  constructor(child, timeoutMs, onChange) {
    this.child = child;
    this.timeoutMs = timeoutMs;
    this.nextId = 1;
    this.pending = new Map();
    this.handlers = new Set();
    this.buffer = Buffer.alloc(0);
    this.closed = false;
    this.onChange = onChange;
    this.spawnError = child.spawnError || null;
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
    child.stdio[4].on("error", (err) => this.failAll(this.spawnError || err));
    child.stdio[3].on("error", (err) => this.failAll(this.spawnError || err));
    child.on("error", (err) => {
      if (!this.spawnError) this.spawnError = child.spawnError || new Error(`Chrome spawn failed: ${formatSpawnError(err)}`);
      this.failAll(this.spawnError);
    });
    child.on("exit", (code, signal) =>
      this.failAll(this.spawnError || new Error(`Chrome exited (code=${code}, signal=${signal})`)),
    );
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
    if (this.spawnError) return Promise.reject(this.spawnError);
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
        reject(this.spawnError || err);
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

export async function evaluate(cdp, sessionId, expression, { awaitPromise = false } = {}) {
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

export async function waitFor(predicate, deadline, label, intervalMs = 100) {
  let last;
  while (Date.now() < deadline) {
    try {
      last = await predicate();
      if (last && last.ready) return last.value !== undefined ? last.value : last;
    } catch (err) {
      if (err instanceof SmokeEnvironmentError || err.fatal) throw err;
      last = { ready: false, error: err.message };
    }
    await sleep(intervalMs);
  }
  throw new Error(`timed out waiting for ${label}${last ? ` (last: ${JSON.stringify(last).slice(0, 500)})` : ""}`);
}

export async function stopChild(child, signal = "SIGTERM") {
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

export function pathnameOf(raw) {
  try {
    return new URL(raw).pathname;
  } catch {
    return "";
  }
}

export function assertIncludes(actual, needle, label) {
  if (!String(actual).toLowerCase().includes(String(needle).toLowerCase())) {
    throw new Error(`${label}: expected text to include ${JSON.stringify(needle)}, got ${JSON.stringify(String(actual).slice(0, 600))}`);
  }
}

export async function clickSelector(cdp, sessionId, selector, label) {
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

export async function runStep(name, fn) {
  try {
    return await fn();
  } catch (err) {
    const message = err && err.message ? err.message : String(err);
    const wrapped = new Error(`[${name}] ${message}`);
    wrapped.cause = err;
    throw wrapped;
  }
}

export async function fillInput(cdp, sessionId, selector, value, label) {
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

export async function clickButtonText(cdp, sessionId, text, label, scopeSelector = "main") {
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
