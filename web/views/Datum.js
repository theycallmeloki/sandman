// Datum: one datum's full record (input/output files, timing, reason)
// plus a best-effort viewer of its first output file from the job's
// output commit.
import { api, shortID } from "../shared.js";
import { incrementalDatumModel } from "../incremental.js";
import {
  EvaAlert, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable,
} from "../eva/index.js";

export default {
  name: "Datum",
  components: { EvaAlert, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable },
  props: {
    pipeline: { type: String, required: true },
    job: { type: String, required: true },
    datum: { type: String, required: true },
  },
  data: () => ({
    j: null, info: null, out: null, outErr: "", err: "",
    fileCols: [{ label: "file", key: "path" }],
  }),
  mounted() { this.load(); },
  watch: { datum() { this.load(); } },
  methods: {
    async load() {
      try {
        const [j, info] = await Promise.all([
          api("/jobs/" + encodeURIComponent(this.job)),
          api("/jobs/" + encodeURIComponent(this.job) + "/datums/" + encodeURIComponent(this.datum)),
        ]);
        this.j = j;
        this.info = info;
        this.err = "";
        await this.loadOutput();
      } catch (e) { this.err = String(e.message || e); }
    },
    async loadOutput() {
      this.out = null;
      this.outErr = "";
      const f = this.info && this.info.outputFiles && this.info.outputFiles[0];
      if (!f || !this.j || !this.j.outputCommit) return;
      const seg = f.path.split("/").map(encodeURIComponent).join("/");
      try {
        const r = await fetch("/api/v1/commits/" + encodeURIComponent(this.j.outputCommit) + "/files/" + seg);
        if (!r.ok) throw new Error("file fetch " + r.status);
        const text = await r.text();
        let json = null;
        try { json = JSON.parse(text); } catch {}
        this.out = { path: f.path, text, json };
      } catch (e) { this.outErr = String(e.message || e); }
    },
    fileRow(f) {
      return f ? f.path + (f.hash ? " (" + shortID(f.hash) + ")" : "") : "";
    },
  },
  computed: {
    state() { return this.info ? this.info.state : ""; },
    incremental() { return incrementalDatumModel(this.info && this.info.incremental); },
  },
  template: `
    <div class="breadcrumb">
      <a href="#/flow">flow</a> / <a :href="'#/pipelines/' + encodeURIComponent(pipeline)">{{ pipeline }}</a> / <a :href="'#/pipelines/' + encodeURIComponent(pipeline) + '/jobs/' + encodeURIComponent(job)">{{ shortID(job) }}</a> / <span>{{ shortID(datum) }}</span>
    </div>
    <EvaAlert v-if="err" tone="critical" title="datum">{{ err }}</EvaAlert>
    <template v-if="info">
      <EvaSection>
        <template #title>
          {{ shortID(datum) }} <EvaStatus :state="state" />
        </template>
        <EvaCard>
          <div style="display:flex;flex-wrap:wrap;gap:12px;margin-bottom:14px">
            <EvaStat label="process time" :value="info.processTime ? Math.round(info.processTime) : '—'" :unit="info.processTime ? 's' : ''" />
            <EvaStat label="input files" :value="(info.inputFiles || []).length" />
            <EvaStat label="output files" :value="(info.outputFiles || []).length" />
          </div>
          <div class="keyvals">
            <span class="k">state</span><span>{{ state }}</span>
            <span class="k">started</span><span>{{ fmtTime(info.started) }}</span>
            <span class="k">finished</span><span>{{ fmtTime(info.finished) }}</span>
            <span class="k">worker</span><span>{{ info.worker !== undefined && info.worker !== null ? info.worker : "—" }}</span>
            <span class="k">reason</span><span>{{ info.reason || "—" }}</span>
          </div>
          <div style="margin-top:14px">
            <p class="muted" style="margin:0 0 6px">input files</p>
            <EvaTable :columns="fileCols" :rows="info.inputFiles || []" row-key="path" empty="—" dense>
              <template #cell-path="{ row }">{{ fileRow(row) }}</template>
            </EvaTable>
          </div>
          <div style="margin-top:14px">
            <p class="muted" style="margin:0 0 6px">output files</p>
            <EvaTable :columns="fileCols" :rows="info.outputFiles || []" row-key="path" empty="—" dense>
              <template #cell-path="{ row }">{{ fileRow(row) }}</template>
            </EvaTable>
          </div>
        </EvaCard>
      </EvaSection>
      <EvaSection title="Incremental execution">
        <EvaCard v-if="incremental">
          <div class="keyvals">
            <span class="k">outcome</span><span class="ds-mono">{{ incremental.outcome || "—" }}</span>
            <span class="k">reason code</span><span class="ds-mono">{{ incremental.reasonCode || "—" }}</span>
            <span class="k">source</span><span>{{ incremental.source || "—" }}</span>
            <span class="k">provenance</span><span>{{ incremental.provenance || "—" }}</span>
            <span class="k">input hash</span><span class="ds-mono">{{ incremental.inputHash || "—" }}</span>
            <span class="k">observed decision</span>
            <span v-if="incremental.observedDecision">recorded {{ incremental.observedDecision.recorded }} · <span class="ds-mono">{{ incremental.observedDecision.reason || "—" }}</span> · {{ incremental.observedDecision.source || "—" }}<span v-if="incremental.observedDecision.priorJobId"> · prior job <span class="ds-mono">{{ incremental.observedDecision.priorJobId }}</span></span></span>
            <span v-else class="muted">not recorded</span>
            <span class="k">previous</span>
            <span><span v-if="incremental.previousJobId">job <span class="ds-mono">{{ incremental.previousJobId }}</span> · </span>{{ incremental.previousOutcome || "—" }}<span v-if="incremental.previousOutputCommit"> · commit <span class="ds-mono">{{ incremental.previousOutputCommit }}</span></span></span>
            <span class="k">related history</span>
            <span v-if="incremental.relatedHistory">inferred · job <span class="ds-mono">{{ incremental.relatedHistory.jobId }}</span> · {{ incremental.relatedHistory.outcome || "—" }}<span v-if="incremental.relatedHistory.outputCommit"> · commit <span class="ds-mono">{{ incremental.relatedHistory.outputCommit }}</span></span></span>
            <span v-else class="muted">none</span>
            <span class="k">carried from</span>
            <span>{{ incremental.carriedFromJob || "—" }}<span v-if="incremental.carriedFromOutputCommit"> · commit <span class="ds-mono">{{ incremental.carriedFromOutputCommit }}</span></span></span>
            <span class="k">mismatch fields</span><span>{{ (incremental.mismatchFields || []).join(", ") || "—" }}</span>
            <span class="k">evidence</span>
            <span v-if="incremental.evidence.length">
              <span v-for="(ev, i) in incremental.evidence" :key="ev.kind + ':' + ev.id + ':' + ev.target">
                <a v-if="ev.target" :href="ev.target" target="_blank" rel="noopener">{{ ev.kind }} {{ shortID(ev.id) }}</a>
                <span v-else>{{ ev.kind }} {{ shortID(ev.id) }}</span>
                <span v-if="i < incremental.evidence.length - 1"> · </span>
              </span>
            </span>
            <span v-else class="muted">—</span>
          </div>
        </EvaCard>
        <EvaAlert v-else tone="info" title="incremental explanation unavailable">The daemon did not return a per-datum incremental reason; cache reuse is not inferred from the datum state alone.</EvaAlert>
      </EvaSection>
      <EvaSection v-if="out" :title="'Output: ' + out.path">
        <pre v-if="out.json" class="json">{{ JSON.stringify(out.json, null, 2) }}</pre>
        <pre v-else class="json">{{ out.text }}</pre>
      </EvaSection>
      <EvaAlert v-else-if="outErr" tone="warning" title="output viewer">{{ outErr }}</EvaAlert>
    </template>
    <p v-else class="muted">loading…</p>
  `,
};
