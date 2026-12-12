// EvaStat — one labelled readout (the old `.stat` pulse tiles).
// label/value/unit/hint, an optional numeric trend and an optional
// inline progress bar. The tone colours the value and the left rule.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaStat",
  props: {
    label: { type: String, default: "" },
    value: { type: [String, Number], default: "" },
    unit: { type: String, default: "" },
    hint: { type: String, default: "" },
    tone: {
      type: String,
      default: "default",
      validator: (v) => ["default", "amber", "alert", "mint"].includes(v),
    },
    trend: { type: [Number, String], default: null },
    progress: { type: Number, default: null },
  },
  computed: {
    classes() {
      return ["eu-stat", "eu-stat--" + this.tone];
    },
    hasTrend() {
      return this.trend !== null && this.trend !== undefined && this.trend !== "";
    },
    trendText() {
      if (!this.hasTrend) return "";
      if (typeof this.trend === "number") {
        return (this.trend > 0 ? "+" : "") + this.trend + "%";
      }
      return String(this.trend);
    },
    trendDirection() {
      if (typeof this.trend !== "number") return "flat";
      return this.trend > 0 ? "up" : this.trend < 0 ? "down" : "flat";
    },
    trendArrow() {
      return this.trendDirection === "up" ? "▲" : this.trendDirection === "down" ? "▼" : "·";
    },
    progressPct() {
      if (this.progress === null || this.progress === undefined) return null;
      return Math.max(0, Math.min(100, Number(this.progress) || 0));
    },
  },
  template: `
    <div :class="classes">
      <div class="eu-stat__label">
        <span>{{ label }}</span>
        <span
          v-if="hasTrend"
          :class="['eu-stat__trend', 'eu-stat__trend--' + trendDirection]"
        >{{ trendArrow }} {{ trendText }}</span>
      </div>
      <div class="eu-stat__value">
        <span class="eu-stat__num">{{ value }}</span>
        <span v-if="unit" class="eu-stat__unit">{{ unit }}</span>
      </div>
      <p v-if="hint" class="eu-stat__hint">{{ hint }}</p>
      <div
        v-if="progressPct !== null"
        class="eu-stat__bar"
        role="progressbar"
        :aria-valuenow="progressPct"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-label="label || 'progress'"
      >
        <span class="eu-stat__bar-fill" :style="{ width: progressPct + '%' }"></span>
      </div>
    </div>
  `,
});
