package contextpack

// Pipeline context-pack requirement validation and rendering helpers. The
// daemon orchestrates pack loading and evaluation; these helpers keep the
// declaration-time validation, view narrowing, and refusal rendering pure.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// PackRef is a parsed pack reference: a repository and branch.
type PackRef struct {
	Repo   string
	Branch string
}

// ParsePackRef parses the repo@branch form. Repo and branch are constrained
// exactly as store names are, so the reference can never address anything
// outside a repository's refs directory.
func ParsePackRef(s string) (PackRef, error) {
	repo, branch, ok := strings.Cut(s, "@")
	if !ok || repo == "" || branch == "" {
		return PackRef{}, fmt.Errorf("pack reference %q must be repo@branch", s)
	}
	if strings.Contains(branch, "@") {
		return PackRef{}, fmt.Errorf("pack reference %q must name exactly one repo@branch", s)
	}
	if !store.ValidName(repo) {
		return PackRef{}, fmt.Errorf("invalid pack repo %q", repo)
	}
	if branch == "." || branch == ".." || strings.ContainsAny(branch, `/\`) {
		return PackRef{}, fmt.Errorf("invalid pack branch %q", branch)
	}
	return PackRef{Repo: repo, Branch: branch}, nil
}

// ValidatePackPath checks that a pack directory is a safe relative slash
// path: no absolute paths, backslashes, empty components, or traversal.
// Empty means the repository root.
func ValidatePackPath(p string) error {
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

// ValidatePipelineRequires validates a pipeline's requires declaration at
// creation/update time: the pack must be a well-formed repo@branch, the
// optional path must be safe and relative, and the subject must be a plain
// id (it names subjects/<id>.json). Existence is deliberately not checked
// here — a missing pack or subject is a dispatch-time refusal with a
// recorded reason, not a creation failure. Spout and service pipelines are
// rejected: their long-lived/background jobs have no per-dispatch job to
// gate.
func ValidatePipelineRequires(p client.Pipeline) error {
	r := p.Requires
	if r == nil {
		return nil
	}
	if p.Spout != nil || p.Service != nil {
		return fmt.Errorf("pipeline requires is not supported on spout or service pipelines")
	}
	if _, err := ParsePackRef(r.Pack); err != nil {
		return fmt.Errorf("invalid pipeline requires: %w", err)
	}
	if err := ValidatePackPath(r.Path); err != nil {
		return fmt.Errorf("invalid pipeline requires: %w", err)
	}
	if !store.ValidName(r.Subject) {
		return fmt.Errorf("invalid pipeline requires: invalid subject id %q", r.Subject)
	}
	return nil
}

// PackSubview narrows a revision's view to the pack directory, with paths
// relative to it. Files outside the directory are ignored. An empty dir
// means the whole repository.
func PackSubview(view map[string]store.ViewEntry, dir string) map[string]store.ViewEntry {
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

// RequirementSource is the bounded store surface dispatch-time context-pack
// evaluation needs: resolve a branch head, read its view, and materialize the
// narrowed pack files into a temporary directory. *store.Store satisfies it.
type RequirementSource interface {
	HeadCommitRec(repo, branch string) (client.Commit, error)
	ResolveViewByID(commitID string) (map[string]store.ViewEntry, error)
	MaterializeView(view map[string]store.ViewEntry, dir string) error
}

// CheckPipelineRequires evaluates a pipeline's context-pack precondition
// against the pack repository's current branch head. It returns "" when the
// precondition is met, and otherwise a human-readable reason naming the
// missing/invalid pack or the unsatisfied requirements. The caller records
// the reason durably and refuses to dispatch.
func CheckPipelineRequires(r *client.ContextRequires, src RequirementSource, now time.Time) string {
	if r == nil {
		return ""
	}
	ref, err := ParsePackRef(r.Pack)
	if err != nil {
		return err.Error()
	}
	head, err := src.HeadCommitRec(ref.Repo, ref.Branch)
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	if !head.Finished {
		return fmt.Sprintf("pack %s: head commit is not finished", r.Pack)
	}
	view, err := src.ResolveViewByID(head.ID)
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	files := PackSubview(view, r.Path)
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
	if err := src.MaterializeView(files, dir); err != nil {
		return fmt.Sprintf("pack %s: materialize: %v", r.Pack, err)
	}
	pack, err := LoadDir(dir)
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
	report, err := Evaluate(pack, subject, now)
	if err != nil {
		return fmt.Sprintf("pack %s: %v", r.Pack, err)
	}
	if report.Missing+report.Unknown+report.Stale+report.Revoked+report.Invalid == 0 {
		return ""
	}
	return RequirementGaps(r, report)
}

// RequirementGaps renders the unsatisfied requirements concisely:
// counts plus up to five item statuses with their reasons.
func RequirementGaps(r *client.ContextRequires, report *Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "pack %s subject %s: %d of %d requirements not satisfied",
		r.Pack, r.Subject, report.Required-report.Satisfied, report.Required)
	n := 0
	for _, it := range report.Items {
		if it.Status == StatusSatisfied {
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
