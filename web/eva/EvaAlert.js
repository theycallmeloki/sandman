// EvaAlert — status/emergency banner. `critical` is a role="alert"
// (interrupts); the other tones are polite status regions. The left
// rail carries the tone; the default slot is the message body.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaAlert",
  props: {
    tone: {
      type: String,
      default: "info",
      validator: (v) => ["info", "warning", "critical", "success"].includes(v),
    },
    title: { type: String, default: "" },
  },
  computed: {
    classes() {
      return ["eu-alert", "eu-alert--" + this.tone];
    },
    isCritical() {
      return this.tone === "critical";
    },
  },
  template: `
    <div
      :class="classes"
      :role="isCritical ? 'alert' : 'status'"
      :aria-live="isCritical ? 'assertive' : 'polite'"
    >
      <span class="eu-alert__rail" aria-hidden="true"></span>
      <div class="eu-alert__body">
        <div v-if="title || $slots.title" class="eu-alert__head">
          <span class="eu-alert__glyph" aria-hidden="true">{{ isCritical ? "!" : "▸" }}</span>
          <span v-if="$slots.title" class="eu-alert__title"><slot name="title" /></span>
          <span v-else class="eu-alert__title">{{ title }}</span>
        </div>
        <div class="eu-alert__msg"><slot /></div>
      </div>
      <div v-if="$slots.action" class="eu-alert__action">
        <slot name="action" />
      </div>
    </div>
  `,
});
