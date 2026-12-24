// Revision comparison browser scenarios and assertions.

import { BROWSER_FIXTURE } from "./fixtures.mjs";
import { assertIncludes, browserShortHash, clickSelector, evaluate, fillInput, pathnameOf, waitFor } from "./harness.mjs";
import { assertViewAccessibility } from "./accessibility.mjs";

// assertCompareTab asserts the Compare tab's unified review cards and values
// against the daemon's own comparison document.
export async function assertCompareTab(cdp, sessionId, deadline, fixture) {
  const f = BROWSER_FIXTURE;
  const a11y = [];
  const datasetCompareHref = `#/datasets/${encodeURIComponent(f.datasetRepo)}/${encodeURIComponent(fixture.datasetHead)}/compare`;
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
  return { compare, a11y };
}


// exerciseRevisionComparisonFlow re-selects the comparison revisions through
// the Compare form (from/to inputs) and waits for the daemon response carrying
// the explicit base ref before asserting the rendered review again.
export async function exerciseRevisionComparisonFlow(cdp, sessionId, deadline, baseURL, fixture, state) {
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
