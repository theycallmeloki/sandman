import test from "node:test";
import assert from "node:assert/strict";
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
