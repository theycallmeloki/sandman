import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const read = (rel) => readFileSync(path.join(ROOT, rel), "utf8");

const VOID_TAGS = new Set(["area", "base", "br", "col", "embed", "hr", "img", "input", "link", "meta", "source", "track", "wbr"]);

// Template literals are extracted from the component source. The scanner keeps
// quoted attribute values intact (Vue expressions may contain ">") and builds a
// parent/child stack so controls wrapped in <label> are recognized without
// importing a browser DOM.
function extractTemplates(source) {
  const out = [];
  const re = /template:\s*`([\s\S]*?)`/g;
  let m;
  while ((m = re.exec(source))) out.push(m[1]);
  return out;
}

function scanTemplate(tpl) {
  const nodes = [];
  const stack = [];
  let i = 0;
  while (i < tpl.length) {
    const lt = tpl.indexOf("<", i);
    if (lt < 0) break;
    if (tpl.startsWith("<!--", lt)) {
      const end = tpl.indexOf("-->", lt + 4);
      i = end < 0 ? tpl.length : end + 3;
      continue;
    }
    let j = lt + 1;
    let quote = null;
    while (j < tpl.length) {
      const ch = tpl[j];
      if (quote) {
        if (ch === quote) quote = null;
      } else if (ch === '"' || ch === "'") {
        quote = ch;
      } else if (ch === ">") {
        break;
      }
      j++;
    }
    if (j >= tpl.length) break;
    const raw = tpl.slice(lt + 1, j).trim();
    const openEnd = j + 1;
    i = openEnd;
    if (!raw || raw.startsWith("!") || raw.startsWith("?")) continue;
    const closing = raw.startsWith("/");
    const body = closing ? raw.slice(1).trim() : raw;
    const m = /^([A-Za-z][\w:-]*)([\s\S]*)$/.exec(body);
    if (!m) continue;
    const name = m[1];
    const lower = name.toLowerCase();
    if (closing) {
      for (let k = stack.length - 1; k >= 0; k--) {
        if (stack[k].lower === lower) {
          stack[k].inner = tpl.slice(stack[k].openEnd, lt);
          stack.length = k;
          break;
        }
      }
      continue;
    }
    let attrs = m[2] || "";
    const selfClosing = /\/\s*$/.test(attrs) || VOID_TAGS.has(lower);
    if (selfClosing) attrs = attrs.replace(/\/\s*$/, "");
    const node = {
      name,
      lower,
      attrs,
      inner: "",
      parent: stack.length ? stack[stack.length - 1] : null,
      openEnd,
    };
    nodes.push(node);
    if (!selfClosing) stack.push(node);
  }
  return nodes;
}

