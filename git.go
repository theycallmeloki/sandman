// Git inputs: an input that maps an external git repository
// (identified by a clone URL) onto an auto-created local repository. The
// pipeline's declaration is validated at creation (URL form,
// duplicate names/URLs); each push event for the tracked branch
// commits the pushed revision into the mapped repository and triggers the
// pipeline. The push receiver is the sandman's interface choice: a
// POST /api/v1/git/push carries the pushed refs AND the revision's
// working tree — the webhook delivers the clone result, so no git server
// or credentials machinery lives in the control plane. A push marked
// uncloneable (private, no credentials) produces no commit and fails the
// bound pipelines with a reason naming the URL.
package main

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/scheduler"
)

// validateGitURL enforces a git input's supported URL vocabulary: the
// repository URL must be a plain HTTPS clone URL — https scheme, a host,
// a path ending in ".git", and no embedded port or userinfo. git://
// schemes, scp-style git@host:path forms, port-bearing URLs, and paths
// missing the .git suffix are all rejected at pipeline creation with the
// pinned error signals, before any execution is attempted; only the
// supported form may reach creation.
func validateGitURL(u string) error {
	if u == "" {
		return fmt.Errorf("clone URL is missing")
	}
	if !strings.HasSuffix(u, ".git") {
		return fmt.Errorf("clone URL is missing .git suffix")
	}
	if !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("clone URL must use https protocol")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Hostname() == "" || parsed.Path == "" || parsed.User != nil {
		return fmt.Errorf("clone URL must use https protocol")
	}
	if strings.Contains(parsed.Host, ":") {
		return fmt.Errorf("clone URL must not include a port")
	}
	return nil
}

// gitRepoName derives a mapped repository's name from a clone URL: the
// last path segment without the ".git" suffix ("named after the
// external repository").
func gitRepoName(u string) string {
	trimmed := strings.TrimSuffix(u, ".git")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}

// gitTrackedBranch is the branch a git input watches: the declared branch
// or the external default.
func gitTrackedBranch(g *client.GitInput) string {
	if g.Branch != "" {
		return g.Branch
	}
	return "master"
}

// walkInputs visits every input node of a pipeline's input tree,
// depth-first: each combiner's members (cross, union, join, group, in
// declaration order) are visited before the node itself. Every input
// derivation shares this single walker so a side nested under any
// combiner is seen by every derivation — the git, cron, and trigger
// derivations used to maintain separate copies of this recursion and
// drifted apart (cron/trigger derivation never descended into join or
// group, so a tick or size-trigger side nested there was invisible
// while its enumeration twin listed it).
func walkInputs(in *client.Input, visit func(*client.Input)) {
	// one walker for every derivation: the subscriber index numbers inputs
	// with the same walk, so trigger ledgers and accumulation branches stay
	// aligned with the scheduler's subscriptions.
	scheduler.WalkInputs(in, visit)
}

// gitSideRepos returns the mapped repo names of every git input in the
// spec (deep walk — git sides can be nested in cross/union/join/group):
// the custom name if declared, else the URL-derived name.
func gitSideRepos(in *client.Input) []string {
	var out []string
	walkInputs(in, func(n *client.Input) {
		if n.Git != nil {
			if n.Repo != "" {
				out = append(out, n.Repo)
			} else {
				out = append(out, gitRepoName(n.Git.URL))
			}
		}
	})
	return out
}

// cronSideRepos returns the tick repositories of every cron input in the
// spec: the per-pipeline repo derived from the side name.
func cronSideRepos(pipeline string, in *client.Input) []string {
	var out []string
	walkInputs(in, func(n *client.Input) {
		if n.Cron != "" {
			out = append(out, cronRepo(pipeline, n.Name)) // mirrors deriveCronRepos
		}
	})
	return out
}

