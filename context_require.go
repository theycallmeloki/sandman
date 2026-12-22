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
// the job record.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"time"

	"sandman/client"
	"sandman/internal/contextpack"
)

// contextRequirementReason evaluates a pipeline's context-pack precondition
// against the pack repository's current branch head. It returns "" when the
// precondition is met, and otherwise a human-readable reason naming the
// missing/invalid pack or the unsatisfied requirements. The caller records
// the reason durably and refuses to dispatch.
func (d *daemon) contextRequirementReason(r *client.ContextRequires) string {
	if r == nil {
		return ""
	}
	ref, err := contextpack.ParsePackRef(r.Pack)
	if err != nil {
		return err.Error()
	}
	head, err := d.store.HeadCommitRec(ref.Repo, ref.Branch)
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	if !head.Finished {
		return fmt.Sprintf("pack %s: head commit is not finished", r.Pack)
	}
	view, err := d.store.ResolveViewByID(head.ID)
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	files := contextpack.PackSubview(view, r.Path)
	if len(files) == 0 {
		if r.Path == "" {
			return fmt.Sprintf("pack %s: repository is empty", r.Pack)
		}
		return fmt.Sprintf("pack %s: no files under %q", r.Pack, r.Path)
	}
	dir, err := os.MkdirTemp("", "sandman-context-")
	if err != nil {
		return fmt.Sprintf("pack %s: materialize: %v", r.Pack, err)
	}
	defer os.RemoveAll(dir)
	if err := d.store.MaterializeView(files, dir); err != nil {
		return fmt.Sprintf("pack %s: materialize: %v", r.Pack, err)
	}
	pack, err := contextpack.LoadDir(dir)
	if err != nil {
		return fmt.Sprintf("pack %s invalid: %v", r.Pack, err)
	}
	subject, err := pack.LoadSubject(r.Subject)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			rel := path.Join(r.Path, "subjects", r.Subject+".json")
			return fmt.Sprintf("subject %q not found in pack %s (expected %s)", r.Subject, r.Pack, rel)
		}
		return fmt.Sprintf("subject %q invalid in pack %s: %v", r.Subject, r.Pack, err)
	}
	report, err := contextpack.Evaluate(pack, subject, time.Now().UTC())
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	if report.Missing+report.Unknown+report.Stale+report.Revoked == 0 {
		return ""
	}
	return contextpack.RequirementGaps(r, report)
}
