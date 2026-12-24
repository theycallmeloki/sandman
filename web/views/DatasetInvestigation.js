// DatasetInvestigation renders the Investigation journey tab for one selected
// revision. The journey document is served by the daemon; this component only
// requests it and renders its authoritative stages, gaps, and evidence links.
import { api } from "../shared.js";
import { investigateHref, journeyQueryPath } from "../dataset.js";
import { EvaAlert, EvaSection } from "../eva/index.js";
import JourneyReport from "./JourneyReport.js";

export default {
  name: "DatasetInvestigation",
  components: { EvaAlert, EvaSection, JourneyReport },
  props: {
    repo: { type: String, required: true },
    revision: { type: String, required: true },
    subjectCommit: { type: String, default: "" },
  },
  data: () => ({
    seq: 0,
    journey: null,
    journeyErr: "",
  }),
  computed: {
    routeKey() { return this.repo + "\0" + this.revision + "\0" + this.subjectCommit; },
    journeySubjectCommit() {
      const subj = this.journey && this.journey.subject ? this.journey.subject : null;
      return (subj && (subj.commit || subj.ref)) || this.subjectCommit || this.revision;
    },
  },
  watch: {
    routeKey() { this.onRouteChange(); },
  },
  mounted() { this.onRouteChange(); },
  beforeUnmount() { this.seq++; },
  methods: {
    investigationHref() { return investigateHref(this.repo, this.journeySubjectCommit); },
    async onRouteChange() {
      const s = ++this.seq;
      try {
        const data = await api(journeyQueryPath({ repo: this.repo, ref: this.revision }));
        if (s !== this.seq) return;
        this.journey = data;
        this.journeyErr = "";
      } catch (e) {
        if (s !== this.seq) return;
        this.journey = null;
        this.journeyErr = String(e.message || e);
      }
    },
  },
  template: `
    <div>
      <EvaSection title="Investigation journey">
        <template #actions>
          <a class="pill link" :href="investigationHref()">open full investigation</a>
        </template>
        <EvaAlert v-if="journeyErr" tone="critical" title="investigation">{{ journeyErr }}</EvaAlert>
        <p v-if="!journey && !journeyErr" class="muted">loading investigation journey…</p>
        <JourneyReport :journey="journey" />
      </EvaSection>
    </div>
  `,
};
