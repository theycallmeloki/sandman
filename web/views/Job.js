// Job: header (state, commits, outcome counts), paginated datum table,
// and a log tail with optional follow.
import { api, shortID } from "../shared.js";
import { recoveryModel } from "../recovery.js";
import { incrementalModel, incrementalDisplayDatums } from "../incremental.js";
import {
  EvaAlert, EvaButton, EvaCard, EvaProgress, EvaSection, EvaStat, EvaStatus, EvaTable,
} from "../eva/index.js";

const PAGE = 100;

export default {
  name: "Job",
  components: { EvaAlert, EvaButton, EvaCard, EvaProgress, EvaSection, EvaStat, EvaStatus, EvaTable },
  props: {
    pipeline: { type: String, required: true },
    job: { type: String, required: true },
  },
  data: () => ({
    j: null, dp: null, page: 0, lines: [], follow: false, err: "", logErr: "",
    datumCols: [
      { label: "datum", key: "id" },
      { label: "state", key: "state" },
      { label: "process time", key: "process" },
      { label: "worker", key: "worker" },
      { label: "started", key: "started" },
      { label: "reason", key: "reason" },
    ],
    incDatumCols: [
      { label: "datum", key: "datumId" },
      { label: "outcome", key: "outcome" },
      { label: "reason", key: "reason" },
      { label: "source", key: "source" },
      { label: "provenance", key: "provenance" },
      { label: "details", key: "details" },
      { label: "evidence", key: "evidence" },
    ],
  }),
  mounted() {
    this.load();
    this.loadLogs();
    this.tick = setInterval(() => {
      this.load();
      if (this.follow) this.loadLogs();
    }, 4000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  // the router reuses this component instance across job→job
  // navigations (same component type): mounted() fires once, so a prop
  // change must reload — otherwise the datum table and the log tail
  // keep showing the previous job's data
  watch: {
    job() { this.page = 0; this.lines = []; this.load(); this.loadLogs(); },
  },
  methods: {
    async load() {
      try {
        const [j, dp] = await Promise.all([
          api("/jobs/" + encodeURIComponent(this.job)),
          api("/jobs/" + encodeURIComponent(this.job) + "/datums?limit=" + PAGE + "&page=" + this.page),
        ]);
        this.j = j;
        this.dp = dp;
        this.err = "";
      } catch (e) { this.err = String(e.message || e); }
    },
    async loadLogs() {
      try {
        const r = await api("/logs?job=" + encodeURIComponent(this.job));
        this.lines = r.lines || [];
        this.logErr = "";
      } catch (e) { this.logErr = String(e.message || e); }
    },
    setPage(p) {
      if (p < 0 || (this.dp && p >= this.dp.totalPages)) return;
      this.page = p;
      this.load();
    },
    toggleFollow() {
      this.follow = !this.follow;
      if (this.follow) this.loadLogs();
    },
    // joined in a method, not the template: an escaped "\n" inside the
    // template literal double-escapes through the template compiler's
    // expression parser and corrupts the generated render code
    logText() {
      return this.lines.join("\n");
    },
    // range and PAGE are module/instance state the template cannot see
    // (runtime-compiled templates resolve only component bindings)
    range() {
      if (!this.dp) return "—";
      const first = this.dp.page * PAGE + 1;
      const last = Math.min((this.dp.page + 1) * PAGE, this.total());
      return first + "–" + last + " of " + this.total();
    },
    total() {
      // the live progress snapshot carries the exact datum count; the
      // outcome counters only accumulate once the job finishes
      if (this.j && this.j.progress) return this.j.progress.total;
      if (!this.dp) return 0;
      if (!this.j) return 0;
      return (this.j.processed || 0) + (this.j.recovered || 0) +
             (this.j.failed || 0) + (this.j.skipped || 0);
    },
    // ---- live progress (see Job.Progress on the API) ----
    prog() { return this.j && this.j.progress; },
    pct(kind) {
      const p = this.prog();
      if (!p || !p.total) return 0;
      if (kind === "failed") return Math.round(p.failed / p.total * 100);
      // the green segment is the done portion that is NOT failed; the
      // red failed segment sits inside it, so the two never overlap
      return Math.round((p.done - p.failed) / p.total * 100);
    },
    fmtETA(sec) {
      if (!isFinite(sec) || sec <= 0) return "—";
      if (sec < 90) return "≈ " + Math.round(sec) + "s";
      if (sec < 5400) return "≈ " + Math.round(sec / 60) + " min";
      return "≈ " + (sec / 3600).toFixed(1) + " h";
    },
    etaText() {
      const p = this.prog();
      if (!p || !this.live) return "—";
      if (p.queued <= 0) return "all datums dispatched";
      if (!p.avgProcessTime || !this.j.workers || !this.j.workers.length) {
        return "warming up — no finished datums yet";
      }
      const eta = p.queued * p.avgProcessTime / this.j.workers.length;
      return this.fmtETA(eta) + " — " + p.queued + " queued × " +
        p.avgProcessTime.toFixed(1) + "s avg ÷ " + this.j.workers.length + " workers";
    },
    workerList() { return (this.j && this.j.workers) || []; },
    workerLabel(w) {
      let s = "w" + w.worker;
      if (w.datum) s += " · " + shortID(w.datum);
      if (w.queue > 0) s += " · " + w.queue + " queued";
      return s;
    },
    summary() {
      if (!this.j) return [];
      return [
        ["processed", this.j.processed, "success"],
        ["recovered", this.j.recovered, "recovered"],
        ["failed", this.j.failed, "failure"],
        ["skipped", this.j.skipped, "skipped"],
      ].filter((x) => x[1] > 0);
    },
    recoveryTone(status) {
      if (status === "allowed") return "success";
      if (status === "blocked" || status === "unknown") return "failure";
      return "skipped";
    },
    incDatums() {
      return incrementalDisplayDatums(this.incremental);
    },
    incHidden() {
      if (!this.incremental) return 0;
      return Math.max(0, this.incremental.datums.length - this.incDatums().length);
    },
    incReasonText(counts) {
      return (counts || []).map((c) => c.code + "=" + c.count).join(" · ") || "—";
    },
    incTransferText(tc) {
      const n = (v) => (v === null || v === undefined ? "unknown" : v);
      return "available " + tc.available + " · known " + tc.known +
        " · source " + (tc.source || "—") +
        " · hits " + n(tc.hits) + " · misses " + n(tc.misses) +
        " · bytesSaved " + n(tc.bytesSaved) + " · corruptions " + n(tc.corruptions) +
        " · evictions " + n(tc.evictions);
    },
    incDatumMeta(d) {
      const parts = [];
      if (d.inputHash) parts.push("hash=" + shortID(d.inputHash));
      if (d.observedDecision && d.observedDecision.recorded) {
        parts.push("decision=observed(" + d.observedDecision.reason + ")");
      } else if (!d.observedDecision) {
        parts.push("decision=not_recorded");
      }
      if (d.previousJobId) parts.push("prevJob=" + shortID(d.previousJobId));
      if (d.previousOutcome) {
        parts.push("prev=" + d.previousOutcome + (d.previousOutputCommit ? "@" + shortID(d.previousOutputCommit) : ""));
      }
      if (d.relatedHistory) {
        parts.push("relatedHistory=inferred(" + shortID(d.relatedHistory.jobId) +
          (d.relatedHistory.outcome ? ":" + d.relatedHistory.outcome : "") + ")");
      }
      if (d.carriedFromJob) {
        parts.push("carried=" + shortID(d.carriedFromJob) + (d.carriedFromOutputCommit ? "@" + shortID(d.carriedFromOutputCommit) : ""));
      }
      if (d.mismatchFields && d.mismatchFields.length) parts.push("mismatch=" + d.mismatchFields.join(","));
      return parts.join(" · ");
    },
  },
  computed: {
    state() { return this.j ? this.j.state : ""; },
    live() { return this.state === "running" || this.state === "queued" || this.state === "paused"; },
    recovery() { return recoveryModel(this.j); },
    incremental() { return incrementalModel(this.j); },
  },
  template: `
    <div class="breadcrumb">
      <a href="#/flow">flow</a> / <a :href="'#/pipelines/' + encodeURIComponent(pipeline)">{{ pipeline }}</a> / <span>{{ shortID(job) }}</span>
    </div>
    <EvaAlert v-if="err" tone="critical" title="job">{{ err }}</EvaAlert>
    <template v-if="j">
      <EvaSection>
        <template #title>
          {{ shortID(j.id) }} <EvaStatus :state="state" />
          <span v-if="j.reason" class="muted" style="text-transform:none;letter-spacing:0">— {{ j.reason }}</span>
        </template>
        <EvaCard>
          <div class="keyvals">
            <span class="k">started</span><span>{{ fmtTime(j.started) }} ({{ relTime(j.started) }})</span>
            <span class="k">finished</span><span>{{ fmtTime(j.finished) }}</span>
            <span class="k">duration</span><span>{{ dur(j.started, j.finished) }}</span>
            <span class="k">input commits</span><span>{{ (j.inputCommits || []).map(shortID).join(", ") || "—" }}</span>
            <span class="k">output commit</span><span>{{ shortID(j.outputCommit) || "—" }}</span>
            <span class="k">outcome</span>
              <span><EvaStatus v-for="s in summary()" :key="s[0]" :state="s[2]" :label="s[1] + ' ' + s[0]" /><span v-if="!summary().length" class="muted">—</span></span>
          </div>
        </EvaCard>
      </EvaSection>
      <EvaSection v-if="recovery" title="Recovery">
        <EvaCard :tone="recovery.promotion.status === 'blocked' || recovery.promotion.status === 'unknown' ? 'alert' : 'default'">
          <div class="keyvals">
            <span class="k">failure</span>
            <span>{{ recovery.failure.category }}<span v-if="recovery.failure.reason"> — {{ recovery.failure.reason }}</span> <span class="muted">· source {{ recovery.failure.categorySource }}</span></span>
            <span class="k">counts</span>
            <span>total {{ recovery.counts.total }} · processed {{ recovery.counts.processed }} · recovered {{ recovery.counts.recovered }} · failed {{ recovery.counts.failed }} · skipped {{ recovery.counts.skipped }} · remaining {{ recovery.counts.remaining }}</span>
            <span class="k">output</span>
            <span>{{ recovery.output.state }}<span v-if="recovery.output.commit"> · commit <span class="ds-mono">{{ recovery.output.commit }}</span></span><span v-if="recovery.output.lifecycle"> · lifecycle {{ recovery.output.lifecycle }}</span><span v-if="recovery.output.publication"> · publication {{ recovery.output.publication }}</span></span>
            <span class="k">promotion</span>
            <span><EvaStatus :state="recoveryTone(recovery.promotion.status)" :label="recovery.promotion.status" /> · classification {{ recovery.promotion.classification }} · production eligible {{ recovery.promotion.productionEligible }} · policy {{ recovery.promotion.policy }} · destination evaluated {{ recovery.promotion.destinationEvaluated }}</span>
            <span class="k">preserved</span>
            <span>successful datums {{ recovery.preserved.successfulDatums }} · datum results {{ recovery.preserved.datumResults }} · manifest {{ recovery.preserved.manifestId || '—' }} · logs {{ recovery.preserved.logsAvailable ? 'available' : 'unavailable' }}</span>
          </div>
          <EvaAlert v-if="recovery.promotion.reasons.length" tone="warning" title="promotion reasons">
            <div v-for="(reason, i) in recovery.promotion.reasons" :key="'reason:' + i"><b>{{ reason.code }}</b><span v-if="reason.message">: {{ reason.message }}</span></div>
          </EvaAlert>
          <EvaAlert v-if="recovery.promotion.warnings.length" tone="info" title="recovery warnings">
            <div v-for="(warning, i) in recovery.promotion.warnings" :key="'warning:' + i"><b>{{ warning.code }}</b><span v-if="warning.message">: {{ warning.message }}</span></div>
          </EvaAlert>
          <EvaAlert v-if="recovery.preserved.quarantine" tone="warning" title="quarantine evidence">
            <div v-if="recovery.preserved.quarantine.repository">{{ recovery.preserved.quarantine.repository }}@{{ recovery.preserved.quarantine.branch }}<span v-if="recovery.preserved.quarantine.pathPrefix">:{{ recovery.preserved.quarantine.pathPrefix }}</span></div>
            <div v-if="recovery.preserved.quarantine.commit">commit {{ recovery.preserved.quarantine.commit }}</div>
            <div v-if="recovery.preserved.quarantine.error">error {{ recovery.preserved.quarantine.error }}</div>
          </EvaAlert>
          <div v-if="recovery.suggestedActions.length">
            <p class="muted"><b>suggested actions</b> — advisory; this page never executes them</p>
            <ul class="recovery-actions">
              <li v-for="(action, i) in recovery.suggestedActions" :key="'action:' + i">
                <span>{{ action.label }}</span>: <span class="ds-mono">{{ action.command }}</span>
                <div v-if="action.safetyNote" class="muted">{{ action.safetyNote }}</div>
              </li>
            </ul>
          </div>
        </EvaCard>
      </EvaSection>
      <EvaSection title="Incremental execution">
        <EvaCard v-if="incremental" :tone="!incremental.available || !incremental.complete ? 'amber' : 'default'">
          <EvaAlert v-if="!incremental.available" tone="warning" title="incremental explanation unavailable">This job record has no per-datum incremental evidence; cache hits are not inferred from skipped state alone.</EvaAlert>
          <div class="keyvals">
            <span class="k">cache policy</span>
            <span>mode {{ incremental.cachePolicy.mode || "—" }}<span v-if="incremental.cachePolicy.namespace"> · namespace <span class="ds-mono">{{ incremental.cachePolicy.namespace }}</span></span></span>
            <span class="k">execution identity</span>
            <span>pipelineVersion {{ incremental.executionIdentity.pipelineVersion }} · specCommit {{ shortID(incremental.executionIdentity.specCommit) || "—" }} · transformHash {{ shortID(incremental.executionIdentity.transformHash) || "—" }} · imageDigest {{ shortID(incremental.executionIdentity.imageDigest) || "—" }} · execConfigHash {{ shortID(incremental.executionIdentity.execConfigHash) || "—" }} · complete {{ incremental.executionIdentity.complete }}</span>
            <span class="k">counts</span>
            <span>total {{ incremental.counts.total }} · processed {{ incremental.counts.processed }} · recovered {{ incremental.counts.recovered }} · failed {{ incremental.counts.failed }} · skipped {{ incremental.counts.skipped }} · remaining {{ incremental.counts.remaining }}</span>
            <span class="k">by reason</span>
            <span>{{ incReasonText(incremental.counts.byReason) }}</span>
            <span class="k">transfer cache</span>
            <span>{{ incTransferText(incremental.transferCache) }}</span>
            <span class="k">history scan</span>
            <span>{{ incremental.historyScanNotNeeded ? "not needed (recorded decision evidence complete)" : (incremental.historyScanUsed ? "used" : "not used") }} · recordsRead {{ incremental.historyScanRecordsRead }}</span>
          </div>
          <EvaAlert v-if="incremental.transferCache.gaps.length" tone="info" title="transfer cache gaps">
            <div v-for="(g, i) in incremental.transferCache.gaps" :key="'tc:' + i"><b>{{ g.code }}</b> <span class="ds-mono">{{ g.subject }}</span>: {{ g.message }}</div>
          </EvaAlert>
          <EvaAlert v-if="incremental.historyScanTruncated" tone="warning" title="history scan truncated">The bounded job-history scan was cut off before all job records were read; predecessor evidence may be incomplete and missing history is not shown as new-datum evidence.</EvaAlert>
          <EvaAlert v-if="incremental.datumsTruncated" tone="warning" title="truncated">Datum explanations were truncated by the daemon; counts cover all datums.</EvaAlert>
          <EvaAlert v-if="!incremental.complete" tone="warning" title="incomplete">Incremental evidence is incomplete; see gaps below.</EvaAlert>
          <EvaAlert v-if="incremental.gaps.length" tone="warning" title="incremental gaps">
            <div v-for="(g, i) in incremental.gaps" :key="'gap:' + i"><b>{{ g.code }}</b> <span class="ds-mono">{{ g.subject }}</span>: {{ g.message }}</div>
          </EvaAlert>
          <div v-if="incremental.datums.length" style="margin-top:14px">
            <p class="muted" style="margin:0 0 6px">datum reasons — showing {{ incDatums().length }} of {{ incremental.datums.length }}</p>
            <EvaTable :columns="incDatumCols" :rows="incDatums()" row-key="datumId" empty="no datum explanations">
              <template #cell-datumId="{ row }">
                <a :href="'#/pipelines/' + encodeURIComponent(pipeline) + '/jobs/' + encodeURIComponent(job) + '/datums/' + encodeURIComponent(row.datumId)">{{ row.datumId }}</a>
              </template>
              <template #cell-outcome="{ row }"><span class="ds-mono">{{ row.outcome || "—" }}</span></template>
              <template #cell-reason="{ row }"><span class="ds-mono">{{ row.reasonCode || "—" }}</span></template>
              <template #cell-source="{ row }"><span class="muted">{{ row.source || "—" }}</span></template>
              <template #cell-provenance="{ row }"><span class="muted">{{ row.provenance || "—" }}</span></template>
              <template #cell-details="{ row }"><span class="muted">{{ incDatumMeta(row) || "—" }}</span></template>
              <template #cell-evidence="{ row }">
                <span v-if="row.evidence.length">
                  <span v-for="(ev, i) in row.evidence" :key="ev.kind + ':' + ev.id + ':' + ev.target">
                    <a v-if="ev.target" :href="ev.target" target="_blank" rel="noopener">{{ ev.kind }} {{ shortID(ev.id) }}</a>
                    <span v-else>{{ ev.kind }} {{ shortID(ev.id) }}</span>
                    <span v-if="i < row.evidence.length - 1"> · </span>
                  </span>
                </span>
                <span v-else class="muted">—</span>
              </template>
            </EvaTable>
            <p v-if="incHidden() > 0" class="muted">showing first {{ incDatums().length }} of {{ incremental.datums.length }} datum explanations; inspect the job JSON for the rest.</p>
          </div>
          <p v-else class="muted">no datum explanations</p>
        </EvaCard>
        <EvaAlert v-else tone="info" title="incremental explanation unavailable">The daemon did not return an incremental execution explanation for this job; cache reuse is not inferred.</EvaAlert>
      </EvaSection>
      <EvaSection v-if="prog() && prog().total > 0">
        <template #title>
          Progress
          <span class="muted" style="text-transform:none;letter-spacing:0">— {{ prog().done }}/{{ prog().total }} datums</span>
        </template>
        <EvaCard :tone="live ? 'amber' : 'default'">
          <div style="display:grid;gap:8px">
            <EvaProgress label="done" :value="pct('ok')" tone="mint"
              :title="prog().done + '/' + prog().total + ' done, ' + prog().failed + ' failed'" />
            <EvaProgress v-if="prog().failed > 0" label="failed" :value="pct('failed')" tone="alert" size="sm"
              :title="prog().failed + ' failed of ' + prog().total" />
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:12px;margin:12px 0">
            <EvaStat label="done" :value="prog().done" tone="mint" />
            <EvaStat label="failed" :value="prog().failed" tone="alert" />
            <EvaStat label="running" :value="prog().running" tone="amber" />
            <EvaStat label="queued" :value="prog().queued" />
            <EvaStat label="avg / datum" :value="prog().avgProcessTime ? prog().avgProcessTime.toFixed(1) + 's' : '—'" />
          </div>
          <div class="keyvals">
            <span class="k">eta</span><span>{{ etaText() }}</span>
            <template v-if="live">
              <span class="k">workers</span>
              <span style="display:inline-flex;flex-wrap:wrap;gap:6px">
                <EvaStatus v-for="w in workerList()" :key="w.worker"
                  :state="w.datum ? 'running' : 'standby'"
                  :label="workerLabel(w)"
                  :title="w.datum ? 'processing ' + w.datum + (w.started ? ' since ' + w.started : '') : 'idle'" />
                <span v-if="!workerList().length" class="muted">—</span>
              </span>
            </template>
          </div>
        </EvaCard>
      </EvaSection>
      <EvaSection>
        <template #title>
          Datums
          <span class="muted" style="text-transform:none;letter-spacing:0">— {{ range() }} (state-ordered: failed first)</span>
        </template>
        <template #actions>
          <div class="pager" v-if="dp && dp.totalPages > 1">
            <EvaButton size="sm" :disabled="page <= 0" @click="setPage(page - 1)">prev</EvaButton>
            <span class="muted">page {{ page + 1 }} / {{ dp.totalPages }}</span>
            <EvaButton size="sm" :disabled="page >= dp.totalPages - 1" @click="setPage(page + 1)">next</EvaButton>
          </div>
        </template>
        <EvaTable :columns="datumCols" :rows="dp ? (dp.datums || []) : []" empty="no datums">
          <template #cell-id="{ row }">
            <a :href="'#/pipelines/' + encodeURIComponent(pipeline) + '/jobs/' + encodeURIComponent(job) + '/datums/' + encodeURIComponent(row.id)">{{ row.id }}</a>
          </template>
          <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
          <template #cell-process="{ row }">{{ row.processTime ? Math.round(row.processTime) + "s" : "—" }}</template>
          <template #cell-worker="{ row }"><span class="muted">{{ row.worker !== undefined && row.worker !== null ? row.worker : "—" }}</span></template>
          <template #cell-started="{ row }"><span class="muted">{{ relTime(row.started) }}</span></template>
          <template #cell-reason="{ row }"><span class="muted" :title="row.reason || (row.incremental && row.incremental.reasonCode) || ''">{{ (row.incremental && row.incremental.reasonCode) || row.reason || "" }}</span></template>
        </EvaTable>
      </EvaSection>
      <EvaSection title="Logs">
        <template #actions>
          <label class="toggle"><input type="checkbox" :checked="follow" @change="toggleFollow"> follow</label>
        </template>
        <EvaAlert v-if="logErr" tone="critical" title="logs">{{ logErr }}</EvaAlert>
        <div class="logs">{{ logText() || "(no log lines)" }}</div>
      </EvaSection>
    </template>
    <p v-else class="muted">loading…</p>
  `,
};
