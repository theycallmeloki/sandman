// DatasetComparison renders the revision comparison tab: the unified review
// document (fixed-order answer cards), legacy changed-files/diff fallback,
// query state (from/to/destination/offset), and file/review links. Assessment
// labels and eligibility are rendered from the daemon-owned assessment fields.
import { api } from "../shared.js";
import {
  assessmentLabel,
  assessmentTone,
  changeTone,
  comparisonModel,
  comparisonRequestPaths,
  datasetFileHref,
  datasetHref,
  formatBytes,
  parseDatasetQuery,
  reviewCardTone,
  reviewTone,
  shortHash,
} from "../dataset.js";
import { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable } from "../eva/index.js";

const CHANGE_COLUMNS = [
  { label: "path", key: "path" },
  { label: "status", key: "status" },
  { label: "old size", key: "oldSize" },
  { label: "new size", key: "newSize" },
  { label: "delta", key: "delta" },
  { label: "old hash", key: "oldHash" },
  { label: "new hash", key: "newHash" },
];
const REVIEW_INPUT_PRODUCER_COLUMNS = [
  { label: "origin", key: "origin" },
  { label: "job", key: "jobId" },
  { label: "pipeline", key: "pipeline" },
  { label: "version", key: "pipelineVersion" },
  { label: "state", key: "state" },
  { label: "manifest", key: "manifestAvailable" },
  { label: "inputs", key: "sourceCommitments" },
];
const REVIEW_INPUT_CHANGE_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "kind", key: "kind" },
  { label: "binding", key: "bindingLabel" },
  { label: "change", key: "change" },
  { label: "changed fields", key: "changedFields" },
];
const REVIEW_PIPELINE_CHANGE_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "origin", key: "origin" },
  { label: "change", key: "change" },
  { label: "changed fields", key: "changedFields" },
  { label: "base version", key: "base" },
  { label: "head version", key: "head" },
];
const REVIEW_SCHEMA_CHANGE_COLUMNS = [
  { label: "path", key: "path" },
  { label: "kind", key: "kind" },
  { label: "column", key: "column" },
  { label: "from", key: "from" },
  { label: "to", key: "to" },
];
const REVIEW_FORMAT_DELTA_COLUMNS = [
  { label: "format", key: "format" },
  { label: "base files", key: "baseFiles" },
  { label: "head files", key: "headFiles" },
  { label: "files delta", key: "filesDelta" },
  { label: "bytes delta", key: "bytesDelta" },
];
const REVIEW_QUALITY_PRODUCER_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "change", key: "change" },
  { label: "base job", key: "baseJobId" },
  { label: "head job", key: "headJobId" },
  { label: "base state", key: "baseState" },
  { label: "head state", key: "headState" },
  { label: "changed fields", key: "changedFields" },
];
const REVIEW_QUALITY_CONTRACT_COLUMNS = [
  { label: "contract", key: "contractName" },
  { label: "path glob", key: "pathGlob" },
  { label: "change", key: "change" },
  { label: "base outcome", key: "baseOutcome" },
  { label: "head outcome", key: "headOutcome" },
  { label: "changed fields", key: "changedFields" },
];
const REVIEW_ASSESSMENT_CHANGE_COLUMNS = [
  { label: "field", key: "field" },
  { label: "base", key: "base" },
  { label: "head", key: "head" },
];
const REVIEW_DOWNSTREAM_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "role", key: "role" },
  { label: "hop", key: "hop" },
  { label: "state", key: "state" },
  { label: "branches", key: "branches" },
  { label: "jobs", key: "jobCount" },
];

