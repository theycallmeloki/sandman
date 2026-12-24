// DatasetPromotion renders the guarded Promote and Rollback tabs: plan
// forms, PlanDetails evidence, explicit confirmation gates, apply/recover by
// idempotency key, CLI fallback, and result records. Planning/apply decisions
// (applyable, blocking, provenance eligibility, delivery) come from the
// daemon plan and record documents.
import { api, promotionPost } from "../shared.js";
import {
  newIdempotencyKey,
  promotionApplyPayload,
  promotionCliCommand,
  promotionPlanPayload,
  recordTone,
} from "../dataset.js";
import { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable } from "../eva/index.js";

const PLAN_DIFF_COLUMNS = [
  { label: "path", key: "path" },
  { label: "change", key: "change" },
  { label: "base size", key: "baseSize" },
  { label: "new size", key: "newSize" },
  { label: "delta", key: "deltaBytes" },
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
  name: "DatasetPromotion",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStatus, EvaTable, PlanDetails },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    subjectCommit: { type: String, default: "" },
    tab: { type: String, default: "promote" },
    overview: { type: Object, default: null },
  },
  emits: ["refresh"],
  data: () => ({
    copied: "",
    copyTimer: null,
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
    pinnedSource() {
      const ov = this.overview;
      const repo = ov && ov.revision ? ov.revision.repo : this.repo;
      const commit = this.subjectCommit || (ov && ov.revision ? ov.revision.commit : "") || this.revision;
      return repo + "@" + commit;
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
    overview: {
      immediate: true,
      handler(ov) {
        if (!ov || !ov.revision) return;
        const dest = (ov.promotion && ov.promotion.destination) ||
          (ov.revision.repo + "@" + (ov.revision.branch || "master"));
        if (!this.promoteDest) this.promoteDest = dest;
        if (!this.rollbackDest) this.rollbackDest = dest;
      },
    },
  },
  beforeUnmount() {
    clearTimeout(this.copyTimer);
  },
  methods: {
    recordTone(rec) { return recordTone(rec); },
    copyText(text, key) {
      const mark = () => {
        this.copied = key || text;
        clearTimeout(this.copyTimer);
        this.copyTimer = setTimeout(() => { this.copied = ""; }, 1500);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(String(text || "")).then(mark).catch(() => {});
      } else {
        mark();
      }
    },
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
        source: this.pinnedSource,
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
      this.$emit("refresh");
    },
  },
  template: `
    <div>
      <div v-if="tab === 'promote'">
        <EvaSection title="Promote revision">
          <EvaCard dense>
            <div class="keyvals">
              <span class="k">source (pinned)</span><span>{{ overview.revision.repo }}@{{ overview.revision.ref }} · <span class="ds-mono">{{ overview.revision.commit }}</span></span>
              <span class="k">destination (live observation)</span><span>{{ overview.promotion.destination }}</span>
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
    </div>
  `,
};
