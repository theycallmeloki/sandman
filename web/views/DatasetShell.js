// DatasetShell renders the dataset page navigation and selected-revision
// shell: breadcrumb, revision picker, overview summary, copy controls, and
// the EvaTabs switcher. Tab panels are supplied by the routed Dataset view
// through the default slot, so routes and tab state stay in one place.
import { DATASET_TABS, datasetHref, formatBytes, investigateHref, qualityTone } from "../dataset.js";
import { fmtTime } from "../shared.js";
import { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStatus, EvaTabs } from "../eva/index.js";

export default {
  name: "DatasetShell",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStatus, EvaTabs },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    subjectCommit: { type: String, default: "" },
    tab: { type: String, default: "browse" },
    overview: { type: Object, default: null },
    overviewErr: { type: String, default: "" },
  },
  emits: ["navigate"],
  data: () => ({
    tabs: DATASET_TABS,
    revisionRepo: "",
    revisionRef: "",
    copied: "",
    copyTimer: null,
  }),
  computed: {
    snapshotRef() { return this.subjectCommit || this.revision; },
    currentBranch() {
      const ov = this.overview;
      if (!ov || !ov.revision) return "";
      return ov.revision.branch || (ov.revision.kind === "branch" ? ov.revision.ref : "") || "";
    },
    tabItems() {
      const ov = this.overview;
      return this.tabs.map((t) => {
        const item = { value: t.value, label: t.label };
        if (!ov) return item;
        if (t.value === "browse") item.badge = ov.files ? ov.files.count : undefined;
        if (t.value === "quality") item.badge = ov.quality ? ov.quality.state : undefined;
        if (t.value === "consumers") item.badge = ov.consumers ? ov.consumers.total : undefined;
        return item;
      });
    },
  },
  watch: {
    repo: { immediate: true, handler() { this.syncRevisionInputs(); } },
    revision: { immediate: true, handler() { this.syncRevisionInputs(); } },
  },
  beforeUnmount() {
    clearTimeout(this.copyTimer);
  },
  methods: {
    syncRevisionInputs() {
      this.revisionRepo = this.repo;
      this.revisionRef = this.revision;
    },
    goRevision() {
      const repo = String(this.revisionRepo || this.repo).trim();
      const ref = String(this.revisionRef || this.revision).trim();
      if (!repo || !ref) return;
      window.location.hash = datasetHref(repo, ref, "browse");
    },
    goTab(tab) {
      if (tab === this.tab) return;
      // Preserve the routed revision path on in-page tab switches so focus
      // and route identity stay stable; tab data queries still use the
      // resolved subject commit.
      window.location.hash = datasetHref(this.repo, this.revision, tab);
    },
    hrefFor(repo, ref, tab) { return datasetHref(repo, ref, tab || this.tab); },
    investigationHref() { return investigateHref(this.repo, this.snapshotRef); },
    liveBranchHref() {
      if (!this.currentBranch) return "";
      return datasetHref(this.repo, this.currentBranch, this.tab);
    },
    copyText(text, key) {
      const mark = () => {
        this.copied = key || text;
        clearTimeout(this.copyTimer);
        this.copyTimer = setTimeout(() => { this.copied = ""; }, 1500);
      };
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(String(text || "")).then(mark).catch(() => {});
      } else {
        mark();
      }
    },
    fmtTime(iso) { return fmtTime(iso); },
    fmtBytes(n) { return formatBytes(n); },
    qualityTone(outcome) { return qualityTone(outcome); },
  },
  template: `
    <div>
      <div class="breadcrumb">
        <a href="#/investigate">investigate</a> / <a href="#/flow">flow</a> / <a href="#/jobs">jobs</a> / dataset
        <b>{{ repo }}@{{ revision }}</b>
      </div>

      <form class="ds-toolbar" aria-label="dataset revision" @submit.prevent="goRevision">
        <input class="ds-input" v-model="revisionRepo" placeholder="repo" aria-label="repository">
        <span class="muted">@</span>
        <input class="ds-input" v-model="revisionRef" placeholder="ref" aria-label="revision">
        <EvaButton size="sm" tone="amber" type="submit">go</EvaButton>
        <a class="pill link" :href="investigationHref()">investigate journey</a>
        <template v-if="overview">
          <a v-if="overview.commit.parentId" class="pill link" :href="hrefFor(overview.revision.repo, overview.commit.parentId, tab)">prev revision</a>
          <a v-if="liveBranchHref()" class="pill link" :href="liveBranchHref()">latest branch head (live)</a>
        </template>
      </form>

      <EvaAlert v-if="overviewErr" tone="critical" title="dataset">{{ overviewErr }}</EvaAlert>

      <template v-if="overview">
        <EvaSection>
          <template #title>
            {{ overview.revision.repo }}@{{ overview.revision.ref }}
            <EvaStatus :state="overview.revision.kind === 'branch' ? 'success' : overview.revision.kind === 'tag' ? 'queued' : 'skipped'" :label="overview.revision.kind" />
          </template>
          <template #actions>
            <EvaButton size="sm" @click="copyText(overview.revision.repo + '@' + overview.revision.ref, 'ref')">{{ copied === 'ref' ? 'copied' : 'copy ref' }}</EvaButton>
            <EvaButton size="sm" @click="copyText(overview.revision.commit, 'commit')">{{ copied === 'commit' ? 'copied' : 'copy commit' }}</EvaButton>
          </template>
          <EvaCard dense>
            <div class="keyvals">
              <span class="k">commit</span><span class="ds-mono">{{ overview.revision.commit }}</span>
              <span class="k">branch</span><span>{{ overview.revision.branch || "—" }}<span v-if="overview.revision.tag"> · tag {{ overview.revision.tag }}</span></span>
              <span class="k">created</span><span>{{ fmtTime(overview.commit.createdAt) }}</span>
              <span class="k">description</span><span>{{ overview.commit.description || "—" }}</span>
              <span class="k">lifecycle</span><span>{{ overview.commit.lifecycle }}<span v-if="overview.commit.lifecycleReason"> — {{ overview.commit.lifecycleReason }}</span></span>
              <span class="k">parent</span><span class="ds-mono">{{ overview.commit.parentId || "—" }}</span>
              <span class="k">files</span><span>{{ overview.files.count }} files · {{ fmtBytes(overview.files.totalBytes) }}</span>
              <span class="k">changed</span><span v-if="overview.changedFiles.hasBase">+{{ overview.changedFiles.summary.added }} ~{{ overview.changedFiles.summary.modified }} -{{ overview.changedFiles.summary.deleted }} ({{ overview.changedFiles.summary.totalChanges }} total)</span><span v-else class="muted">no base revision</span>
              <span class="k">quality</span><span><EvaStatus :state="qualityTone(overview.quality.state)" :label="overview.quality.state" /> <span class="muted">{{ overview.quality.producerJobs }} producer job(s), {{ overview.quality.qualityReports }} report(s)<template v-if="overview.quality.quarantined"> · quarantined</template></span></span>
              <span class="k">consumers</span><span>{{ overview.consumers.total }} (direct {{ overview.consumers.direct }}, downstream {{ overview.consumers.downstream }}, stopped {{ overview.consumers.stopped }}, blocked {{ overview.consumers.blocked }})</span>
              <span class="k">promotion</span><span>{{ overview.promotion.destination }}<template v-if="overview.promotion.latestStatus"> · latest {{ overview.promotion.latestStatus }}</template><template v-if="overview.promotion.rollbackAvailable"> · rollback available</template></span>
            </div>
          </EvaCard>
          <EvaAlert v-if="overview.truncated" tone="warning" title="truncated">Some bounded overview summaries were cut; open the matching tab for detail.</EvaAlert>
          <EvaAlert v-if="(overview.gaps || []).length" tone="warning" title="overview gaps">
            <div v-for="(g, i) in overview.gaps" :key="i"><b>{{ g.code }}</b> {{ g.subject }}: {{ g.message }}</div>
          </EvaAlert>
        </EvaSection>

        <EvaTabs :model-value="tab" :items="tabItems" aria-label="dataset views" @update:modelValue="goTab">
          <slot />
        </EvaTabs>
      </template>
      <p v-else-if="!overviewErr" class="muted">loading dataset…</p>
    </div>
  `,
};