export default {
  name: "DatasetComparison",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    subjectCommit: { type: String, default: "" },
    qs: { type: String, default: "" },
    overview: { type: Object, default: null },
  },
  data: () => ({
    seq: 0,
    changeColumns: CHANGE_COLUMNS,
    reviewProducerColumns: REVIEW_INPUT_PRODUCER_COLUMNS,
    reviewInputColumns: REVIEW_INPUT_CHANGE_COLUMNS,
    reviewPipelineColumns: REVIEW_PIPELINE_CHANGE_COLUMNS,
    reviewSchemaColumns: REVIEW_SCHEMA_CHANGE_COLUMNS,
    reviewFormatColumns: REVIEW_FORMAT_DELTA_COLUMNS,
    reviewQualityProducerColumns: REVIEW_QUALITY_PRODUCER_COLUMNS,
    reviewQualityContractColumns: REVIEW_QUALITY_CONTRACT_COLUMNS,
    reviewAssessmentColumns: REVIEW_ASSESSMENT_CHANGE_COLUMNS,
    reviewDownstreamColumns: REVIEW_DOWNSTREAM_COLUMNS,
    compareFrom: "",
    compareTo: "",
    compareDestination: "",
    compareOffset: 0,
    compare: null,
    compareReview: null,
    compareMode: "",
    compareErr: "",
    compareUnifiedErr: "",
    compareLegacyErr: "",
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.revision + "\0" + this.qs; },
    snapshotRef() { return this.subjectCommit || this.revision; },
    review() { return this.compareReview; },
    reviewUnified() { return !!(this.compareReview && this.compareReview.unified); },
    compareSummary() {
      if (this.compareReview && this.compareReview.unified && this.compareReview.summary) {
        return this.compareReview.summary;
      }
      if (this.compare && this.compare.summary) return this.compare.summary;
      if (this.compareReview && this.compareReview.summary) return this.compareReview.summary;
      return {};
    },
    compareChanges() {
      if (this.compare && Array.isArray(this.compare.changes)) return this.compare.changes;
      if (this.compareReview && Array.isArray(this.compareReview.changes)) return this.compareReview.changes;
      return [];
    },
    compareTargetCommit() {
      if (this.compareReview && this.compareReview.head && this.compareReview.head.commit) {
        return this.compareReview.head.commit;
      }
      if (this.compare && this.compare.to && this.compare.to.commit) return this.compare.to.commit;
      if (this.compare && this.compare.revision && this.compare.revision.commit) return this.compare.revision.commit;
      return "";
    },
    compareBaseLabel() {
      if (this.compareReview && this.compareReview.base) {
        return this.compareReview.base.repo + "@" + this.compareReview.base.ref;
      }
      if (this.compare && this.compare.base) return this.compare.base.repo + "@" + this.compare.base.ref;
      if (this.compare && this.compare.from) return this.compare.from.repo + "@" + this.compare.from.ref;
      return "no base";
    },
    compareHeadLabel() {
      if (this.compareReview && this.compareReview.head) {
        return this.compareReview.head.repo + "@" + this.compareReview.head.ref;
      }
      if (this.compare && this.compare.to) return this.compare.to.repo + "@" + this.compare.to.ref;
      if (this.compare && this.compare.revision) return this.compare.revision.repo + "@" + this.compare.revision.ref;
      return "";
    },
    comparePaging() {
      if (this.compare) return this.compare;
      if (this.compareReview && this.compareReview.legacy) return this.compareReview;
      return null;
    },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() { this.seq++; },
  methods: {
    shortHashH(h) { return shortHash(h); },
    fmtBytes(n) { return formatBytes(n); },
    assessmentTone(assessment) { return assessmentTone(assessment); },
    assessmentLabel(assessment) { return assessmentLabel(assessment); },
    reviewTone(status) { return reviewTone(status); },
    reviewCardTone(status) { return reviewCardTone(status); },
    changeTone(change) { return changeTone(change); },
    fileHref(path, rev) { return datasetFileHref(this.repo, this.snapshotRef, path, rev || this.subjectCommit); },
    fmtCost(amount, currency) {
      const n = Number(amount);
      if (!Number.isFinite(n)) return "—";
      const cur = String(currency || "");
      return (cur ? cur + " " : "") + n.toFixed(4);
    },
    listText(items) {
      return Array.isArray(items) && items.length ? items.join(", ") : "—";
    },
    pipelineIdentityLabel(producer) {
      if (!producer) return "—";
      const parts = [];
      if (producer.pipelineVersion) parts.push("v" + producer.pipelineVersion);
      if (producer.executionPlanHash) parts.push(shortHash(producer.executionPlanHash));
      if (producer.imageDigest) parts.push(shortHash(producer.imageDigest));
      return parts.length ? parts.join(" · ") : (producer.pipeline || "—");
    },
    changeDelta(row) {
      const oldS = row.oldSize === undefined || row.oldSize === null ? 0 : row.oldSize;
      const newS = row.newSize === undefined || row.newSize === null ? 0 : row.newSize;
      const d = newS - oldS;
      return (d > 0 ? "+" : "") + d;
    },
    async onRouteChange() {
      const s = ++this.seq;
      const q = parseDatasetQuery(this.qs);
      this.compareFrom = q.from || "";
      this.compareTo = q.to || "";
      this.compareDestination = q.destination || "";
      this.compareOffset = Math.max(0, parseInt(q.coffset || "0", 10) || 0);
      await this.loadCompare(s);
    },
    compareDefaultTo() { return this.overview && this.overview.revision ? this.overview.revision.commit : this.snapshotRef; },
    navigateTo(query) {
      const h = datasetHref(this.repo, this.snapshotRef, "compare", query || {});
      if (window.location.hash === h) {
        this.onRouteChange();
        return;
      }
      window.location.hash = h;
    },
    applyCompare() {
      this.navigateTo({
        from: String(this.compareFrom || "").trim(),
        to: String(this.compareTo || "").trim(),
        destination: String(this.compareDestination || "").trim(),
      });
    },
    comparePage(delta) {
      const paging = this.comparePaging;
      const step = paging && paging.limit ? paging.limit : 100;
      let next;
      if (delta > 0) {
        next = paging && paging.nextOffset !== undefined && paging.nextOffset !== null
          ? paging.nextOffset : this.compareOffset + step;
      } else {
        next = Math.max(0, this.compareOffset - step);
      }
      this.navigateTo({
        from: String(this.compareFrom || "").trim(),
        to: String(this.compareTo || "").trim(),
        destination: String(this.compareDestination || "").trim(),
        coffset: next > 0 ? next : "",
      });
    },
    async loadCompare(s) {
      const from = String(this.compareFrom || "").trim();
      const to = String(this.compareTo || this.compareDefaultTo() || "").trim();
      const destination = String(this.compareDestination || "").trim();
      const paths = comparisonRequestPaths({
        repo: this.repo,
        from,
        to,
        destination,
        offset: this.compareOffset,
      });
      const [unifiedRes, legacyRes] = await Promise.allSettled([
        api(paths.unifiedPath),
        api(paths.legacyPath),
      ]);
      if (s !== this.seq) return;
      this.compareMode = paths.mode;
      const errText = (e) => String((e && e.message) || e || "request failed");
      this.compareUnifiedErr = unifiedRes.status === "fulfilled" ? "" : errText(unifiedRes.reason);
      this.compareLegacyErr = legacyRes.status === "fulfilled" ? "" : errText(legacyRes.reason);
      if (legacyRes.status === "fulfilled") {
        this.compare = legacyRes.value;
      } else {
        this.compare = null;
      }
      if (unifiedRes.status === "fulfilled") {
        this.compareReview = comparisonModel(unifiedRes.value, { mode: paths.mode });
        this.compareErr = "";
      } else if (legacyRes.status === "fulfilled") {
        // Old-server compatibility: keep the legacy changed-files/diff view
        // usable and show the unified endpoint failure as a warning.
        this.compareReview = comparisonModel(legacyRes.value, { mode: paths.mode });
        this.compareErr = "";
      } else {
        this.compareReview = null;
        this.compareErr = this.compareUnifiedErr || this.compareLegacyErr || "comparison failed";
      }
    },
  },
  template: `
    <div>
      <EvaSection title="Compare revisions">
        <template #actions>
          <form class="ds-toolbar" aria-label="compare revisions" @submit.prevent="applyCompare">
            <input class="ds-input" v-model="compareFrom" placeholder="from ref (blank = parent)" aria-label="from revision">
            <span class="muted">→</span>
            <input class="ds-input" v-model="compareTo" :placeholder="'to ref (' + (overview && overview.revision ? overview.revision.commit : revision) + ')'" aria-label="to revision">
            <input class="ds-input" v-model="compareDestination" placeholder="destination repo@branch (optional)" aria-label="promotion destination">
            <EvaButton size="sm" tone="amber" type="submit">compare</EvaButton>
          </form>
        </template>
        <EvaAlert v-if="compareErr" tone="critical" title="compare">{{ compareErr }}</EvaAlert>
        <EvaAlert v-if="compareUnifiedErr && compare" tone="warning" title="unified comparison unavailable">
          {{ compareUnifiedErr }} — showing the legacy changed-files/diff view.
        </EvaAlert>
        <EvaAlert v-if="compareLegacyErr && reviewUnified" tone="warning" title="changed file list unavailable">
          {{ compareLegacyErr }} — review cards still use the unified comparison.
        </EvaAlert>

        <template v-if="reviewUnified">
          <EvaCard title="revision review" dense>
            <div class="keyvals">
              <span class="k">base</span>
              <span>
                <template v-if="review.base">{{ review.base.repo }}@{{ review.base.ref }} <span class="ds-mono" :title="review.base.commit">{{ shortHashH(review.base.commit) }}</span></template>
                <span v-else>no base revision</span>
                <span class="muted"> · source {{ review.baseSource || 'none' }}</span>
              </span>
              <span class="k">head</span>
              <span>{{ review.head ? (review.head.repo + '@' + review.head.ref) : '' }} <span v-if="review.head" class="ds-mono" :title="review.head.commit">{{ shortHashH(review.head.commit) }}</span></span>
              <span class="k">assessment</span>
              <span v-if="review.assessment.head">
                <EvaStatus :state="assessmentTone(review.assessment.head)" :label="assessmentLabel(review.assessment.head)" />
                <span class="muted">production eligible {{ review.assessment.head.productionEligible }} · origin {{ review.assessment.head.origin || '—' }} · available {{ review.assessment.head.available }}</span>
              </span>
              <span v-else class="muted">unavailable</span>
              <span class="k">reasons</span>
              <span>
                <template v-if="review.assessment.head && review.assessment.head.reasons.length">
                  <span v-for="(r, i) in review.assessment.head.reasons" :key="i" class="pill" :title="r.message">{{ r.code }}<span v-if="r.blocking"> (blocking)</span></span>
                </template>
                <span v-else class="muted">—</span>
              </span>
              <span class="k">warnings</span>
              <span>
                <template v-if="review.assessment.head && review.assessment.head.warnings.length">
                  <span v-for="(w, i) in review.assessment.head.warnings" :key="i" class="pill" :title="w.message">{{ w.code }}</span>
                </template>
                <span v-else class="muted">—</span>
              </span>
              <span class="k">destination</span>
              <span v-if="review.answers.promotion.destination">
                <EvaStatus :state="review.answers.promotion.destination.applyable ? 'success' : 'failure'" :label="review.answers.promotion.destination.applyable ? 'applyable' : 'blocked'" />
                <span class="ds-mono">{{ review.answers.promotion.destination.ref }}</span>
              </span>
              <span v-else class="muted">no destination plan</span>
              <span class="k">bounds</span>
              <span class="muted">jobs {{ review.bounds.jobsLimit || 0 }} · files {{ review.bounds.maxFiles || 0 }} · rows {{ review.bounds.maxRows || 0 }} · bytes {{ review.bounds.maxBytes || 0 }}</span>
            </div>
            <EvaAlert v-if="!review.complete" tone="warning" title="incomplete comparison">Comparison evidence is incomplete; see gaps below.</EvaAlert>
            <EvaAlert v-if="review.truncated" tone="warning" title="truncated">At least one bounded comparison answer was truncated.</EvaAlert>
            <EvaAlert v-if="review.gaps.length" tone="warning" title="comparison gaps">
              <div v-for="(g, i) in review.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
            </EvaAlert>
          </EvaCard>

          <EvaCard v-for="section in review.sections" :key="section.key" :title="section.title" :tone="reviewCardTone(section.status)">
            <p class="muted">
              <EvaStatus :state="reviewTone(section.status)" :label="section.status" />
              <span> · complete {{ section.complete }}</span>
              <span v-if="section.truncated"> · truncated</span>
            </p>

            <template v-if="section.key === 'whatChanged'">
              <div class="pulse">
                <EvaStat label="added" :value="section.answer.summary.added" tone="mint" />
                <EvaStat label="modified" :value="section.answer.summary.modified" tone="amber" />
                <EvaStat label="deleted" :value="section.answer.summary.deleted" tone="alert" />
                <EvaStat label="total changes" :value="section.answer.summary.totalChanges" />
                <EvaStat label="unchanged" :value="section.answer.summary.unchanged" />
              </div>
              <p class="muted">bytes: added {{ section.answer.summary.addedBytes }} B · modified {{ section.answer.summary.modifiedOldBytes }} → {{ section.answer.summary.modifiedNewBytes }} B · deleted {{ section.answer.summary.deletedBytes }} B · rename detection {{ section.answer.renameDetection }}</p>
            </template>

            <template v-else-if="section.key === 'inputs'">
              <p class="muted">producers: base {{ section.answer.base ? section.answer.base.producers.length : 0 }} · head {{ section.answer.head ? section.answer.head.producers.length : 0 }} · changed commits {{ section.answer.changedCommits.length }} · missing commits {{ section.answer.missingCommits.length }}</p>
              <p class="muted"><b>base producers</b></p>
              <EvaTable v-if="section.answer.base" :columns="reviewProducerColumns" :rows="section.answer.base.producers" row-key="_key" empty="no base producers">
                <template #cell-manifest="{ row }">{{ row.manifestAvailable ? (row.manifestId || 'available') : 'missing' }}</template>
                <template #cell-inputs="{ row }">{{ (row.sourceCommitments || []).length }} commitment(s) · {{ (row.inputCommits || []).length }} commit(s)</template>
              </EvaTable>
              <p class="muted"><b>head producers</b></p>
              <EvaTable v-if="section.answer.head" :columns="reviewProducerColumns" :rows="section.answer.head.producers" row-key="_key" empty="no head producers">
                <template #cell-manifest="{ row }">{{ row.manifestAvailable ? (row.manifestId || 'available') : 'missing' }}</template>
                <template #cell-inputs="{ row }">{{ (row.sourceCommitments || []).length }} commitment(s) · {{ (row.inputCommits || []).length }} commit(s)</template>
              </EvaTable>
              <EvaTable :columns="reviewInputColumns" :rows="section.answer.changes" row-key="_key" empty="no aligned input changes">
                <template #cell-change="{ row }"><EvaStatus :state="changeTone(row.change)" :label="row.change" /></template>
                <template #cell-changedFields="{ row }">{{ listText(row.changedFields) }}</template>
              </EvaTable>
              <div v-if="section.answer.changedCommits.length" class="muted">
                <b>changed commits:</b>
                <span v-for="(c, i) in section.answer.changedCommits" :key="c._key">
                  <span class="ds-mono" :title="c.commit">{{ shortHashH(c.commit) }}</span> ({{ c.change }})<span v-if="i < section.answer.changedCommits.length - 1"> · </span>
                </span>
              </div>
              <EvaAlert v-if="section.answer.missingCommits.length" tone="warning" title="missing input commits">
                <span v-for="(c, i) in section.answer.missingCommits" :key="i" class="ds-mono">{{ c }} </span>
              </EvaAlert>
            </template>

            <template v-else-if="section.key === 'pipeline'">
              <EvaTable :columns="reviewPipelineColumns" :rows="section.answer.changes" row-key="_key" empty="no pipeline identity changes">
                <template #cell-change="{ row }"><EvaStatus :state="changeTone(row.change)" :label="row.change" /></template>
                <template #cell-changedFields="{ row }">{{ listText(row.changedFields) }}</template>
                <template #cell-base="{ row }">{{ pipelineIdentityLabel(row.base) }}</template>
                <template #cell-head="{ row }">{{ pipelineIdentityLabel(row.head) }}</template>
              </EvaTable>
              <div v-for="change in section.answer.changes" :key="'fields:' + change._key" class="muted">
                <template v-if="change.fieldDiffs && change.fieldDiffs.length">
                  <b>{{ change.pipeline || change.origin || 'producer' }}:</b>
                  <span v-for="(f, i) in change.fieldDiffs" :key="f.field">{{ f.field }} {{ f.base || '—' }} → {{ f.head || '—' }}<span v-if="i < change.fieldDiffs.length - 1"> · </span></span>
                </template>
              </div>
            </template>

            <template v-else-if="section.key === 'schema'">
              <p class="muted">
                scope {{ section.answer.scope }} ·
                tabular files base {{ section.answer.base ? section.answer.base.summary.tabularFiles : '—' }} → head {{ section.answer.head ? section.answer.head.summary.tabularFiles : '—' }} ·
                files profiled base {{ section.answer.base ? section.answer.base.summary.filesProfiled : '—' }} → head {{ section.answer.head ? section.answer.head.summary.filesProfiled : '—' }} ·
                total files delta {{ section.answer.delta.totalFilesDelta }} · total bytes delta {{ section.answer.delta.totalBytesDelta }} · tabular files delta {{ section.answer.delta.tabularFilesDelta }} · files profiled delta {{ section.answer.delta.filesProfiledDelta }}
              </p>
              <EvaTable :columns="reviewSchemaColumns" :rows="section.answer.delta.schemaChanges" row-key="_key" empty="no schema changes">
                <template #cell-column="{ row }">{{ row.column || '—' }}</template>
                <template #cell-from="{ row }">{{ row.from || '—' }}</template>
                <template #cell-to="{ row }">{{ row.to || '—' }}</template>
              </EvaTable>
              <EvaTable v-if="section.answer.delta.formats.length" :columns="reviewFormatColumns" :rows="section.answer.delta.formats" row-key="_key" empty="no format changes" />
            </template>

            <template v-else-if="section.key === 'quality'">
              <p class="muted">outcome: base {{ section.answer.base ? section.answer.base.outcome : '—' }} → head {{ section.answer.head ? section.answer.head.outcome : '—' }} · changed {{ section.answer.delta.outcomeChanged }} · findings delta breaking {{ section.answer.delta.findingsDelta.breaking }} · warning {{ section.answer.delta.findingsDelta.warning }} · info {{ section.answer.delta.findingsDelta.info }}</p>
              <EvaAlert v-if="section.answer.head && section.answer.head.gaps.length" tone="warning" title="head quality gaps">
                <div v-for="(g, i) in section.answer.head.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
              </EvaAlert>
              <EvaTable :columns="reviewQualityProducerColumns" :rows="section.answer.delta.producerChanges" row-key="_key" empty="no producer quality changes">
                <template #cell-change="{ row }"><EvaStatus :state="changeTone(row.change)" :label="row.change" /></template>
                <template #cell-changedFields="{ row }">{{ listText(row.changedFields) }}</template>
              </EvaTable>
              <EvaTable :columns="reviewQualityContractColumns" :rows="section.answer.delta.contractChanges" row-key="_key" empty="no contract evaluation changes">
                <template #cell-change="{ row }"><EvaStatus :state="changeTone(row.change)" :label="row.change" /></template>
                <template #cell-changedFields="{ row }">{{ listText(row.changedFields) }}</template>
              </EvaTable>
            </template>

            <template v-else-if="section.key === 'cost'">
              <div class="keyvals">
                <span class="k">assumptions</span>
                <span>{{ section.answer.assumptions.currency || '—' }} · source {{ section.answer.assumptions.source || '—' }} · defaulted {{ listText(section.answer.assumptions.defaulted) }}</span>
                <span class="k">base estimate</span>
                <span v-if="section.answer.base">
                  <EvaStatus :state="section.answer.base.complete ? 'success' : 'failure'" :label="section.answer.base.complete ? 'complete' : 'incomplete'" />
                  <span v-if="section.answer.base.estimate.total.available">{{ fmtCost(section.answer.base.estimate.total.amount, section.answer.delta.currency) }}</span>
                  <span v-else class="muted">{{ section.answer.base.estimate.total.reason || 'unavailable' }}</span>
                </span>
                <span v-else class="muted">no base</span>
                <span class="k">head estimate</span>
                <span v-if="section.answer.head">
                  <EvaStatus :state="section.answer.head.complete ? 'success' : 'failure'" :label="section.answer.head.complete ? 'complete' : 'incomplete'" />
                  <span v-if="section.answer.head.estimate.total.available">{{ fmtCost(section.answer.head.estimate.total.amount, section.answer.delta.currency) }}</span>
                  <span v-else class="muted">{{ section.answer.head.estimate.total.reason || 'unavailable' }}</span>
                </span>
                <span v-else class="muted">no head</span>
                <span class="k">delta total</span>
                <span>
                  <EvaStatus :state="section.answer.delta.total.available ? 'success' : 'failure'" :label="section.answer.delta.total.available ? 'available' : 'unavailable'" />
                  <span v-if="section.answer.delta.total.available">{{ fmtCost(section.answer.delta.total.amount, section.answer.delta.currency) }}</span>
                  <span v-else class="muted">{{ section.answer.delta.total.reason || 'unavailable' }}</span>
                </span>
                <span class="k">measured usage delta</span>
                <span>
                  <EvaStatus :state="section.answer.delta.measuredUsage.available ? 'success' : 'failure'" :label="section.answer.delta.measuredUsage.available ? 'available' : 'unavailable'" />
                  <template v-if="section.answer.delta.measuredUsage.available">
                    cpu {{ section.answer.delta.measuredUsage.cpuSeconds }}s · gpu {{ section.answer.delta.measuredUsage.gpuSeconds }}s · exec {{ section.answer.delta.measuredUsage.executionSeconds }}s · wall {{ section.answer.delta.measuredUsage.wallSeconds }}s · storage {{ section.answer.delta.measuredUsage.incrementalStorageBytes }} B
                  </template>
                  <span v-else class="muted">{{ section.answer.delta.measuredUsage.reason || 'unavailable' }}</span>
                </span>
                <span class="k">missing usage jobs</span>
                <span>base {{ listText(section.answer.base ? section.answer.base.missingUsageJobs : []) }} · head {{ listText(section.answer.head ? section.answer.head.missingUsageJobs : []) }}</span>
                <span class="k">unavailable producers</span>
                <span>base {{ section.answer.base && section.answer.base.unavailableProducers.length ? section.answer.base.unavailableProducers.length : 0 }} · head {{ section.answer.head && section.answer.head.unavailableProducers.length ? section.answer.head.unavailableProducers.length : 0 }}</span>
              </div>
              <p v-if="section.answer.notes.length" class="muted"><b>notes:</b> {{ section.answer.notes.join(' · ') }}</p>
            </template>

            <template v-else-if="section.key === 'promotion'">
              <div class="keyvals">
                <span class="k">revision verdict</span>
                <span>
                  <EvaStatus :state="reviewTone(section.answer.status)" :label="section.answer.status" />
                  <span class="muted">classification {{ section.answer.headClassification || '—' }} · production eligible {{ section.answer.headProductionEligible }}</span>
                </span>
                <span class="k">head assessment</span>
                <span v-if="section.answer.assessment.head">
                  <EvaStatus :state="assessmentTone(section.answer.assessment.head)" :label="assessmentLabel(section.answer.assessment.head)" />
                  <span class="muted">origin {{ section.answer.assessment.head.origin || '—' }} · persisted {{ section.answer.assessment.head.persisted }}</span>
                </span>
                <span v-else class="muted">unavailable</span>
                <span class="k">assessment changes</span>
                <span>{{ section.answer.assessmentChanges.length }}</span>
              </div>
              <EvaTable v-if="section.answer.assessmentChanges.length" :columns="reviewAssessmentColumns" :rows="section.answer.assessmentChanges" row-key="_key" empty="no assessment changes" />
              <div v-if="section.answer.destination">
                <p class="muted"><b>destination plan</b> (<span class="ds-mono">{{ section.answer.destination.ref }}</span>) — revision eligibility is destination-independent; destination applyability is reported separately.</p>
                <div class="keyvals">
                  <span class="k">applyable</span>
                  <span><EvaStatus :state="section.answer.destination.applyable ? 'success' : 'failure'" :label="section.answer.destination.applyable ? 'applyable' : 'not applyable'" /></span>
                  <span class="k">policy source</span><span>{{ section.answer.destination.destinationPolicySource || '—' }}</span>
                  <span class="k">validation</span><span>{{ section.answer.destination.validation.policy || '—' }} → {{ section.answer.destination.validation.outcome || 'unknown' }}<span v-if="section.answer.destination.validation.overridden"> (overridden)</span></span>
                  <span class="k">plan hash</span><span class="ds-mono">{{ section.answer.destination.planHash || '—' }}</span>
                  <span class="k">expected head</span><span class="ds-mono">{{ section.answer.destination.expectedDestinationHead || '—' }}</span>
                  <span class="k">result</span><span class="ds-mono">{{ section.answer.destination.resultRevision || '—' }}</span>
                  <span class="k">rollback revision</span><span class="ds-mono">{{ section.answer.destination.rollbackRevision || 'null' }}</span>
                  <span class="k">delivery</span><span>{{ section.answer.destination.delivery.action || '—' }} · notify {{ section.answer.destination.delivery.notify }}<span v-if="section.answer.destination.delivery.reason"> · {{ section.answer.destination.delivery.reason }}</span></span>
                  <span class="k">downstream</span><span>direct {{ section.answer.destination.downstreamSummary.direct }} · downstream {{ section.answer.destination.downstreamSummary.downstream }} · will trigger {{ section.answer.destination.downstreamSummary.willTrigger }} · estimated jobs {{ section.answer.destination.downstreamSummary.estimatedJobs }}<span v-if="section.answer.destination.downstreamSummary.inconsistent"> · inconsistent {{ section.answer.destination.downstreamSummary.inconsistent }}</span></span>
                </div>
                <EvaAlert v-if="section.answer.destination.blocking.length" tone="critical" title="destination blocking">
                  <div v-for="b in section.answer.destination.blocking" :key="b._key"><b>{{ b.code }}</b>: {{ b.message }}</div>
                </EvaAlert>
                <EvaAlert v-if="section.answer.destination.warnings.length" tone="warning" title="destination warnings">
                  <div v-for="(w, i) in section.answer.destination.warnings" :key="i">{{ w }}</div>
                </EvaAlert>
              </div>
              <p v-else class="muted">No destination plan requested; the verdict above is revision-level assessment only.</p>
            </template>

            <template v-else-if="section.key === 'downstream'">
              <p class="muted" v-if="section.answer.head">
                head {{ section.answer.head.effectiveBranch || '—' }} · affected {{ section.answer.head.summary.total }} (direct {{ section.answer.head.summary.direct }}, downstream {{ section.answer.head.summary.downstream }}, stopped {{ section.answer.head.summary.stopped }}, blocked {{ section.answer.head.summary.blocked }}, jobs {{ section.answer.head.summary.affectedJobs }})<span v-if="section.answer.head.truncated"> · truncated</span>
              </p>
              <p class="muted" v-if="section.answer.base">
                base {{ section.answer.base.effectiveBranch || '—' }} · affected {{ section.answer.base.summary.total }} (direct {{ section.answer.base.summary.direct }}, downstream {{ section.answer.base.summary.downstream }}, stopped {{ section.answer.base.summary.stopped }}, blocked {{ section.answer.base.summary.blocked }}, jobs {{ section.answer.base.summary.affectedJobs }})<span v-if="section.answer.base.truncated"> · truncated</span>
              </p>
              <div class="keyvals">
                <span class="k">pipeline delta</span><span>added {{ listText(section.answer.delta.pipelinesAdded) }} · removed {{ listText(section.answer.delta.pipelinesRemoved) }} · retained {{ listText(section.answer.delta.pipelinesRetained) }}</span>
                <span class="k">branch delta</span><span>added {{ listText(section.answer.delta.branchesAdded) }} · removed {{ listText(section.answer.delta.branchesRemoved) }} · retained {{ listText(section.answer.delta.branchesRetained) }}</span>
                <span class="k">jobs delta</span><span>{{ section.answer.delta.affectedJobsDelta }}</span>
                <span class="k">same branch</span><span>{{ section.answer.delta.sameEffectiveBranch }} · static pipeline sets equal {{ section.answer.delta.staticPipelineSetsEqual }}<span v-if="section.answer.delta.note"> · {{ section.answer.delta.note }}</span></span>
              </div>
              <EvaTable :columns="reviewDownstreamColumns" :rows="section.answer.head ? section.answer.head.affectedPipelines : []" row-key="_key" empty="no affected pipelines">
                <template #cell-branches="{ row }">{{ listText(row.branches) }}</template>
              </EvaTable>
              <EvaTable v-if="section.answer.base && section.answer.base.affectedPipelines.length" :columns="reviewDownstreamColumns" :rows="section.answer.base.affectedPipelines" row-key="_key" empty="no base affected pipelines">
                <template #cell-branches="{ row }">{{ listText(row.branches) }}</template>
              </EvaTable>
              <div v-if="section.answer.head && section.answer.head.warnings.length" class="muted"><b>head warnings:</b> <span v-for="(w, i) in section.answer.head.warnings" :key="i">{{ w }}; </span></div>
              <div v-if="section.answer.base && section.answer.base.warnings.length" class="muted"><b>base warnings:</b> <span v-for="(w, i) in section.answer.base.warnings" :key="i">{{ w }}; </span></div>
              <p v-if="section.answer.destination" class="muted"><b>destination downstream:</b> {{ section.answer.destination.repo }}@{{ section.answer.destination.branch }} · direct {{ section.answer.destination.summary.direct }} · downstream {{ section.answer.destination.summary.downstream }} · will trigger {{ section.answer.destination.summary.willTrigger }} · delivery {{ section.answer.destination.deliveryAction || '—' }} · notify {{ section.answer.destination.notify }}<span v-if="section.answer.destination.deliveryReason"> · {{ section.answer.destination.deliveryReason }}</span></p>
            </template>

            <div v-if="section.reasons.length" class="muted">
              <b>reasons:</b>
              <span v-for="(r, i) in section.reasons" :key="i">{{ r.code }}<span v-if="r.message"> — {{ r.message }}</span><span v-if="i < section.reasons.length - 1">; </span></span>
            </div>
            <EvaAlert v-if="section.gaps.length" tone="warning" title="gaps">
              <div v-for="(g, i) in section.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
            </EvaAlert>
            <div v-if="section.evidence.length" class="muted">
              <b>evidence:</b>
              <span v-for="(ev, i) in section.evidence" :key="i"><a :href="ev.target" target="_blank" rel="noopener">{{ ev.kind }} {{ shortHashH(ev.id) }}</a><span v-if="i < section.evidence.length - 1"> · </span></span>
            </div>
          </EvaCard>
        </template>

        <template v-if="!reviewUnified && (compare || compareReview)">
          <p class="muted">
            {{ compareMode === 'changed' ? 'default parent/changed-files' : 'arbitrary diff' }} ·
            {{ compareBaseLabel }} → {{ compareHeadLabel }}
            <span v-if="(compare && compare.hasBase === false) || (compareReview && compareReview.baseSource === 'none')"> · no base revision</span>
          </p>
          <div class="pulse">
            <EvaStat label="added" :value="compareSummary.added || 0" tone="mint" />
            <EvaStat label="modified" :value="compareSummary.modified || 0" tone="amber" />
            <EvaStat label="deleted" :value="compareSummary.deleted || 0" tone="alert" />
            <EvaStat label="total changes" :value="compareSummary.totalChanges || 0" />
            <EvaStat label="unchanged" :value="compareSummary.unchanged || 0" />
          </div>
          <p class="muted">bytes: added {{ compareSummary.addedBytes || 0 }} · modified {{ compareSummary.modifiedOldBytes || 0 }} → {{ compareSummary.modifiedNewBytes || 0 }} · deleted {{ compareSummary.deletedBytes || 0 }} · rename detection {{ (compare && compare.renameDetection) || 'none' }}</p>
        </template>

        <EvaCard v-if="compare || (compareReview && !reviewUnified)" title="changed files">
          <EvaTable :columns="changeColumns" :rows="compareChanges" row-key="path" empty="no changed files">
            <template #cell-path="{ row }"><a v-if="row.status !== 'deleted'" :href="fileHref(row.path, compareTargetCommit)">{{ row.path }}</a><span v-else>{{ row.path }}</span></template>
            <template #cell-status="{ row }"><EvaStatus :state="row.status === 'added' ? 'success' : row.status === 'deleted' ? 'failure' : 'queued'" :label="row.status" /></template>
            <template #cell-oldSize="{ row }">{{ row.oldSize === undefined || row.oldSize === null ? '—' : fmtBytes(row.oldSize) }}</template>
            <template #cell-newSize="{ row }">{{ row.newSize === undefined || row.newSize === null ? '—' : fmtBytes(row.newSize) }}</template>
            <template #cell-delta="{ row }">{{ changeDelta(row) }} B</template>
            <template #cell-oldHash="{ row }"><span class="ds-mono" :title="row.oldHash">{{ shortHashH(row.oldHash) }}</span></template>
            <template #cell-newHash="{ row }"><span class="ds-mono" :title="row.newHash">{{ shortHashH(row.newHash) }}</span></template>
          </EvaTable>
          <div v-if="comparePaging" class="pager">
            <EvaButton size="sm" :disabled="compareOffset <= 0" @click="comparePage(-1)">prev</EvaButton>
            <span class="muted">offset {{ comparePaging.offset || 0 }} / {{ comparePaging.total || 0 }}</span>
            <EvaButton size="sm" :disabled="!comparePaging.hasMore" @click="comparePage(1)">next</EvaButton>
          </div>
        </EvaCard>

        <p v-if="!compare && !compareReview && !compareErr" class="muted">loading comparison…</p>
      </EvaSection>
    </div>
  `,
};
