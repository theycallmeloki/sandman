// EvaHex — a decorative honeycomb field (EVA's hex overlay), meant as a
// positioned backdrop behind a card or chart. Purely visual:
// aria-hidden, pointer-events none.
import { defineComponent } from "vue";

let hexCounter = 0;

export default defineComponent({
  name: "EvaHex",
  props: {
    cols: { type: Number, default: 20 },
    rows: { type: Number, default: 10 },
    size: { type: Number, default: 26 },
    tone: {
      type: String,
      default: "amber",
      validator: (v) => ["amber", "mint", "alert", "muted"].includes(v),
    },
    opacity: { type: Number, default: 0.5 },
  },
  data() {
    return { uid: "eu-hex-" + ++hexCounter };
  },
  computed: {
    cells() {
      const cols = Math.max(1, Math.min(80, Math.floor(this.cols)));
      const rows = Math.max(1, Math.min(60, Math.floor(this.rows)));
      const r = Math.max(6, this.size) / 2;
      const w = Math.sqrt(3) * r;
      const stepY = 1.5 * r;
      const out = [];
      for (let row = 0; row < rows; row++) {
        for (let col = 0; col < cols; col++) {
          const cx = col * w + w / 2 + (row % 2 ? w / 2 : 0);
          const cy = row * stepY + r;
          const pts = [];
          for (let i = 0; i < 6; i++) {
            const angle = (Math.PI / 180) * (60 * i + 30);
            pts.push(
              (cx + r * Math.cos(angle)).toFixed(1) + "," +
              (cy + r * Math.sin(angle)).toFixed(1)
            );
          }
          out.push({ key: row + ":" + col, points: pts.join(" ") });
        }
      }
      return out;
    },
    box() {
      const r = Math.max(6, this.size) / 2;
      const w = Math.sqrt(3) * r;
      const cols = Math.max(1, Math.min(80, Math.floor(this.cols)));
      const rows = Math.max(1, Math.min(60, Math.floor(this.rows)));
      return {
        w: cols * w + w,
        h: rows * 1.5 * r + r * 2,
      };
    },
    viewBox() {
      return "0 0 " + this.box.w.toFixed(1) + " " + this.box.h.toFixed(1);
    },
    classes() {
      return ["eu-hex", "eu-hex--" + this.tone];
    },
  },
  template: `
    <svg
      :class="classes"
      :viewBox="viewBox"
      preserveAspectRatio="xMidYMid slice"
      aria-hidden="true"
      focusable="false"
      :style="{ opacity: opacity }"
    >
      <g class="eu-hex__cells">
        <polygon v-for="cell in cells" :key="cell.key" :points="cell.points" />
      </g>
    </svg>
  `,
});
