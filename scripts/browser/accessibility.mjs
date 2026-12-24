// Bounded keyboard-navigation and core accessibility assertions.

import { BROWSER_FIXTURE } from "./fixtures.mjs";
import { evaluate, sleep, waitFor } from "./harness.mjs";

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

export async function assertViewAccessibility(cdp, sessionId, label) {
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

// exerciseKeyboardNavigationAndAccessibility checks bounded keyboard focus
// travel through the header nav (including Enter activation), EvaTabs roving
// arrow-key focus/selection, visible focus rings, and Jobs-view semantics.
export async function exerciseKeyboardNavigationAndAccessibility(cdp, sessionId, deadline, baseURL) {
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
          const ready = location.hash.startsWith(${JSON.stringify(`#/datasets/${encodeURIComponent(f.datasetRepo)}/`)}) &&
            location.hash.endsWith("/compare") && focus.euValue === "compare" &&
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

