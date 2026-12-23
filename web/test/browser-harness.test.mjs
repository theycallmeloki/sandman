import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { accessSync, chmodSync, constants, mkdirSync, mkdtempSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { isLocalDashboardURL, parseCDPBuffer } from "../../scripts/dashboard-browser-smoke.mjs";

test("browser harness allows only the exact loopback dashboard origin", () => {
  const port = 43123;
  for (const url of [
    "http://127.0.0.1:43123/",
    "http://127.0.0.1:43123/ui/app.js",
    "http://127.0.0.1:43123/api/v1/version",
    "http://127.0.0.1:43123/ui/vendor/fonts/fonts.css?v=1",
  ]) {
    assert.equal(isLocalDashboardURL(url, port), true, "expected local: " + url);
  }
  for (const url of [
    "http://127.0.0.1:43124/",
    "http://localhost:43123/",
    "https://127.0.0.1:43123/",
    "https://example.invalid/ui/app.js",
    "http://10.0.0.5:43123/",
    "ws://127.0.0.1:43123/",
    "data:text/html,ok",
    "not a url",
  ]) {
    assert.equal(isLocalDashboardURL(url, port), false, "expected external/blocked: " + url);
  }
});

test("browser harness decodes NUL-delimited CDP messages across chunk boundaries", () => {
  const first = Buffer.from(JSON.stringify({ id: 1, result: { ok: true } }) + "\0" + JSON.stringify({ method: "Page.frameNavigated", params: { title: "sandmand — 日本語" } }) + "\0", "utf8");
  const split = 5; // inside the first JSON message, before its NUL terminator

  const a = parseCDPBuffer(Buffer.alloc(0), first.subarray(0, split));
  assert.deepEqual(a.messages, []);
  assert.ok(a.rest.length > 0);

  const b = parseCDPBuffer(a.rest, first.subarray(split));
  assert.equal(b.messages.length, 2);
  assert.deepEqual(b.messages[0], { id: 1, result: { ok: true } });
  assert.equal(b.messages[1].params.title, "sandmand — 日本語");
  assert.equal(b.rest.length, 0);
});

test("browser harness ignores empty segments and preserves a trailing partial message", () => {
  const buffer = Buffer.from("\0\0" + JSON.stringify({ id: 2 }) + "\0" + '{"id":3', "utf8");
  const { messages, rest } = parseCDPBuffer(Buffer.alloc(0), buffer);
  assert.deepEqual(messages, [{ id: 2 }]);
  assert.equal(rest.toString("utf8"), '{"id":3');
});

test("browser harness CLI rejects bad arguments and missing browser without skipping", () => {
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
  const script = path.join(root, "scripts", "dashboard-browser-smoke.mjs");
  const env = { ...process.env };
  for (const key of ["CHROME_BIN", "SANDMAN_BIN", "BROWSER_SMOKE_TIMEOUT_MS"]) delete env[key];
  const run = (args, extraEnv = {}) => {
    const res = spawnSync(process.execPath, [script, ...args], {
      cwd: root,
      env: { ...env, ...extraEnv },
      encoding: "utf8",
      timeout: 30000,
    });
    if (res.error) {
      assert.fail(`spawning browser harness failed: ${res.error.code || ""} ${res.error.message}`);
    }
    return res;
  };

  const help = run(["--help"]);
  assert.equal(help.status, 0, help.stderr);
  assert.match(help.stdout, /--timeout-ms N/);

  for (const bad of ["0", "-5", "nope"]) {
    const res = run(["--timeout-ms", bad]);
    assert.equal(res.status, 2, `--timeout-ms ${bad}: ${res.stderr}`);
    assert.match(res.stderr, /--timeout-ms requires a positive number/);
  }

  const unknown = run(["--not-a-flag"]);
  assert.equal(unknown.status, 2, unknown.stderr);
  assert.match(unknown.stderr, /unknown argument: --not-a-flag/);

  const missing = run(["--chrome", "/nonexistent/sandman-browser-smoke-chrome"], {
    CHROME_BIN: "",
  });
  assert.equal(missing.status, 2, missing.stderr);
  assert.match(missing.stderr, /Chrome\/Chromium not found/);
});

test("browser harness surfaces subprocess spawn and denial errors directly", (t) => {
  if (process.platform === "win32") return t.skip("POSIX executable/shebang semantics");
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
  const script = path.join(root, "scripts", "dashboard-browser-smoke.mjs");
  const tmp = mkdtempSync(path.join(tmpdir(), "sandman-browser-spawn-diag-"));
  const env = { ...process.env };
  for (const key of ["CHROME_BIN", "SANDMAN_BIN", "BROWSER_SMOKE_TIMEOUT_MS"]) delete env[key];
  const run = (args) => {
    const res = spawnSync(process.execPath, [script, ...args], {
      cwd: root,
      env,
      encoding: "utf8",
      timeout: 15000,
    });
    if (res.error) assert.fail(`spawning browser harness failed: ${res.error.code || ""} ${res.error.message}`);
    return res;
  };
  const writeExecutable = (name, content, mode = 0o755) => {
    const file = path.join(tmp, name);
    writeFileSync(file, content, { mode });
    chmodSync(file, mode);
    return file;
  };

  try {
    const fakeDaemon = writeExecutable(
      "fake-daemon.cjs",
      `#!${process.execPath}
const http = require("node:http");
const args = process.argv.slice(2);
const port = Number(args[args.indexOf("-port") + 1]);
const srv = http.createServer((req, res) => {
  res.setHeader("content-type", "application/json");
  res.end(JSON.stringify({ version: "fixture" }));
});
srv.listen(port, "127.0.0.1");
process.on("SIGTERM", () => srv.close(() => process.exit(0)));
`,
    );
    const badInterpreter = writeExecutable(
      "fake-chrome",
      "#!/nonexistent/sandman-browser-smoke-interpreter\n",
    );

    const spawnFailure = run(["--bin", fakeDaemon, "--chrome", badInterpreter, "--timeout-ms", "5000"]);
    assert.equal(spawnFailure.status, 2, spawnFailure.stdout + spawnFailure.stderr);
    assert.match(spawnFailure.stderr, /Chrome\/Chromium spawn failed:/);
    assert.match(spawnFailure.stderr, /ENOENT|no such file/i);
    assert.doesNotMatch(spawnFailure.stderr, /timed out waiting|Chrome exited/);

    const denied = writeExecutable("denied-chrome", "#!/bin/sh\n", 0o644);
    const denial = run(["--bin", fakeDaemon, "--chrome", denied, "--timeout-ms", "5000"]);
    assert.equal(denial.status, 2, denial.stdout + denial.stderr);
    assert.match(denial.stderr, /Chrome\/Chromium not found or not executable:/);
    assert.match(denial.stderr, new RegExp(denied.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
    assert.doesNotMatch(denial.stderr, /timed out waiting|Chrome exited/);
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

test("test-browser-smoke Make target bounds timeout and skip/fail policies deterministically", (t) => {
  if (process.platform === "win32") return t.skip("POSIX shell/Make semantics");
  const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
  const findOnPath = (name) => {
    for (const dir of (process.env.PATH || "").split(path.delimiter)) {
      if (!dir) continue;
      const candidate = path.join(dir, name);
      try {
        accessSync(candidate, constants.X_OK);
        if (statSync(candidate).isFile()) return candidate;
      } catch {}
    }
    return "";
  };
  const makePath = process.env.MAKE || findOnPath("make");
  if (!makePath) return t.skip("make not found on PATH");
  const shellTools = ["uname", "sed", "grep"].map((name) => [name, findOnPath(name)]);
  if (shellTools.some(([, resolved]) => !resolved)) return t.skip("make shell prerequisites not found on PATH");

  const tmp = mkdtempSync(path.join(tmpdir(), "sandman-browser-smoke-policy-"));
  const binDir = path.join(tmp, "bin");
  const emptyDir = path.join(tmp, "empty");
  mkdirSync(binDir);
  mkdirSync(emptyDir);
  for (const [name, resolved] of shellTools) {
    symlinkSync(resolved, path.join(binDir, name));
    symlinkSync(resolved, path.join(emptyDir, name));
  }
  symlinkSync(process.execPath, path.join(binDir, "node"));

  const baseEnv = { ...process.env, VERSION: "0.0.1" };
  for (const key of [
    "CHROME_BIN",
    "SANDMAN_BIN",
    "GO",
    "BROWSER_SMOKE_TIMEOUT_MS",
    "BROWSER_SMOKE_REQUIRE",
    "SANDMAN_BROWSER_SMOKE_REQUIRE",
  ]) {
    delete baseEnv[key];
  }
  const runMake = (extraEnv = {}, args = [], pathValue = binDir) =>
    spawnSync(makePath, [...args, "test-browser-smoke"], {
      cwd: root,
      env: { ...baseEnv, ...extraEnv, PATH: pathValue },
      encoding: "utf8",
      timeout: 30000,
    });

  try {
    for (const bad of ["0", "abc"]) {
      const res = runMake({ BROWSER_SMOKE_TIMEOUT_MS: bad });
      assert.notEqual(res.status, 0, `BROWSER_SMOKE_TIMEOUT_MS=${bad}: ${res.stdout}\n${res.stderr}`);
      assert.match(res.stderr, /BROWSER_SMOKE_TIMEOUT_MS must be a positive integer/);
    }

    const noNode = runMake({}, [], emptyDir);
    assert.notEqual(noNode.status, 0, noNode.stdout + noNode.stderr);
    assert.match(noNode.stderr, /node not found on PATH/);

    const skip = runMake();
    assert.equal(skip.status, 0, skip.stdout + skip.stderr);
    assert.match(skip.stdout, /test-browser-smoke: SKIP: Chrome\/Chromium not found/);

    const requireEnv = runMake({ SANDMAN_BROWSER_SMOKE_REQUIRE: "1" });
    assert.notEqual(requireEnv.status, 0, requireEnv.stdout + requireEnv.stderr);
    assert.match(requireEnv.stderr, /Chrome\/Chromium not found/);
    assert.doesNotMatch(requireEnv.stdout + requireEnv.stderr, /test-browser-smoke: SKIP/);

    const requireVar = runMake({}, ["BROWSER_SMOKE_REQUIRE=1"]);
    assert.notEqual(requireVar.status, 0, requireVar.stdout + requireVar.stderr);
    assert.match(requireVar.stderr, /Chrome\/Chromium not found/);

    const badChrome = runMake({ CHROME_BIN: "/nonexistent/sandman-browser-smoke-chrome" });
    assert.notEqual(badChrome.status, 0, badChrome.stdout + badChrome.stderr);
    assert.match(badChrome.stderr, /CHROME_BIN is not executable/);
    assert.doesNotMatch(badChrome.stdout + badChrome.stderr, /test-browser-smoke: SKIP/);
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});