function attrValue(attrs, name) {
  const re = new RegExp("(?:^|\\s)" + name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&") + "\\s*=\\s*(?:\"([^\"]*)\"|'([^']*)')");
  const m = re.exec(attrs);
  if (!m) return null;
  return m[1] !== undefined ? m[1] : m[2];
}

function hasBinding(attrs, name) {
  for (const key of [":" + name, "v-bind:" + name]) {
    const value = attrValue(attrs, key);
    if (value !== null && value.trim() !== "") return true;
  }
  return false;
}

function hasAccessibleName(attrs) {
  for (const key of ["aria-label", ":aria-label", "v-bind:aria-label"]) {
    const value = attrValue(attrs, key);
    if (value !== null && value.trim() !== "") return true;
  }
  return false;
}

function insideTag(node, lower) {
  for (let cur = node.parent; cur; cur = cur.parent) {
    if (cur.lower === lower) return true;
  }
  return false;
}

function visibleInnerText(node) {
  // Tags and mustache expressions still render user/testable text; treat a
  // non-empty expression as a label only when static words accompany it.
  return node.inner
    .replace(/<[^>]*>/g, " ")
    .replace(/\{\{[\s\S]*?\}\}/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

const DATASET_VIEW_FILES = [
  "web/views/Dataset.js",
  "web/views/DatasetShell.js",
  "web/views/DatasetInvestigation.js",
  "web/views/DatasetComparison.js",
  "web/views/DatasetPromotion.js",
  "web/views/DatasetQuality.js",
  "web/views/InvestigationSummary.js",
];
const datasetSources = DATASET_VIEW_FILES.map(read);
const datasetSource = datasetSources.join("\n");
const datasetTemplates = datasetSources.flatMap(extractTemplates);

test("dataset page templates render no unsafe HTML and label every control", () => {
  assert.equal(datasetTemplates.length, 8, "expected Dataset, shell, investigation, comparison, promotion/plan, quality, and summary templates");
  for (const src of datasetSources) {
    assert.doesNotMatch(src, /v-html\s*=/, "dataset page must never render API/file content as HTML");
  }

  const forms = [];
  const controls = [];
  const images = [];
  const blankLinks = [];
  const tabs = [];
  const nativeTables = [];
  const labels = [];

  for (const tpl of datasetTemplates) {
    for (const node of scanTemplate(tpl)) {
      if (node.lower === "form") forms.push(node);
      if (node.lower === "input" || node.lower === "select" || node.lower === "textarea") controls.push(node);
      if (node.lower === "img") images.push(node);
      if (node.lower === "a" && attrValue(node.attrs, "target") === "_blank") blankLinks.push(node);
      if (node.lower === "evatabs") tabs.push(node);
      if (node.lower === "table") nativeTables.push(node);
      if (node.lower === "label") labels.push(node);
      if (node.lower === "button") controls.push(node);
    }
  }

  assert.ok(forms.length >= 6, "expected revision, browse, preview, compare, promote, and rollback forms");
  for (const form of forms) {
    assert.ok(hasAccessibleName(form.attrs), `form lacks accessible name: <form ${form.attrs.trim()}>`);
  }
  for (const label of labels) {
    const wrapsControl = label.inner.includes("<input") || label.inner.includes("<select") || label.inner.includes("<textarea");
    assert.ok(wrapsControl || attrValue(label.attrs, "for"), `label is not associated with a control: <label ${label.attrs.trim()}>`);
  }
  for (const ctrl of controls) {
    if (ctrl.lower === "button") {
      assert.ok(hasAccessibleName(ctrl.attrs) || visibleInnerText(ctrl) !== "", `button lacks accessible name: <${ctrl.name} ${ctrl.attrs.trim()}>`);
      continue;
    }
    assert.ok(
      hasAccessibleName(ctrl.attrs) || insideTag(ctrl, "label"),
      `form control lacks accessible name: <${ctrl.name} ${ctrl.attrs.trim()}>`,
    );
  }
  for (const img of images) {
    const alt = attrValue(img.attrs, "alt");
    const boundAlt = attrValue(img.attrs, ":alt");
    assert.ok((alt !== null && alt.trim() !== "") || (boundAlt !== null && boundAlt.trim() !== ""), `image lacks alt text: <img ${img.attrs.trim()}>`);
  }
  for (const link of blankLinks) {
    const rel = attrValue(link.attrs, "rel") || "";
    assert.match(rel, /\bnoopener\b/, `target=_blank link lacks rel=noopener: <a ${link.attrs.trim()}>`);
  }
  for (const tab of tabs) {
    assert.ok(hasAccessibleName(tab.attrs), `EvaTabs lacks accessible name: <EvaTabs ${tab.attrs.trim()}>`);
  }
  for (const table of nativeTables) {
    assert.ok(
      hasAccessibleName(table.attrs) || table.inner.includes("<caption"),
      `native table lacks accessible name/caption: <table ${table.attrs.trim()}>`,
    );
  }
});

test("investigation summary exposes accessible three-question and incident summary controls", () => {
  const src = read("web/views/InvestigationSummary.js");
  const tpl = extractTemplates(src)[0];
  assert.ok(tpl, "InvestigationSummary template missing");
  const nodes = scanTemplate(tpl);
  for (const status of ["execution.status", "promotion.status", "evidence.status"]) {
    assert.ok(
      nodes.some((n) => (attrValue(n.attrs, ":data-execution-status") || attrValue(n.attrs, ":data-promotion-status") || attrValue(n.attrs, ":data-evidence-status") || "") === status),
      `summary missing status binding for ${status}`,
    );
  }
  const incidentTextarea = nodes.find((n) => n.lower === "textarea" && attrValue(n.attrs, "aria-label") === "incident investigation summary");
  assert.ok(incidentTextarea, "incident summary textarea missing accessible name");
  assert.ok(incidentTextarea && insideTag(incidentTextarea, "label"), "incident summary textarea must be associated with its label");
  const copyIncident = nodes.find((n) => n.lower === "evabutton" && attrValue(n.attrs, "aria-label") === "Copy incident summary");
  assert.ok(copyIncident, "copy incident summary button missing accessible name");
  assert.match(src, /navigator\.clipboard/, "copy incident summary must use clipboard with fallback");
});

test("dataset preview image guard excludes SVG and oversized raw images", () => {
  const previewSource = read("web/views/Dataset.js");
  assert.match(previewSource, /ct\s*!==\s*["']image\/svg\+xml["']/, "SVG must not render as active image content");
  assert.match(previewSource, /file\.size\s*<=\s*2\s*\*\s*1024\s*\*\s*1024/, "image preview must stay bounded to 2 MiB");
});

test("EvaTabs implements accessible tab semantics and roving keyboard focus", () => {
  const src = read("web/eva/EvaTabs.js");
  const tpl = extractTemplates(src)[0];
  assert.ok(tpl, "EvaTabs template missing");
  const nodes = scanTemplate(tpl);
  const tablist = nodes.find((n) => attrValue(n.attrs, "role") === "tablist");
  assert.ok(tablist, "tablist role missing");
  assert.ok(hasAccessibleName(tablist.attrs), "tablist lacks aria-label binding");
  const tab = nodes.find((n) => attrValue(n.attrs, "role") === "tab");
  assert.ok(tab, "tab role missing");
  assert.equal(attrValue(tab.attrs, ":aria-selected"), "isActive(item) ? 'true' : 'false'");
  assert.ok(attrValue(tab.attrs, ":aria-controls") !== null, "tab lacks aria-controls");
  assert.match(attrValue(tab.attrs, ":tabindex") || "", /isActive\(item\)\s*\?\s*0\s*:\s*-1/, "inactive tabs must leave the tab order");
  assert.match(attrValue(tab.attrs, ":disabled") || "", /item\.disabled/, "disabled tabs must be disabled");
  const panel = nodes.find((n) => attrValue(n.attrs, "role") === "tabpanel");
  assert.ok(panel, "tabpanel role missing");
  assert.ok(attrValue(panel.attrs, ":aria-labelledby") !== null, "tabpanel must be labelled by active tab");
  assert.match(tablist.attrs, /@keydown\s*=\s*"onKeydown"/, "tablist must handle keyboard navigation");

  const keys = ["ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp", "Home", "End"];
  for (const key of keys) {
    assert.ok(src.includes(`"${key}"`), `EvaTabs keyboard handler missing ${key}`);
  }
  assert.match(src, /event\.preventDefault\(\)/, "arrow navigation must prevent page scroll");
  assert.match(src, /this\.select\(this\.items\[enabled\[next\]\], true\)/, "keyboard navigation must move focus with selection");
});

test("EvaAlert and EvaTable expose status and header semantics", () => {
  const alertSrc = read("web/eva/EvaAlert.js");
  assert.match(alertSrc, /:role="isCritical \? 'alert' : 'status'"/);
  assert.match(alertSrc, /:aria-live="isCritical \? 'assertive' : 'polite'"/);

  const tableSrc = read("web/eva/EvaTable.js");
  const tpl = extractTemplates(tableSrc)[0];
  assert.ok(scanTemplate(tpl).some((n) => n.lower === "th" && attrValue(n.attrs, "scope") === "col"), "table headers need scope=col");
  assert.ok(scanTemplate(tpl).some((n) => n.lower === "caption"), "table caption support missing");
});
