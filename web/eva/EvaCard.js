// EvaCard — the EVA surface panel. Replaces the bare `.card` markup:
// optional corner brackets, eyebrow/title header, and header/default/
// footer slots. `tone` tints the bracket + border, never the content.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaCard",
  props: {
    tone: {
      type: String,
      default: "default",
      validator: (v) => ["default", "amber", "alert", "mint"].includes(v),
    },
    eyebrow: { type: String, default: "" },
    title: { type: String, default: "" },
    dense: { type: Boolean, default: false },
  },
  computed: {
    classes() {
      return [
        "eu-card",
        "eu-card--" + this.tone,
        { "eu-card--dense": this.dense },
      ];
    },
    hasHead() {
      return !!(this.eyebrow || this.title || this.$slots.header);
    },
  },
  template: `
    <section :class="classes">
      <header v-if="hasHead" class="eu-card__head">
        <div class="eu-card__heading">
          <p v-if="eyebrow" class="eu-card__eyebrow">{{ eyebrow }}</p>
          <h3 v-if="title" class="eu-card__title">{{ title }}</h3>
        </div>
        <div v-if="$slots.header" class="eu-card__headslot">
          <slot name="header" />
        </div>
      </header>
      <div class="eu-card__body">
        <slot />
      </div>
      <footer v-if="$slots.footer" class="eu-card__foot">
        <slot name="footer" />
      </footer>
    </section>
  `,
});
