// Flow: the system as a chain — a live pulse row (is it moving? is
// anything wrong?), the pipeline DAG laid out by data flow (source
// repos -> pipelines -> downstream, edges derived from the output-repo
// naming convention), and recent activity. Auto-refresh.
//
// The chain is the dashboard's primary artifact: an operator of a
// pipeline system reasons in terms of data moving through stages, not
// in terms of an inventory of pipelines and jobs.
import { api, chainLayout, inputRepos, jobPulse, jobHref, shortID, relTime, dur } from "../shared.js";
import {
  EvaAlert,
  EvaCard,
  EvaMeter,
  EvaProgress,
  EvaSection,
  EvaStat,
  EvaStatus,
  EvaTable,
} from "../eva/index.js";

// inspected live jobs: the progress snapshot rides inspect only, so the
// running/queued jobs are re-inspected each refresh, capped to bound
// the request rate
const LIVE_CAP = 8;

const JOB_COLUMNS = [
  { label: "job", key: "job" },
  { label: "pipeline", key: "pipeline" },
  { label: "state", key: "state" },
  { label: "outcome", key: "outcome" },
  { label: "started", key: "started" },
  { label: "duration", key: "duration" },
  { label: "reason", key: "reason" },
];

export default {
  name: "Flow",
  components: {
    EvaAlert,
    EvaCard,
    EvaMeter,
    EvaProgress,
    EvaSection,
    EvaStat,
    EvaStatus,
    EvaTable,
  },
  data: () => ({ pipelines: [], jobs: [], progs: {}, err: "", jobColumns: JOB_COLUMNS }),
  mounted() {
    this.load();
    this.tick = setInterval(this.load, 5000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  methods: {
    async load() {
      try {
        const [p, j] = await Promise.all([
          api("/pipelines"),
          api("/jobs?history=0"),
        ]);
        this.pipelines = p || [];
        this.jobs = j || [];
        this.err = "";
        await this.loadProgress();
      } catch (e) { this.err = String(e.message || e); }
    },
    async loadProgress() {
      const live = this.jobs
        .filter((j) => j.state === "running" || j.state === "queued")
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
    stateOf(p) { return p.state; },
    isPipeline(repo) { return this.pipeNames.has(repo); },
    nodeInputs(p) { return inputRepos(p.input); },
    driverOf(p) {
      if (p.spout) return "spout";
      if (p.input && p.input.cron) return "cron";
      if (p.input && p.input.git) return "git";
      if (p.input && p.input.trigger) return "size-trigger";
      return "";
    },
    // the progress snapshot of the pipeline's live job, if any
    liveProg(p) {
      for (const j of this.jobs) {
        if (j.pipeline !== p.name) continue;
        const x = this.progs[j.id];
        if (x && x.progress) return x.progress;
      }
      return null;
    },
    barPct(prog) {
      return prog && prog.total ? Math.round(prog.done / prog.total * 100) : 0;
    },
    // nodeLive: does the pipeline have a job in flight? (drives the
    // pulsing node border and the animated connector — the pipeline
    // state stays "running" even when idle, so only live jobs mean
    // flow)
    nodeLive(p) {
      return this.jobs.some((j) => j.pipeline === p.name && (j.state === "running" || j.state === "queued"));
    },
    // is any pipeline in levels[levelIdx] actually processing? (the
    // animated connector into that column)
    colLive(levelIdx) {
      const col = this.layout.levels[levelIdx];
      return !!(col && col.some((p) => this.nodeLive(p)));
    },
    // per-pipeline live job-state counts, tallied from the jobs listing
    // (the pipelines listing does not carry jobCounts — inspect does,
    // and inspecting every pipeline per refresh is wasteful)
    countsOf(p) {
      const acc = {};
      for (const j of this.jobs) {
        if (j.pipeline !== p.name) continue;
        acc[j.state] = (acc[j.state] || 0) + 1;
      }
      return Object.entries(acc).sort((a, b) => b[1] - a[1]).slice(0, 3);
    },
    // EVA card tone for a pipeline node: failure dominates, then a live
    // job (flow), otherwise the neutral surface.
    nodeTone(p) {
      const state = this.stateOf(p);
      if (state === "failure" || state === "crashed") return "alert";
      if (this.nodeLive(p)) return "amber";
      return "default";
    },
    jobRowClass(j) {
      return j.state === "failure" || j.state === "killed" ? "rowfail" : null;
    },
  },
  computed: {
    layout() { return chainLayout(this.pipelines); },
    pipeNames() { return new Set(this.pipelines.map((p) => p.name)); },
    pipelineCols() { return this.layout.levels.slice(1); },
    pulse() {
      const jp = jobPulse(this.jobs);
      // datums not yet done: in flight (running) plus still queued
      let queuedDatums = 0;
      for (const j of this.jobs) {
        const p = this.progs[j.id];
        if (p && p.progress) queuedDatums += p.progress.running + p.progress.queued;
      }
      const day = Date.now() - 24 * 3600 * 1000;
      let failedDatums = 0;
      for (const j of this.jobs) {
        const t = new Date(j.finished || "").getTime();
        if (!Number.isNaN(t) && t >= day) failedDatums += j.failed || 0;
      }
      return { jp, queuedDatums, failedDatums };
    },
    trouble() {
      return this.pipelines.filter((p) => p.state === "failure" || p.state === "crashed");
    },
    recentJobs() {
      return [...this.jobs]
        .sort((a, b) => (b.started || "").localeCompare(a.started || ""))
        .slice(0, 15);
    },
  },
  template: `
    <EvaAlert v-if="err" tone="critical" title="flow feed">{{ err }}</EvaAlert>

    <section class="pulse">
      <EvaStat label="jobs running" :value="pulse.jp.running" tone="amber" />
      <EvaStat label="jobs queued" :value="pulse.jp.queued" />
      <EvaStat label="datums in flight" :value="pulse.queuedDatums" />
      <EvaStat label="datums failed · 24h" :value="pulse.failedDatums"
               :tone="pulse.failedDatums > 0 ? 'alert' : 'default'" />
      <EvaStat label="pipelines in trouble" :value="trouble.length"
               :tone="trouble.length > 0 ? 'alert' : 'default'" />
    </section>

    <EvaSection eyebrow="pipeline fabric" title="Flow">
      <template #actions>
        <EvaMeter v-if="pipelines.length" label="operational"
                  :value="pipelines.length - trouble.length" :max="pipelines.length"
                  :tone="trouble.length ? 'alert' : 'mint'" size="sm" />
      </template>
      <div class="chain" v-if="pipelines.length">
        <div class="chain-col" v-if="layout.sources.length">
          <div class="chain-col-head">sources</div>
          <a v-for="s in layout.sources" :key="s.repo" class="pill link"
             :href="'#/datasets/' + encodeURIComponent(s.repo) + '/' + encodeURIComponent(s.branch || 'master') + '/browse'">{{ s.repo }}<template v-if="s.branch && s.branch !== 'master'">@{{ s.branch }}</template></a>
        </div>
        <template v-for="(col, i) in pipelineCols" :key="'col' + col.map((p) => p.name).join('+')">
          <div class="chain-arrow" :class="{ live: colLive(i + 1) }">▶</div>
          <div class="chain-col">
            <EvaCard v-for="p in col" :key="p.name" dense :tone="nodeTone(p)">
              <div class="node-head">
                <a :href="'#/pipelines/' + encodeURIComponent(p.name)"><b>{{ p.name }}</b></a>
                <EvaStatus :state="stateOf(p)" :live="false" />
              </div>
              <div class="node-in" v-if="nodeInputs(p).length">
                <span class="in-lbl">from</span>
                <a v-for="r in nodeInputs(p)" :key="r.repo" class="pill"
                   :class="{ link: isPipeline(r.repo) }"
                   :href="isPipeline(r.repo) ? '#/pipelines/' + encodeURIComponent(r.repo) : undefined">{{ r.repo }}<template v-if="r.branch && r.branch !== 'master'">@{{ r.branch }}</template></a>
              </div>
              <div class="node-in" v-else-if="driverOf(p)">
                <span class="in-lbl">driver</span>
                <span class="pill driver">{{ driverOf(p) }}</span>
              </div>
              <p v-if="p.description" class="muted node-desc">{{ p.description }}</p>
              <div class="node-live" v-if="liveProg(p)"
                   :title="liveProg(p).done + '/' + liveProg(p).total + ' done, ' + liveProg(p).failed + ' failed'">
                <EvaProgress size="sm" tone="mint" :value="barPct(liveProg(p))" />
                <span class="muted">{{ liveProg(p).done }}/{{ liveProg(p).total }}</span>
              </div>
              <div class="node-counts" v-if="countsOf(p).length">
                <EvaStatus v-for="c in countsOf(p)" :key="c[0]" :state="c[0]"
                           :label="c[1] + ' ' + c[0]" :live="false" />
              </div>
              <p v-if="p.reason" class="reason">{{ p.reason }}</p>
            </EvaCard>
          </div>
        </template>
      </div>
      <p v-if="!pipelines.length" class="muted">no pipelines yet — create one with the CLI</p>
      <p class="muted chain-note">chain edges follow the output repo of each pipeline; a pipeline downstream of another lists it under "from"</p>
    </EvaSection>

    <EvaSection eyebrow="activity" title="Recent jobs">
      <EvaTable :columns="jobColumns" :rows="recentJobs" row-key="id"
                :row-class="jobRowClass" empty="no jobs yet">
        <template #cell-job="{ row }">
          <a :href="jobHref(row)">{{ shortID(row.id) }}</a>
        </template>
        <template #cell-state="{ row }"><EvaStatus :state="row.state" :live="false" /></template>
        <template #cell-outcome="{ row }">
          <div class="outcome">
            <EvaStatus v-if="row.processed" state="success" :label="row.processed + ' ✓'" :live="false" />
            <EvaStatus v-if="row.recovered" state="recovered" :label="row.recovered + ' ↻'" :live="false" />
            <EvaStatus v-if="row.failed" state="failure" :label="row.failed + ' ✗'" :live="false" />
            <EvaStatus v-if="row.skipped" state="skipped" :label="row.skipped + ' –'" :live="false" />
            <span v-if="!row.processed && !row.recovered && !row.failed && !row.skipped" class="muted">—</span>
          </div>
        </template>
        <template #cell-started="{ row }">
          <span class="muted" :title="row.started" style="cursor:help">{{ relTime(row.started) }}</span>
        </template>
        <template #cell-duration="{ row }"><span class="muted">{{ dur(row.started, row.finished) }}</span></template>
        <template #cell-reason="{ row }">
          <span class="muted" :title="row.reason">{{ row.reason || "" }}</span>
        </template>
      </EvaTable>
    </EvaSection>
  `,
};
