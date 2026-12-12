// EvaCountdown — time remaining to a deadline, ticking once a second.
// `target` is an epoch-ms number or ISO string; `seconds` is a relative
// alternative for demos/ephemeral timers. warnAt/criticalAt recolour the
// digits. Emits complete once when the clock reaches zero.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaCountdown",
  props: {
    label: { type: String, default: "T-MINUS" },
    target: { type: [Number, String], default: null },
    seconds: { type: Number, default: 0 },
    warnAt: { type: Number, default: 300 },
    criticalAt: { type: Number, default: 60 },
  },
  emits: ["complete"],
  data() {
    return { now: Date.now(), deadline: 0, completed: false, timer: null };
  },
  computed: {
    remaining() {
      if (!this.deadline) return 0;
      return Math.max(0, this.deadline - this.now);
    },
    remainingSec() {
      return Math.ceil(this.remaining / 1000);
    },
    display() {
      const total = this.remainingSec;
      const h = Math.floor(total / 3600);
      const m = Math.floor((total % 3600) / 60);
      const s = total % 60;
      const pad = (n) => String(n).padStart(2, "0");
      return h > 0 ? h + ":" + pad(m) + ":" + pad(s) : pad(m) + ":" + pad(s);
    },
    toneClass() {
      if (this.remainingSec <= 0) return "is-complete";
      if (this.remainingSec <= this.criticalAt) return "is-critical";
      if (this.remainingSec <= this.warnAt) return "is-warning";
      return "";
    },
    ariaLabel() {
      return this.label + " " + this.display;
    },
  },
  mounted() {
    this.reset();
    this.timer = setInterval(() => this.tick(), 1000);
  },
  beforeUnmount() {
    clearInterval(this.timer);
  },
  watch: {
    target() { this.reset(); },
    seconds() { this.reset(); },
  },
  methods: {
    reset() {
      this.completed = false;
      if (this.target !== null && this.target !== undefined && this.target !== "") {
        this.deadline = typeof this.target === "number" ? this.target : new Date(this.target).getTime();
      } else {
        this.deadline = Date.now() + Math.max(0, Number(this.seconds) || 0) * 1000;
      }
      if (!Number.isFinite(this.deadline)) this.deadline = 0;
      this.now = Date.now();
      this.tick();
    },
    tick() {
      this.now = Date.now();
      if (this.deadline && this.now >= this.deadline && !this.completed) {
        this.completed = true;
        this.$emit("complete");
      }
    },
  },
  template: `
    <div
      :class="['eu-countdown', toneClass]"
      role="timer"
      :aria-label="ariaLabel"
    >
      <span v-if="label" class="eu-countdown__label">{{ label }}</span>
      <span class="eu-countdown__time">{{ display }}</span>
    </div>
  `,
});
