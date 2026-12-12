# web/eva — EVA Vue components

A small, build-free Vue 3 component layer for the sandmand console. The
visual language is ported from [EVA-UI](https://www.ff.bio/ui/evangelion)
by Soham Waychal (MIT); no React code is used. Every module exports a
`defineComponent` options object with a runtime template string, so the
dashboard keeps its no-build model and loads Vue from the import map in
`web/index.html`.

The layer is purely presentational: no fetching, no timers except
`EvaCountdown`, no router, no global state.

## Import

```js
// web/views/Flow.js
import { EvaCard, EvaStatus, EvaProgress, EvaSection } from "../eva/index.js";

export default {
  name: "Flow",
  components: { EvaCard, EvaStatus, EvaProgress, EvaSection },
  template: `
    <EvaSection eyebrow="data flow" title="Flow">
      <EvaCard title="ingest" tone="amber">
        <EvaStatus state="running" />
        <EvaProgress label="done" :value="42" tone="mint" show-value />
      </EvaCard>
    </EvaSection>
  `,
};
```

Register every component a template uses under `components` (or
`app.component(...)` in the shell). Runtime-compiled templates resolve
names through the instance, not module scope — an unregistered import
renders as an unknown element.

`web/eva.css` carries all `eu-*` styles and is already linked in
`web/index.html`. No other stylesheet change is needed.

## Components

### EvaCard

Surface panel with corner brackets and an optional header.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `tone` | `"default" \| "amber" \| "alert" \| "mint"` | `"default"` | Tints border and brackets. |
| `eyebrow` | String | `""` | Small mono line above the title. |
| `title` | String | `""` | Condensed uppercase heading. |
| `dense` | Boolean | `false` | Tighter padding. |

Slots: `header` (beside the title), default body, `footer`.
Classes: `.eu-card`, `.eu-card--{tone}`, `.eu-card--dense`,
`.eu-card__head`, `__eyebrow`, `__title`, `__headslot`, `__body`, `__foot`.

### EvaButton

Native button, or anchor when `href` is set.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `tone` | `"default" \| "amber" \| "danger" \| "mint"` | `"default"` | Treatment. |
| `size` | `"sm" \| "md" \| "lg"` | `"md"` | Padding/type scale. |
| `href` | String | `""` | Renders `<a>` instead of `<button>`. |
| `type` | String | `"button"` | Native button type. |
| `disabled` | Boolean | `false` | Sets `disabled` / `aria-disabled` + `tabindex=-1` on anchors. |

Emits `click` only while enabled. Slots: `icon` (aria-hidden wrapper),
default label. Classes: `.eu-btn`, `.eu-btn--{tone}`, `.eu-btn--{size}`,
`.is-disabled`, `.eu-btn__icon`, `.eu-btn__label`.

### EvaStatus

Status plate for job, pipeline, worker and datum states. Replaces the
legacy `.chip.<state>`.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `state` | String | `""` | API state vocabulary. |
| `label` | String | `""` | Overrides the displayed word. |
| `tone` | String | `""` | Manual override of the state mapping. |
| `live` | Boolean | `true` | `role="status"` + `aria-live="polite"`. |
| `dot` | Boolean | `true` | Leading indicator square. |

State → tone: `success` mint, `running` amber (pulsing dot),
`queued`/`paused`/`standby` info blue, `failure`/`crashed` alert red,
`recovered` gold, `killed` violet, `skipped`/`stopped` muted, anything
else neutral. Classes: `.eu-status`, `.eu-status--{tone}`,
`.eu-status--running`, `.eu-status__dot`, `.eu-status__label`.

### EvaStat

One labelled readout (replaces `.stat` pulse tiles).

| prop | type | default | notes |
| --- | --- | --- | --- |
| `label` | String | `""` | Uppercase key line. |
| `value` | String \| Number | `""` | Large display numeral. |
| `unit` | String | `""` | Small trailing unit. |
| `hint` | String | `""` | Caption under the value. |
| `tone` | `"default" \| "amber" \| "alert" \| "mint"` | `"default"` | Value/rule colour. |
| `trend` | Number \| String | `null` | Number renders `▲ +4%`; string renders verbatim. |
| `progress` | Number \| null | `null` | 0–100 inline bar (`role="progressbar"`). |

Classes: `.eu-stat`, `.eu-stat--{tone}`, `.eu-stat__label`, `__trend`,
`__value`, `__num`, `__unit`, `__hint`, `__bar`, `__bar-fill`.

### EvaMeter

Scalar reading in a known range, with optional threshold marker.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `value` | Number | required | Reading. |
| `label` | String | `""` | Text above the bar / accessible name. |
| `min` / `max` | Number | `0` / `100` | Scale. |
| `unit` | String | `""` | Appended to the readout. |
| `tone` | `"amber" \| "mint" \| "alert" \| "muted"` | `"amber"` | Fill colour. |
| `threshold` | Number \| null | `null` | Vertical marker on the track. |
| `showValue` | Boolean | `true` | Readout on the right. |
| `size` | `"sm" \| "md" \| "lg"` | `"md"` | Track thickness. |

Root track carries `role="meter"` and `aria-valuemin/max/now/valuetext`.
Classes: `.eu-meter`, `.eu-meter--{tone}`, `--{size}`, `.eu-meter__head`,
`__label`, `__value`, `__track`, `__fill`, `__threshold`.

### EvaProgress

Determinate progress, continuous or segmented (replaces `.progressbar` /
`.minibar`).

| prop | type | default | notes |
| --- | --- | --- | --- |
| `value` | Number | `0` | Progress on the 0…max scale. |
| `label` | String | `""` | Text above the bar. |
| `max` | Number | `100` | Scale end; pass `total` to use `done` directly. |
| `tone` | `"amber" \| "mint" \| "alert" \| "muted"` | `"amber"` | Fill colour. |
| `showValue` | Boolean | `false` | Right-aligned percentage. |
| `segments` | Number | `0` | >0 draws that many cells instead of a bar (capped at 64). |
| `size` | `"sm" \| "md" \| "lg"` | `"md"` | Track/cell thickness. |

`role="progressbar"` + aria values on the track. Classes:
`.eu-progress`, `.eu-progress--{tone}`, `--{size}`, `--segmented`,
`.eu-progress__head`, `__label`, `__value`, `__track`, `__fill`,
`__cells`, `__cell` (`.is-on`).

### EvaAlert

Status/emergency banner (replaces `.error` and `.allclear` blocks).

| prop | type | default | notes |
| --- | --- | --- | --- |
| `tone` | `"info" \| "warning" \| "critical" \| "success"` | `"info"` | Colour + rail. |
| `title` | String | `""` | Condensed headline. |

`critical` is `role="alert"`/`aria-live="assertive"`; the rest are polite
status regions. Slots: `title` (overrides prop), default message,
`action` (right-aligned control). Classes: `.eu-alert`,
`.eu-alert--{tone}`, `.eu-alert__rail`, `__body`, `__head`, `__glyph`,
`__title`, `__msg`, `__action`.

### EvaTable

Thin presentational table wrapper.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `columns` | Array | `[]` | `[{ label, key, align, width }]`. |
| `rows` | Array | `[]` | Existing API rows. |
| `rowKey` | String | `"id"` | Row property used as `:key`; falls back to index. |
| `empty` | String | `"no rows"` | Empty-state text. |
| `dense` | Boolean | `false` | Tighter cells. |
| `rowClass` | Function \| String | `null` | `(row, index) => class` or a fixed class. |
| `caption` | String | `""` | Optional `<caption>`. |

Slots: `cell-<key>` with `{ row, value, index, column }`, `head-<key>`
with `{ column }`, and `empty`. Classes: `.eu-table-wrap`,
`.eu-table-wrap--dense`, `.eu-table`, `.eu-table__caption`,
`.eu-table__empty`.

### EvaTabs

Keyboard-accessible tab switcher with badges.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `items` | Array | `[]` | `[{ value, label, badge?, disabled? }]`. |
| `modelValue` | String \| Number | `undefined` | `v-model`; omit for uncontrolled. |
| `ariaLabel` | String | `"sections"` | Tablist accessible name. |
| `idPrefix` | String | generated | Stable id prefix. |

Emits `update:modelValue` and `change` (the value). Keyboard:
ArrowLeft/Right/Up/Down, Home, End move selection and focus; inactive
tabs are out of the tab order. Slots: `tab` with `{ item, active }`,
default panel with `{ item, value }` (panel only renders when the slot
is present). Classes: `.eu-tabs`, `.eu-tabs__list`, `.eu-tab`
(`.is-active`, `.is-disabled`), `.eu-tab__label`, `.eu-tab__badge`,
`.eu-tabs__panel`.

### EvaSection

Page section with eyebrow, title and an actions slot.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `title` | String | `""` | Uppercase accent title. |
| `eyebrow` | String | `""` | Small mono line above. |

Slots: `title` (rich heading), `actions` (right side), default body.
Classes: `.eu-section`, `.eu-section__head`, `__heading`, `__eyebrow`,
`__title`, `__actions`, `__body`.

### EvaCountdown

Deadline countdown, one tick per second.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `label` | String | `"T-MINUS"` | Caption above the digits. |
| `target` | Number \| String | `null` | Epoch ms or ISO date. |
| `seconds` | Number | `0` | Relative alternative when `target` is absent. |
| `warnAt` / `criticalAt` | Number | `300` / `60` | Thresholds in seconds. |

Emits `complete` once at zero. `role="timer"` with a composed
`aria-label`. Classes: `.eu-countdown`, `.eu-countdown__label`,
`.eu-countdown__time`, `.is-warning`, `.is-critical`, `.is-complete`.

### EvaHex

Decorative honeycomb backdrop. `aria-hidden`, pointer-events none.

| prop | type | default | notes |
| --- | --- | --- | --- |
| `cols` / `rows` | Number | `20` / `10` | Cell grid (clamped). |
| `size` | Number | `26` | Cell diameter in px. |
| `tone` | `"amber" \| "mint" \| "alert" \| "muted"` | `"amber"` | Stroke colour. |
| `opacity` | Number | `0.5` | SVG opacity. |

Classes: `.eu-hex`, `.eu-hex--{tone}`, `.eu-hex__cells`.

## Migration map

| Current marker | Replacement | Notes |
| --- | --- | --- |
| `.card` | `EvaCard` | Move header text into `eyebrow`/`title`; footer controls to `#footer`. |
| `.card.running` | `EvaCard tone="amber"` + `EvaStatus state="running"` | Live state is a plate, not a border animation. |
| `.card.trouble` | `EvaCard tone="alert"` | Failure/crashed. |
| `.chip.<state>` | `EvaStatus :state="…"` | State mapping is centralized in `states.js`. |
| `.stat` / Flow pulse tiles | `EvaStat` | Map `num.running` → `tone="amber"`, `num.failure` → `tone="alert"`. |
| `.progressbar` (Job) | `EvaProgress` | Overall bar: `:value="donePct"`. Failed portion stays a separate indicator. |
| `.progressbar .fill.ok/.bad` | `EvaProgress tone="mint"` / `tone="alert"` | One tone per bar. |
| `.minibar` | `EvaProgress size="sm"` | Omit label/value for inline bars. |
| `table` / `thead` / `tbody` | `EvaTable` | Columns become `{label,key}`; cells that render chips become `#cell-<key>` slots. |
| `button.filter` | `EvaButton size="sm"` | Use `tone="amber"` for the active filter. |
| `.pager button` | `EvaButton size="sm"` | Keep `disabled`. |
| `.dag-export` | `EvaButton size="sm"` | Icon slot optional. |
| `<section><h2>…` | `EvaSection` | Put filters/actions in `#actions`. |
| `.error` | `EvaAlert tone="critical"` | Server/API failures. |
| `.allclear` | `EvaAlert tone="success"` | Clear-system message. |
| `.reason` text | `EvaAlert tone="warning"` or plain text | Inline reason under a card is usually plain text. |
| `.keyvals` | `EvaCard` body + `EvaTable dense` | Two-column label/value table, or keep the definition grid inside the card. |
| `.dag-node` | `EvaCard tone="alert"` / `dense` | Positioning stays with the DAG layout; state chip → `EvaStatus`. |
| `.chain-node` | `EvaCard` | `tone="alert"` when trouble; add `EvaProgress size="sm"` for live progress. |
| `.workers .worker` | `EvaStatus` / `EvaCard dense` | Working/idle maps to running/standby. |
| `.outcome` spans | `EvaStatus` | Success/recovered/failure/skipped plates. |
| `.pill` | unchanged | Repo/branch labels are not states; keep or wrap in `EvaStatus tone="muted"` if a plate is wanted. |
| `.logs`, `pre.json`, `.breadcrumb` | unchanged | No EVA primitive; keep the existing markup. |

## Verification

Syntax/build check (Bun only, no install):

```sh
bun build web/eva/index.js --target=browser --outdir /tmp/eva-check
```

Runtime-compiler check: mount the barrel with Vue's full browser build
(`vue/dist/vue.esm-browser.js` or `vue.esm-bundler.js`) under a DOM
(`happy-dom` is enough) and approve the `[Vue warn]` output. Components
are plain options objects; `createApp({ components, template }).mount()`
exercises compile + slots + events.

Embed check from the repo root:

```sh
go build ./...
```

The package is presentational and imports only `vue`; no module touches
`shared.js`, `app.js`, or the Go API.
