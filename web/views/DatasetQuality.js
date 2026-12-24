// DatasetQuality renders the daemon's dataset quality document for one
// revision: outcome, completeness/truncation, explicit gaps, producer quality
// rows, contract bindings/evaluations, and the on-demand full job report.
// Outcome and evidence limitations are rendered from daemon-owned fields; the
// component never re-derives a producer's quality state or eligibility.
import { api, shortID } from "../shared.js";
import { qualityTone, shortHash } from "../dataset.js";
import { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStatus, EvaTable } from "../eva/index.js";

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

export default {
  name: "DatasetQuality",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStatus, EvaTable },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    subjectCommit: { type: String, default: "" },
  },
  data: () => ({
    seq: 0,
    quality: null,
    qualityErr: "",
    jobReportId: "",
    jobReport: null,
    jobReportErr: "",
    producerColumns: PRODUCER_COLUMNS,
    bindingColumns: BINDING_COLUMNS,
    evalColumns: EVAL_COLUMNS,
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.revision + "\0" + this.subjectCommit; },
    snapshotRef() { return this.subjectCommit || this.revision; },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() { this.seq++; },
  methods: {
    shortID(id) { return shortID(id); },
    shortHashH(h) { return shortHash(h); },
    qualityTone(outcome) { return qualityTone(outcome); },
    async onRouteChange() {
      const s = ++this.seq;
      this.jobReportId = "";
      this.jobReport = null;
      this.jobReportErr = "";
      try {
        const data = await api("/datasets/quality?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.snapshotRef));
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
  },
  template: `
    <div>
      <EvaSection title="Quality">
        <EvaAlert v-if="qualityErr" tone="critical" title="quality">{{ qualityErr }}</EvaAlert>
        <template v-if="quality">
          <EvaCard dense>
            <div class="keyvals">
              <span class="k">requested</span><span>{{ repo }}@{{ revision }}</span>
              <span class="k">resolved commit</span><span class="ds-mono">{{ subjectCommit || revision }}</span>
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
  `,
};
