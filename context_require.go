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
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/contextpack"
	"sandman/internal/store"
)

// packRef is a parsed pack reference: a repository and branch.
type packRef struct {
	repo   string
	branch string
}

// parsePackRef parses the repo@branch form. Repo and branch are constrained
// exactly as store names are, so the reference can never address anything
// outside a repository's refs directory.
func parsePackRef(s string) (packRef, error) {
	repo, branch, ok := strings.Cut(s, "@")
	if !ok || repo == "" || branch == "" {
		return packRef{}, fmt.Errorf("pack reference %q must be repo@branch", s)
	}
	if strings.Contains(branch, "@") {
		return packRef{}, fmt.Errorf("pack reference %q must name exactly one repo@branch", s)
	}
	if !store.ValidName(repo) {
		return packRef{}, fmt.Errorf("invalid pack repo %q", repo)
	}
	if branch == "." || branch == ".." || strings.ContainsAny(branch, `/\`) {
		return packRef{}, fmt.Errorf("invalid pack branch %q", branch)
	}
	return packRef{repo: repo, branch: branch}, nil
}

// validatePackPath checks that a pack directory is a safe relative slash
// path: no absolute paths, backslashes, empty components, or traversal.
// Empty means the repository root.
func validatePackPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return fmt.Errorf("pack path %q must be a relative slash path", p)
	}
	if path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return fmt.Errorf("pack path %q must not contain empty, '.', or '..' components", p)
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("pack path %q must not contain empty, '.', or '..' components", p)
		}
	}
	return nil
}

// validatePipelineRequires validates a pipeline's requires declaration at
// creation/update time: the pack must be a well-formed repo@branch, the
// optional path must be safe and relative, and the subject must be a plain
// id (it names subjects/<id>.json). Existence is deliberately not checked
// here — a missing pack or subject is a dispatch-time refusal with a
// recorded reason, not a creation failure. Spout and service pipelines are
// rejected: their long-lived/background jobs have no per-dispatch job to
// gate.
func validatePipelineRequires(p client.Pipeline) error {
	r := p.Requires
	if r == nil {
		return nil
	}
	if p.Spout != nil || p.Service != nil {
		return fmt.Errorf("pipeline requires is not supported on spout or service pipelines")
	}
	if _, err := parsePackRef(r.Pack); err != nil {
		return fmt.Errorf("invalid pipeline requires: %w", err)
	}
	if err := validatePackPath(r.Path); err != nil {
		return fmt.Errorf("invalid pipeline requires: %w", err)
	}
	if !store.ValidName(r.Subject) {
		return fmt.Errorf("invalid pipeline requires: invalid subject id %q", r.Subject)
	}
	return nil
}

// packSubview narrows a revision's view to the pack directory, with paths
// relative to it. Files outside the directory are ignored. An empty dir
// means the whole repository.
func packSubview(view map[string]store.ViewEntry, dir string) map[string]store.ViewEntry {
	if dir == "" {
		return view
	}
	prefix := dir + "/"
	out := make(map[string]store.ViewEntry, len(view))
	for p, f := range view {
		if rel, ok := strings.CutPrefix(p, prefix); ok && rel != "" {
			out[rel] = f
		}
	}
	return out
}

// contextRequirementReason evaluates a pipeline's context-pack precondition
// against the pack repository's current branch head. It returns "" when the
// precondition is met, and otherwise a human-readable reason naming the
// missing/invalid pack or the unsatisfied requirements. The caller records
// the reason durably and refuses to dispatch.
func (d *daemon) contextRequirementReason(r *client.ContextRequires) string {
	if r == nil {
		return ""
	}
	ref, err := parsePackRef(r.Pack)
	if err != nil {
		return err.Error()
	}
	head, err := d.store.HeadCommitRec(ref.repo, ref.branch)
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
	files := packSubview(view, r.Path)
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
	return contextRequirementGaps(r, report)
}

// contextRequirementGaps renders the unsatisfied requirements concisely:
// counts plus up to five item statuses with their reasons.
func contextRequirementGaps(r *client.ContextRequires, report *contextpack.Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "pack %s subject %s: %d of %d requirements not satisfied",
		r.Pack, r.Subject, report.Required-report.Satisfied, report.Required)
	n := 0
	for _, it := range report.Items {
		if it.Status == contextpack.StatusSatisfied {
			continue
		}
		if n == 5 {
			b.WriteString("; ...")
			break
		}
		b.WriteString("; ")
		b.WriteString(it.ID)
		b.WriteString(": ")
		b.WriteString(it.Status)
		if it.Reason != "" {
			b.WriteString(" (")
			b.WriteString(it.Reason)
			b.WriteString(")")
		}
		n++
	}
	return b.String()
}
