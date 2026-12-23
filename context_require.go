package main

// Opt-in pipeline preflight. A pipeline may declare requires — a context
// pack (repo@branch plus an optional pack directory) and a subject id — and
// the daemon refuses to dispatch a job unless the pack loads from that
// branch's head and every requirement that applies to the subject is
// satisfied at dispatch time. The check is per dispatch, never persisted as
// a pipeline failure: a later input or a corrected pack is re-evaluated.
//
// Refusal rule: dispatch proceeds only when coverage has no gaps — every
// applicable requirement is satisfied. A subject with no applicable
// requirements passes vacuously. Age is judged at dispatch time (UTC), so a
// fact older than its maxAgeDays refuses even if it was current when the
// pipeline was created. A pack that cannot be found, loaded, or validated,
// or a missing/invalid subject, refuses the job with the reason recorded on
// the job record. The evaluation lives in internal/contextpack; this file
// keeps the daemon adapter.

import (
	"time"

	"sandman/client"
	"sandman/internal/contextpack"
)

func (d *daemon) contextRequirementReason(r *client.ContextRequires) string {
	return contextpack.CheckPipelineRequires(r, d.store, time.Now().UTC())
}
