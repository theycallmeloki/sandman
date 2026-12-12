// EvaButton — a native button, or an anchor when `href` is given.
// `tone` is the treatment (default/amber/danger/mint); `size` scales the
// plate. Click is emitted only while enabled; nothing is swallowed for
// assistive tech (disabled anchors get aria-disabled + tabindex=-1).
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaButton",
  inheritAttrs: false,
  props: {
    tone: {
      type: String,
      default: "default",
      validator: (v) => ["default", "amber", "danger", "mint"].includes(v),
    },
    size: {
      type: String,
      default: "md",
      validator: (v) => ["sm", "md", "lg"].includes(v),
    },
    href: { type: String, default: "" },
    type: { type: String, default: "button" },
    disabled: { type: Boolean, default: false },
  },
  emits: ["click"],
  computed: {
    tag() {
      return this.href ? "a" : "button";
    },
    classes() {
      return [
        "eu-btn",
        "eu-btn--" + this.tone,
        "eu-btn--" + this.size,
        { "is-disabled": this.disabled },
      ];
    },
  },
  methods: {
    onClick(event) {
      if (this.disabled) {
        event.preventDefault();
        event.stopPropagation();
        return;
      }
      this.$emit("click", event);
    },
  },
  template: `
    <component
      :is="tag"
      :class="classes"
      :href="tag === 'a' ? (href || undefined) : undefined"
      :type="tag === 'button' ? type : undefined"
      :disabled="tag === 'button' ? disabled : undefined"
      :aria-disabled="disabled ? 'true' : undefined"
      :tabindex="disabled && tag === 'a' ? -1 : undefined"
      v-bind="$attrs"
      @click="onClick"
    >
      <span v-if="$slots.icon" class="eu-btn__icon" aria-hidden="true">
        <slot name="icon" />
      </span>
      <span class="eu-btn__label"><slot /></span>
    </component>
  `,
});
