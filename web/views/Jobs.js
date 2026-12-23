// Jobs: the full cross-pipeline job ledger — filter by pipeline, state,
// and version depth; live jobs carry their progress bar (inspected, per
// the API's inspect-only progress snapshot).
import { api, jobHref, shortID, relTime, dur } from "../shared.js";
import { EvaAlert, EvaButton, EvaProgress, EvaSection, EvaStatus, EvaTable } from "../eva/index.js";

const LIVE_CAP = 12;
const JOB_STATES = ["running", "queued", "paused", "success", "failure", "killed", "skipped"];
const JOB_COLUMNS = [
  { label: "job", key: "id" },
  { label: "pipeline", key: "pipeline" },
  { label: "state", key: "state" },
  { label: "progress", key: "progress" },
  { label: "started", key: "started" },
  { label: "duration", key: "duration" },
  { label: "proc", key: "processed" },
  { label: "rec", key: "recovered" },
  { label: "fail", key: "failed" },
  { label: "skip", key: "skipped" },
  { label: "reason", key: "reason" },
];

export default {
  name: "Jobs",
  components: { EvaAlert, EvaButton, EvaProgress, EvaSection, EvaStatus, EvaTable },
  data: () => ({ pipelines: [], jobs: [], progs: {}, filter: "", pipeline: "", allVersions: false, err: "", JOB_STATES, jobColumns: JOB_COLUMNS }),
  mounted() {
    this.load();
    this.tick = setInterval(() => { this.load(); }, 5000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  watch: { filter() { this.load(); }, pipeline() { this.load(); }, allVersions() { this.load(); } },
  methods: {
    async load() {
      try {
        const [pl] = await Promise.all([api("/pipelines")]);
        this.pipelines = pl || [];
        const q = ["history=" + (this.allVersions ? "-1" : "0")];
        if (this.pipeline) q.push("pipeline=" + encodeURIComponent(this.pipeline));
        if (this.filter) q.push("state=" + encodeURIComponent(this.filter));
        this.jobs = await api("/jobs?" + q.join("&"));
        this.err = "";
        await this.loadProgress();
      } catch (e) { this.err = String(e.message || e); }
    },
    async loadProgress() {
      const live = this.jobs
        .filter((j) => j.state === "running" || j.state === "queued" || j.state === "paused")
        .slice(0, LIVE_CAP);
      const out = {};
      await Promise.all(live.map(async (j) => {
        try {
          const insp = await api("/jobs/" + encodeURIComponent(j.id));
          out[j.id] = insp;
        } catch {}
      }));
      this.progs = out;
    },
    setFilter(s) { this.filter = this.filter === s ? "" : s; },
    jobRowClass(j) { return j.state === "failure" || j.state === "killed" ? "rowfail" : ""; },
    progOf(j) { const x = this.progs[j.id]; return x && x.progress; },
  },
  template: `
    <EvaAlert v-if="err" tone="critical" title="API error">{{ err }}</EvaAlert>
    <EvaSection title="Jobs">
      <template #actions>
        <select class="filter select" v-model="pipeline" aria-label="pipeline filter">
          <option value="">all pipelines</option>
          <option v-for="p in pipelines" :key="p.name" :value="p.name">{{ p.name }}</option>
        </select>
        <EvaButton size="sm" :tone="!filter ? 'amber' : 'default'" :aria-pressed="!filter" @click="setFilter('')">all</EvaButton>
        <EvaButton v-for="s in JOB_STATES" :key="s" size="sm" :tone="filter === s ? 'amber' : 'default'" :aria-pressed="filter === s" @click="setFilter(s)">{{ s }}</EvaButton>
        <label class="toggle"><input type="checkbox" v-model="allVersions"> all versions</label>
      </template>
      <EvaTable :columns="jobColumns" :rows="jobs" row-key="id" :row-class="jobRowClass" empty="no jobs match">
        <template #cell-id="{ row }"><a :href="jobHref(row)">{{ shortID(row.id) }}</a></template>
        <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
        <template #cell-progress="{ row }">
          <div v-if="progOf(row) && progOf(row).total > 0" :title="progOf(row).done + '/' + progOf(row).total + ' done'">
            <EvaProgress size="sm" tone="mint" :value="progOf(row).done" :max="progOf(row).total" />
            <span class="muted">{{ progOf(row).done }}/{{ progOf(row).total }}</span>
          </div>
          <span v-else class="muted">—</span>
        </template>
        <template #cell-started="{ row }"><span class="muted" :title="row.started" style="cursor:help">{{ relTime(row.started) }}</span></template>
        <template #cell-duration="{ row }"><span class="muted">{{ dur(row.started, row.finished) }}</span></template>
        <template #cell-reason="{ row }"><span class="muted" :title="row.reason">{{ row.reason || "" }}</span></template>
      </EvaTable>
    </EvaSection>
  `,
};
