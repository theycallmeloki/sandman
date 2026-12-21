// Dataset: the revision workflow page. Tabs cover Browse, Preview, Compare,
// Lineage, Quality, History, Consumers, Promote, and Rollback over the
// bounded read-only dataset APIs plus the existing guarded promotion
// plan/apply contracts. All tab/file/base state lives in the hash query so
// reloads and deep links preserve context.
import { api, promotionPost, shortID, relTime, fmtTime, jobHref } from "../shared.js";
import {
  DATASET_TABS,
  datasetHref,
  datasetFileHref,
  parseDatasetQuery,
  formatBytes,
  shortHash,
  newIdempotencyKey,
  promotionPlanPayload,
  promotionApplyPayload,
  promotionCliCommand,
} from "../dataset.js";
import {
  EvaAlert,
  EvaButton,
  EvaCard,
  EvaSection,
  EvaStat,
  EvaStatus,
  EvaTable,
  EvaTabs,
} from "../eva/index.js";

const FILE_COLUMNS = [
  { label: "path", key: "path" },
  { label: "size", key: "size" },
  { label: "hash", key: "hash" },
];
const CHANGE_COLUMNS = [
  { label: "path", key: "path" },
  { label: "status", key: "status" },
  { label: "old size", key: "oldSize" },
  { label: "new size", key: "newSize" },
  { label: "delta", key: "delta" },
  { label: "old hash", key: "oldHash" },
  { label: "new hash", key: "newHash" },
];
const PLAN_DIFF_COLUMNS = [
  { label: "path", key: "path" },
  { label: "change", key: "change" },
  { label: "base size", key: "baseSize" },
  { label: "new size", key: "newSize" },
  { label: "delta", key: "deltaBytes" },
];
const LINEAGE_COLUMNS = [
  { label: "commit", key: "commit" },
  { label: "repo", key: "repo" },
  { label: "depth", key: "depth" },
  { label: "producer", key: "producer" },
  { label: "files", key: "files" },
  { label: "inputs", key: "inputs" },
];
const PRODUCER_COLUMNS = [
  { label: "job", key: "jobId" },
  { label: "pipeline", key: "pipeline" },
  { label: "version", key: "pipelineVersion" },
  { label: "state", key: "state" },
  { label: "quality", key: "quality" },
  { label: "checks", key: "checks" },
  { label: "report", key: "report" },
];
const BINDING_COLUMNS = [
  { label: "contract", key: "contract" },
  { label: "path glob", key: "pathGlob" },
  { label: "enforcement", key: "enforcement" },
  { label: "source", key: "bindingSource" },
  { label: "baseline", key: "baseline" },
];
const EVAL_COLUMNS = [
  { label: "evaluation", key: "evaluationId" },
  { label: "contract", key: "contract" },
  { label: "outcome", key: "outcome" },
  { label: "findings", key: "findings" },
  { label: "baseline", key: "baseline" },
  { label: "complete", key: "complete" },
];
const HISTORY_COLUMNS = [
  { label: "commit", key: "id" },
  { label: "description", key: "description" },
  { label: "created", key: "createdAt" },
  { label: "parent", key: "parentId" },
  { label: "finished", key: "finished" },
  { label: "lifecycle", key: "lifecycle" },
];
const PROMO_COLUMNS = [
  { label: "promotion", key: "id" },
  { label: "action", key: "action" },
  { label: "status", key: "status" },
  { label: "destination", key: "destination" },
  { label: "source", key: "source" },
  { label: "result", key: "result" },
  { label: "created", key: "createdAt" },
];
const CONSUMER_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "role", key: "role" },
  { label: "hop", key: "hop" },
  { label: "state", key: "state" },
  { label: "branches", key: "branches" },
  { label: "via", key: "via" },
  { label: "bindings", key: "bindings" },
  { label: "jobs", key: "jobs" },
  { label: "blocked by", key: "blockedBy" },
];
const VALIDATION_CHECK_COLUMNS = [
  { label: "check", key: "id" },
  { label: "kind", key: "kind" },
  { label: "pipeline", key: "pipeline" },
  { label: "required", key: "required" },
  { label: "status", key: "status" },
  { label: "reason", key: "reason" },
];
const PROVENANCE_COLUMNS = [
  { label: "job", key: "jobId" },
  { label: "pipeline", key: "pipeline" },
  { label: "state", key: "state" },
  { label: "eligible", key: "eligible" },
  { label: "quality", key: "qualityState" },
  { label: "blocking", key: "blockingReasons" },
];
const DOWNSTREAM_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "role", key: "role" },
  { label: "hop", key: "hop" },
  { label: "state", key: "state" },
  { label: "will trigger", key: "willTrigger" },
  { label: "inconsistent", key: "inconsistent" },
  { label: "reason", key: "reason" },
];

// PlanDetails renders a PromotionPlan without owning any apply control:
// blocking/warnings/diff/validation/provenance/downstream/delivery evidence
// are always shown in full, never hidden behind an applyable check.
const PlanDetails = {
  name: "PlanDetails",
  components: { EvaAlert, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable },
  props: { plan: { type: Object, required: true } },
  data: () => ({
    diffColumns: PLAN_DIFF_COLUMNS,
    checkColumns: VALIDATION_CHECK_COLUMNS,
    provenanceColumns: PROVENANCE_COLUMNS,
    downstreamColumns: DOWNSTREAM_COLUMNS,
  }),
  computed: {
    diff() { return this.plan.diff || {}; },
    validation() { return this.plan.validation || {}; },
    provenance() { return this.plan.provenance || {}; },
    downstream() { return this.plan.downstream || []; },
    downstreamSummary() { return this.plan.downstreamSummary || {}; },
    delivery() { return this.plan.delivery || {}; },
  },
  template: `
    <div class="ds-plan">
      <EvaAlert v-if="!plan.applyable" tone="critical" title="plan not applyable">
        Blocking conditions must be resolved before this plan can be applied.
      </EvaAlert>
      <EvaAlert v-else-if="plan.noChanges" tone="info" title="no changes">
        Source already equals the destination head; apply is a no-op.
      </EvaAlert>
      <EvaAlert v-else tone="success" title="plan applyable">All blocking preconditions passed.</EvaAlert>

      <EvaCard dense>
        <div class="keyvals">
          <span class="k">action</span><span>{{ plan.action }}</span>
          <span class="k">plan hash</span><span class="ds-mono">{{ plan.planHash }}</span>
          <span class="k">source</span><span>{{ plan.source && plan.source.repo }}@{{ plan.source && plan.source.ref }} · <span class="ds-mono">{{ plan.source && plan.source.commit }}</span></span>
          <span class="k">destination</span><span>{{ plan.destination && plan.destination.ref }} (head <span class="ds-mono">{{ plan.expectedDestinationHead }}</span>)</span>
          <span class="k">open commits</span><span>{{ (plan.destination && plan.destination.openCommits || []).length }}</span>
          <span class="k">result</span><span class="ds-mono">{{ plan.resultRevision }}</span>
          <span class="k">rollback revision</span><span class="ds-mono">{{ plan.rollbackRevision || "null" }}</span>
          <span class="k">validation policy</span><span>{{ plan.validationPolicy }}</span>
          <span class="k">downstream policy</span><span>{{ plan.downstreamPolicy || "—" }}</span>
          <span class="k">allow empty</span><span>{{ plan.allowEmpty }}</span>
          <span class="k">no changes</span><span>{{ plan.noChanges }}</span>
          <span class="k">applyable</span><span>{{ plan.applyable }}</span>
        </div>
      </EvaCard>

      <EvaAlert v-if="(plan.blocking || []).length" tone="critical" title="blocking">
        <div v-for="(b, i) in plan.blocking" :key="i"><b>{{ b.code }}</b>: {{ b.message }}<span v-if="b.checkIds && b.checkIds.length"> ({{ b.checkIds.join(", ") }})</span></div>
      </EvaAlert>
      <EvaAlert v-if="(plan.warnings || []).length" tone="warning" title="warnings">
        <div v-for="(w, i) in plan.warnings" :key="i">{{ w }}</div>
      </EvaAlert>

      <EvaCard title="diff summary">
        <div class="pulse">
          <EvaStat label="added" :value="diff.counts ? diff.counts.added : 0" tone="mint" />
          <EvaStat label="modified" :value="diff.counts ? diff.counts.modified : 0" tone="amber" />
          <EvaStat label="deleted" :value="diff.counts ? diff.counts.deleted : 0" tone="alert" />
          <EvaStat label="total changes" :value="diff.totalChanges || 0" />
          <EvaStat label="delta bytes" :value="diff.deltaBytes || 0" />
        </div>
        <p class="muted">base {{ diff.baseRevision }} ({{ diff.baseBytes }} B) → head {{ diff.headRevision }} ({{ diff.headBytes }} B)<span v-if="diff.truncated"> · truncated</span></p>
        <EvaTable :columns="diffColumns" :rows="diff.files || []" row-key="path" empty="no changed files">
          <template #cell-change="{ row }"><EvaStatus :state="row.change === 'added' ? 'success' : row.change === 'deleted' ? 'failure' : 'queued'" :label="row.change" /></template>
          <template #cell-baseHash="{ row }"><span class="ds-mono">{{ row.baseHash || '—' }}</span></template>
          <template #cell-newHash="{ row }"><span class="ds-mono">{{ row.newHash || '—' }}</span></template>
        </EvaTable>
      </EvaCard>

      <EvaCard title="validation">
        <div class="keyvals">
          <span class="k">policy</span><span>{{ validation.policy }}</span>
          <span class="k">outcome</span><span><EvaStatus :state="validation.outcome === 'passed' ? 'success' : validation.outcome === 'failed' ? 'failure' : 'skipped'" :label="validation.outcome || 'unknown'" /></span>
          <span class="k">revision</span><span class="ds-mono">{{ validation.revision }}</span>
          <span class="k">overridden</span><span>{{ validation.overridden }}</span>
        </div>
        <EvaAlert v-if="validation.override" tone="warning" title="override applied">
          {{ validation.override.actor }}: {{ validation.override.reason }}
        </EvaAlert>
        <EvaTable :columns="checkColumns" :rows="validation.checks || []" empty="no validation checks">
          <template #cell-status="{ row }"><EvaStatus :state="row.status === 'passed' ? 'success' : row.status === 'failed' ? 'failure' : 'skipped'" :label="row.status" /></template>
        </EvaTable>
      </EvaCard>

      <EvaCard title="provenance">
        <p class="muted">complete: {{ provenance.complete }} · recorded provenance: {{ (provenance.recordedProvenance || []).length }}</p>
        <EvaTable :columns="provenanceColumns" :rows="provenance.producerJobs || []" row-key="jobId" empty="no producer jobs">
          <template #cell-eligible="{ row }"><EvaStatus :state="row.eligible ? 'success' : 'failure'" :label="row.eligible ? 'eligible' : 'ineligible'" /></template>
          <template #cell-blocking="{ row }">{{ (row.blockingReasons || []).join(", ") || "—" }}</template>
        </EvaTable>
        <EvaAlert v-if="(provenance.unavailable || []).length" tone="warning" title="provenance gaps">
          <div v-for="(g, i) in provenance.unavailable" :key="i">{{ g.item }} {{ g.id }}: {{ g.reason }}</div>
        </EvaAlert>
      </EvaCard>

      <EvaCard title="downstream">
        <p class="muted">direct {{ downstreamSummary.direct || 0 }} · downstream {{ downstreamSummary.downstream || 0 }} · will trigger {{ downstreamSummary.willTrigger || 0 }} · estimated jobs {{ downstreamSummary.estimatedJobs || 0 }}<span v-if="downstreamSummary.inconsistent"> · inconsistent {{ downstreamSummary.inconsistent }}</span></p>
        <EvaTable :columns="downstreamColumns" :rows="downstream" row-key="pipeline" empty="no downstream pipelines">
          <template #cell-willTrigger="{ row }">{{ row.willTrigger }}</template>
          <template #cell-inconsistent="{ row }">{{ row.inconsistent ? (row.inconsistentReason || "inconsistent") : "—" }}</template>
        </EvaTable>
      </EvaCard>

      <EvaCard title="delivery preview">
        <div class="keyvals">
          <span class="k">notify</span><span>{{ delivery.notify }}</span>
          <span class="k">action</span><span>{{ delivery.action }}</span>
          <span class="k">key</span><span class="ds-mono">{{ delivery.key }}</span>
          <span class="k">existing</span><span>{{ delivery.existing }} {{ delivery.existingState || "" }}</span>
          <span class="k">reason</span><span>{{ delivery.reason || "—" }}</span>
        </div>
      </EvaCard>
    </div>
  `,
};

