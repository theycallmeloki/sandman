// Dataset: the routed dataset workflow page. Navigation and the selected
// revision shell live in DatasetShell; Investigation, Compare, Quality, and
// Promote/Rollback live in their own components. This view keeps the simple
// read-only tab state (Browse, Preview, Lineage, History, Consumers) plus the
// hash query state so reloads and deep links preserve context.
import { api, jobHref, shortID, relTime, fmtTime } from "../shared.js";
import {
  datasetFileHref,
  datasetHref,
  parseDatasetQuery,
  formatBytes,
  shortHash,
} from "../dataset.js";
import DatasetShell from "./DatasetShell.js";
import DatasetInvestigation from "./DatasetInvestigation.js";
import DatasetComparison from "./DatasetComparison.js";
import DatasetPromotion from "./DatasetPromotion.js";
import DatasetQuality from "./DatasetQuality.js";
import {
  EvaAlert,
  EvaButton,
  EvaCard,
  EvaSection,
  EvaStat,
  EvaStatus,
  EvaTable,
} from "../eva/index.js";

const FILE_COLUMNS = [
  { label: "path", key: "path" },
  { label: "size", key: "size" },
  { label: "hash", key: "hash" },
];
const LINEAGE_COLUMNS = [
  { label: "commit", key: "commit" },
  { label: "repo", key: "repo" },
  { label: "depth", key: "depth" },
  { label: "producer", key: "producer" },
  { label: "files", key: "files" },
  { label: "inputs", key: "inputs" },
];
const HISTORY_COLUMNS = [
  { label: "commit", key: "id" },
  { label: "description", key: "description" },
  { label: "created", key: "createdAt" },
  { label: "parent", key: "parentId" },
  { label: "finished", key: "finished" },
  { label: "lifecycle", key: "lifecycle" },
];
const PROMO_COLUMNS = [
  { label: "promotion", key: "id" },
  { label: "action", key: "action" },
  { label: "status", key: "status" },
  { label: "destination", key: "destination" },
  { label: "source", key: "source" },
  { label: "result", key: "result" },
  { label: "created", key: "createdAt" },
];
const CONSUMER_COLUMNS = [
  { label: "pipeline", key: "pipeline" },
  { label: "role", key: "role" },
  { label: "hop", key: "hop" },
  { label: "state", key: "state" },
  { label: "branches", key: "branches" },
  { label: "via", key: "via" },
  { label: "bindings", key: "bindings" },
  { label: "jobs", key: "jobs" },
  { label: "blocked by", key: "blockedBy" },
];

