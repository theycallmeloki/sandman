// InvestigationSummary renders the server-derived concise investigation
// summary at the top of the journey view: headline outcome, what happened,
// why, data changed, trust/quality, and evidence-backed next steps. Every
// field is rendered from the journey document verbatim; the component never
// recomputes findings or fabricates unsupported actions.
import { EvaCard, EvaStatus } from "../eva/index.js";
import { journeyStatusState } from "../dataset.js";

export default {
  name: "InvestigationSummary",
  components: { EvaCard, EvaStatus },
  props: {
    journey: { type: Object, default: null },
  },
  computed: {
    summary() {
      return this.journey && this.journey.summary && typeof this.journey.summary === "object"
        ? this.journey.summary
        : null;
    },
    reasons() {
      return this.summary && Array.isArray(this.summary.why) ? this.summary.why : [];
    },
    steps() {
      return this.summary && Array.isArray(this.summary.nextSteps) ? this.summary.nextSteps : [];
    },
    changed() {
      return this.summary && this.summary.dataChanged ? this.summary.dataChanged : null;
    },
    trust() {
      return this.summary && this.summary.trust ? this.summary.trust : null;
    },
  },
  methods: {
    statusState(status) { return journeyStatusState(status); },
    isEvidence(step) { return step && step.kind === "evidence"; },
  },
  template: `
    <EvaCard v-if="summary" class="investigation-summary" data-investigation-summary="true" title="Investigation summary">
      <template #header>
        <EvaStatus :state="statusState(summary.outcome)" :label="summary.outcome" />
      </template>
      <p class="journey-summary"><b>{{ summary.headline }}</b></p>
      <div class="keyvals">
        <span class="k">what happened</span><span>{{ summary.whatHappened }}</span>
        <template v-if="reasons.length">
          <span class="k">why</span>
          <ul class="journey-list summary-why" aria-label="summary reasons">
            <li v-for="(w, i) in reasons" :key="'why-' + i">
              <span class="pill" :class="w.blocking ? 'failure' : ''">{{ w.blocking ? "blocking" : "advisory" }}</span>
              <span class="ds-mono">{{ w.stage || "journey" }}/{{ w.code }}</span>
              {{ w.message }}
            </li>
          </ul>
        </template>
        <template v-if="changed">
          <span class="k">data changed</span>
          <span>
            <span v-if="changed.available">changed files: {{ changed.changedFiles }}<template v-if="changed.baseCommit"> · base <span class="ds-mono">{{ changed.baseCommit }}</span></template></span>
            <span v-else>{{ changed.message }}</span>
            <span class="muted"> · files {{ changed.files }} · bytes {{ changed.bytes }}</span>
          </span>
        </template>
        <template v-if="trust">
          <span class="k">trust / quality</span>
          <span>{{ trust.message }}<template v-if="trust.qualityOutcome"> · outcome {{ trust.qualityOutcome }}</template></span>
        </template>
        <template v-if="steps.length">
          <span class="k">next steps</span>
          <div class="ds-actions summary-next-steps" aria-label="investigation next steps">
            <template v-for="(step, i) in steps" :key="'next-' + i">
              <a v-if="isEvidence(step)" :href="step.href" target="_blank" rel="noopener" class="pill link" :data-next-step="step.rel">
                {{ step.label }}
              </a>
              <a v-else :href="step.href" class="pill link" :data-next-step="step.rel">
                {{ step.label }}
              </a>
            </template>
          </div>
        </template>
      </div>
    </EvaCard>
  `,
};
