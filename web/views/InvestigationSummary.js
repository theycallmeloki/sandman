// InvestigationSummary renders the server-derived concise investigation
// summary at the top of the journey view: three separate answers (execution
// outcome, promotion eligibility under the destination policy, evidence
// completeness), headline outcome, what happened, why, data changed,
// trust/quality, evidence-backed next steps, and the copyable incident
// investigation summary. Every field is rendered from the journey document
// verbatim; the component never recomputes findings, conflates incomplete
// evidence with failure, or fabricates unsupported actions.
import { EvaButton, EvaCard, EvaStatus } from "../eva/index.js";
import {
  journeyAnswerState,
  journeyIncidentSummary,
  journeyIncidentText,
  journeyStatusState,
} from "../dataset.js";

export default {
  name: "InvestigationSummary",
  components: { EvaButton, EvaCard, EvaStatus },
  props: {
    journey: { type: Object, default: null },
  },
  data: () => ({
    incidentCopyStatus: "",
    incidentCopyErr: "",
  }),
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
    execution() {
      return this.summary && this.summary.execution ? this.summary.execution : null;
    },
    promotion() {
      return this.summary && this.summary.promotion ? this.summary.promotion : null;
    },
    evidence() {
      return this.summary && this.summary.evidence ? this.summary.evidence : null;
    },
    evidenceItems() {
      return this.evidence && Array.isArray(this.evidence.items) ? this.evidence.items : [];
    },
    incident() {
      return journeyIncidentSummary(this.journey);
    },
    originAndPath() {
      return typeof window !== "undefined" && window.location
        ? window.location.origin + window.location.pathname
        : "";
    },
    incidentText() {
      return journeyIncidentText(this.journey, this.originAndPath);
    },
  },
  methods: {
    statusState(status) { return journeyStatusState(status); },
    answerState(status) { return journeyAnswerState(status); },
    isEvidence(step) { return step && step.kind === "evidence"; },
    async copyIncident() {
      const text = this.incidentText;
      if (!text) return;
      this.incidentCopyStatus = "";
      this.incidentCopyErr = "";
      try {
        if (typeof navigator !== "undefined" && navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(text);
          this.incidentCopyStatus = "copied incident summary";
          return;
        }
      } catch (e) {
        // fall through to the selection fallback
      }
      try {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.setAttribute("readonly", "");
        ta.setAttribute("aria-hidden", "true");
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        const ok = document.execCommand("copy");
        document.body.removeChild(ta);
        if (ok) {
          this.incidentCopyStatus = "copied incident summary";
          return;
        }
      } catch (e) {
        // fall through to explicit unavailable status
      }
      this.incidentCopyErr = "copy unavailable; select the incident summary text to copy";
    },
  },
  template: `
    <EvaCard v-if="summary" class="investigation-summary" data-investigation-summary="true" title="Investigation summary">
      <template #header>
        <EvaStatus :state="statusState(summary.outcome)" :label="summary.outcome" />
      </template>
      <p class="journey-summary"><b>{{ summary.headline }}</b></p>
      <div v-if="execution || promotion || evidence" class="keyvals summary-answers" aria-label="three question investigation summary">
        <template v-if="execution">
          <span class="k">execution</span>
          <span :data-execution-status="execution.status">
            <EvaStatus :state="answerState(execution.status)" :label="execution.status" />
            {{ execution.message }}
          </span>
        </template>
        <template v-if="promotion">
          <span class="k">promotion eligibility</span>
          <span :data-promotion-status="promotion.status">
            <EvaStatus :state="answerState(promotion.status)" :label="promotion.status" />
            <template v-if="promotion.destination"> · destination <span class="ds-mono">{{ promotion.destination }}</span></template>
            · {{ promotion.message }}
          </span>
        </template>
        <template v-if="evidence">
          <span class="k">evidence completeness</span>
          <span :data-evidence-status="evidence.status">
            <EvaStatus :state="answerState(evidence.status)" :label="evidence.status" />
            {{ evidence.message }}
          </span>
          <template v-if="evidenceItems.length">
            <span class="k">missing evidence</span>
            <ul class="journey-list summary-evidence-items" aria-label="missing or incomplete evidence">
              <li v-for="(item, i) in evidenceItems" :key="'ev-' + i">
                <span class="pill">{{ item.code }}</span>
                <b>{{ item.label }}</b><template v-if="item.message"> — {{ item.message }}</template>
              </li>
            </ul>
          </template>
        </template>
      </div>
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
            <span v-if="changed.available">changed files: {{ changed.changedFiles }}<template v-if="changed.baseCommit"> · {{ changed.baseLabel || "comparison base" }} <span class="ds-mono">{{ changed.baseCommit }}</span></template></span>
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
      <div v-if="incident && incident.text" class="incident-summary" data-incident-summary="true">
        <label>
          <span>incident investigation summary</span>
          <textarea class="ds-input ds-mono" readonly rows="11" :value="incidentText" aria-label="incident investigation summary"></textarea>
        </label>
        <div class="ds-actions">
          <EvaButton size="sm" aria-label="Copy incident summary" @click="copyIncident">copy incident summary</EvaButton>
        </div>
        <p v-if="incidentCopyStatus" class="muted" role="status" aria-live="polite">{{ incidentCopyStatus }}</p>
        <p v-if="incidentCopyErr" class="muted" role="status" aria-live="polite">{{ incidentCopyErr }}</p>
      </div>
    </EvaCard>
  `,
};
