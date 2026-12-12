// EvaProgress — determinate progress, continuous or segmented.
// value is 0..100 by default; max only exists so a caller can hand it a
// done/total pair without arithmetic. `segments` draws discrete cells.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaProgress",
  props: {
    label: { type: String, default: "" },
    value: { type: Number, default: 0 },
    max: { type: Number, default: 100 },
    tone: {
      type: String,
      default: "amber",
      validator: (v) => ["amber", "mint", "alert", "muted"].includes(v),
    },
    showValue: { type: Boolean, default: false },
    segments: { type: Number, default: 0 },
    size: {
      type: String,
      default: "md",
      validator: (v) => ["sm", "md", "lg"].includes(v),
    },
  },
  computed: {
    pct() {
      const max = Number(this.max) || 100;
      return Math.max(0, Math.min(100, (Number(this.value) / max) * 100));
    },
    roundedPct() {
      return Math.round(this.pct);
    },
    cellCount() {
      return Math.max(0, Math.min(64, Math.floor(Number(this.segments) || 0)));
    },
    filledCells() {
      return Math.round((this.pct / 100) * this.cellCount);
    },
    classes() {
      return [
        "eu-progress",
        "eu-progress--" + this.tone,
        "eu-progress--" + this.size,
        { "eu-progress--segmented": this.cellCount > 0 },
      ];
    },
  },
  template: `
    <div :class="classes">
      <div v-if="label || showValue" class="eu-progress__head">
        <span v-if="label" class="eu-progress__label">{{ label }}</span>
        <span v-if="showValue" class="eu-progress__value">{{ roundedPct }}%</span>
      </div>
      <div
        v-if="cellCount > 0"
        class="eu-progress__cells"
        role="progressbar"
        :aria-label="label || 'progress'"
        :aria-valuemin="0"
        :aria-valuemax="max"
        :aria-valuenow="value"
      >
        <span
          v-for="n in cellCount"
          :key="n"
          :class="['eu-progress__cell', { 'is-on': n <= filledCells }]"
        ></span>
      </div>
      <div
        v-else
        class="eu-progress__track"
        role="progressbar"
        :aria-label="label || 'progress'"
        :aria-valuemin="0"
        :aria-valuemax="max"
        :aria-valuenow="value"
      >
        <span class="eu-progress__fill" :style="{ width: pct + '%' }"></span>
      </div>
    </div>
  `,
});
