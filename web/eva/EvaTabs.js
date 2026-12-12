// EvaTabs — accessible tab switcher with optional panels.
// items: [{ value, label, badge?, disabled? }]. Works controlled
// (v-model) or uncontrolled. Arrow keys/Home/End move selection and
// focus; only the active tab is in the tab order.
import { defineComponent, nextTick } from "vue";

let uidCounter = 0;

function itemValue(item) {
  return item && item.value !== undefined ? item.value : item && item.id;
}

function firstEnabled(items) {
  const found = (items || []).find((item) => item && !item.disabled);
  return found ? itemValue(found) : null;
}

export default defineComponent({
  name: "EvaTabs",
  props: {
    items: { type: Array, default: () => [] },
    modelValue: { type: [String, Number], default: undefined },
    ariaLabel: { type: String, default: "sections" },
    idPrefix: { type: String, default: "" },
  },
  emits: ["update:modelValue", "change"],
  data() {
    const uid = this.idPrefix || "eu-tabs-" + ++uidCounter;
    return {
      uid,
      internal: this.modelValue !== undefined ? this.modelValue : firstEnabled(this.items),
    };
  },
  computed: {
    activeValue() {
      return this.modelValue !== undefined ? this.modelValue : this.internal;
    },
    activeItem() {
      return this.items.find((item) => itemValue(item) === this.activeValue) || null;
    },
    activeIndex() {
      return this.items.findIndex((item) => itemValue(item) === this.activeValue);
    },
    hasPanel() {
      return !!this.$slots.default;
    },
    panelId() {
      return this.uid + "-panel";
    },
  },
  methods: {
    valueOf(item) {
      return itemValue(item);
    },
    labelOf(item) {
      return item && item.label !== undefined ? item.label : item && item.value;
    },
    tabId(item) {
      const safe = String(itemValue(item)).replace(/[^a-zA-Z0-9_-]+/g, "-");
      return this.uid + "-tab-" + safe;
    },
    isActive(item) {
      return itemValue(item) === this.activeValue;
    },
    enabledIndexes() {
      return this.items
        .map((item, i) => (item && !item.disabled ? i : -1))
        .filter((i) => i >= 0);
    },
    select(item, focus) {
      if (!item || item.disabled) return;
      const value = itemValue(item);
      if (this.modelValue === undefined) this.internal = value;
      if (value !== this.activeValue) {
        this.$emit("update:modelValue", value);
        this.$emit("change", value);
      }
      if (focus) this.focusValue(value);
    },
    focusValue(value) {
      nextTick(() => {
        const list = this.$refs.list;
        if (!list) return;
        const tabs = list.querySelectorAll('[role="tab"]');
        for (const el of tabs) {
          if (el.dataset.euValue === String(value)) {
            el.focus();
            return;
          }
        }
      });
    },
    onKeydown(event) {
      const keys = ["ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp", "Home", "End"];
      if (!keys.includes(event.key)) return;
      const enabled = this.enabledIndexes();
      if (!enabled.length) return;
      event.preventDefault();
      let pos = enabled.indexOf(this.activeIndex);
      if (pos < 0) pos = 0;
      let next = pos;
      if (event.key === "ArrowRight" || event.key === "ArrowDown") {
        next = (pos + 1) % enabled.length;
      } else if (event.key === "ArrowLeft" || event.key === "ArrowUp") {
        next = (pos - 1 + enabled.length) % enabled.length;
      } else if (event.key === "Home") {
        next = 0;
      } else if (event.key === "End") {
        next = enabled.length - 1;
      }
      this.select(this.items[enabled[next]], true);
    },
  },
  template: `
    <div class="eu-tabs">
      <div
        ref="list"
        class="eu-tabs__list"
        role="tablist"
        :aria-label="ariaLabel"
        @keydown="onKeydown"
      >
        <button
          v-for="item in items"
          :key="valueOf(item)"
          type="button"
          role="tab"
          class="eu-tab"
          :class="{ 'is-active': isActive(item), 'is-disabled': item.disabled }"
          :id="tabId(item)"
          :data-eu-value="valueOf(item)"
          :aria-selected="isActive(item) ? 'true' : 'false'"
          :aria-controls="hasPanel ? panelId : undefined"
          :tabindex="isActive(item) ? 0 : -1"
          :disabled="!!item.disabled"
          @click="select(item, false)"
        >
          <slot name="tab" :item="item" :active="isActive(item)">
            <span class="eu-tab__label">{{ labelOf(item) }}</span>
            <span
              v-if="item.badge !== undefined && item.badge !== null"
              class="eu-tab__badge"
            >{{ item.badge }}</span>
          </slot>
        </button>
      </div>
      <div
        v-if="hasPanel"
        :id="panelId"
        class="eu-tabs__panel"
        role="tabpanel"
        :aria-labelledby="activeItem ? tabId(activeItem) : undefined"
      >
        <slot :item="activeItem" :value="activeValue" />
      </div>
    </div>
  `,
});
