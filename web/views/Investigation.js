// Investigation: the dashboard's primary dataset-investigation flow. It
// composes the read-only nine-stage journey over one resolved revision, keeps
// repo/ref/focus/base/destination in the hash for deep links and reloads,
// links every stage to its dataset/job/pipeline pages and read-only evidence
// targets, and fails gracefully on missing revisions (404) or explicit gaps.
import { api } from "../shared.js";
import {
  datasetHref,
  investigateHref,
  investigationShareLink,
  journeyBaseRelationship,
  journeyCLICommand,
  journeyFocus,
  journeyLiveDestination,
  journeyNavigation,
  journeyObservedHeads,
  journeyQueryPath,
  journeyReproducible,
  journeySnapshotSummary,
  parseDatasetQuery,
  shortHash,
} from "../dataset.js";
import { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus } from "../eva/index.js";
import InvestigationSummary from "./InvestigationSummary.js";
import JourneyReport from "./JourneyReport.js";

export default {
  name: "Investigation",
  components: { EvaAlert, EvaButton, EvaCard, EvaSection, EvaStat, EvaStatus, InvestigationSummary, JourneyReport },
  props: {
    repo: { type: String, default: "" },
    revision: { type: String, default: "" },
    qs: { type: String, default: "" },
  },
  data: () => ({
    seq: 0,
    loading: false,
    journey: null,
    err: "",
    errStatus: 0,
    repos: [],
    reposErr: "",
    formRepo: "",
    formRef: "",
    base: "",
    destination: "",
    destinationCommit: "",
    job: "",
    pipeline: "",
    sharedSnapshot: "",
    jobsLimit: "",
    evaluationsLimit: "",
    maxFiles: "",
    maxRows: "",
    maxBytes: "",
    showFocus: false,
    copyStatus: "",
    copyErr: "",
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.revision + "\0" + this.qs; },
    hasSubject() { return !!(this.repo && this.revision); },
    subjectLabel() { return this.hasSubject ? this.repo + "@" + this.revision : ""; },
    stages() { return this.journey && Array.isArray(this.journey.stages) ? this.journey.stages : []; },
    gaps() { return this.journey && Array.isArray(this.journey.gaps) ? this.journey.gaps : []; },
    snapshot() { return journeySnapshotSummary(this.journey); },
    navigation() { return journeyNavigation(this.journey); },
    baseRelationship() { return journeyBaseRelationship(this.journey); },
    focusView() { return journeyFocus(this.journey); },
    reproducible() { return journeyReproducible(this.journey); },
    shareLink() {
      const rep = this.reproducible;
      if (!rep || !rep.route) return "";
      const base = typeof window !== "undefined" && window.location
        ? window.location.origin + window.location.pathname
        : "";
      return investigationShareLink(this.journey, base);
    },
    liveDestination() { return journeyLiveDestination(this.journey); },
    observedHeads() { return journeyObservedHeads(this.journey); },
    headWarnings() { return this.snapshot ? this.snapshot.warnings : []; },
    okCount() { return this.stageCount("ok"); },
    attentionCount() { return this.stageCount("attention"); },
    blockedCount() { return this.stageCount("blocked"); },
    unknownCount() { return this.stageCount("unknown"); },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() { this.seq++; },
  methods: {
    stageCount(status) {
      return this.stages.filter((s) => s && s.status === status).length;
    },
    async onRouteChange() {
      const s = ++this.seq;
      const q = parseDatasetQuery(this.qs);
      this.formRepo = this.repo || q.repo || "";
      this.formRef = this.revision || q.ref || "";
      this.base = q.base || "";
      this.destination = q.destination || "";
      this.destinationCommit = q.destinationCommit || "";
      this.job = q.job || "";
      this.pipeline = q.pipeline || "";
      this.sharedSnapshot = q.snapshot || "";
      this.jobsLimit = q.jobsLimit || "";
      this.evaluationsLimit = q.evaluationsLimit || "";
      this.maxFiles = q.maxFiles || "";
      this.maxRows = q.maxRows || "";
      this.maxBytes = q.maxBytes || "";
      this.copyStatus = "";
      this.copyErr = "";
      this.showFocus = !!(this.base || this.destination || this.destinationCommit || this.job || this.pipeline || this.sharedSnapshot || this.jobsLimit || this.evaluationsLimit || this.maxFiles || this.maxRows || this.maxBytes);
      if (!this.hasSubject) {
        this.journey = null;
        this.err = "";
        this.errStatus = 0;
        this.loading = false;
        await this.loadRepos(s);
        return;
      }
      await this.loadJourney(s);
    },
    async loadJourney(s) {
      this.loading = true;
      try {
        const data = await api(journeyQueryPath({
          repo: this.repo,
          ref: this.revision,
          base: this.base,
          destination: this.destination,
          destinationCommit: this.destinationCommit,
          job: this.job,
          pipeline: this.pipeline,
          snapshot: this.sharedSnapshot,
          jobsLimit: this.jobsLimit,
          evaluationsLimit: this.evaluationsLimit,
          maxFiles: this.maxFiles,
          maxRows: this.maxRows,
          maxBytes: this.maxBytes,
        }));
        if (s !== this.seq) return;
        this.journey = data;
        this.err = "";
        this.errStatus = 0;
      } catch (e) {
        if (s !== this.seq) return;
        this.journey = null;
        this.errStatus = Number(e.status) || 0;
        this.err = String(e.message || e);
      } finally {
        if (s === this.seq) this.loading = false;
      }
    },
    async loadRepos(s) {
      try {
        const list = await api("/repos");
        if (s !== this.seq) return;
        this.repos = Array.isArray(list) ? list : [];
        this.reposErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.repos = [];
        this.reposErr = String(e.message || e);
      }
    },
    submitInvestigation() {
      const repo = String(this.formRepo || "").trim();
      const ref = String(this.formRef || "").trim();
      if (!repo || !ref) return;
      const query = {};
      if (this.base) query.base = String(this.base).trim();
      if (this.destination) query.destination = String(this.destination).trim();
      if (this.job) query.job = String(this.job).trim();
      if (this.pipeline) query.pipeline = String(this.pipeline).trim();
      const href = investigateHref(repo, ref, query);
      if (window.location.hash === href) this.onRouteChange();
      else window.location.hash = href;
    },
    retry() { this.onRouteChange(); },
    repoBranchLinks(r) {
      const branches = r && Array.isArray(r.branches) && r.branches.length ? r.branches : ["master"];
      return branches.map((b) => ({
        label: b,
        href: investigateHref(r.name, b),
        datasetHref: datasetHref(r.name, b, "browse"),
      }));
    },
    shortCommit(c) { return shortHash(c); },
    destinationLabel(d) {
      if (!d) return "none";
      const ref = String(d.ref || "").trim();
      if (!ref) return d.repo || "none";
      if (ref.includes("@") || !d.repo) return ref;
      return d.repo + "@" + ref;
    },
    datasetBrowseHref() {
      const subj = this.journey && this.journey.subject ? this.journey.subject : null;
      if (!subj) return "#/investigate";
      // Snapshot action: prefer the resolved immutable commit over the
      // mutable requested branch ref.
      return datasetHref(subj.repo, subj.commit || subj.ref, "browse");
    },
    liveBranchHref() {
      const nav = this.navigation;
      if (!nav || !nav.currentBranch || !nav.subjectRepo) return "";
      return datasetHref(nav.subjectRepo, nav.requestedRef || nav.currentBranch, "browse");
    },
    async copyInvestigationLink() {
      const link = this.shareLink;
      if (!link) return;
      this.copyStatus = "";
      this.copyErr = "";
      try {
        if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(link);
          this.copyStatus = "copied investigation link";
          return;
        }
      } catch (e) {
        // fall through to the selection fallback
      }
      try {
        const ta = document.createElement("textarea");
        ta.value = link;
        ta.setAttribute("readonly", "");
        ta.setAttribute("aria-hidden", "true");
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        const ok = document.execCommand("copy");
        document.body.removeChild(ta);
        if (ok) {
          this.copyStatus = "copied investigation link";
          return;
        }
      } catch (e) {
        // fall through to explicit unavailable status
      }
      this.copyErr = "copy unavailable; select the investigation link to copy";
    },
    cliCommand() {
      if (this.reproducible && this.reproducible.cliCommand) {
        const host = typeof window !== "undefined" && window.location ? window.location.host : "";
        return journeyCLICommand(this.journey, { addr: host });
      }
      if (!this.hasSubject) return "";
      let cmd = "sandman investigate " + this.repo + "@" + this.revision;
      if (this.base) cmd += " --base " + this.base;
      if (this.destination) cmd += " --destination " + this.destination;
      if (this.job) cmd += " --job " + this.job;
      if (this.pipeline) cmd += " --pipeline " + this.pipeline;
      return cmd;
    },
  },
  template: `
    <div class="investigation-view">
      <div class="breadcrumb">
        <a href="#/investigate">investigate</a>
        <template v-if="hasSubject"> / dataset <b>{{ subjectLabel }}</b></template>
      </div>

      <EvaSection eyebrow="dataset investigation" title="Investigation">
        <template #actions>
          <a v-if="journey" class="pill link" :href="datasetBrowseHref()">open dataset page (commit {{ shortCommit(journey.subject.commit) }})</a>
          <a v-if="liveBranchHref()" class="pill link" :href="liveBranchHref()">latest branch head (live)</a>
          <EvaButton v-if="journey && shareLink" size="sm" aria-label="Copy investigation link" @click="copyInvestigationLink">copy investigation link</EvaButton>
        </template>
        <form class="ds-toolbar" aria-label="dataset investigation" @submit.prevent="submitInvestigation">
          <input class="ds-input" v-model="formRepo" placeholder="repo" aria-label="repository">
          <span class="muted">@</span>
          <input class="ds-input" v-model="formRef" placeholder="ref (branch, tag, commit)" aria-label="revision">
          <EvaButton size="sm" tone="amber" type="submit">investigate</EvaButton>
          <a class="pill link" href="#/flow">flow</a>
          <a class="pill link" href="#/jobs">jobs</a>
        </form>
        <form v-if="showFocus" class="ds-form" aria-label="investigation focus options" @submit.prevent="submitInvestigation">
          <label><span>base</span><input class="ds-input ds-input-sm" v-model="base" aria-label="base revision"></label>
          <label><span>destination</span><input class="ds-input ds-input-sm" v-model="destination" aria-label="destination"></label>
          <label><span>job</span><input class="ds-input ds-input-sm" v-model="job" aria-label="focus job"></label>
          <label><span>pipeline</span><input class="ds-input ds-input-sm" v-model="pipeline" aria-label="focus pipeline"></label>
          <EvaButton size="sm" type="submit">apply</EvaButton>
        </form>
        <p v-if="journey" class="muted ds-mono">CLI: {{ cliCommand() }}</p>

        <EvaAlert v-if="err" :tone="errStatus === 404 ? 'warning' : 'critical'" :title="errStatus === 404 ? 'revision not found' : 'dataset investigation'">
          <span v-if="errStatus === 404">No dataset revision matches <b>{{ subjectLabel }}</b>: {{ err }}.</span>
          <span v-else>{{ err }}</span>
          <div class="ds-actions">
            <a class="pill link" href="#/investigate">choose another revision</a>
            <EvaButton size="sm" @click="retry">retry</EvaButton>
          </div>
        </EvaAlert>
        <p v-if="loading" class="muted">loading investigation journey…</p>
      </EvaSection>

      <template v-if="hasSubject && journey">
        <InvestigationSummary :journey="journey" />
        <section class="pulse">
          <EvaStat label="stages" :value="stages.length" />
          <EvaStat label="ok" :value="okCount" tone="mint" />
          <EvaStat label="attention" :value="attentionCount" :tone="attentionCount ? 'amber' : 'default'" />
          <EvaStat label="blocked" :value="blockedCount" :tone="blockedCount ? 'alert' : 'default'" />
          <EvaStat label="unknown" :value="unknownCount" />
          <EvaStat label="gaps" :value="gaps.length" :tone="gaps.length ? 'amber' : 'default'" />
        </section>

        <EvaSection title="Subject">
          <EvaCard dense>
            <div class="keyvals">
              <span class="k">requested</span><span v-if="snapshot">{{ snapshot.requested.repo }}@{{ snapshot.requested.ref }}<template v-if="snapshot.requested.base"> · base {{ snapshot.requested.base }}</template><template v-if="snapshot.requested.destination"> · dest {{ snapshot.requested.destination }}</template></span>
              <span class="k">subject</span><span>{{ journey.subject.repo }}@{{ journey.subject.ref }} <EvaStatus :state="journey.subject.kind === 'branch' ? 'success' : 'queued'" :label="journey.subject.kind" /></span>
              <span class="k">snapshot commit</span><span class="ds-mono">{{ journey.subject.commit }}</span>
              <template v-if="navigation">
                <span class="k">comparison base</span><span v-if="navigation.comparisonBaseCommit">{{ navigation.comparisonBaseRef }} <span class="ds-mono">{{ shortCommit(navigation.comparisonBaseCommit) }}</span></span><span v-else class="muted">none</span>
                <span class="k">promotion destination</span><span v-if="navigation.promotionDestination">{{ navigation.promotionDestination }} <span class="ds-mono">{{ shortCommit(navigation.promotionDestinationCommit) }}</span><template v-if="navigation.promotionDestinationHeadAvailable"> <span class="muted">(current head <span class="ds-mono">{{ shortCommit(navigation.promotionDestinationHead) }}</span>)</span></template></span><span v-else class="muted">none</span>
              </template>
              <span class="k">branch / tag</span><span>{{ journey.subject.branch || "—" }}<span v-if="journey.subject.tag"> · tag {{ journey.subject.tag }}</span></span>
              <span class="k">{{ baseRelationship ? baseRelationship.label : "base" }}</span><span v-if="journey.base">{{ journey.base.repo }}@{{ journey.base.ref }} <span class="ds-mono">{{ shortCommit(journey.base.commit) }}</span><span v-if="baseRelationship && baseRelationship.source" class="muted"> ({{ baseRelationship.source }})</span></span><span v-else class="muted">none</span>
              <span class="k">destination</span><span v-if="journey.destination">{{ destinationLabel(journey.destination) }} <span class="ds-mono">{{ shortCommit(journey.destination.commit) }}</span></span><span v-else class="muted">none</span>
              <span class="k" v-for="h in observedHeads" :key="'obs-' + h.role">{{ h.label }}</span>
              <span v-for="h in observedHeads" :key="'obs-val-' + h.role">
                {{ h.repo }}@{{ h.branch }} ·
                <span class="ds-mono" v-if="h.available">{{ shortCommit(h.commit) }}</span><span v-else class="muted">unavailable</span>
                <span class="muted"> (snapshot <span class="ds-mono">{{ shortCommit(h.snapshotCommit) }}</span>)</span>
                <span class="pill" :class="h.warning ? 'failure' : ''">{{ h.warning || "matches snapshot" }}</span>
              </span>
              <span class="k">focus</span><span>stage {{ journey.focus.stage }}<template v-if="journey.focus.jobId"> · job {{ journey.focus.jobId }}</template><template v-if="journey.focus.pipeline"> · pipeline {{ journey.focus.pipeline }}</template><template v-if="focusView && !focusView.resolved.available"> · <span class="pill failure">historical focus; producer record unavailable</span> <span class="muted">{{ focusView.resolved.unavailableReason }}</span></template></span>
              <span class="k">requested focus</span><span v-if="focusView && (focusView.requested.jobId || focusView.requested.pipeline)"><template v-if="focusView.requested.jobId">job {{ focusView.requested.jobId }}</template><template v-if="focusView.requested.jobId && focusView.requested.pipeline"> · </template><template v-if="focusView.requested.pipeline">pipeline {{ focusView.requested.pipeline }}</template></span><span v-else class="muted">none</span>
              <span class="k">complete</span><span>{{ journey.complete ? "yes" : "no" }}<template v-if="journey.truncated"> · truncated</template> · {{ gaps.length }} gap(s)</span>
            </div>
          </EvaCard>
          <EvaAlert v-if="headWarnings.length" tone="warning" title="branch head observations">
            <div v-for="w in headWarnings" :key="w.role + '-' + w.code" class="journey-line">
              <b>{{ w.code }}</b> {{ w.message }}
            </div>
            <p class="muted">Stage facts stay pinned to the immutable subject/base snapshot above.</p>
          </EvaAlert>
        </EvaSection>

        <EvaSection v-if="reproducible && shareLink" title="Reproducible investigation link">
          <EvaCard dense>
            <label>
              <span>reproducible investigation link</span>
              <input class="ds-input ds-mono" readonly :value="shareLink" aria-label="reproducible investigation link">
            </label>
            <p class="muted ds-mono">CLI: {{ cliCommand() }}</p>
            <p class="muted ds-mono">findings snapshot: {{ reproducible.findingsSnapshot }}</p>
            <p v-if="copyStatus" class="muted" role="status" aria-live="polite">{{ copyStatus }}</p>
            <p v-if="copyErr" class="muted" role="status" aria-live="polite">{{ copyErr }}</p>
            <EvaAlert v-if="reproducible.snapshotMatch === false" tone="warning" title="findings snapshot mismatch">
              Shared snapshot {{ reproducible.requestedSnapshot }} does not match the current pinned findings snapshot {{ reproducible.findingsSnapshot }}. Historical stage facts remain pinned to the resolved commits; live destination state is reported separately.
            </EvaAlert>
            <p v-else-if="reproducible.snapshotMatch === true" class="muted">findings snapshot matches the shared snapshotted investigation.</p>
          </EvaCard>
          <EvaAlert v-if="liveDestination" :tone="liveDestination.status === 'unchanged' ? 'info' : 'warning'" title="live destination observation" :data-live-destination="liveDestination.status">
            <span>
              Live destination <b>{{ liveDestination.label }}</b>:
              <template v-if="liveDestination.status === 'unchanged'">unchanged (head <span class="ds-mono">{{ shortCommit(liveDestination.commit) }}</span> matches plan snapshot <span class="ds-mono">{{ shortCommit(liveDestination.snapshotCommit) }}</span>).</template>
              <template v-else-if="liveDestination.status === 'changed'">changed (observed head <span class="ds-mono">{{ shortCommit(liveDestination.commit) }}</span> differs from plan snapshot <span class="ds-mono">{{ shortCommit(liveDestination.snapshotCommit) }}</span>).</template>
              <template v-else>unavailable (plan snapshot <span class="ds-mono">{{ shortCommit(liveDestination.snapshotCommit) }}</span>).</template>
            </span>
            <p class="muted">Live destination state is an observation kept separate from the shared findings snapshot.</p>
          </EvaAlert>
        </EvaSection>

        <JourneyReport :journey="journey" hide-summary />
      </template>

      <EvaSection v-if="!hasSubject" title="Choose a dataset revision">
        <EvaAlert v-if="reposErr" tone="critical" title="repositories">{{ reposErr }}</EvaAlert>
        <p class="muted">Pick a repository branch to open its nine-stage investigation journey, or enter a <span class="ds-mono">repo@ref</span> above.</p>
        <p class="muted">First run? In a project directory, run <span class="ds-mono">sandman init python-etl python-etl-demo &amp;&amp; cd python-etl-demo &amp;&amp; sandman dev</span>, then investigate <span class="ds-mono">transform@master</span> here or run <span class="ds-mono">sandman investigate transform@master --addr 127.0.0.1:14242</span>. The <a href="#/flow">flow</a> and <a href="#/jobs">jobs</a> views show the same run's live state.</p>
        <EvaCard v-for="r in repos" :key="r.name" :title="r.name" dense>
          <div class="ds-actions">
            <a v-for="b in repoBranchLinks(r)" :key="b.label" class="pill link" :href="b.href">investigate {{ r.name }}@{{ b.label }}</a>
            <a v-for="b in repoBranchLinks(r)" :key="'d-' + b.label" class="pill link" :href="b.datasetHref">browse {{ b.label }}</a>
          </div>
        </EvaCard>
        <p v-if="!repos.length && !reposErr" class="muted">no repositories yet — run the local quickstart above to publish sample input and produce a first revision.</p>
      </EvaSection>
    </div>
  `,
};