export default {
  name: "Dataset",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable, EvaTabs, PlanDetails },
  props: {
    repo: { type: String, required: true },
    ref: { type: String, required: true },
    tab: { type: String, default: "browse" },
    qs: { type: String, default: "" },
  },
  data: () => ({
    seq: 0,
    loadedKey: "",
    revisionRepo: "",
    revisionRef: "",
    tabs: DATASET_TABS,
    copied: "",
    copyTimer: null,

    overview: null,
    overviewErr: "",

    browseColumns: FILE_COLUMNS,
    changeColumns: CHANGE_COLUMNS,
    lineageColumns: LINEAGE_COLUMNS,
    producerColumns: PRODUCER_COLUMNS,
    bindingColumns: BINDING_COLUMNS,
    evalColumns: EVAL_COLUMNS,
    historyColumns: HISTORY_COLUMNS,
    promoColumns: PROMO_COLUMNS,
    consumerColumns: CONSUMER_COLUMNS,

    prefix: "",
    sort: "path",
    browseOffset: 0,
    browseLimit: 50,
    files: null,
    filesErr: "",

    previewPath: "",
    previewRev: "",
    file: null,
    fileErr: "",

    compareFrom: "",
    compareTo: "",
    compareOffset: 0,
    compare: null,
    compareMode: "",
    compareErr: "",

    lineage: null,
    lineageErr: "",

    quality: null,
    qualityErr: "",
    jobReportId: "",
    jobReport: null,
    jobReportErr: "",

    historyOffset: 0,
    history: null,
    historyErr: "",
    promotions: [],
    promoErr: "",

    consumers: null,
    consumersErr: "",
    expanded: {},

    promoteDest: "",
    promotePolicy: "",
    promoteAllowEmpty: false,
    promoteMaxDiff: "",
    promoteOverrideOn: false,
    promoteOverrideActor: "",
    promoteOverrideReason: "",
    promoteLoading: false,
    promotePlan: null,
    promotePlanReview: null,
    promoteErr: null,
    promoteKey: "",
    promoteConfirm: false,
    promoteApplying: false,
    promoteRecord: null,
    promoteRecordErr: null,
    promoteByKeyBusy: false,
    promoteCanWrite: true,

    rollbackDest: "",
    rollbackPromoId: "",
    rollbackPolicy: "",
    rollbackDownstream: "none",
    rollbackAllowEmpty: false,
    rollbackLoading: false,
    rollbackPlan: null,
    rollbackPlanReview: null,
    rollbackErr: null,
    rollbackKey: "",
    rollbackConfirm: false,
    rollbackApplying: false,
    rollbackRecord: null,
    rollbackRecordErr: null,
    rollbackByKeyBusy: false,
    rollbackCanWrite: true,
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.ref + "\0" + this.tab + "\0" + this.qs; },
    tabItems() {
      const ov = this.overview;
      return this.tabs.map((t) => {
        const item = { value: t.value, label: t.label };
        if (!ov) return item;
        if (t.value === "browse") item.badge = ov.files ? ov.files.count : undefined;
        if (t.value === "quality") item.badge = ov.quality ? ov.quality.state : undefined;
        if (t.value === "consumers") item.badge = ov.consumers ? ov.consumers.total : undefined;
        return item;
      });
    },
    previewColumns() {
      if (!this.file || !this.file.preview || this.file.preview.kind !== "table") return [];
      const cols = this.file.preview.columns || [];
      return [{ label: "#", key: "idx" }].concat(cols.map((c, i) => ({ label: c, key: "c" + i })));
    },
    compareSummary() {
      if (!this.compare) return {};
      return this.compare.summary || {};
    },
    compareChanges() { return this.compare && this.compare.changes ? this.compare.changes : []; },
    compareTargetCommit() {
      if (!this.compare) return "";
      if (this.compare.to && this.compare.to.commit) return this.compare.to.commit;
      if (this.compare.revision && this.compare.revision.commit) return this.compare.revision.commit;
      return "";
    },
    promoteOverride() {
      if (!this.promoteOverrideOn) return null;
      return {
        actor: String(this.promoteOverrideActor || "").trim(),
        reason: String(this.promoteOverrideReason || "").trim(),
      };
    },
    promoteCli() {
      return promotionCliCommand(this.promotePlan, this.promoteKey || "<idempotency-key>", {
        source: this.promotePlanReview ? this.promotePlanReview.source : "",
        override: this.promotePlanReview ? this.promotePlanReview.override : null,
      });
    },
    rollbackCli() {
      return promotionCliCommand(this.rollbackPlan, this.rollbackKey || "<idempotency-key>", {
        promotionId: this.rollbackPlanReview ? this.rollbackPlanReview.promotionId : "",
      });
    },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() {
    this.seq++;
    if (this.copyTimer) clearTimeout(this.copyTimer);
  },
  methods: {
    async onRouteChange() {
      const s = ++this.seq;
      const q = parseDatasetQuery(this.qs);
      const key = this.repo + "\0" + this.ref;
      if (this.loadedKey !== key || !this.overview) {
        this.loadedKey = key;
        this.revisionRepo = this.repo;
        this.revisionRef = this.ref;
        this.resetTabState();
        await this.loadOverview(s);
        if (s !== this.seq) return;
      }
      this.applyTabQuery(q);
      await this.loadTab(s);
    },
    resetTabState() {
      this.overview = null;
      this.overviewErr = "";
      this.files = null; this.filesErr = "";
      this.file = null; this.fileErr = "";
      this.compare = null; this.compareErr = ""; this.compareMode = "";
      this.lineage = null; this.lineageErr = "";
      this.quality = null; this.qualityErr = "";
      this.jobReportId = ""; this.jobReport = null; this.jobReportErr = "";
      this.history = null; this.historyErr = ""; this.promotions = []; this.promoErr = "";
      this.consumers = null; this.consumersErr = ""; this.expanded = {};
      this.promoteDest = "";
      this.promotePolicy = ""; this.promoteAllowEmpty = false; this.promoteMaxDiff = "";
      this.promoteOverrideOn = false; this.promoteOverrideActor = ""; this.promoteOverrideReason = "";
      this.promotePlan = null; this.promotePlanReview = null; this.promoteErr = null;
      this.promoteKey = ""; this.promoteConfirm = false; this.promoteRecord = null;
      this.promoteRecordErr = null; this.promoteCanWrite = true;
      this.rollbackDest = ""; this.rollbackPromoId = "";
      this.rollbackPolicy = ""; this.rollbackDownstream = "none"; this.rollbackAllowEmpty = false;
      this.rollbackPlan = null; this.rollbackPlanReview = null; this.rollbackErr = null;
      this.rollbackKey = ""; this.rollbackConfirm = false; this.rollbackRecord = null;
      this.rollbackRecordErr = null; this.rollbackCanWrite = true;
    },
    applyTabQuery(q) {
      this.prefix = q.prefix || "";
      this.sort = q.sort === "size" ? "size" : "path";
      this.browseOffset = Math.max(0, parseInt(q.offset || "0", 10) || 0);
      const lim = parseInt(q.limit || "50", 10);
      this.browseLimit = lim > 0 ? Math.min(lim, 1000) : 50;
      this.previewPath = q.path || "";
      this.previewRev = q.rev || "";
      this.compareFrom = q.from || "";
      this.compareTo = q.to || "";
      this.compareOffset = Math.max(0, parseInt(q.coffset || "0", 10) || 0);
      this.historyOffset = Math.max(0, parseInt(q.hoffset || "0", 10) || 0);
    },
    async loadOverview(s) {
      try {
        const ov = await api("/datasets/overview?repo=" + encodeURIComponent(this.repo) + "&ref=" + encodeURIComponent(this.ref));
        if (s !== this.seq) return;
        this.overview = ov;
        this.overviewErr = "";
        const dest = (ov.promotion && ov.promotion.destination) ||
          (ov.revision.repo + "@" + (ov.revision.branch || "master"));
        if (!this.promoteDest) this.promoteDest = dest;
        if (!this.rollbackDest) this.rollbackDest = dest;
      } catch (e) {
        if (s !== this.seq) return;
        this.overview = null;
        this.overviewErr = String(e.message || e);
      }
    },
    async loadTab(s) {
      switch (this.tab) {
        case "browse": await this.loadFiles(s); break;
        case "preview": await this.loadPreview(s); break;
        case "compare": await this.loadCompare(s); break;
        case "lineage": await this.loadLineage(s); break;
        case "quality": await this.loadQuality(s); break;
        case "history": await this.loadHistory(s); break;
        case "consumers": await this.loadConsumers(s); break;
        default: break;
      }
    },
    navigateTo(tab, query) {
      const h = datasetHref(this.repo, this.ref, tab, query || {});
      if (window.location.hash === h) {
        this.onRouteChange();
        return;
      }
      window.location.hash = h;
    },
    goTab(tab) {
      if (tab === this.tab) return;
      window.location.hash = datasetHref(this.repo, this.ref, tab);
    },
    goRevision() {
      const repo = String(this.revisionRepo || this.repo).trim();
      const ref = String(this.revisionRef || this.ref).trim();
      if (!repo || !ref) return;
      window.location.hash = datasetHref(repo, ref, "browse");
    },
    hrefFor(repo, ref, tab) { return datasetHref(repo, ref, tab || this.tab); },
    fileHref(path, rev) { return datasetFileHref(this.repo, this.ref, path, rev); },
    fmtBytes(n) { return formatBytes(n); },
    shortHashH(h) { return shortHash(h); },
    traceHref() {
      const rev = this.previewRev || this.ref;
      return "/api/v1/datasets/trace?repo=" + encodeURIComponent(this.repo) +
        "&ref=" + encodeURIComponent(rev) + "&path=" + encodeURIComponent(this.previewPath);
    },
    copyText(text, key) {
      const mark = () => {
        this.copied = key || text;
        if (this.copyTimer) clearTimeout(this.copyTimer);
        this.copyTimer = setTimeout(() => { this.copied = ""; }, 1500);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(String(text || "")).then(mark).catch(() => {});
      } else {
        mark();
      }
    },
    qualityTone(outcome) {
      switch (outcome) {
        case "passed": return "success";
        case "failed": case "quarantined": case "quarantine_failed": case "unavailable": return "failure";
        case "warned": return "queued";
        default: return "skipped";
      }
    },
    // ---- Browse ----
    async loadFiles(s) {
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", this.ref);
      if (this.prefix) p.set("prefix", this.prefix);
      p.set("sort", this.sort);
      p.set("limit", String(this.browseLimit));
      if (this.browseOffset > 0) p.set("offset", String(this.browseOffset));
      try {
        const data = await api("/datasets/files?" + p.toString());
        if (s !== this.seq) return;
        this.files = data;
        this.filesErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.files = null;
        this.filesErr = String(e.message || e);
      }
    },
    applyBrowse(offset) {
      const { prefix, sort, limit } = this;
      this.navigateTo("browse", {
        prefix: String(prefix || "").trim(),
        sort: sort === "size" ? "size" : "",
        offset: offset > 0 ? offset : "",
        limit: limit !== 50 ? limit : "",
      });
    },
    browsePage(delta) {
      const next = Math.max(0, this.browseOffset + delta * this.browseLimit);
      this.applyBrowse(next);
    },
    // ---- Preview ----
    openPreviewPath() {
      if (!this.previewPath) return;
      this.navigateTo("preview", { path: this.previewPath });
    },
    async loadPreview(s) {
      if (!this.previewPath) {
        this.file = null; this.fileErr = "";
        return;
      }
      const rev = this.previewRev || this.ref;
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", rev);
      p.set("path", this.previewPath);
      try {
        const data = await api("/datasets/file?" + p.toString());
        if (s !== this.seq) return;
        this.file = data;
        this.fileErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.file = null;
        this.fileErr = String(e.message || e);
      }
    },
    previewRows() {
      if (!this.file || !this.file.preview || this.file.preview.kind !== "table") return [];
      const rows = this.file.preview.rows || [];
      return rows.map((r, idx) => {
        const o = { idx: idx + 1 };
        for (let i = 0; i < r.length; i++) o["c" + i] = r[i];
        return o;
      });
    },
    previewJson() {
      if (!this.file || !this.file.preview) return "";
      try { return JSON.stringify(this.file.preview.value, null, 2); } catch { return String(this.file.preview.value); }
    },
    showImage() {
      if (!this.file) return false;
      const ct = String(this.file.contentType || "").toLowerCase();
      return this.file.previewAvailable && ct.indexOf("image/") === 0 && ct !== "image/svg+xml" &&
        this.file.size <= 2 * 1024 * 1024 && !!this.file.rawPath;
    },
    // ---- Compare ----
    compareDefaultTo() { return this.overview ? this.overview.revision.commit : this.ref; },
    applyCompare() {
      this.navigateTo("compare", {
        from: String(this.compareFrom || "").trim(),
        to: String(this.compareTo || "").trim(),
      });
    },
    comparePage(delta) {
      const step = this.compare && this.compare.limit ? this.compare.limit : 100;
      let next;
      if (delta > 0) {
        next = this.compare && this.compare.nextOffset !== undefined && this.compare.nextOffset !== null
          ? this.compare.nextOffset : this.compareOffset + step;
      } else {
        next = Math.max(0, this.compareOffset - step);
      }
      this.navigateTo("compare", {
        from: String(this.compareFrom || "").trim(),
        to: String(this.compareTo || "").trim(),
        coffset: next > 0 ? next : "",
      });
    },
    async loadCompare(s) {
      const from = this.compareFrom;
      const to = this.compareTo || this.compareDefaultTo();
      const p = new URLSearchParams();
      p.set("limit", "100");
      if (this.compareOffset > 0) p.set("offset", String(this.compareOffset));
      try {
        let data;
        if (!from) {
          p.set("repo", this.repo);
          p.set("ref", to);
          data = await api("/datasets/changed-files?" + p.toString());
          if (s !== this.seq) return;
          this.compareMode = "changed";
        } else {
          p.set("fromRepo", this.repo);
          p.set("fromRef", from);
          p.set("toRepo", this.repo);
          p.set("toRef", to);
          data = await api("/datasets/diff?" + p.toString());
          if (s !== this.seq) return;
          this.compareMode = "diff";
        }
        this.compare = data;
        this.compareErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.compare = null;
        this.compareErr = String(e.message || e);
      }
    },
    changeDelta(row) {
      const oldS = row.oldSize === undefined || row.oldSize === null ? 0 : row.oldSize;
      const newS = row.newSize === undefined || row.newSize === null ? 0 : row.newSize;
      const d = newS - oldS;
      return (d > 0 ? "+" : "") + d;
    },
    // ---- Lineage ----
    async loadLineage(s) {
      try {
        const data = await api("/datasets/lineage?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.ref) + "&filesLimit=50");
        if (s !== this.seq) return;
        this.lineage = data;
        this.lineageErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.lineage = null;
        this.lineageErr = String(e.message || e);
      }
    },
    // ---- Quality ----
    async loadQuality(s) {
      try {
        const data = await api("/datasets/quality?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.ref));
        if (s !== this.seq) return;
        this.quality = data;
        this.qualityErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.quality = null;
        this.qualityErr = String(e.message || e);
      }
    },
    async loadJobReport(id) {
      this.jobReportId = id;
      this.jobReport = null;
      this.jobReportErr = "";
      try {
        this.jobReport = await api("/jobs/" + encodeURIComponent(id) + "/quality");
      } catch (e) {
        this.jobReportErr = String(e.message || e);
      }
    },
    closeJobReport() {
      this.jobReportId = "";
      this.jobReport = null;
      this.jobReportErr = "";
    },
    // ---- History ----
    async loadHistory(s) {
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", this.ref);
      p.set("limit", "50");
      if (this.historyOffset > 0) p.set("offset", String(this.historyOffset));
      try {
        const data = await api("/datasets/history?" + p.toString());
        if (s !== this.seq) return;
        this.history = data;
        this.historyErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.history = null;
        this.historyErr = String(e.message || e);
      }
      const ov = this.overview;
      const dest = (ov && ov.promotion && ov.promotion.destination) ||
        (this.repo + "@" + (ov && ov.revision && ov.revision.branch ? ov.revision.branch : "master"));
      try {
        const list = await api("/promotions?destination=" + encodeURIComponent(dest) + "&limit=50");
        if (s !== this.seq) return;
        this.promotions = (list && list.promotions) || [];
        this.promoErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.promotions = [];
        this.promoErr = String(e.message || e);
      }
    },
    historyPage(delta) {
      const step = 50;
      const next = Math.max(0, this.historyOffset + delta * step);
      this.navigateTo("history", { hoffset: next > 0 ? next : "" });
    },
    // ---- Consumers ----
    async loadConsumers(s) {
      try {
        const data = await api("/datasets/consumers?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.ref));
        if (s !== this.seq) return;
        this.consumers = data;
        this.consumersErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.consumers = null;
        this.consumersErr = String(e.message || e);
      }
    },
    toggleJobs(pipeline) {
      this.expanded = Object.assign({}, this.expanded, { [pipeline]: !this.expanded[pipeline] });
    },
    consumerJobs(row) { return row && row.jobs ? row.jobs : []; },
    // ---- Promote ----
    setActionError(target, e) {
      const status = e && e.status ? e.status : 0;
      const code = e && e.code ? e.code : "";
      const message = String((e && e.message) || e || "request failed");
      const detail = e && e.detail ? e.detail : null;
      if (target === "promote") {
        this.promoteErr = { status, code, message, detail };
        if (status === 401) this.promoteCanWrite = false;
      } else {
        this.rollbackErr = { status, code, message, detail };
        if (status === 401) this.rollbackCanWrite = false;
      }
    },
    promoteFormOpts() {
      if (!this.overview) return null;
      if (this.promoteOverrideOn && (!this.promoteOverrideActor.trim() || !this.promoteOverrideReason.trim())) {
        this.promoteErr = { status: 0, code: "invalid_override", message: "override requires both actor and reason" };
        return null;
      }
      const dest = String(this.promoteDest || "").trim();
      if (!dest) {
        this.promoteErr = { status: 0, code: "invalid_request", message: "destination is required" };
        return null;
      }
      return {
        action: "promote",
        source: this.overview.revision.repo + "@" + this.overview.revision.commit,
        destination: dest,
        validationPolicy: this.promotePolicy,
        allowEmpty: this.promoteAllowEmpty,
        maxDiffFiles: this.promoteMaxDiff,
        override: this.promoteOverride,
      };
    },
    async previewPromote() {
      const opts = this.promoteFormOpts();
      if (!opts) return;
      this.promoteLoading = true;
      try {
        const plan = await promotionPost("/promotions/plan", promotionPlanPayload(opts));
        this.promotePlan = plan;
        this.promotePlanReview = opts;
        this.promoteErr = null;
        this.promoteKey = "";
        this.promoteConfirm = false;
        this.promoteRecord = null;
        this.promoteRecordErr = null;
      } catch (e) {
        this.promotePlan = null;
        this.promotePlanReview = null;
        this.setActionError("promote", e);
      } finally {
        this.promoteLoading = false;
      }
    },
    openPromoteConfirm() {
      if (!this.promotePlan || !this.promotePlan.applyable || this.promoteApplying || !this.promoteCanWrite) return;
      if (!this.promoteKey) this.promoteKey = newIdempotencyKey();
      this.promoteConfirm = true;
      this.promoteRecordErr = null;
    },
    cancelPromoteConfirm() { this.promoteConfirm = false; },
    async applyPromote() {
      if (!this.promotePlan || !this.promotePlanReview || !this.promoteKey || this.promoteApplying) return;
      this.promoteApplying = true;
      this.promoteRecordErr = null;
      try {
        const body = promotionApplyPayload(this.promotePlan, this.promoteKey, {
          source: this.promotePlanReview.source,
          promotionId: this.promotePlanReview.promotionId,
          override: this.promotePlanReview.override,
        });
        const rec = await promotionPost("/promotions", body);
        this.promoteRecord = rec;
        this.promoteConfirm = false;
        this.promoteErr = null;
        this.promoteRecordErr = null;
        this.refreshAfterApply();
      } catch (e) {
        this.promoteRecordErr = {
          status: e.status || 0, code: e.code || "",
          message: String(e.message || e), detail: e.detail || null,
        };
        if (e.status === 401) this.promoteCanWrite = false;
      } finally {
        this.promoteApplying = false;
      }
    },
    async recoverPromoteByKey() {
      if (!this.promoteKey || this.promoteByKeyBusy) return;
      this.promoteByKeyBusy = true;
      try {
        const rec = await api("/promotions/by-key/" + encodeURIComponent(this.promoteKey));
        this.promoteRecord = rec;
        this.promoteConfirm = false;
        this.promoteRecordErr = null;
        this.refreshAfterApply();
      } catch (e) {
        this.promoteRecordErr = {
          status: e.status || 0, code: e.code || "",
          message: String(e.message || e), detail: e.detail || null,
        };
      } finally {
        this.promoteByKeyBusy = false;
      }
    },
    // ---- Rollback ----
    rollbackFormOpts() {
      const dest = String(this.rollbackDest || "").trim();
      if (!dest) {
        this.rollbackErr = { status: 0, code: "invalid_request", message: "destination is required" };
        return null;
      }
      return {
        action: "rollback",
        destination: dest,
        promotionId: String(this.rollbackPromoId || "").trim(),
        validationPolicy: this.rollbackPolicy,
        downstreamPolicy: this.rollbackDownstream,
        allowEmpty: this.rollbackAllowEmpty,
      };
    },
    async previewRollback() {
      const opts = this.rollbackFormOpts();
      if (!opts) return;
      this.rollbackLoading = true;
      try {
        const plan = await promotionPost("/promotions/plan", promotionPlanPayload(opts));
        this.rollbackPlan = plan;
        this.rollbackPlanReview = opts;
        this.rollbackErr = null;
        this.rollbackKey = "";
        this.rollbackConfirm = false;
        this.rollbackRecord = null;
        this.rollbackRecordErr = null;
      } catch (e) {
        this.rollbackPlan = null;
        this.rollbackPlanReview = null;
        this.setActionError("rollback", e);
      } finally {
        this.rollbackLoading = false;
      }
    },
    openRollbackConfirm() {
      if (!this.rollbackPlan || !this.rollbackPlan.applyable || this.rollbackApplying || !this.rollbackCanWrite) return;
      if (!this.rollbackKey) this.rollbackKey = newIdempotencyKey();
      this.rollbackConfirm = true;
      this.rollbackRecordErr = null;
    },
    cancelRollbackConfirm() { this.rollbackConfirm = false; },
    async applyRollback() {
      if (!this.rollbackPlan || !this.rollbackPlanReview || !this.rollbackKey || this.rollbackApplying) return;
      this.rollbackApplying = true;
      this.rollbackRecordErr = null;
      try {
        const body = promotionApplyPayload(this.rollbackPlan, this.rollbackKey, {
          promotionId: this.rollbackPlanReview.promotionId,
        });
        const rec = await promotionPost("/promotions", body);
        this.rollbackRecord = rec;
        this.rollbackConfirm = false;
        this.rollbackErr = null;
        this.rollbackRecordErr = null;
        this.refreshAfterApply();
      } catch (e) {
        this.rollbackRecordErr = {
          status: e.status || 0, code: e.code || "",
          message: String(e.message || e), detail: e.detail || null,
        };
        if (e.status === 401) this.rollbackCanWrite = false;
      } finally {
        this.rollbackApplying = false;
      }
    },
    async recoverRollbackByKey() {
      if (!this.rollbackKey || this.rollbackByKeyBusy) return;
      this.rollbackByKeyBusy = true;
      try {
        const rec = await api("/promotions/by-key/" + encodeURIComponent(this.rollbackKey));
        this.rollbackRecord = rec;
        this.rollbackConfirm = false;
        this.rollbackRecordErr = null;
        this.refreshAfterApply();
      } catch (e) {
        this.rollbackRecordErr = {
          status: e.status || 0, code: e.code || "",
          message: String(e.message || e), detail: e.detail || null,
        };
      } finally {
        this.rollbackByKeyBusy = false;
      }
    },
    refreshAfterApply() {
      const s = this.seq;
      this.loadOverview(s);
      if (this.tab === "history") this.loadHistory(s);
    },
    recordTone(rec) {
      if (!rec) return "queued";
      if (rec.status === "completed") return "success";
      if (rec.status === "noop") return "queued";
      return "failure";
    },
  },
  template: `
    <div>
      <div class="breadcrumb">
        <a href="#/flow">flow</a> / <a href="#/jobs">jobs</a> / dataset
        <b>{{ repo }}@{{ ref }}</b>
      </div>

      <form class="ds-toolbar" aria-label="dataset revision" @submit.prevent="goRevision">
        <input class="ds-input" v-model="revisionRepo" placeholder="repo" aria-label="repository">
        <span class="muted">@</span>
        <input class="ds-input" v-model="revisionRef" placeholder="ref" aria-label="revision">
        <EvaButton size="sm" tone="amber" type="submit">go</EvaButton>
        <template v-if="overview">
          <a v-if="overview.commit.parentId" class="pill link" :href="hrefFor(overview.revision.repo, overview.commit.parentId, tab)">prev revision</a>
          <a v-if="overview.revision.kind !== 'branch' && overview.revision.branch" class="pill link" :href="hrefFor(overview.revision.repo, overview.revision.branch, tab)">branch head</a>
        </template>
      </form>

      <EvaAlert v-if="overviewErr" tone="critical" title="dataset">{{ overviewErr }}</EvaAlert>

      <template v-if="overview">
        <EvaSection>
          <template #title>
            {{ overview.revision.repo }}@{{ overview.revision.ref }}
            <EvaStatus :state="overview.revision.kind === 'branch' ? 'success' : overview.revision.kind === 'tag' ? 'queued' : 'skipped'" :label="overview.revision.kind" />
          </template>
          <template #actions>
            <EvaButton size="sm" @click="copyText(overview.revision.repo + '@' + overview.revision.ref, 'ref')">{{ copied === 'ref' ? 'copied' : 'copy ref' }}</EvaButton>
            <EvaButton size="sm" @click="copyText(overview.revision.commit, 'commit')">{{ copied === 'commit' ? 'copied' : 'copy commit' }}</EvaButton>
          </template>
          <EvaCard dense>
            <div class="keyvals">
              <span class="k">commit</span><span class="ds-mono">{{ overview.revision.commit }}</span>
              <span class="k">branch</span><span>{{ overview.revision.branch || "—" }}<span v-if="overview.revision.tag"> · tag {{ overview.revision.tag }}</span></span>
              <span class="k">created</span><span>{{ fmtTime(overview.commit.createdAt) }}</span>
              <span class="k">description</span><span>{{ overview.commit.description || "—" }}</span>
              <span class="k">lifecycle</span><span>{{ overview.commit.lifecycle }}<span v-if="overview.commit.lifecycleReason"> — {{ overview.commit.lifecycleReason }}</span></span>
              <span class="k">parent</span><span class="ds-mono">{{ overview.commit.parentId || "—" }}</span>
              <span class="k">files</span><span>{{ overview.files.count }} files · {{ fmtBytes(overview.files.totalBytes) }}</span>
              <span class="k">changed</span><span v-if="overview.changedFiles.hasBase">+{{ overview.changedFiles.summary.added }} ~{{ overview.changedFiles.summary.modified }} -{{ overview.changedFiles.summary.deleted }} ({{ overview.changedFiles.summary.totalChanges }} total)</span><span v-else class="muted">no base revision</span>
              <span class="k">quality</span><span><EvaStatus :state="qualityTone(overview.quality.state)" :label="overview.quality.state" /> <span class="muted">{{ overview.quality.producerJobs }} producer job(s), {{ overview.quality.qualityReports }} report(s)<template v-if="overview.quality.quarantined"> · quarantined</template></span></span>
              <span class="k">consumers</span><span>{{ overview.consumers.total }} (direct {{ overview.consumers.direct }}, downstream {{ overview.consumers.downstream }}, stopped {{ overview.consumers.stopped }}, blocked {{ overview.consumers.blocked }})</span>
              <span class="k">promotion</span><span>{{ overview.promotion.destination }}<template v-if="overview.promotion.latestStatus"> · latest {{ overview.promotion.latestStatus }}</template><template v-if="overview.promotion.rollbackAvailable"> · rollback available</template></span>
            </div>
          </EvaCard>
          <EvaAlert v-if="overview.truncated" tone="warning" title="truncated">Some bounded overview summaries were cut; open the matching tab for detail.</EvaAlert>
          <EvaAlert v-if="(overview.gaps || []).length" tone="warning" title="overview gaps">
            <div v-for="(g, i) in overview.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
          </EvaAlert>
        </EvaSection>

        <EvaTabs :model-value="tab" :items="tabItems" aria-label="dataset views" @update:modelValue="goTab">
          <!-- Browse -->
          <div v-if="tab === 'browse'">
            <EvaSection title="Browse files">
              <template #actions>
                <form class="ds-toolbar" aria-label="browse files filter" @submit.prevent="applyBrowse(0)">
                  <input class="ds-input" v-model="prefix" placeholder="literal prefix" aria-label="prefix">
                  <select class="filter" v-model="sort" aria-label="sort order">
                    <option value="path">sort: path</option>
                    <option value="size">sort: size</option>
                  </select>
                  <EvaButton size="sm" tone="amber" type="submit">filter</EvaButton>
                </form>
              </template>
              <EvaAlert v-if="filesErr" tone="critical" title="files">{{ filesErr }}</EvaAlert>
              <EvaAlert v-if="files && files.truncated" tone="warning" title="truncated">file listing was truncated</EvaAlert>
              <EvaAlert v-if="files && (files.gaps || []).length" tone="warning" title="gaps">
                <div v-for="(g, i) in files.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
              </EvaAlert>
              <template v-if="files">
                <p class="muted">{{ files.total }} file(s) · prefix {{ files.prefix || "(all)" }} · sort {{ files.sort }} · offset {{ files.offset }}</p>
                <EvaTable :columns="browseColumns" :rows="files.files || []" row-key="path" empty="no files">
                  <template #cell-path="{ row }"><a :href="fileHref(row.path, overview.revision.commit)">{{ row.path }}</a></template>
                  <template #cell-size="{ row }">{{ fmtBytes(row.size) }}</template>
                  <template #cell-hash="{ row }"><span class="ds-mono" :title="row.hash">{{ shortHashH(row.hash) }}</span></template>
                </EvaTable>
                <div class="pager">
                  <EvaButton size="sm" :disabled="files.offset <= 0" @click="browsePage(-1)">prev</EvaButton>
                  <span class="muted">offset {{ files.offset }} / {{ files.total }}</span>
                  <EvaButton size="sm" :disabled="!files.hasMore" @click="browsePage(1)">next</EvaButton>
                </div>
              </template>
              <p v-else-if="!filesErr" class="muted">loading files…</p>
            </EvaSection>
          </div>

          <!-- Preview -->
          <div v-if="tab === 'preview'">
            <EvaSection title="File preview">
              <template #actions>
                <form class="ds-toolbar" aria-label="preview file" @submit.prevent="openPreviewPath">
                  <input class="ds-input" v-model="previewPath" placeholder="file path" aria-label="file path">
                  <EvaButton size="sm" tone="amber" type="submit">preview</EvaButton>
                </form>
              </template>
              <EvaAlert v-if="fileErr" tone="critical" title="preview">{{ fileErr }}</EvaAlert>
              <template v-if="file">
                <EvaCard dense>
                  <div class="keyvals">
                    <span class="k">path</span><span class="ds-mono">{{ file.path }}<template v-if="previewRev"> @ {{ previewRev }}</template></span>
                    <span class="k">size</span><span>{{ fmtBytes(file.size) }} ({{ file.size }} B)</span>
                    <span class="k">type</span><span>{{ file.contentType || "unknown" }}</span>
                    <span class="k">hash</span><span class="ds-mono">{{ file.hash || "—" }}</span>
                    <span class="k">available</span><span>{{ file.previewAvailable }}<span v-if="file.reason"> · {{ file.reason }}</span></span>
                    <span class="k">links</span>
                    <span>
                      <a v-if="file.rawPath" :href="file.rawPath + '?download=true'" target="_blank" rel="noopener">raw download</a>
                      <span class="muted"> · </span>
                      <a :href="traceHref()" target="_blank" rel="noopener">trace JSON</a>
                    </span>
                  </div>
                </EvaCard>
                <EvaAlert v-if="(file.gaps || []).length" tone="warning" title="gaps">
                  <div v-for="(g, i) in file.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
                </EvaAlert>
                <template v-if="file.previewAvailable && file.preview">
                  <EvaAlert v-if="file.preview.truncated" tone="warning" title="truncated">preview truncated by {{ file.preview.truncation || 'bounds' }}</EvaAlert>
                  <EvaAlert v-if="file.preview.reason" tone="info" title="preview note">{{ file.preview.reason }}</EvaAlert>
                  <div v-if="file.preview.kind === 'text'" class="logs">{{ file.preview.text }}</div>
                  <pre v-else-if="file.preview.kind === 'json'" class="json">{{ previewJson() }}</pre>
                  <div v-else-if="file.preview.kind === 'table'" class="ds-table-wrap">
                    <table v-if="previewRows().length" :aria-label="'preview rows for ' + file.path">
                      <thead><tr><th v-for="col in previewColumns" :key="col.key">{{ col.label }}</th></tr></thead>
                      <tbody>
                        <tr v-for="row in previewRows()" :key="row.idx">
                          <td v-for="col in previewColumns" :key="col.key">{{ row[col.key] }}</td>
                        </tr>
                      </tbody>
                    </table>
                    <p v-else class="muted">no rows</p>
                  </div>
                  <div v-else-if="file.preview.kind === 'image'">
                    <img v-if="showImage()" :src="file.rawPath" :alt="file.path" class="ds-image">
                    <p v-if="!showImage()" class="muted">image metadata only ({{ file.contentType }}, {{ fmtBytes(file.size) }})</p>
                  </div>
                  <div v-else class="logs">{{ file.preview.kind }} — metadata only</div>
                </template>
                <EvaAlert v-else tone="warning" title="no preview">{{ file.reason || "preview unavailable" }}</EvaAlert>
              </template>
              <p v-else-if="!fileErr" class="muted">select a file from Browse or enter a path above</p>
            </EvaSection>
          </div>

          <!-- Compare -->
          <div v-if="tab === 'compare'">
            <EvaSection title="Compare revisions">
              <template #actions>
                <form class="ds-toolbar" aria-label="compare revisions" @submit.prevent="applyCompare">
                  <input class="ds-input" v-model="compareFrom" placeholder="from ref (blank = parent)" aria-label="from revision">
                  <span class="muted">→</span>
                  <input class="ds-input" v-model="compareTo" :placeholder="'to ref (' + (overview.revision.commit || ref) + ')'" aria-label="to revision">
                  <EvaButton size="sm" tone="amber" type="submit">compare</EvaButton>
                </form>
              </template>
              <EvaAlert v-if="compareErr" tone="critical" title="compare">{{ compareErr }}</EvaAlert>
              <template v-if="compare">
                <p class="muted">
                  {{ compareMode === 'changed' ? 'default parent/changed-files' : 'arbitrary diff' }} ·
                  {{ compare.base ? (compare.base.repo + '@' + compare.base.ref) : (compare.from ? compare.from.repo + '@' + compare.from.ref : 'no base') }}
                  → {{ compare.to ? (compare.to.repo + '@' + compare.to.ref) : (compare.revision ? compare.revision.repo + '@' + compare.revision.ref : '') }}
                  <span v-if="compare.hasBase === false"> · no base revision</span>
                </p>
                <div class="pulse">
                  <EvaStat label="added" :value="compareSummary.added || 0" tone="mint" />
                  <EvaStat label="modified" :value="compareSummary.modified || 0" tone="amber" />
                  <EvaStat label="deleted" :value="compareSummary.deleted || 0" tone="alert" />
                  <EvaStat label="total changes" :value="compareSummary.totalChanges || 0" />
                  <EvaStat label="unchanged" :value="compareSummary.unchanged || 0" />
                </div>
                <p class="muted">bytes: added {{ compareSummary.addedBytes || 0 }} · modified {{ compareSummary.modifiedOldBytes || 0 }} → {{ compareSummary.modifiedNewBytes || 0 }} · deleted {{ compareSummary.deletedBytes || 0 }} · rename detection {{ compare.renameDetection || 'none' }}</p>
                <EvaTable :columns="changeColumns" :rows="compareChanges" row-key="path" empty="no changed files">
                  <template #cell-path="{ row }"><a v-if="row.status !== 'deleted'" :href="fileHref(row.path, compareTargetCommit)">{{ row.path }}</a><span v-else>{{ row.path }}</span></template>
                  <template #cell-status="{ row }"><EvaStatus :state="row.status === 'added' ? 'success' : row.status === 'deleted' ? 'failure' : 'queued'" :label="row.status" /></template>
                  <template #cell-oldSize="{ row }">{{ row.oldSize === undefined || row.oldSize === null ? '—' : fmtBytes(row.oldSize) }}</template>
                  <template #cell-newSize="{ row }">{{ row.newSize === undefined || row.newSize === null ? '—' : fmtBytes(row.newSize) }}</template>
                  <template #cell-delta="{ row }">{{ changeDelta(row) }} B</template>
                  <template #cell-oldHash="{ row }"><span class="ds-mono" :title="row.oldHash">{{ shortHashH(row.oldHash) }}</span></template>
                  <template #cell-newHash="{ row }"><span class="ds-mono" :title="row.newHash">{{ shortHashH(row.newHash) }}</span></template>
                </EvaTable>
                <div class="pager">
                  <EvaButton size="sm" :disabled="compareOffset <= 0" @click="comparePage(-1)">prev</EvaButton>
                  <span class="muted">offset {{ compare.offset || 0 }} / {{ compare.total || 0 }}</span>
                  <EvaButton size="sm" :disabled="!compare.hasMore" @click="comparePage(1)">next</EvaButton>
                </div>
              </template>
              <p v-else-if="!compareErr" class="muted">loading comparison…</p>
            </EvaSection>
          </div>

          <!-- Lineage -->
          <div v-if="tab === 'lineage'">
            <EvaSection title="Lineage">
              <EvaAlert v-if="lineageErr" tone="critical" title="lineage">{{ lineageErr }}</EvaAlert>
              <template v-if="lineage">
                <EvaAlert v-if="!lineage.complete" tone="warning" title="incomplete lineage">Lineage evidence is incomplete; see gaps below.</EvaAlert>
                <EvaAlert v-if="lineage.truncated" tone="warning" title="truncated">Lineage lists were truncated at the node/file bounds.</EvaAlert>
                <EvaAlert v-if="(lineage.gaps || []).length" tone="warning" title="gaps">
                  <div v-for="(g, i) in lineage.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
                </EvaAlert>
                <p class="muted">root {{ lineage.root }} · {{ (lineage.nodes || []).length }} node(s)</p>
                <EvaTable :columns="lineageColumns" :rows="lineage.nodes || []" row-key="commit" empty="no lineage nodes">
                  <template #cell-commit="{ row }"><a :href="hrefFor(row.repo, row.commit, 'browse')" :title="row.commit">{{ shortID(row.commit) }}</a></template>
                  <template #cell-producer="{ row }">
                    <template v-if="row.producerJob">
                      <a :href="jobHref(row.producerJob)">{{ row.producerJob.id }}</a>
                      <span class="muted"> · {{ row.producerJob.pipeline }}@v{{ row.producerJob.pipelineVersion }}</span>
                      <span v-if="row.producerJob.worker" class="muted"> · {{ row.producerJob.worker }}</span>
                      <a class="pill link" :href="'#/pipelines/' + encodeURIComponent(row.producerJob.pipeline)">pipeline</a>
                    </template>
                    <span v-else class="muted">source</span>
                  </template>
                  <template #cell-files="{ row }">{{ row.fileCount }}<span v-if="row.filesTruncated" class="muted"> (truncated)</span><div v-for="f in row.files || []" :key="f.path" class="muted ds-filelist"><a :href="fileHref(f.path, row.commit)">{{ f.path }}</a> ({{ fmtBytes(f.size) }})</div></template>
                  <template #cell-inputs="{ row }">
                    <span v-for="(inp, i) in row.inputs || []" :key="i" class="pill" :title="inp.commit">{{ inp.name || inp.key || inp.repo }} <span v-if="!inp.present">(missing)</span></span>
                    <span v-if="!(row.inputs || []).length" class="muted">—</span>
                  </template>
                </EvaTable>
              </template>
              <p v-else-if="!lineageErr" class="muted">loading lineage…</p>
            </EvaSection>
          </div>

          <!-- Quality -->
          <div v-if="tab === 'quality'">
            <EvaSection title="Quality">
              <EvaAlert v-if="qualityErr" tone="critical" title="quality">{{ qualityErr }}</EvaAlert>
              <template v-if="quality">
                <EvaCard dense>
                  <div class="keyvals">
                    <span class="k">outcome</span><span><EvaStatus :state="qualityTone(quality.outcome)" :label="quality.outcome" /></span>
                    <span class="k">complete</span><span>{{ quality.complete }}<span v-if="quality.truncated"> · truncated</span></span>
                    <span class="k">producer jobs</span><span>{{ (quality.producerJobs || []).length }}<span v-if="quality.jobsTruncated"> (truncated)</span></span>
                    <span class="k">contracts</span><span>{{ (quality.contractBindings || []).length }} binding(s), {{ (quality.contractEvaluations || []).length }} evaluation(s)</span>
                  </div>
                </EvaCard>
                <EvaAlert v-if="quality.outcome === 'absent'" tone="info" title="no quality evidence">No producer quality policy or contract binding applies to this revision.</EvaAlert>
                <EvaAlert v-if="quality.outcome === 'unavailable'" tone="warning" title="quality unavailable">Required evidence is missing, corrupt, or truncated; it is never treated as passed.</EvaAlert>
                <EvaAlert v-if="(quality.gaps || []).length" tone="warning" title="gaps">
                  <div v-for="(g, i) in quality.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
                </EvaAlert>
                <EvaCard title="producer jobs">
                  <EvaTable :columns="producerColumns" :rows="quality.producerJobs || []" row-key="jobId" empty="no producing jobs">
                    <template #cell-jobId="{ row }"><a :href="'#/pipelines/' + encodeURIComponent(row.pipeline) + '/jobs/' + encodeURIComponent(row.jobId)">{{ shortID(row.jobId) }}</a></template>
                    <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
                    <template #cell-quality="{ row }"><EvaStatus :state="qualityTone(row.quality.state)" :label="row.quality.state" /><span v-if="row.quality.quarantined" class="muted"> · quarantined</span></template>
                    <template #cell-checks="{ row }">{{ row.quality.checks.passed }} passed / {{ row.quality.checks.failed }} failed / {{ row.quality.checks.skipped }} skipped</template>
                    <template #cell-report="{ row }">
                      <EvaButton size="sm" @click="loadJobReport(row.jobId)">full report</EvaButton>
                      <a :href="'/api/v1/jobs/' + encodeURIComponent(row.jobId) + '/quality'" target="_blank" rel="noopener" style="margin-left:8px">JSON</a>
                    </template>
                  </EvaTable>
                </EvaCard>
                <EvaCard v-if="jobReportId" title="full job report">
                  <template #header>
                    <EvaButton size="sm" @click="closeJobReport">close</EvaButton>
                  </template>
                  <EvaAlert v-if="jobReportErr" tone="critical" title="report">{{ jobReportErr }}</EvaAlert>
                  <pre v-else-if="jobReport" class="json">{{ JSON.stringify(jobReport, null, 2) }}</pre>
                  <p v-else class="muted">loading…</p>
                </EvaCard>
                <EvaCard title="contract bindings">
                  <EvaTable :columns="bindingColumns" :rows="quality.contractBindings || []" empty="no contract bindings">
                    <template #cell-contract="{ row }">{{ row.contract.name }}@v{{ row.contract.version }} <span class="ds-mono" :title="row.contract.hash">{{ shortHashH(row.contract.hash) }}</span></template>
                  </EvaTable>
                </EvaCard>
                <EvaCard title="contract evaluations">
                  <EvaTable :columns="evalColumns" :rows="quality.contractEvaluations || []" row-key="evaluationId" empty="no contract evaluations">
                    <template #cell-evaluationId="{ row }"><a :href="'/api/v1/contracts/evaluations/' + encodeURIComponent(row.evaluationId)" target="_blank" rel="noopener">{{ shortID(row.evaluationId) }}</a></template>
                    <template #cell-contract="{ row }">{{ row.contract.name }}@v{{ row.contract.version }}</template>
                    <template #cell-outcome="{ row }"><EvaStatus :state="qualityTone(row.outcome)" :label="row.outcome" /></template>
                    <template #cell-findings="{ row }">breaking {{ row.findings.breaking }} · warning {{ row.findings.warning }} · info {{ row.findings.info }}</template>
                    <template #cell-baseline="{ row }">{{ row.baseline ? (row.baseline.kind + (row.baseline.revision ? ' ' + row.baseline.revision.repo + '@' + row.baseline.revision.ref : '')) : '—' }}</template>
                    <template #cell-complete="{ row }">{{ row.complete }}<span v-if="row.truncated"> (truncated)</span></template>
                  </EvaTable>
                </EvaCard>
              </template>
              <p v-else-if="!qualityErr" class="muted">loading quality…</p>
            </EvaSection>
          </div>

          <!-- History -->
          <div v-if="tab === 'history'">
            <EvaSection title="Commit history">
              <EvaAlert v-if="historyErr" tone="critical" title="history">{{ historyErr }}</EvaAlert>
              <template v-if="history">
                <EvaAlert v-if="history.truncated" tone="warning" title="truncated">Commit history traversal was truncated.</EvaAlert>
                <EvaAlert v-if="(history.gaps || []).length" tone="warning" title="gaps">
                  <div v-for="(g, i) in history.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
                </EvaAlert>
                <p class="muted">{{ history.repo }}@{{ history.branch || "master" }} · head {{ history.head }} · {{ history.total === null ? "at least " + ((history.commits || []).length + history.offset) : history.total }} commit(s)</p>
                <EvaTable :columns="historyColumns" :rows="history.commits || []" row-key="id" empty="no commits">
                  <template #cell-id="{ row }"><a :href="hrefFor(row.repo || repo, row.id, 'browse')" :title="row.id">{{ shortID(row.id) }}</a></template>
                  <template #cell-createdAt="{ row }"><span class="muted" :title="fmtTime(row.createdAt)">{{ relTime(row.createdAt) }}</span></template>
                  <template #cell-parentId="{ row }"><span class="ds-mono">{{ row.parentId ? shortID(row.parentId) : "—" }}</span></template>
                  <template #cell-finished="{ row }">{{ row.finished }}</template>
                </EvaTable>
                <div class="pager">
                  <EvaButton size="sm" :disabled="historyOffset <= 0" @click="historyPage(-1)">prev</EvaButton>
                  <span class="muted">offset {{ history.offset }} / {{ history.total === null ? "?" : history.total }}</span>
                  <EvaButton size="sm" :disabled="!history.hasMore" @click="historyPage(1)">next</EvaButton>
                </div>
              </template>
              <p v-else-if="!historyErr" class="muted">loading history…</p>
            </EvaSection>
            <EvaSection title="Promotion history">
              <EvaAlert v-if="promoErr" tone="warning" title="promotions">{{ promoErr }}</EvaAlert>
              <EvaTable :columns="promoColumns" :rows="promotions" row-key="id" empty="no promotion records for this destination">
                <template #cell-id="{ row }"><a :href="'/api/v1/promotions/' + encodeURIComponent(row.id)" target="_blank" rel="noopener" :title="row.id">{{ shortID(row.id) }}</a></template>
                <template #cell-source="{ row }">{{ row.source && row.source.repo ? row.source.repo + '@' + row.source.ref : '—' }}</template>
                <template #cell-result="{ row }">{{ row.result && row.result.toHead ? shortID(row.result.toHead) : (row.error ? row.error.code : '—') }}</template>
                <template #cell-createdAt="{ row }"><span class="muted" :title="fmtTime(row.createdAt)">{{ relTime(row.createdAt) }}</span></template>
              </EvaTable>
            </EvaSection>
          </div>

          <!-- Consumers -->
          <div v-if="tab === 'consumers'">
            <EvaSection title="Consumers">
              <EvaAlert v-if="consumersErr" tone="critical" title="consumers">{{ consumersErr }}</EvaAlert>
              <template v-if="consumers">
                <div class="pulse">
                  <EvaStat label="direct" :value="consumers.summary.direct" />
                  <EvaStat label="downstream" :value="consumers.summary.downstream" />
                  <EvaStat label="total" :value="consumers.summary.total" />
                  <EvaStat label="stopped" :value="consumers.summary.stopped" :tone="consumers.summary.stopped ? 'alert' : 'default'" />
                  <EvaStat label="blocked" :value="consumers.summary.blocked" :tone="consumers.summary.blocked ? 'alert' : 'default'" />
                  <EvaStat label="affected jobs" :value="consumers.summary.affectedJobs" />
                </div>
                <EvaAlert v-if="(consumers.warnings || []).length" tone="warning" title="warnings">
                  <div v-for="(w, i) in consumers.warnings" :key="i">{{ w }}</div>
                </EvaAlert>
                <p class="muted">affected branches: <span v-for="b in consumers.affectedBranches || []" :key="b" class="pill">{{ b }}</span></p>
                <EvaTable :columns="consumerColumns" :rows="consumers.affectedPipelines || []" row-key="pipeline" empty="no affected pipelines">
                  <template #cell-pipeline="{ row }"><a :href="'#/pipelines/' + encodeURIComponent(row.pipeline)">{{ row.pipeline }}</a></template>
                  <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
                  <template #cell-branches="{ row }"><span v-for="b in row.branches || []" :key="b" class="pill">{{ b }}</span></template>
                  <template #cell-via="{ row }">{{ (row.via || []).join(", ") || "—" }}</template>
                  <template #cell-bindings="{ row }"><div v-for="(b, i) in row.bindings || []" :key="i" class="muted">{{ b.repo }}@{{ b.branch }}<template v-if="b.key">:{{ b.key }}</template></div><span v-if="!(row.bindings || []).length" class="muted">—</span></template>
                  <template #cell-jobs="{ row }">
                    <EvaButton size="sm" @click="toggleJobs(row.pipeline)">{{ row.jobCount || (row.jobs || []).length }} job(s) {{ expanded[row.pipeline] ? '▾' : '▸' }}</EvaButton>
                    <div v-if="expanded[row.pipeline]" class="ds-jobs">
                      <div v-for="j in consumerJobs(row)" :key="j.id"><a :href="jobHref(j)">{{ shortID(j.id) }}</a> <EvaStatus :state="j.state" :live="false" /></div>
                      <div v-if="row.jobsTruncated" class="muted">jobs list truncated</div>
                      <div v-if="!consumerJobs(row).length" class="muted">no bounded jobs</div>
                    </div>
                  </template>
                  <template #cell-blockedBy="{ row }">{{ (row.blockedBy || []).join(", ") || "—" }}</template>
                </EvaTable>
              </template>
              <p v-else-if="!consumersErr" class="muted">loading consumers…</p>
            </EvaSection>
          </div>

          <!-- Promote -->
          <div v-if="tab === 'promote'">
            <EvaSection title="Promote revision">
              <EvaCard dense>
                <div class="keyvals">
                  <span class="k">source</span><span>{{ overview.revision.repo }}@{{ overview.revision.ref }} · <span class="ds-mono">{{ overview.revision.commit }}</span></span>
                  <span class="k">destination</span><span>{{ overview.promotion.destination }}</span>
                  <span class="k">current promotion</span><span>{{ overview.promotion.latestRecordId || "none" }}<span v-if="overview.promotion.activePromotionId"> · active {{ overview.promotion.activePromotionId }}</span></span>
                </div>
              </EvaCard>
              <form class="ds-form" aria-label="promote options" @submit.prevent="previewPromote">
                <label>destination <input class="ds-input" v-model="promoteDest" placeholder="repo@branch" aria-label="destination"></label>
                <label>validation policy
                  <select class="filter" v-model="promotePolicy" aria-label="validation policy">
                    <option value="">inherit/environment default</option>
                    <option value="require">require</option>
                    <option value="advisory">advisory</option>
                  </select>
                </label>
                <label>max diff files <input class="ds-input ds-input-sm" v-model="promoteMaxDiff" placeholder="server default" aria-label="max diff files"></label>
                <label class="toggle"><input type="checkbox" v-model="promoteAllowEmpty"> allow empty</label>
                <label class="toggle"><input type="checkbox" v-model="promoteOverrideOn"> recovery override</label>
                <template v-if="promoteOverrideOn">
                  <label>override actor <input class="ds-input" v-model="promoteOverrideActor" placeholder="actor (never prefilled)" aria-label="override actor"></label>
                  <label>override reason <input class="ds-input" v-model="promoteOverrideReason" placeholder="reason (never prefilled)" aria-label="override reason"></label>
                </template>
                <EvaButton type="submit" tone="amber" :disabled="promoteLoading">{{ promoteLoading ? "planning…" : "Preview plan" }}</EvaButton>
              </form>
              <EvaAlert v-if="promoteErr" tone="critical" title="promote plan error">
                <span v-if="promoteErr.code"><b>{{ promoteErr.code }}</b>: </span>{{ promoteErr.message }}
                <div v-if="promoteErr.detail && promoteErr.detail.blocking">
                  <div v-for="(b, i) in promoteErr.detail.blocking" :key="i">{{ b.code }}: {{ b.message }}</div>
                </div>
              </EvaAlert>
              <template v-if="promotePlan">
                <PlanDetails :plan="promotePlan" />
                <EvaCard title="review and apply">
                  <EvaAlert v-if="!promoteCanWrite" tone="warning" title="apply unavailable">
                    Browser apply is unavailable for this session. Copy the equivalent CLI command below.
                  </EvaAlert>
                  <p class="muted">idempotency key: <span class="ds-mono">{{ promoteKey || "(generated when confirmation opens)" }}</span></p>
                  <div v-if="!promoteConfirm">
                    <EvaButton tone="danger" :disabled="!promotePlan.applyable || !promoteCanWrite || promoteApplying" @click="openPromoteConfirm">Apply promotion…</EvaButton>
                  </div>
                  <div v-else class="ds-confirm">
                    <EvaAlert tone="warning" title="confirm promotion apply">
                      source {{ promotePlan.source.repo }}@{{ promotePlan.source.ref }} ({{ promotePlan.source.commit }}) → destination {{ promotePlan.destination.ref }}<br>
                      expected head {{ promotePlan.expectedDestinationHead }} → result {{ promotePlan.resultRevision }}<br>
                      diff: +{{ promotePlan.diff.counts.added }} ~{{ promotePlan.diff.counts.modified }} -{{ promotePlan.diff.counts.deleted }} ({{ promotePlan.diff.totalChanges }} changes)
                    </EvaAlert>
                    <EvaButton tone="danger" :disabled="promoteApplying" @click="applyPromote">{{ promoteApplying ? "applying…" : "Confirm apply" }}</EvaButton>
                    <EvaButton @click="cancelPromoteConfirm">Cancel</EvaButton>
                  </div>
                  <EvaAlert v-if="promoteRecordErr" tone="critical" title="apply failed">
                    <span v-if="promoteRecordErr.code"><b>{{ promoteRecordErr.code }}</b>: </span>{{ promoteRecordErr.message }}
                    <div v-if="promoteRecordErr.status === 409">Destination changed or plan is stale. Re-run Preview plan before applying again.</div>
                    <div v-if="promoteRecordErr.detail && promoteRecordErr.detail.blocking">
                      <div v-for="(b, i) in promoteRecordErr.detail.blocking" :key="i">{{ b.code }}: {{ b.message }}</div>
                    </div>
                    <div class="ds-actions">
                      <EvaButton size="sm" :disabled="promoteByKeyBusy" @click="recoverPromoteByKey">Check result by key</EvaButton>
                      <EvaButton size="sm" @click="previewPromote">Re-plan</EvaButton>
                    </div>
                  </EvaAlert>
                  <EvaAlert v-if="promoteRecord" :tone="promoteRecord.status === 'completed' ? 'success' : 'info'" title="promotion result">
                    <div class="keyvals">
                      <span class="k">status</span><span><EvaStatus :state="recordTone(promoteRecord)" :label="promoteRecord.status" /></span>
                      <span class="k">record</span><span class="ds-mono">{{ promoteRecord.id }}</span>
                      <span class="k">applied</span><span>{{ promoteRecord.result && promoteRecord.result.applied }} · branch moved {{ promoteRecord.result && promoteRecord.result.branchMoved }} · downstream triggered {{ promoteRecord.result && promoteRecord.result.downstreamTriggered }}</span>
                      <span class="k">replayed</span><span>{{ promoteRecord.replayed }}</span>
                      <span class="k">audit</span><span><a :href="'/api/v1/promotions/' + encodeURIComponent(promoteRecord.id)" target="_blank" rel="noopener">inspect record</a></span>
                    </div>
                    <div v-if="promoteRecord.error"><b>{{ promoteRecord.error.code }}</b>: {{ promoteRecord.error.message }}</div>
                  </EvaAlert>
                  <div class="ds-actions">
                    <span class="muted">CLI fallback:</span>
                    <code class="ds-cmd">{{ promoteCli }}</code>
                    <EvaButton size="sm" @click="copyText(promoteCli, 'promote-cli')">{{ copied === 'promote-cli' ? 'copied' : 'copy' }}</EvaButton>
                  </div>
                </EvaCard>
              </template>
            </EvaSection>
          </div>

          <!-- Rollback -->
          <div v-if="tab === 'rollback'">
            <EvaSection title="Rollback destination">
              <EvaAlert tone="info" title="downstream notice">Rollback restores the destination branch and never notifies or replays downstream pipelines.</EvaAlert>
              <EvaCard dense>
                <div class="keyvals">
                  <span class="k">destination</span><span>{{ overview.promotion.destination }}</span>
                  <span class="k">latest record</span><span>{{ overview.promotion.latestRecordId || "none" }}<span v-if="overview.promotion.latestStatus"> · {{ overview.promotion.latestStatus }}</span></span>
                  <span class="k">rollback available</span><span>{{ overview.promotion.rollbackAvailable }}</span>
                </div>
              </EvaCard>
              <form class="ds-form" aria-label="rollback options" @submit.prevent="previewRollback">
                <label>destination <input class="ds-input" v-model="rollbackDest" placeholder="repo@branch" aria-label="rollback destination"></label>
                <label>promotion id <input class="ds-input" v-model="rollbackPromoId" placeholder="optional promo- id" aria-label="promotion id"></label>
                <label>validation policy
                  <select class="filter" v-model="rollbackPolicy" aria-label="rollback validation policy">
                    <option value="">inherit/environment default</option>
                    <option value="require">require</option>
                    <option value="advisory">advisory</option>
                  </select>
                </label>
                <label>downstream policy
                  <select class="filter" v-model="rollbackDownstream" aria-label="downstream policy">
                    <option value="none">none</option>
                    <option value="recompute">recompute</option>
                    <option value="restore">restore</option>
                  </select>
                </label>
                <label class="toggle"><input type="checkbox" v-model="rollbackAllowEmpty"> allow empty</label>
                <EvaButton type="submit" tone="amber" :disabled="rollbackLoading">{{ rollbackLoading ? "planning…" : "Preview rollback plan" }}</EvaButton>
              </form>
              <EvaAlert v-if="rollbackErr" tone="critical" title="rollback plan error">
                <span v-if="rollbackErr.code"><b>{{ rollbackErr.code }}</b>: </span>{{ rollbackErr.message }}
              </EvaAlert>
              <template v-if="rollbackPlan">
                <PlanDetails :plan="rollbackPlan" />
                <EvaCard title="review and apply rollback">
                  <EvaAlert v-if="!rollbackCanWrite" tone="warning" title="apply unavailable">
                    Browser apply is unavailable for this session. Copy the equivalent CLI command below.
                  </EvaAlert>
                  <p class="muted">idempotency key: <span class="ds-mono">{{ rollbackKey || "(generated when confirmation opens)" }}</span></p>
                  <div v-if="!rollbackConfirm">
                    <EvaButton tone="danger" :disabled="!rollbackPlan.applyable || !rollbackCanWrite || rollbackApplying" @click="openRollbackConfirm">Apply rollback…</EvaButton>
                  </div>
                  <div v-else class="ds-confirm">
                    <EvaAlert tone="warning" title="confirm rollback apply">
                      destination {{ rollbackPlan.destination.ref }} (head {{ rollbackPlan.expectedDestinationHead }}) → rollback revision {{ rollbackPlan.resultRevision }}<br>
                      rollback target {{ rollbackPlan.source && rollbackPlan.source.commit }} · downstream policy {{ rollbackPlan.downstreamPolicy || "none" }}<br>
                      Rollback does not notify or replay downstream pipelines.
                    </EvaAlert>
                    <EvaButton tone="danger" :disabled="rollbackApplying" @click="applyRollback">{{ rollbackApplying ? "applying…" : "Confirm rollback" }}</EvaButton>
                    <EvaButton @click="cancelRollbackConfirm">Cancel</EvaButton>
                  </div>
                  <EvaAlert v-if="rollbackRecordErr" tone="critical" title="rollback failed">
                    <span v-if="rollbackRecordErr.code"><b>{{ rollbackRecordErr.code }}</b>: </span>{{ rollbackRecordErr.message }}
                    <div v-if="rollbackRecordErr.status === 409">Destination changed or plan is stale. Re-run Preview rollback plan before applying again.</div>
                    <div class="ds-actions">
                      <EvaButton size="sm" :disabled="rollbackByKeyBusy" @click="recoverRollbackByKey">Check result by key</EvaButton>
                      <EvaButton size="sm" @click="previewRollback">Re-plan</EvaButton>
                    </div>
                  </EvaAlert>
                  <EvaAlert v-if="rollbackRecord" :tone="rollbackRecord.status === 'completed' ? 'success' : 'info'" title="rollback result">
                    <div class="keyvals">
                      <span class="k">status</span><span><EvaStatus :state="recordTone(rollbackRecord)" :label="rollbackRecord.status" /></span>
                      <span class="k">record</span><span class="ds-mono">{{ rollbackRecord.id }}</span>
                      <span class="k">rollback of</span><span class="ds-mono">{{ rollbackRecord.rollbackOf || "—" }}</span>
                      <span class="k">downstream triggered</span><span>{{ rollbackRecord.result && rollbackRecord.result.downstreamTriggered }}</span>
                      <span class="k">replayed</span><span>{{ rollbackRecord.replayed }}</span>
                      <span class="k">audit</span><span><a :href="'/api/v1/promotions/' + encodeURIComponent(rollbackRecord.id)" target="_blank" rel="noopener">inspect record</a></span>
                    </div>
                    <div v-if="rollbackRecord.error"><b>{{ rollbackRecord.error.code }}</b>: {{ rollbackRecord.error.message }}</div>
                  </EvaAlert>
                  <div class="ds-actions">
                    <span class="muted">CLI fallback:</span>
                    <code class="ds-cmd">{{ rollbackCli }}</code>
                    <EvaButton size="sm" @click="copyText(rollbackCli, 'rollback-cli')">{{ copied === 'rollback-cli' ? 'copied' : 'copy' }}</EvaButton>
                  </div>
                </EvaCard>
              </template>
            </EvaSection>
          </div>
        </EvaTabs>
      </template>
      <p v-else-if="!overviewErr" class="muted">loading dataset…</p>
    </div>
  `,
};
