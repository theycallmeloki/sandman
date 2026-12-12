// EvaTable — a presentational data table. `columns` is
// [{ label, key, align, width }] and `rows` is the existing API shape;
// per-column cell slots are `#cell-<key>` (row, value, index) and
// `#head-<key>` overrides a heading. The empty state renders one row.
import { defineComponent } from "vue";

export default defineComponent({
  name: "EvaTable",
  props: {
    columns: { type: Array, default: () => [] },
    rows: { type: Array, default: () => [] },
    rowKey: { type: String, default: "id" },
    empty: { type: String, default: "no rows" },
    dense: { type: Boolean, default: false },
    rowClass: { type: [Function, String], default: null },
    caption: { type: String, default: "" },
  },
  computed: {
    classes() {
      return ["eu-table-wrap", { "eu-table-wrap--dense": this.dense }];
    },
  },
  methods: {
    keyFor(row, index) {
      if (row && row[this.rowKey] !== undefined && row[this.rowKey] !== null) {
        return row[this.rowKey];
      }
      return index;
    },
    cellValue(row, column) {
      return row ? row[column.key] : undefined;
    },
    cellAlign(column) {
      return column.align || null;
    },
    cellWidth(column) {
      return column.width || null;
    },
    rowClasses(row, index) {
      if (typeof this.rowClass === "function") return this.rowClass(row, index);
      return this.rowClass || null;
    },
  },
  template: `
    <div :class="classes">
      <table class="eu-table">
        <caption v-if="caption" class="eu-table__caption">{{ caption }}</caption>
        <thead>
          <tr>
            <th
              v-for="col in columns"
              :key="col.key"
              scope="col"
              :style="{ textAlign: cellAlign(col), width: cellWidth(col) }"
            >
              <slot :name="'head-' + col.key" :column="col">{{ col.label }}</slot>
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="(row, i) in rows"
            :key="keyFor(row, i)"
            :class="rowClasses(row, i)"
          >
            <td
              v-for="col in columns"
              :key="col.key"
              :style="{ textAlign: cellAlign(col) }"
            >
              <slot
                :name="'cell-' + col.key"
                :row="row"
                :value="cellValue(row, col)"
                :index="i"
                :column="col"
              >{{ cellValue(row, col) }}</slot>
            </td>
          </tr>
          <tr v-if="!rows.length" class="eu-table__empty-row">
            <td :colspan="columns.length || 1" class="eu-table__empty">
              <slot name="empty">{{ empty }}</slot>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
  `,
});
