// Datum: one datum's full record (input/output files, timing, reason)
// plus a best-effort viewer of its first output file from the job's
// output commit.
import { api, shortID } from "../shared.js";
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
      <EvaSection v-if="out" :title="'Output: ' + out.path">
        <pre v-if="out.json" class="json">{{ JSON.stringify(out.json, null, 2) }}</pre>
        <pre v-else class="json">{{ out.text }}</pre>
      </EvaSection>
      <EvaAlert v-else-if="outErr" tone="warning" title="output viewer">{{ outErr }}</EvaAlert>
    </template>
    <p v-else class="muted">loading…</p>
  `,
};
