// EvaMeter — a scalar reading in a known range (load, disk, queue
// depth). `role="meter"` plus aria-value* so the reading is announced;
// an optional threshold marker shows the line the value must stay under
// (or over, the caller decides).
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaMeter",
  props: {
    label: { type: String, default: "" },
    value: { type: Number, required: true },
    min: { type: Number, default: 0 },
    max: { type: Number, default: 100 },
    unit: { type: String, default: "" },
    tone: {
      type: String,
      default: "amber",
      validator: (v) => ["amber", "mint", "alert", "muted"].includes(v),
    },
    threshold: { type: Number, default: null },
    showValue: { type: Boolean, default: true },
    size: {
      type: String,
      default: "md",
      validator: (v) => ["sm", "md", "lg"].includes(v),
    },
  },
  computed: {
    span() {
      return this.max - this.min || 1;
    },
    pct() {
      return Math.max(0, Math.min(100, ((Number(this.value) - this.min) / this.span) * 100));
    },
    thresholdPct() {
      if (this.threshold === null || this.threshold === undefined) return null;
      return Math.max(0, Math.min(100, ((Number(this.threshold) - this.min) / this.span) * 100));
    },
    displayValue() {
      return this.value + (this.unit ? " " + this.unit : "");
    },
    classes() {
      return ["eu-meter", "eu-meter--" + this.tone, "eu-meter--" + this.size];
    },
    ariaText() {
      return this.displayValue + " of " + this.max + (this.unit ? " " + this.unit : "");
    },
  },
  template: `
    <div :class="classes">
      <div class="eu-meter__head">
        <span v-if="label" class="eu-meter__label">{{ label }}</span>
        <span v-if="showValue" class="eu-meter__value">{{ displayValue }}</span>
      </div>
      <div
        class="eu-meter__track"
        role="meter"
        :aria-label="label || 'meter'"
        :aria-valuemin="min"
        :aria-valuemax="max"
        :aria-valuenow="value"
        :aria-valuetext="ariaText"
      >
        <span class="eu-meter__fill" :style="{ width: pct + '%' }"></span>
        <span
          v-if="thresholdPct !== null"
          class="eu-meter__threshold"
          :style="{ left: thresholdPct + '%' }"
          aria-hidden="true"
        ></span>
      </div>
    </div>
  `,
});