export default {
  name: "Dataset",
  components: {
    EvaAlert,
    EvaButton,
    EvaCard,
    EvaSection,
    EvaStat,
    EvaStatus,
    EvaTable,
    DatasetShell,
    DatasetInvestigation,
    DatasetComparison,
    DatasetPromotion,
    DatasetQuality,
  },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    tab: { type: String, default: "browse" },
    qs: { type: String, default: "" },
  },
  data: () => ({
    seq: 0,
    loadedKey: "",

    overview: null,
    overviewErr: "",

    browseColumns: FILE_COLUMNS,
    lineageColumns: LINEAGE_COLUMNS,
    historyColumns: HISTORY_COLUMNS,
    promoColumns: PROMO_COLUMNS,
    consumerColumns: CONSUMER_COLUMNS,

    prefix: "",
    sort: "path",
    browseOffset: 0,
    browseLimit: 50,
    files: null,
    filesErr: "",

    previewPath: "",
    previewRev: "",
    file: null,
    fileErr: "",

    lineage: null,
    lineageErr: "",

    historyOffset: 0,
    history: null,
    historyErr: "",
    promotions: [],
    promoErr: "",

    consumers: null,
    consumersErr: "",
    expanded: {},
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.revision + "\0" + this.tab + "\0" + this.qs; },
    revisionKey() { return this.repo + "\0" + this.revision; },
    resolvedCommit() { return this.overview && this.overview.revision ? this.overview.revision.commit : ""; },
    snapshotRef() { return this.resolvedCommit || this.revision; },
    previewColumns() {
      if (!this.file || !this.file.preview || this.file.preview.kind !== "table") return [];
      const cols = this.file.preview.columns || [];
      return [{ label: "#", key: "idx" }].concat(cols.map((c, i) => ({ label: c, key: "c" + i })));
    },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() { this.seq++; },
  methods: {
    shortID(id) { return shortID(id); },
    relTime(iso) { return relTime(iso); },
    fmtTime(iso) { return fmtTime(iso); },
    jobHref(job) { return jobHref(job); },
    async onRouteChange() {
      const s = ++this.seq;
      const q = parseDatasetQuery(this.qs);
      const key = this.repo + "\0" + this.revision;
      if (this.loadedKey !== key || !this.overview) {
        this.loadedKey = key;
        this.resetTabState();
        await this.loadOverview(s);
        if (s !== this.seq) return;
      }
      this.applyTabQuery(q);
      await this.loadTab(s);
    },
    resetTabState() {
      this.overview = null;
      this.overviewErr = "";
      this.files = null; this.filesErr = "";
      this.file = null; this.fileErr = "";
      this.lineage = null; this.lineageErr = "";
      this.history = null; this.historyErr = ""; this.promotions = []; this.promoErr = "";
      this.consumers = null; this.consumersErr = ""; this.expanded = {};
    },
    applyTabQuery(q) {
      this.prefix = q.prefix || "";
      this.sort = q.sort === "size" ? "size" : "path";
      this.browseOffset = Math.max(0, parseInt(q.offset || "0", 10) || 0);
      const lim = parseInt(q.limit || "50", 10);
      this.browseLimit = lim > 0 ? Math.min(lim, 1000) : 50;
      this.previewPath = q.path || "";
      this.previewRev = q.rev || "";
      this.historyOffset = Math.max(0, parseInt(q.hoffset || "0", 10) || 0);
    },
    async loadOverview(s) {
      try {
        const ov = await api("/datasets/overview?repo=" + encodeURIComponent(this.repo) + "&ref=" + encodeURIComponent(this.revision));
        if (s !== this.seq) return;
        this.overview = ov;
        this.overviewErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.overview = null;
        this.overviewErr = String(e.message || e);
      }
    },
    async loadTab(s) {
      switch (this.tab) {
        case "browse": await this.loadFiles(s); break;
        case "preview": await this.loadPreview(s); break;
        case "lineage": await this.loadLineage(s); break;
        case "history": await this.loadHistory(s); break;
        case "consumers": await this.loadConsumers(s); break;
        default: break;
      }
    },
    onPromotionRefresh() {
      const s = this.seq;
      this.loadOverview(s);
      if (this.tab === "history") this.loadHistory(s);
    },
    navigateTo(tab, query) {
      const h = datasetHref(this.repo, this.snapshotRef, tab, query || {});
      if (window.location.hash === h) {
        this.onRouteChange();
        return;
      }
      window.location.hash = h;
    },
    hrefFor(repo, ref, tab) { return datasetHref(repo, ref, tab || this.tab); },
    fileHref(path, rev) { return datasetFileHref(this.repo, this.snapshotRef, path, rev || this.resolvedCommit); },
    fmtBytes(n) { return formatBytes(n); },
    shortHashH(h) { return shortHash(h); },
    traceHref() {
      const rev = this.previewRev || this.snapshotRef;
      return "/api/v1/datasets/trace?repo=" + encodeURIComponent(this.repo) +
        "&ref=" + encodeURIComponent(rev) + "&path=" + encodeURIComponent(this.previewPath);
    },
    // ---- Browse ----
    async loadFiles(s) {
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", this.snapshotRef);
      if (this.prefix) p.set("prefix", this.prefix);
      p.set("sort", this.sort);
      p.set("limit", String(this.browseLimit));
      if (this.browseOffset > 0) p.set("offset", String(this.browseOffset));
      try {
        const data = await api("/datasets/files?" + p.toString());
        if (s !== this.seq) return;
        this.files = data;
        this.filesErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.files = null;
        this.filesErr = String(e.message || e);
      }
    },
    applyBrowse(offset) {
      const { prefix, sort, limit } = this;
      this.navigateTo("browse", {
        prefix: String(prefix || "").trim(),
        sort: sort === "size" ? "size" : "",
        offset: offset > 0 ? offset : "",
        limit: limit !== 50 ? limit : "",
      });
    },
    browsePage(delta) {
      const next = Math.max(0, this.browseOffset + delta * this.browseLimit);
      this.applyBrowse(next);
    },
    // ---- Preview ----
    openPreviewPath() {
      if (!this.previewPath) return;
      this.navigateTo("preview", { path: this.previewPath });
    },
    async loadPreview(s) {
      if (!this.previewPath) {
        this.file = null; this.fileErr = "";
        return;
      }
      const rev = this.previewRev || this.snapshotRef;
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", rev);
      p.set("path", this.previewPath);
      try {
        const data = await api("/datasets/file?" + p.toString());
        if (s !== this.seq) return;
        this.file = data;
        this.fileErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.file = null;
        this.fileErr = String(e.message || e);
      }
    },
    previewRows() {
      if (!this.file || !this.file.preview || this.file.preview.kind !== "table") return [];
      const rows = this.file.preview.rows || [];
      return rows.map((r, idx) => {
        const o = { idx: idx + 1 };
        for (let i = 0; i < r.length; i++) o["c" + i] = r[i];
        return o;
      });
    },
    previewJson() {
      if (!this.file || !this.file.preview) return "";
      try { return JSON.stringify(this.file.preview.value, null, 2); } catch { return String(this.file.preview.value); }
    },
    showImage() {
      if (!this.file) return false;
      const ct = String(this.file.contentType || "").toLowerCase();
      return this.file.previewAvailable && ct.indexOf("image/") === 0 && ct !== "image/svg+xml" &&
        this.file.size <= 2 * 1024 * 1024 && !!this.file.rawPath;
    },
    // ---- Lineage ----
    async loadLineage(s) {
      try {
        const data = await api("/datasets/lineage?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.snapshotRef) + "&filesLimit=50");
        if (s !== this.seq) return;
        this.lineage = data;
        this.lineageErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.lineage = null;
        this.lineageErr = String(e.message || e);
      }
    },
    // ---- History ----
    async loadHistory(s) {
      const p = new URLSearchParams();
      p.set("repo", this.repo);
      p.set("ref", this.snapshotRef);
      p.set("limit", "50");
      if (this.historyOffset > 0) p.set("offset", String(this.historyOffset));
      try {
        const data = await api("/datasets/history?" + p.toString());
        if (s !== this.seq) return;
        this.history = data;
        this.historyErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.history = null;
        this.historyErr = String(e.message || e);
      }
      const ov = this.overview;
      const dest = (ov && ov.promotion && ov.promotion.destination) ||
        (this.repo + "@" + (ov && ov.revision && ov.revision.branch ? ov.revision.branch : "master"));
      try {
        const list = await api("/promotions?destination=" + encodeURIComponent(dest) + "&limit=50");
        if (s !== this.seq) return;
        this.promotions = (list && list.promotions) || [];
        this.promoErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.promotions = [];
        this.promoErr = String(e.message || e);
      }
    },
    historyPage(delta) {
      const step = 50;
      const next = Math.max(0, this.historyOffset + delta * step);
      this.navigateTo("history", { hoffset: next > 0 ? next : "" });
    },
    // ---- Consumers ----
    async loadConsumers(s) {
      try {
        const data = await api("/datasets/consumers?repo=" + encodeURIComponent(this.repo) +
          "&ref=" + encodeURIComponent(this.snapshotRef));
        if (s !== this.seq) return;
        this.consumers = data;
        this.consumersErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.consumers = null;
        this.consumersErr = String(e.message || e);
      }
    },
    toggleJobs(pipeline) {
      this.expanded = Object.assign({}, this.expanded, { [pipeline]: !this.expanded[pipeline] });
    },
    consumerJobs(row) { return row && row.jobs ? row.jobs : []; },
  },
  template: `
    <DatasetShell :repo="repo" :revision="revision" :subject-commit="resolvedCommit" :tab="tab" :overview="overview" :overview-err="overviewErr">
      <!-- Investigation -->
      <div v-if="tab === 'investigation'">
        <DatasetInvestigation :key="revisionKey" :repo="repo" :revision="revision" :subject-commit="resolvedCommit" />
      </div>
      <!-- Browse -->
      <div v-if="tab === 'browse'">
        <EvaSection title="Browse files">
          <template #actions>
            <form class="ds-toolbar" aria-label="browse files filter" @submit.prevent="applyBrowse(0)">
              <input class="ds-input" v-model="prefix" placeholder="literal prefix" aria-label="prefix">
              <select class="filter" v-model="sort" aria-label="sort order">
                <option value="path">sort: path</option>
                <option value="size">sort: size</option>
              </select>
              <EvaButton size="sm" tone="amber" type="submit">filter</EvaButton>
            </form>
          </template>
          <EvaAlert v-if="filesErr" tone="critical" title="files">{{ filesErr }}</EvaAlert>
          <EvaAlert v-if="files && files.truncated" tone="warning" title="truncated">file listing was truncated</EvaAlert>
          <EvaAlert v-if="files && (files.gaps || []).length" tone="warning" title="gaps">
            <div v-for="(g, i) in files.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
          </EvaAlert>
          <template v-if="files">
            <p class="muted">{{ files.total }} file(s) · prefix {{ files.prefix || "(all)" }} · sort {{ files.sort }} · offset {{ files.offset }}</p>
            <EvaTable :columns="browseColumns" :rows="files.files || []" row-key="path" empty="no files">
              <template #cell-path="{ row }"><a :href="fileHref(row.path, overview.revision.commit)">{{ row.path }}</a></template>
              <template #cell-size="{ row }">{{ fmtBytes(row.size) }}</template>
              <template #cell-hash="{ row }"><span class="ds-mono" :title="row.hash">{{ shortHashH(row.hash) }}</span></template>
            </EvaTable>
            <div class="pager">
              <EvaButton size="sm" :disabled="files.offset <= 0" @click="browsePage(-1)">prev</EvaButton>
              <span class="muted">offset {{ files.offset }} / {{ files.total }}</span>
              <EvaButton size="sm" :disabled="!files.hasMore" @click="browsePage(1)">next</EvaButton>
            </div>
          </template>
          <p v-else-if="!filesErr" class="muted">loading files…</p>
        </EvaSection>
      </div>

      <!-- Preview -->
      <div v-if="tab === 'preview'">
        <EvaSection title="File preview">
          <template #actions>
            <form class="ds-toolbar" aria-label="preview file" @submit.prevent="openPreviewPath">
              <input class="ds-input" v-model="previewPath" placeholder="file path" aria-label="file path">
              <EvaButton size="sm" tone="amber" type="submit">preview</EvaButton>
            </form>
          </template>
          <EvaAlert v-if="fileErr" tone="critical" title="preview">{{ fileErr }}</EvaAlert>
          <template v-if="file">
            <EvaCard dense>
              <div class="keyvals">
                <span class="k">path</span><span class="ds-mono">{{ file.path }}<template v-if="previewRev"> @ {{ previewRev }}</template></span>
                <span class="k">size</span><span>{{ fmtBytes(file.size) }} ({{ file.size }} B)</span>
                <span class="k">type</span><span>{{ file.contentType || "unknown" }}</span>
                <span class="k">hash</span><span class="ds-mono">{{ file.hash || "—" }}</span>
                <span class="k">available</span><span>{{ file.previewAvailable }}<span v-if="file.reason"> · {{ file.reason }}</span></span>
                <span class="k">links</span>
                <span>
                  <a v-if="file.rawPath" :href="file.rawPath + '?download=true'" target="_blank" rel="noopener">raw download</a>
                  <span class="muted"> · </span>
                  <a :href="traceHref()" target="_blank" rel="noopener">trace JSON</a>
                </span>
              </div>
            </EvaCard>
            <EvaAlert v-if="(file.gaps || []).length" tone="warning" title="gaps">
              <div v-for="(g, i) in file.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
            </EvaAlert>
            <template v-if="file.previewAvailable && file.preview">
              <EvaAlert v-if="file.preview.truncated" tone="warning" title="truncated">preview truncated by {{ file.preview.truncation || 'bounds' }}</EvaAlert>
              <EvaAlert v-if="file.preview.reason" tone="info" title="preview note">{{ file.preview.reason }}</EvaAlert>
              <div v-if="file.preview.kind === 'text'" class="logs">{{ file.preview.text }}</div>
              <pre v-else-if="file.preview.kind === 'json'" class="json">{{ previewJson() }}</pre>
              <div v-else-if="file.preview.kind === 'table'" class="ds-table-wrap">
                <table v-if="previewRows().length" :aria-label="'preview rows for ' + file.path">
                  <thead><tr><th v-for="col in previewColumns" :key="col.key">{{ col.label }}</th></tr></thead>
                  <tbody>
                    <tr v-for="row in previewRows()" :key="row.idx">
                      <td v-for="col in previewColumns" :key="col.key">{{ row[col.key] }}</td>
                    </tr>
                  </tbody>
                </table>
                <p v-else class="muted">no rows</p>
              </div>
              <div v-else-if="file.preview.kind === 'image'">
                <img v-if="showImage()" :src="file.rawPath" :alt="file.path" class="ds-image">
                <p v-if="!showImage()" class="muted">image metadata only ({{ file.contentType }}, {{ fmtBytes(file.size) }})</p>
              </div>
              <div v-else class="logs">{{ file.preview.kind }} — metadata only</div>
            </template>
            <EvaAlert v-else tone="warning" title="no preview">{{ file.reason || "preview unavailable" }}</EvaAlert>
          </template>
          <p v-else-if="!fileErr" class="muted">select a file from Browse or enter a path above</p>
        </EvaSection>
      </div>

      <!-- Compare -->
      <div v-if="tab === 'compare'">
        <DatasetComparison :key="revisionKey" :repo="repo" :revision="revision" :subject-commit="resolvedCommit" :qs="qs" :overview="overview" />
      </div>

      <!-- Lineage -->
      <div v-if="tab === 'lineage'">
        <EvaSection title="Lineage">
          <EvaAlert v-if="lineageErr" tone="critical" title="lineage">{{ lineageErr }}</EvaAlert>
          <template v-if="lineage">
            <EvaAlert v-if="!lineage.complete" tone="warning" title="incomplete lineage">Lineage evidence is incomplete; see gaps below.</EvaAlert>
            <EvaAlert v-if="lineage.truncated" tone="warning" title="truncated">Lineage lists were truncated at the node/file bounds.</EvaAlert>
            <EvaAlert v-if="(lineage.gaps || []).length" tone="warning" title="gaps">
              <div v-for="(g, i) in lineage.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
            </EvaAlert>
            <p class="muted">root {{ lineage.root }} · {{ (lineage.nodes || []).length }} node(s)</p>
            <EvaTable :columns="lineageColumns" :rows="lineage.nodes || []" row-key="commit" empty="no lineage nodes">
              <template #cell-commit="{ row }"><a :href="hrefFor(row.repo, row.commit, 'browse')" :title="row.commit">{{ shortID(row.commit) }}</a></template>
              <template #cell-producer="{ row }">
                <template v-if="row.producerJob">
                  <a :href="jobHref(row.producerJob)">{{ row.producerJob.id }}</a>
                  <span class="muted"> · {{ row.producerJob.pipeline }}@v{{ row.producerJob.pipelineVersion }}</span>
                  <span v-if="row.producerJob.worker" class="muted"> · {{ row.producerJob.worker }}</span>
                  <a class="pill link" :href="'#/pipelines/' + encodeURIComponent(row.producerJob.pipeline)">pipeline</a>
                </template>
                <span v-else class="muted">source</span>
              </template>
              <template #cell-files="{ row }">{{ row.fileCount }}<span v-if="row.filesTruncated" class="muted"> (truncated)</span><div v-for="f in row.files || []" :key="f.path" class="muted ds-filelist"><a :href="fileHref(f.path, row.commit)">{{ f.path }}</a> ({{ fmtBytes(f.size) }})</div></template>
              <template #cell-inputs="{ row }">
                <span v-for="(inp, i) in row.inputs || []" :key="i" class="pill" :title="inp.commit">{{ inp.name || inp.key || inp.repo }} <span v-if="!inp.present">(missing)</span></span>
                <span v-if="!(row.inputs || []).length" class="muted">—</span>
              </template>
            </EvaTable>
          </template>
          <p v-else-if="!lineageErr" class="muted">loading lineage…</p>
        </EvaSection>
      </div>

      <!-- Quality -->
      <div v-if="tab === 'quality'">
        <DatasetQuality :key="revisionKey" :repo="repo" :revision="revision" :subject-commit="resolvedCommit" />
      </div>

      <!-- History -->
      <div v-if="tab === 'history'">
        <EvaSection title="Commit history">
          <EvaAlert v-if="historyErr" tone="critical" title="history">{{ historyErr }}</EvaAlert>
          <template v-if="history">
            <EvaAlert v-if="history.truncated" tone="warning" title="truncated">Commit history traversal was truncated.</EvaAlert>
            <EvaAlert v-if="(history.gaps || []).length" tone="warning" title="gaps">
              <div v-for="(g, i) in history.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
            </EvaAlert>
            <p class="muted">{{ history.repo }}@{{ history.branch || "master" }} · head {{ history.head }} · {{ history.total === null ? "at least " + ((history.commits || []).length + history.offset) : history.total }} commit(s)</p>
            <EvaTable :columns="historyColumns" :rows="history.commits || []" row-key="id" empty="no commits">
              <template #cell-id="{ row }"><a :href="hrefFor(row.repo || repo, row.id, 'browse')" :title="row.id">{{ shortID(row.id) }}</a></template>
              <template #cell-createdAt="{ row }"><span class="muted" :title="fmtTime(row.createdAt)">{{ relTime(row.createdAt) }}</span></template>
              <template #cell-parentId="{ row }"><span class="ds-mono">{{ row.parentId ? shortID(row.parentId) : "—" }}</span></template>
              <template #cell-finished="{ row }">{{ row.finished }}</template>
            </EvaTable>
            <div class="pager">
              <EvaButton size="sm" :disabled="historyOffset <= 0" @click="historyPage(-1)">prev</EvaButton>
              <span class="muted">offset {{ history.offset }} / {{ history.total === null ? "?" : history.total }}</span>
              <EvaButton size="sm" :disabled="!history.hasMore" @click="historyPage(1)">next</EvaButton>
            </div>
          </template>
          <p v-else-if="!historyErr" class="muted">loading history…</p>
        </EvaSection>
        <EvaSection title="Promotion history">
          <EvaAlert v-if="promoErr" tone="warning" title="promotions">{{ promoErr }}</EvaAlert>
          <EvaTable :columns="promoColumns" :rows="promotions" row-key="id" empty="no promotion records for this destination">
            <template #cell-id="{ row }"><a :href="'/api/v1/promotions/' + encodeURIComponent(row.id)" target="_blank" rel="noopener" :title="row.id">{{ shortID(row.id) }}</a></template>
            <template #cell-source="{ row }">{{ row.source && row.source.repo ? row.source.repo + '@' + row.source.ref : '—' }}</template>
            <template #cell-result="{ row }">{{ row.result && row.result.toHead ? shortID(row.result.toHead) : (row.error ? row.error.code : '—') }}</template>
            <template #cell-createdAt="{ row }"><span class="muted" :title="fmtTime(row.createdAt)">{{ relTime(row.createdAt) }}</span></template>
          </EvaTable>
        </EvaSection>
      </div>

      <!-- Consumers -->
      <div v-if="tab === 'consumers'">
        <EvaSection title="Consumers">
          <EvaAlert v-if="consumersErr" tone="critical" title="consumers">{{ consumersErr }}</EvaAlert>
          <template v-if="consumers">
            <div class="pulse">
              <EvaStat label="direct" :value="consumers.summary.direct" />
              <EvaStat label="downstream" :value="consumers.summary.downstream" />
              <EvaStat label="total" :value="consumers.summary.total" />
              <EvaStat label="stopped" :value="consumers.summary.stopped" :tone="consumers.summary.stopped ? 'alert' : 'default'" />
              <EvaStat label="blocked" :value="consumers.summary.blocked" :tone="consumers.summary.blocked ? 'alert' : 'default'" />
              <EvaStat label="affected jobs" :value="consumers.summary.affectedJobs" />
            </div>
            <EvaAlert v-if="(consumers.warnings || []).length" tone="warning" title="warnings">
              <div v-for="(w, i) in consumers.warnings" :key="i">{{ w }}</div>
            </EvaAlert>
            <p class="muted">affected branches: <span v-for="b in consumers.affectedBranches || []" :key="b" class="pill">{{ b }}</span></p>
            <EvaTable :columns="consumerColumns" :rows="consumers.affectedPipelines || []" row-key="pipeline" empty="no affected pipelines">
              <template #cell-pipeline="{ row }"><a :href="'#/pipelines/' + encodeURIComponent(row.pipeline)">{{ row.pipeline }}</a></template>
              <template #cell-state="{ row }"><EvaStatus :state="row.state" /></template>
              <template #cell-branches="{ row }"><span v-for="b in row.branches || []" :key="b" class="pill">{{ b }}</span></template>
              <template #cell-via="{ row }">{{ (row.via || []).join(", ") || "—" }}</template>
              <template #cell-bindings="{ row }"><div v-for="(b, i) in row.bindings || []" :key="i" class="muted">{{ b.repo }}@{{ b.branch }}<template v-if="b.key">:{{ b.key }}</template></div><span v-if="!(row.bindings || []).length" class="muted">—</span></template>
              <template #cell-jobs="{ row }">
                <EvaButton size="sm" @click="toggleJobs(row.pipeline)">{{ row.jobCount || (row.jobs || []).length }} job(s) {{ expanded[row.pipeline] ? '▾' : '▸' }}</EvaButton>
                <div v-if="expanded[row.pipeline]" class="ds-jobs">
                  <div v-for="j in consumerJobs(row)" :key="j.id"><a :href="jobHref(j)">{{ shortID(j.id) }}</a> <EvaStatus :state="j.state" :live="false" /></div>
                  <div v-if="row.jobsTruncated" class="muted">jobs list truncated</div>
                  <div v-if="!consumerJobs(row).length" class="muted">no bounded jobs</div>
                </div>
              </template>
              <template #cell-blockedBy="{ row }">{{ (row.blockedBy || []).join(", ") || "—" }}</template>
            </EvaTable>
          </template>
          <p v-else-if="!consumersErr" class="muted">loading consumers…</p>
        </EvaSection>
      </div>

      <!-- Promote / Rollback -->
      <div v-if="tab === 'promote' || tab === 'rollback'">
        <DatasetPromotion :key="revisionKey" :repo="repo" :revision="revision" :subject-commit="resolvedCommit" :tab="tab" :overview="overview" @refresh="onPromotionRefresh" />
      </div>
    </DatasetShell>
  `,
};
