// JourneyReport renders the read-only dataset investigation journey document
// returned by GET /api/v1/datasets/journey. It is shared by the primary
// Investigation view and the dataset page's Investigation tab. Every stage is
// rendered in wire order with its closed status, counts, reasons, explicit
// gaps, read-only evidence targets, and console navigation links; top-level
// gaps and truncation stay visible instead of being collapsed into "ok".
import { EvaAlert, EvaCard, EvaStatus } from "../eva/index.js";
import { journeyHeadWarnings, journeyLinkMode, journeyStatusState, sortedCountEntries } from "../dataset.js";
import InvestigationSummary from "./InvestigationSummary.js";

export default {
  name: "JourneyReport",
  components: { EvaAlert, EvaCard, EvaStatus, InvestigationSummary },
  props: {
    journey: { type: Object, default: null },
    hideSummary: { type: Boolean, default: false },
  },
  computed: {
    stages() {
      return this.journey && Array.isArray(this.journey.stages) ? this.journey.stages : [];
    },
    gaps() {
      return this.journey && Array.isArray(this.journey.gaps) ? this.journey.gaps : [];
    },
    headWarnings() {
      return journeyHeadWarnings(this.journey);
    },
  },
  methods: {
    statusState(status) { return journeyStatusState(status); },
    linkMode(link) { return journeyLinkMode(link); },
    isLiveLink(link) { return journeyLinkMode(link) === "live"; },
    countEntries(counts) { return sortedCountEntries(counts); },
    isApiTarget(target) { return typeof target === "string" && target.startsWith("/"); },
  },
  template: `
    <div v-if="journey" class="journey-report">
      <InvestigationSummary v-if="!hideSummary" :journey="journey" />
      <EvaAlert v-if="journey.truncated" tone="warning" title="truncated">
        One or more journey stages hit a bound; evidence is incomplete. Open the stage gaps or narrow the revision.
      </EvaAlert>
      <EvaAlert v-if="headWarnings.length" tone="warning" title="branch head observations">
        <div v-for="w in headWarnings" :key="w.role + '-' + w.code" class="journey-line">
          <b>{{ w.code }}</b> {{ w.message }}
        </div>
        <p class="muted">Stage facts stay pinned to the immutable subject/base snapshot, not the current head.</p>
      </EvaAlert>
      <EvaAlert v-if="gaps.length" tone="warning" title="gaps">
        <div v-for="(g, i) in gaps" :key="'gap-' + i" class="journey-line">
          <b>{{ g.code }}</b> <span class="ds-mono">{{ g.subject }}</span>: {{ g.message }}
        </div>
      </EvaAlert>
      <EvaAlert v-if="journey.complete === false && !gaps.length && !journey.truncated" tone="warning" title="incomplete">
        The journey is not complete; inspect each stage for missing or bounded evidence.
      </EvaAlert>

      <div class="journey-stages">
        <EvaCard v-for="st in stages" :key="st.key" :data-stage="st.key" :tone="st.status === 'blocked' ? 'alert' : st.status === 'attention' ? 'amber' : 'default'" :title="st.order + '. ' + st.label + ' (' + st.key + ')'">
          <template #header>
            <EvaStatus :state="statusState(st.status)" :label="st.status" />
          </template>
          <p v-if="st.summary" class="journey-summary">{{ st.summary }}</p>
          <p v-if="st.truncated" class="journey-truncated"><b>truncated</b> — this stage hit a bound.</p>

          <div v-if="countEntries(st.counts).length" class="journey-counts">
            <span v-for="c in countEntries(st.counts)" :key="c.key" class="pill">{{ c.key }}: {{ c.value }}</span>
          </div>

          <div v-if="(st.reasons || []).length" class="journey-reasons">
            <div v-for="(r, i) in st.reasons" :key="'r-' + i" class="journey-line">
              <b>{{ r.code }}</b>
              <span class="pill" :class="r.blocking ? 'failure' : ''">{{ r.blocking ? 'blocking' : 'advisory' }}</span>
              {{ r.message }}
            </div>
          </div>

          <div v-if="(st.gaps || []).length" class="journey-gaps">
            <div v-for="(g, i) in st.gaps" :key="'sg-' + i" class="journey-line">
              <b>{{ g.code }}</b> <span class="ds-mono">{{ g.subject }}</span>: {{ g.message }}
            </div>
          </div>

          <div v-if="(st.evidence || []).length" class="journey-evidence">
            <p class="journey-label">evidence</p>
            <ul class="journey-list">
              <li v-for="(ev, i) in st.evidence" :key="'e-' + i">
                <span class="pill">{{ ev.kind }}</span>
                <span class="ds-mono">{{ ev.id }}</span>
                <a v-if="isApiTarget(ev.target)" :href="ev.target" target="_blank" rel="noopener">target</a>
                <span v-else class="ds-mono">{{ ev.target }}</span>
              </li>
            </ul>
          </div>

          <div v-if="(st.links || []).length" class="journey-links">
            <p class="journey-label">navigate</p>
            <div class="ds-actions">
              <a v-for="(lk, i) in st.links" :key="'l-' + i" class="pill link" :class="isLiveLink(lk) ? 'journey-link-live' : 'journey-link-snapshot'" :href="lk.href">
                <span class="journey-link-mode">{{ linkMode(lk) }}</span>
                {{ lk.label || lk.rel }}
              </a>
            </div>
          </div>
        </EvaCard>
      </div>
      <p v-if="!stages.length" class="muted">No journey stages were returned.</p>
    </div>
  `,
};
