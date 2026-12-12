// EvaStatus — the status plate/chip for job, pipeline, worker and datum
// states. Replaces `.chip.<state>` while keeping the same state names.
// Running pulses; everything else is a still plate. Defaults to a polite
// live region so a state change is announced once, not on every render.
import { defineComponent } from "vue";
import { stateTone, stateLabel } from "./states.js";

export default defineComponent({
  name: "EvaStatus",
  props: {
    state: { type: String, default: "" },
    label: { type: String, default: "" },
    tone: { type: String, default: "" },
    live: { type: Boolean, default: true },
    dot: { type: Boolean, default: true },
  },
  computed: {
    toneName() {
      return this.tone || stateTone(this.state);
    },
    text() {
      return this.label || stateLabel(this.state);
    },
    classes() {
      return [
        "eu-status",
        "eu-status--" + this.toneName,
        { "eu-status--running": String(this.state).toLowerCase() === "running" },
      ];
    },
  },
  template: `
    <span
      :class="classes"
      :data-state="state"
      :role="live ? 'status' : undefined"
      :aria-live="live ? 'polite' : undefined"
    >
      <span v-if="dot" class="eu-status__dot" aria-hidden="true"></span>
      <span class="eu-status__label">{{ text }}</span>
    </span>
  `,
});
