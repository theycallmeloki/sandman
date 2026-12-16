// Attention: everything that needs a human, in one place, with reasons
// inline — no click-through to learn why something failed. Sections:
// pipelines in failure/crashed, failed/killed jobs, failed datums (from
// the newest failing jobs), and hosts whose heartbeat has lapsed. A
// clear system gets one confident line, not an empty page.
//
// Datums have no cross-job endpoint and the listing is failed-first
// ordered, so the failed datums of the newest failing jobs are pulled
// per job, capped — failures are rare in practice, so the request
// volume stays flat when nothing is wrong.
import { api, jobHref, shortID, relTime, hostStale } from "../shared.js";
import { EvaAlert, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable } from "../eva/index.js";

const DATUM_JOBS_CAP = 3;
const DATUM_LIMIT = 25;
const JOB_COLUMNS = [
  { label: "job", key: "id" },
  { label: "pipeline", key: "pipeline" },
  { label: "state", key: "state" },
  { label: "outcome", key: "outcome" },
  { label: "started", key: "started" },
  { label: "reason", key: "reason" },
];

export default {
  name: "Attention",
  components: { EvaAlert, EvaCard, EvaSection, EvaStat, EvaStatus, EvaTable },
  data: () => ({ pipelines: [], jobs: [], hosts: [], datumJobs: {}, health: null, healthErr: "", err: "", jobColumns: JOB_COLUMNS }),
  mounted() {
    this.load();
    this.tick = setInterval(this.load, 5000);
  },
  beforeUnmount() { clearInterval(this.tick); },
  methods: {
    async load() {
      try {
        const healthReq = api("/health")
          .then((v) => ({ ok: true, v }))
          .catch((e) => ({ ok: false, e: String(e.message || e) }));
        const [p, j, h, hr] = await Promise.all([
          api("/pipelines"),
          api("/jobs?history=0"),
          api("/hosts").catch(() => []),
          healthReq,
        ]);
        this.pipelines = p || [];
        this.jobs = j || [];
        this.hosts = h || [];
        if (hr.ok) {
          this.health = hr.v;
          this.healthErr = "";
        } else {
          this.health = null;
          this.healthErr = hr.e;
        }
        this.err = "";
        await this.loadFailedDatums();
      } catch (e) { this.err = String(e.message || e); }
    },
    ageLabel(seconds) {
      const s = Number(seconds) || 0;
      if (s < 60) return s + "s";
      if (s < 3600) return Math.floor(s / 60) + "m";
      if (s < 86400) return Math.floor(s / 3600) + "h";
      return Math.floor(s / 86400) + "d";
    },
    formatBytes(n) {
      const v = Math.max(0, Number(n) || 0);
      if (v >= 1024 * 1024 * 1024) return (v / (1024 * 1024 * 1024)).toFixed(1) + " GiB";
      if (v >= 1024 * 1024) return (v / (1024 * 1024)).toFixed(1) + " MiB";
      if (v >= 1024) return (v / 1024).toFixed(1) + " KiB";
      return v + " B";
    },
    revisionLabel(r) {
      if (!r) return "none";
      if (r.kind === "trigger") return "trigger " + (r.deliveryId || r.commitId || "?");
      return (r.repo || "") + "@" + (r.branch || "") + ":" + (r.commitId || "");
    },
    // failed datums of the newest failing/killed jobs — the listing is
    // failed-first ordered, so page 0 carries them. Datum listings are
    // identity-only (no state, no reason) unless the pipeline records
    // per-datum statistics, so only stats-enabled pipelines are pulled;
    // the pipeline inspection is cheap because there are few.
    async loadFailedDatums() {
      const targets = this.problemJobs.slice(0, DATUM_JOBS_CAP);
      const pipeInfo = {};
      await Promise.all(targets.map(async (j) => {
        if (pipeInfo[j.pipeline] === undefined) {
          try {
            const info = await api("/pipelines/" + encodeURIComponent(j.pipeline));
            pipeInfo[j.pipeline] = !!info.enableStats;
          } catch { pipeInfo[j.pipeline] = false; }
        }
      }));
      const out = {};
      await Promise.all(targets.map(async (j) => {
        if (!pipeInfo[j.pipeline]) return;
        try {
          const dp = await api("/jobs/" + encodeURIComponent(j.id) + "/datums?limit=" + DATUM_LIMIT + "&page=0");
          out[j.id] = {
            job: j,
            datums: (dp.datums || []).filter((d) => d.state === "failed"),
          };
        } catch {}
      }));
      this.datumJobs = out;
    },
    counts(jc) {
      if (!jc) return [];
      return Object.entries(jc).sort((a, b) => b[1] - a[1]);
    },
  },
  computed: {
    problemPipelines() {
      return this.pipelines.filter((p) => p.state === "failure" || p.state === "crashed");
    },
    problemJobs() {
      return this.jobs
        .filter((j) => j.state === "failure" || j.state === "killed")
        .sort((a, b) => (b.started || "").localeCompare(a.started || ""));
    },
    failedDatumGroups() {
      return Object.values(this.datumJobs).filter((g) => g.datums.length);
    },
    staleHosts() {
      return this.hosts.filter(hostStale);
    },
    problemAlerts() {
      const a = (this.health && this.health.alerts) || [];
      return a.filter((x) => x.status === "warning" || x.status === "critical");
    },
    unknownAlerts() {
      const a = (this.health && this.health.alerts) || [];
      return a.filter((x) => x.status === "unknown");
    },
    oldestUndeliveredHint() {
      const r = this.health && this.health.oldestUndeliveredRevision;
      if (!r) return "oldest: none";
      return "oldest " + this.revisionLabel(r) + " · " + this.ageLabel(r.ageSeconds) + " ago";
    },
    lastBackupLabel() {
      if (!this.health || !this.health.lastSuccessfulBackup) return "none";
      if (this.health.lastSuccessfulBackupAgeSeconds === null || this.health.lastSuccessfulBackupAgeSeconds === undefined) {
        return this.health.lastSuccessfulBackup;
      }
      return this.ageLabel(this.health.lastSuccessfulBackupAgeSeconds) + " ago";
    },
    reclaimableLabel() {
      const r = this.health && this.health.reclaimableStorage;
      if (!r) return "unknown";
      if (!r.known) return "unknown";
      return this.formatBytes(r.bytes) + " (" + r.objects + " objects)";
    },
    allClear() {
      return !this.err && !this.healthErr && !!this.health &&
             this.health.status === "healthy" && !this.problemAlerts.length &&
             !this.problemPipelines.length && !this.problemJobs.length &&
             !this.failedDatumGroups.length && !this.staleHosts.length;
    },
  },
  template: `
    <EvaAlert v-if="err" tone="critical" title="API error">{{ err }}</EvaAlert>
    <EvaAlert v-if="healthErr" tone="critical" title="Health unavailable">
      recovery health could not be read: {{ healthErr }} — state is unknown, not clear
    </EvaAlert>
    <EvaAlert v-else-if="!health" tone="warning" title="Health unknown">
      waiting for the daemon health report — state is unknown, not clear
    </EvaAlert>
    <EvaSection v-if="health" title="Recovery health">
      <div class="pulse">
        <EvaStat label="pending deliveries" :value="health.pendingDeliveries" :hint="oldestUndeliveredHint" :tone="health.pendingDeliveries ? 'alert' : 'mint'" />
        <EvaStat label="interrupted transactions" :value="health.interruptedTransactions" :tone="health.interruptedTransactions ? 'alert' : 'mint'" />
        <EvaStat label="orphaned commits" :value="health.orphanedCommits" :tone="health.orphanedCommits ? 'alert' : 'mint'" />
        <EvaStat label="stale open commits" :value="health.staleOpenCommits" :tone="health.staleOpenCommits ? 'alert' : 'mint'" />
        <EvaStat label="unavailable workers" :value="health.unavailableWorkers" :tone="health.unavailableWorkers ? 'alert' : 'mint'" />
        <EvaStat label="failed metadata writes" :value="health.failedMetadataWrites" :tone="health.failedMetadataWrites ? 'alert' : 'mint'" />
        <EvaStat label="last successful backup" :value="lastBackupLabel" :hint="health.lastSuccessfulBackup || 'never recorded'" />
        <EvaStat label="reclaimable storage" :value="reclaimableLabel" :hint="health.reclaimableStorage && health.reclaimableStorage.known ? 'GC candidates' : 'unknown'" />
      </div>
      <p v-if="health.oldestUndeliveredRevision" class="muted" style="margin:8px 0 0">
        oldest undelivered: {{ revisionLabel(health.oldestUndeliveredRevision) }} ({{ ageLabel(health.oldestUndeliveredRevision.ageSeconds) }} ago)
      </p>
      <p v-if="health.oldestOpenCommit" class="muted" style="margin:4px 0 0">
        oldest stale open commit: {{ health.oldestOpenCommit.repo }}@{{ health.oldestOpenCommit.branch }}:{{ health.oldestOpenCommit.commitId }} ({{ ageLabel(health.oldestOpenCommit.ageSeconds) }} ago)
      </p>
    </EvaSection>
    <EvaSection v-if="problemAlerts.length || unknownAlerts.length" title="Alerts">
      <div style="display:grid;gap:10px">
        <EvaCard v-for="a in problemAlerts" :key="a.code" tone="alert" dense>
          <div><b>{{ a.title }}</b> <span class="muted">{{ a.code }} · {{ a.severity }}</span></div>
          <p class="reason" style="margin:6px 0 0">{{ a.reason }}</p>
          <p class="muted" style="margin:4px 0 0">owner: {{ a.owner }} · runbook: {{ a.runbook }}</p>
        </EvaCard>
        <EvaCard v-for="a in unknownAlerts" :key="a.code" dense>
          <div><b>{{ a.title }}</b> <span class="muted">{{ a.code }} · unknown</span></div>
          <p class="reason" style="margin:6px 0 0">{{ a.reason }}</p>
          <p class="muted" style="margin:4px 0 0">owner: {{ a.owner }} · runbook: {{ a.runbook }}</p>
        </EvaCard>
      </div>
    </EvaSection>
    <EvaAlert v-if="allClear" tone="success" title="All clear">
      <div class="pulse">
        <EvaStat label="pipelines" :value="pipelines.length" tone="mint" />
        <EvaStat label="failed jobs" :value="0" tone="mint" />
        <EvaStat label="failed datums" :value="0" tone="mint" />
        <EvaStat label="hosts heartbeating" :value="hosts.length" tone="mint" />
      </div>
    </EvaAlert>
    <template v-else>
      <EvaSection v-if="problemPipelines.length" title="Pipelines">
        <div style="display:grid;gap:10px">
          <EvaCard v-for="p in problemPipelines" :key="p.name" tone="alert" dense>
            <div>
              <a :href="'#/pipelines/' + encodeURIComponent(p.name)"><b>{{ p.name }}</b></a>
              <EvaStatus :state="p.state" style="margin-left:8px" />
            </div>
            <p class="reason" style="margin:6px 0 0">{{ p.reason || "no reason recorded" }}</p>
            <p v-if="counts(p.jobCounts).length" style="margin:6px 0 0">
              <EvaStatus v-for="c in counts(p.jobCounts)" :key="c[0]" :state="c[0]" :label="c[1] + ' ' + c[0]" :live="false" style="margin-right:6px" />
            </p>
          </EvaCard>
        </div>
      </EvaSection>
      <EvaSection v-if="problemJobs.length" title="Failed jobs">
        <EvaTable :columns="jobColumns" :rows="problemJobs" row-key="id" row-class="rowfail">
          <template #cell-id="{ row }"><a :href="jobHref(row)">{{ shortID(row.id) }}</a></template>
          <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
          <template #cell-outcome="{ row }"><span class="muted">{{ row.processed }} / {{ row.recovered }} / {{ row.failed }} / {{ row.skipped }}</span></template>
          <template #cell-started="{ row }"><span class="muted">{{ relTime(row.started) }}</span></template>
          <template #cell-reason="{ row }"><span :title="row.reason">{{ row.reason || "" }}</span></template>
        </EvaTable>
      </EvaSection>
      <EvaSection v-if="problemJobs.length && !failedDatumGroups.length" title="Failed datums">
        <p class="muted">per-datum statistics are not enabled for the failing pipelines — set <code>enableStats</code> on the spec to inspect individual datums</p>
      </EvaSection>
      <EvaSection v-if="staleHosts.length" title="Hosts">
        <div style="display:grid;gap:10px">
          <EvaCard v-for="h in staleHosts" :key="h.name" tone="alert" dense>
            <div><b>{{ h.name }}</b> <span class="muted">{{ h.addr }}</span></div>
            <p class="reason" style="margin:6px 0 0">no heartbeat since {{ relTime(h.seen) }} — worker may be down</p>
          </EvaCard>
        </div>
      </EvaSection>
    </template>
  `,
};
