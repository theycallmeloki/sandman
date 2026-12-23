// Guarded promotion preview/confirmation/apply browser scenario.

import { BROWSER_FIXTURE, seedPromotionFixture } from "./fixtures.mjs";
import { assertIncludes, clickButtonText, clickSelector, evaluate, fillInput, seedJSON, waitFor } from "./harness.mjs";
import { assertViewAccessibility } from "./accessibility.mjs";

// exercisePromotionFlow drives the guarded Promote tab through preview,
// confirmation cancel, and confirmed apply against the local daemon fixture.
export async function exercisePromotionFlow(cdp, sessionId, deadline, port, baseURL, fixture) {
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

