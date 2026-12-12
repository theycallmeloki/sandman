// EvaSection — a page section with an eyebrow/title head and an actions
// slot on the right. Replaces the `<section><h2>…` pattern while keeping
// the default slot's content untouched.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaSection",
  props: {
    eyebrow: { type: String, default: "" },
    title: { type: String, default: "" },
  },
  template: `
    <section class="eu-section">
      <header v-if="eyebrow || title || $slots.title || $slots.actions" class="eu-section__head">
        <div class="eu-section__heading">
          <p v-if="eyebrow" class="eu-section__eyebrow">{{ eyebrow }}</p>
          <h2 v-if="$slots.title" class="eu-section__title"><slot name="title" /></h2>
          <h2 v-else-if="title" class="eu-section__title">{{ title }}</h2>
        </div>
        <div v-if="$slots.actions" class="eu-section__actions">
          <slot name="actions" />
        </div>
      </header>
      <div class="eu-section__body">
        <slot />
      </div>
    </section>
  `,
});