// repoReferencedByOther reports whether any pipeline other than except
// references the repo in an input position: a plain repo input, a
// git-derived mapped repo, or a cron tick repo (all carry a Repo on the
// stored side after derivation).
func (d *daemon) repoReferencedByOther(repo, except string) bool {
	for _, p := range d.loadAllPipelineRecs() {
		if p.Pipeline.Name == except || p.Pipeline.Input == nil {
			continue
		}
		if inputConsumesRepo(p.Pipeline.Input, repo) {
			return true
		}
	}
	return false
}

// deriveGitRepos resolves a pipeline spec's git inputs: a git input's
// custom name, when declared, overrides the URL-derived name everywhere
// — the auto-created repository, the branch mapping, and the mount the
// pipeline reads all use it, and the URL-derived name is not created.
// Each side's repository is the mapped name, the side gets the default
// glob, the tracked branch, and its environment name, and the mapped
// repository is created, empty, exactly as the record demands ("a
// repository is auto-created ... and it starts with zero commits"). The
// stored spec's sides then carry real repos for triggering, pairing, and
// enumeration (mirroring deriveCronRepos).
func (d *daemon) deriveGitRepos(p *client.Pipeline) error {
	var firstErr error
	walkInputs(p.Input, func(in *client.Input) {
		if in.Git != nil {
			// the mapped repository is named by the input's own name
			// or derived from the URL when unnamed
			// the mapped repository keeps the URL-derived spelling (a
			// repo name may carry hyphens); the side's environment name
			// is the shell-legal sanitized form, matching what
			// validation checked (pipeline.go). Repo and Name therefore
			// differ for a hyphenated URL: `vendor-specs` / `vendor_specs`.
			name := in.Name
			if name == "" {
				name = gitRepoName(in.Git.URL)
			}
			in.Repo = name
			in.Name = envName(name)
			if in.Glob == "" {
				// the whole revision is one datum: the commit's tree
				// (including its .git metadata) is the input
				in.Glob = "/"
			}
			in.Branch = gitTrackedBranch(in.Git)
			if err := d.ensureDerivedRepo(name); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

// gitPushEvent is the push-receiver payload (the sandman's git-input
// interface): the pushed refs plus the revision's working tree. private
// marks a repository the control plane cannot clone (no credentials).
type gitPushEvent struct {
	URL      string            `json:"url"`
	Branch   string            `json:"branch"`
	Revision string            `json:"revision"`
	Files    map[string]string `json:"files,omitempty"`
	Private  bool              `json:"private,omitempty"`
}

// gitPushH is the push receiver (POST /api/v1/git/push). Delivery never
// errors on the repository's behalf: an uncloneable repository fails the
// bound pipelines asynchronously, it does not reject the event.
func (d *daemon) gitPushH(w http.ResponseWriter, r *http.Request) error {
	var ev gitPushEvent
	if err := decodeBody(r, &ev); err != nil {
		return fmt.Errorf("invalid request body")
	}
	d.gitPush(ev)
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

// gitBinding binds one pipeline to the mapped repository its git input
// derives for a url/branch pair: the input's custom name when declared,
// else the URL-derived name.
type gitBinding struct{ pipeline, repo string }

// gitBindings returns every pipeline whose git input tracks (url, branch)
// and the set of mapped repositories they fan out to — the shared bind
// step of the push and delta receivers. It is a pure read: no pipelines
// bound yields two empties and every caller no-ops.
//
// An input binds when its tracked branch matches AND either its declared
// URL equals the event URL (the exact spelling it was wired with) or its
// mapped repository is the repository the event URL names. The fallback
// is the drift guard: a git input's URL is a binding key stored at wire
// time, while the events a repo receives are addressed by the mirror URL
// the emitters record — a spelling drift between the two (a hyphenated
// repo rewired to its env-safe underscore mirror, a .git suffix or
// trailing-slash mismatch) must not silently unbind the pipeline. The
// mapped repository is the stable identity: bus-wire points an input's
// name and the mirror URL at the same env-safe repo, so the URL-derived
// name matches exactly when the spellings agree, and an input whose
// custom name maps a DIFFERENT repo is never swept in (its repo != the
// URL-derived name).
func (d *daemon) gitBindings(url, branch string) ([]gitBinding, map[string]bool) {
	var bound []gitBinding
	seen := map[string]bool{}
	pipes, err := d.listPipelinesFiltered(nil, "", false)
	if err != nil {
		return bound, seen
	}
	for _, p := range pipes {
		rec, err := d.loadPipeline(p.Name)
		if err != nil {
			continue
		}
		walkInputs(rec.Pipeline.Input, func(in *client.Input) {
			if in.Git != nil && gitTrackedBranch(in.Git) == branch &&
				(in.Git.URL == url || (in.Repo != "" && in.Repo == gitRepoName(url))) {
				repo := in.Repo
				if repo == "" {
					repo = gitRepoName(url)
				}
				bound = append(bound, gitBinding{pipeline: rec.Pipeline.Name, repo: repo})
				seen[repo] = true
			}
		})
	}
	return bound, seen
}

// gitPush processes one push event: every pipeline whose git input binds
// this URL and tracks this branch receives the revision — one commit per
// mapped repository (pipelines sharing a mapped repository — a URL with
// no custom names — share the commit; distinct custom names split it
// into one repository per pipeline), each replacing the previous
// revision's tree and carrying the revision identifier in .git/HEAD.
// Each push produces exactly one new commit advancing the tracked
// branch's head and re-triggers the pipeline, so the branch list never
// grows beyond the tracked branch; a push to any other branch is a
// complete no-op — no branch, no commit, no job. An uncloneable
// repository produces no commit and fails the bound pipelines with a
// reason naming the URL; a later successful push to the same URL clears
// the clone-only failure and resumes triggering, while structural
// failures stay failed until explicit repair.
func (d *daemon) gitPush(ev gitPushEvent) {
	bound, seen := d.gitBindings(ev.URL, ev.Branch)
	if len(bound) == 0 {
		return
	}
	if ev.Private {
		// the repository cannot be cloned: no commit, and every bound
		// pipeline fails with a reason naming the cause and the URL
		for _, b := range bound {
			d.markPipelineFailed(b.pipeline, fmt.Sprintf("unable to clone private repository (%s)", ev.URL))
		}
		return
	}
	// A successful push is the recovery signal for a pipeline failed
	// only by a previous uncloneable push: the repository became
	// cloneable again (creds fixed, visibility changed), so the failure
	// clears and the push triggers normally. Without this a failed
	// pipeline was permanently silenced — commits kept landing with zero
	// processing until a manual update. The clear is scoped to the clone
	// reason; structural failures (output repository missing) stay
	// failed until an explicit repair.
	for _, b := range bound {
		d.clearPipelineFailure(b.pipeline, "unable to clone private repository")
	}
	// one commit per mapped repository; the revision's tree replaces the
	// previous revision's content at every path
	repos := make([]string, 0, len(seen))
	for repo := range seen {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		d.jobCompletion().CommitRevision(repo, ev.Branch, func(commitID string) bool {
			paths := make([]string, 0, len(ev.Files)+1)
			for p := range ev.Files {
				paths = append(paths, p)
			}
			paths = append(paths, ".git/HEAD")
			sort.Strings(paths)
			for _, p := range paths {
				content := ev.Files[p]
				if p == ".git/HEAD" {
					content = ev.Revision
				}
				if err := d.store.OverwriteFile(commitID, p, []byte(content)); err != nil {
					// a failed write abandons the revision rather than
					// publishing a partial tree
					return false
				}
			}
			return true
		}, nil)
	}
}

// gitDeltaEvent is the delta-receiver payload (POST /api/v1/git/delta): an
// edit to the mapped repository rather than a full working-tree
// replacement. files holds the complete new content of every path the edit
// adds or changes; deleted lists the paths the edit removes. Both apply
// onto the repository's existing tree — unchanged paths are untouched (a
// delta commit carries only its changes; the store resolves the view
// through the commit's ancestry). base is the external revision the edit
// was made against: when set it must equal the revision recorded at the
// mapped head (.git/HEAD), guarding against applying an edit made against
// a stale tree onto a newer head; empty applies blindly onto whatever the
// head is. revision is the edit's own external revision identifier,
// recorded in .git/HEAD exactly as a push records its revision. private
// has the same meaning as in gitPushEvent: a repository the control plane
// cannot access, producing no commit and failing the bound pipelines.
type gitDeltaEvent struct {
	URL      string            `json:"url"`
	Branch   string            `json:"branch"`
	Revision string            `json:"revision"`
	Base     string            `json:"base,omitempty"`
	Files    map[string]string `json:"files,omitempty"`
	Deleted  []string          `json:"deleted,omitempty"`
	Private  bool              `json:"private,omitempty"`
}

// gitDeltaOutcome reports what a delta event did to the mapped
// repositories: applied is true when at least one repository committed the
// edit (zero-bound and base-mismatch events commit nothing); reason names
// the refusal when nothing applied; head is the resulting head commit id
// of the first repository that committed ("" when nothing applied). The
// response never carries a hard error — delivery semantics — but a
// sender that reads it learns immediately whether the edit landed, instead
// of discovering a silent no-op later.
type gitDeltaOutcome struct {
	Applied bool   `json:"applied"`
	Reason  string `json:"reason,omitempty"`
	Head    string `json:"head,omitempty"`
}

// gitDeltaH is the delta receiver (POST /api/v1/git/delta). Delivery never
// errors on the repository's behalf: an uncloneable repository or a base
// that does not match the mapped head fails the bound pipelines
// asynchronously, it does not reject the event — but the response reports
// the outcome, so an event that bound no pipelines (a URL spelling drift
// or an untracked branch) or failed every base check is visible to the
// emitter as applied=false with the reason, not a bare ok.
func (d *daemon) gitDeltaH(w http.ResponseWriter, r *http.Request) error {
	var ev gitDeltaEvent
	if err := decodeBody(r, &ev); err != nil {
		return fmt.Errorf("invalid request body")
	}
	out := d.gitDelta(ev)
	resp := map[string]any{"ok": "true", "applied": out.Applied}
	if out.Reason != "" {
		resp["reason"] = out.Reason
	}
	if out.Head != "" {
		resp["head"] = out.Head
	}
	writeJSON(w, resp)
	return nil
}

// gitDelta processes one delta event. It binds, fails, and recovers
// exactly like a push — one commit per mapped repository, the private
// (uncloneable) failure semantics, a successful delivery clearing the
// clone-only failure — but the commit it writes is the repository's
// previous tree with the edit applied: deletions first, then the files (a
// path in both is kept — files win), then the .git/HEAD marker. A delta
// whose base does not equal the mapped repository's recorded revision
// produces no commit and fails the bound pipelines with a reason naming
// the expected and recorded revisions: the edit was made against a tree
// the repository no longer holds, so applying it would silently overwrite
// intervening work. The recorded revision is the head's .git/HEAD marker
// when it carries one, otherwise the head commit id itself (a bootstrap
// that materialized the head falls back to that id as its base). A later
// delta with the matching base is the recovery signal and clears that
// failure (a blind delta — no base — commits against whatever the head is
// and clears it too, since the head moved). A delta onto a repository
// with no head yet applies onto the empty tree (it bootstraps a partial
// revision) unless a base is set, in which case there is nothing to match
// and it fails like any stale base.
//
// The outcome reports whether the edit committed anywhere and why not:
// applied is false when no pipeline bound the url/branch (the silent
// no-op class — a delta addressed to a repo no watch tracks is dropped,
// and the emitter must learn that), when the event is private, or when
// every repo's base check refused the edit. The bound pipelines are
// failed exactly as before in each refusal case, so the pipeline state
// and the response agree.
func (d *daemon) gitDelta(ev gitDeltaEvent) gitDeltaOutcome {
	bound, seen := d.gitBindings(ev.URL, ev.Branch)
	if len(bound) == 0 {
		return gitDeltaOutcome{
			Applied: false,
			Reason: fmt.Sprintf(
				"no pipeline is bound to %s branch %q (recorded revision %q); check the git-input URL spelling and tracked branch",
				ev.URL, ev.Branch, ev.Revision),
		}
	}
	if ev.Private {
		for _, b := range bound {
			d.markPipelineFailed(b.pipeline, fmt.Sprintf("unable to clone private repository (%s)", ev.URL))
		}
		return gitDeltaOutcome{Applied: false, Reason: fmt.Sprintf("unable to clone private repository (%s)", ev.URL)}
	}
	for _, b := range bound {
		d.clearPipelineFailure(b.pipeline, "unable to clone private repository")
	}
	repos := make([]string, 0, len(seen))
	for repo := range seen {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	out := gitDeltaOutcome{}
	for _, repo := range repos {
		if ev.Base != "" {
			if marker, ok := d.headRevisionMarker(repo, ev.Branch); !ok || marker != ev.Base {
				reason := fmt.Sprintf("delta base %q does not match mapped head of %s (recorded %q; deliver a full push or a delta with the current base)", ev.Base, ev.URL, marker)
				for _, b := range bound {
					if b.repo == repo {
						d.markPipelineFailed(b.pipeline, reason)
					}
				}
				if out.Reason == "" {
					out.Reason = reason
				}
				continue
			}
		}
		// the base matched (or the delta was blind): a previous
		// base-mismatch failure on this repository is now stale and
		// clears BEFORE the commit lands, mirroring the push recovery
		// ordering (clear, then commit). Clearing after the commit would
		// leave the recovery commit untriggered: triggerForCommit skips
		// pipelines in the failure state, so the commit that resolves
		// the failure would land with no job and no re-trigger until the
		// next push.
		for _, b := range bound {
			if b.repo == repo {
				d.clearPipelineFailure(b.pipeline, "delta base")
			}
		}
		if d.jobCompletion().CommitRevision(repo, ev.Branch, func(commitID string) bool {
			for _, p := range ev.Deleted {
				if err := d.store.DeleteFile(commitID, p); err != nil {
					// a failed write abandons the edit rather than
					// publishing a partial revision
					return false
				}
			}
			paths := make([]string, 0, len(ev.Files)+1)
			for p := range ev.Files {
				paths = append(paths, p)
			}
			paths = append(paths, ".git/HEAD")
			sort.Strings(paths)
			for _, p := range paths {
				content := ev.Files[p]
				if p == ".git/HEAD" {
					content = ev.Revision
				}
				if err := d.store.OverwriteFile(commitID, p, []byte(content)); err != nil {
					return false
				}
			}
			return true
		}, nil) {
			out.Applied = true
			if out.Head == "" {
				if head, err := d.store.HeadCommitRec(repo, ev.Branch); err == nil {
					out.Head = head.ID
				}
			}
		}
	}
	return out
}

// headRevisionMarker returns the revision recorded at the repository's
// head and whether a finished head exists to read it from. The recorded
// revision is the external revision stored at the tree path .git/HEAD
// when the head carries one; a finished head whose tree has no marker
// records its own commit id instead — a bootstrap that materialized the
// head tree falls back to the head id as its delta base (RepoDelta's
// mapped_head does exactly this), so base == head id is a genuine
// match, and a stale editor's base can never equal a moved head.
func (d *daemon) headRevisionMarker(repo, branch string) (string, bool) {
	head, err := d.store.HeadCommitRec(repo, branch)
	if err != nil || !head.Finished {
		return "", false
	}
	view, err := d.store.ResolveViewByID(head.ID)
	if err != nil {
		return "", false
	}
	e, ok := view[".git/HEAD"]
	if !ok {
		return head.ID, true
	}
	b, err := e.Bytes(d.store)
	if err != nil {
		return "", false
	}
	return string(b), true
}
