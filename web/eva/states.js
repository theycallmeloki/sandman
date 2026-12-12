// Shared state vocabulary for the EVA component layer.
// The API's job/pipeline/datum states are the single source of truth;
// every component that shows a state (status plates, stat tiles, tables)
// maps through here so a state can never drift into two colours.
//
// Tones mirror the EVA-UI Original palette: mint = healthy, amber = live,
// vermilion = broken, blue = waiting, gold = recovered, violet = killed,
// grey = inert.

const STATE_TONES = {
  success: "mint",
  running: "amber",
  queued: "info",
  paused: "info",
  standby: "info",
  failure: "alert",
  crashed: "alert",
  recovered: "gold",
  killed: "violet",
  skipped: "muted",
  stopped: "muted",
  unknown: "muted",
};

export function stateTone(state) {
  return STATE_TONES[String(state || "").toLowerCase()] || "neutral";
}

export function stateLabel(state) {
  return state === undefined || state === null || state === "" ? "unknown" : String(state);
}

// stateSlug makes an arbitrary state safe to use as a class suffix.
export function stateSlug(state) {
  return String(state || "unknown").toLowerCase().replace(/[^a-z0-9_-]+/g, "-");
}

export { STATE_TONES };
