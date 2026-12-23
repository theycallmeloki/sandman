// Fleet: the infrastructure inventory — execution hosts (with heartbeat
// freshness), service pipelines, and build/version info. Auto-refresh.
import { api, relTime, hostStale } from "../shared.js";
import { EvaAlert, EvaCard, EvaSection, EvaStatus, EvaTable } from "../eva/index.js";

const HOST_COLUMNS = [
  { label: "host", key: "host" },
  { label: "addr", key: "addr" },
  { label: "labels", key: "labels" },
  { label: "gpus", key: "gpus" },
  { label: "last heartbeat", key: "heartbeat" },
];
const SERVICE_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "port", key: "port" },
  { label: "annotations", key: "annotations" },
];

export default {
  name: "Fleet",
  components: { EvaAlert, EvaCard, EvaSection, EvaStatus, EvaTable },
  data: () => ({ hosts: [], services: [], version: "", err: "", hostColumns: HOST_COLUMNS, serviceColumns: SERVICE_COLUMNS }),
  mounted() {
    this.load();
    this.tick = setInterval(this.load, 5000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  methods: {
    async load() {
      try {
        const [h, s, v] = await Promise.all([
          api("/hosts").catch(() => []),
          api("/services").catch(() => []),
          api("/version").catch(() => ({})),
        ]);
        this.hosts = h;
        this.services = s;
        this.version = v.version || "";
        this.err = "";
      } catch (e) { this.err = String(e.message || e); }
    },
    hostRowClass(h) { return hostStale(h) ? "rowfail" : ""; },
  },
  template: `
    <EvaAlert v-if="err" tone="critical" title="API error">{{ err }}</EvaAlert>
    <EvaSection title="Hosts">
      <EvaTable
        :columns="hostColumns"
        :rows="hosts"
        row-key="name"
        :row-class="hostRowClass"
        empty="no execution hosts registered — jobs run on the control plane itself"
      >
        <template #cell-host="{ row }"><b>{{ row.name }}</b></template>
        <template #cell-addr="{ row }"><span class="muted">{{ row.addr }}</span></template>
        <template #cell-labels="{ row }">
          <span v-for="l in (row.labels || [])" :key="l" class="pill">{{ l }}</span>
          <span v-if="!(row.labels || []).length" class="muted">—</span>
        </template>
        <template #cell-gpus="{ row }">
          <span v-for="g in (row.gpus || [])" :key="g.index" class="pill" :class="{ failure: g.busy }">GPU{{ g.index }} {{ g.name }}<template v-if="g.memoryMiB"> · {{ g.memoryMiB }}MiB</template><template v-if="g.busy"> · busy</template></span>
          <span v-if="!(row.gpus || []).length" class="muted">—</span>
        </template>
        <template #cell-heartbeat="{ row }">
          <span class="muted">{{ relTime(row.seen) }}</span>
          <EvaStatus v-if="hostStale(row)" state="failure" label="no heartbeat" style="margin-left:8px" />
        </template>
      </EvaTable>
    </EvaSection>
    <EvaSection title="Services">
      <EvaTable :columns="serviceColumns" :rows="services" row-key="pipeline" empty="no service pipelines">
        <template #cell-pipeline="{ row }"><a :href="'#/pipelines/' + encodeURIComponent(row.pipeline)"><b>{{ row.pipeline }}</b></a></template>
        <template #cell-port="{ row }"><span class="muted">:{{ row.internalPort }} → :{{ row.externalPort }}</span></template>
        <template #cell-annotations="{ row }"><span class="muted">{{ row.annotations ? JSON.stringify(row.annotations) : "—" }}</span></template>
      </EvaTable>
    </EvaSection>
    <EvaSection v-if="version" title="Build">
      <EvaCard dense><span class="muted">build</span> <b>{{ version }}</b> · Sandman Console · read-only — writes go through the CLI</EvaCard>
    </EvaSection>
  `,
};
