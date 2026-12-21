// Pipeline: spec summary + job history with state filtering.
import { api } from "../shared.js";
import {
  EvaAlert, EvaButton, EvaCard, EvaProgress, EvaSection, EvaStatus, EvaTable,
} from "../eva/index.js";

export default {
  name: "Pipeline",
  components: { EvaAlert, EvaButton, EvaCard, EvaProgress, EvaSection, EvaStatus, EvaTable },
  props: { name: { type: String, required: true } },
  data: () => ({
    p: null, jobs: [], progs: {}, filter: "", allVersions: false, err: "",
    jobCols: [
      { label: "job", key: "id" },
      { label: "state", key: "state" },
      { label: "progress", key: "progress" },
      { label: "started", key: "started" },
      { label: "duration", key: "duration" },
      { label: "proc", key: "processed" },
      { label: "rec", key: "recovered" },
      { label: "fail", key: "failed" },
      { label: "skip", key: "skipped" },
      { label: "reason", key: "reason" },
    ],
  }),
  mounted() {
    this.load();
    this.tick = setInterval(() => { if (this.live) this.load(); }, 5000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  watch: { name() { this.load(); } },
  methods: {
    async load() {
      try {
        const list = await api("/pipelines?name=" + encodeURIComponent(this.name));
        this.p = list.find((x) => x.name === this.name) || null;
        let q = "/jobs?pipeline=" + encodeURIComponent(this.name);
        q += this.allVersions ? "&history=-1" : "&history=0";
        if (this.filter) q += "&state=" + encodeURIComponent(this.filter);
        this.jobs = await api(q);
        // live progress for the executing/queued jobs — the inspect
        // payload carries the progress snapshot; lightweight listings
        // stay lean without it
        const live = this.jobs.filter((j) => j.state === "running" || j.state === "queued");
        const out = {};
        await Promise.all(live.map(async (j) => {
          try { out[j.id] = await api("/jobs/" + encodeURIComponent(j.id)); } catch (e) { out[j.id] = null; }
        }));
        this.progs = out;
        this.err = "";
      } catch (e) { this.err = String(e.message || e); }
    },
    progOf(j) { const x = this.progs[j.id]; return x && x.progress; },
    setFilter(s) { this.filter = this.filter === s ? "" : s; this.load(); },
    toggleVersions() { this.allVersions = !this.allVersions; this.load(); },
    counts(jc) {
      if (!jc) return [];
      return Object.entries(jc).sort((a, b) => b[1] - a[1]);
    },
    stateOf() { return this.p.state; },
    envSummary(t) {
      if (!t || !t.env) return "";
      return Object.keys(t.env).join(", ");
    },
  },
  computed: {
    states() {
      const s = new Set(this.jobs.map((j) => j.state));
      return [...s].sort();
    },
    live() { return this.p && !this.p.stopped; },
  },
  template: `
    <div class="breadcrumb"><a href="#/flow">flow</a> / {{ name }}<template v-if="p"> / <a :href="'#/datasets/' + encodeURIComponent(p.name) + '/' + encodeURIComponent(p.outputBranch || 'master') + '/browse'">dataset</a></template></div>
    <EvaAlert v-if="err" tone="critical" title="pipeline">{{ err }}</EvaAlert>
    <template v-if="p">
      <EvaSection>
        <template #title>
          {{ p.name }} <EvaStatus :state="stateOf()" />
          <span v-if="p.reason" class="muted" style="text-transform:none;letter-spacing:0">— {{ p.reason }}</span>
        </template>
        <EvaCard :tone="stateOf() === 'running' ? 'amber' : 'default'">
          <div class="keyvals">
            <span class="k">input</span><span>{{ inputSummary(p.input) }}</span>
            <span class="k">image</span><span>{{ p.transform && p.transform.image || "—" }}</span>
            <span class="k">cmd</span><span>{{ p.transform && p.transform.cmd ? p.transform.cmd.join(" ") : "—" }}</span>
            <span class="k">env</span><span class="muted">{{ envSummary(p.transform) || "—" }}</span>
            <span class="k">parallelism</span><span>{{ p.parallelism ? (p.parallelism.constant !== undefined ? p.parallelism.constant : JSON.stringify(p.parallelism)) : "—" }}</span>
            <span class="k">options</span>
              <span>
                <EvaStatus v-if="p.reprocess" state="success" label="reprocess" />
                <EvaStatus v-if="p.service" state="queued" label="service" />
                <EvaStatus v-if="p.spout" state="queued" label="spout" />
                <EvaStatus v-if="p.enableStats" state="queued" label="stats" />
                <EvaStatus v-if="p.standby" state="standby" label="standby" />
                <EvaStatus v-if="p.autoscaling" state="queued" label="autoscale" />
                <span v-if="!p.reprocess && !p.service && !p.spout" class="muted">—</span>
              </span>
            <span class="k">jobs</span>
              <span><EvaStatus v-for="c in counts(p.jobCounts)" :key="c[0]" :state="c[0]" :label="c[1] + ' ' + c[0]" /></span>
          </div>
        </EvaCard>
      </EvaSection>
      <EvaSection title="Jobs">
        <template #actions>
          <EvaButton size="sm" :tone="!filter ? 'amber' : 'default'" @click="setFilter('')">all</EvaButton>
          <EvaButton v-for="s in states" :key="s" size="sm" :tone="filter === s ? 'amber' : 'default'" @click="setFilter(s)">{{ s }}</EvaButton>
          <label class="toggle"><input type="checkbox" :checked="allVersions" @change="toggleVersions"> all versions</label>
        </template>
        <EvaTable :columns="jobCols" :rows="jobs" empty="no jobs">
          <template #cell-id="{ row }"><a :href="jobHref(row)">{{ shortID(row.id) }}</a></template>
          <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
          <template #cell-progress="{ row }">
            <div v-if="progOf(row) && progOf(row).total > 0" :title="progOf(row).done + '/' + progOf(row).total + ' done'"
                 style="display:flex;align-items:center;gap:8px;min-width:130px">
              <EvaProgress size="sm" :value="progOf(row).done" :max="progOf(row).total" style="flex:1" />
              <span>{{ progOf(row).done }}/{{ progOf(row).total }}</span>
            </div>
            <span v-else class="muted">—</span>
          </template>
          <template #cell-started="{ row }"><span class="muted" :title="fmtTime(row.started)" style="cursor:help">{{ relTime(row.started) }}</span></template>
          <template #cell-duration="{ row }"><span class="muted">{{ dur(row.started, row.finished) }}</span></template>
          <template #cell-reason="{ row }"><span class="muted" :title="row.reason">{{ row.reason || "" }}</span></template>
        </EvaTable>
      </EvaSection>
    </template>
    <p v-else class="muted">loading…</p>
  `,
};
