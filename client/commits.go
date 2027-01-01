package client

import (
	"fmt"
	"net/url"
	"time"
)

// DefaultFinishTimeout bounds a commit-finish request. Finalizing a large
// tree can replay a large resolved view and notify downstream work, so it
// gets a longer default than the shared 60s control-plane timeout.
const DefaultFinishTimeout = 5 * time.Minute

type Commit struct {
	ID          string `json:"id"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch,omitempty"`
	Description string `json:"description,omitempty"`
	Started     bool   `json:"started"`
	// CreatedAt is the commit's creation time (UTC RFC3339Nano).
	CreatedAt string `json:"createdAt,omitempty"`
	Finished  bool   `json:"finished"`
	Empty     bool   `json:"empty,omitempty"`
	ParentID  string `json:"parentId,omitempty"`
	// Lifecycle is the explicit managed-commit disposition for job-managed
	// output commits: "abandoned" (terminal non-publication rejected the
	// revision), "retained" (terminal non-publication preserved it without
	// advancing the branch), or "discarded" (an abandoned managed commit
	// acknowledged by non-destructive cleanup). Ordinary finished/open
	// commits omit it and remain governed by Finished/Started.
	Lifecycle string `json:"lifecycle,omitempty"`
	// LifecycleReason is the bounded explanation recorded with a terminal
	// managed lifecycle transition (for example the quality rejection or
	// policy that abandoned/retained the commit).
	LifecycleReason string `json:"lifecycleReason,omitempty"`
	// LifecycleAt is when the terminal managed lifecycle transition was
	// recorded (UTC RFC3339Nano).
	LifecycleAt string `json:"lifecycleAt,omitempty"`
	// ManagedJobID/ManagedPipeline identify the job-managed output commit
	// owner for recovery and diagnostics. Ordinary commits omit them.
	ManagedJobID    string `json:"managedJobId,omitempty"`
	ManagedPipeline string `json:"managedPipeline,omitempty"`
	// Provenance is the revision's derivation: the source commits it
	// consumes, transitively (a spout commit records its pipeline's
	// specification commit — its provenance epoch; a job's output records
	// its inputs and their provenance). Subvenants are the commits that
	// derive from this one, recorded only by InspectCommit.
	Provenance []string `json:"provenance,omitempty"`
	Subvenants []string `json:"subvenants,omitempty"`
	// Disposition is the compact, additive read-only producer-disposition
	// summary populated by full commit inspection. It is omitted on
	// lightweight ?brief=1 inspection and for clients talking to daemons
	// that predate disposition inspection.
	Disposition *DispositionSummary `json:"disposition,omitempty"`
}

// Managed commit lifecycle states. Empty (omitted) is the legacy
// open/finished model; terminal managed states are explicit.
const (
	CommitLifecycleOpen      = "open"
	CommitLifecycleFinished  = "finished"
	CommitLifecycleAbandoned = "abandoned"
	CommitLifecycleRetained  = "retained"
	CommitLifecycleDiscarded = "discarded"
)

// IsTerminalManagedLifecycle reports whether a commit lifecycle value is a
// terminal non-publishing managed state.
func IsTerminalManagedLifecycle(lifecycle string) bool {
	switch lifecycle {
	case CommitLifecycleAbandoned, CommitLifecycleRetained, CommitLifecycleDiscarded:
		return true
	}
	return false
}

func (c *Client) StartCommit(repo, branch, description string) (Commit, error) {
	var out Commit
	err := c.do("POST", "/api/v1/repos/"+url.PathEscape(repo)+"/commits",
		map[string]string{"branch": branch, "description": description}, &out)
	return out, err
}

func (c *Client) FinishCommit(id, description string, empty bool) (Commit, error) {
	return c.FinishCommitWithTimeout(id, description, empty, DefaultFinishTimeout)
}

// FinishCommitWithTimeout is FinishCommit with an explicit request deadline;
// timeout <= 0 uses DefaultFinishTimeout. A client timeout leaves the commit
// potentially still finalizing server-side, so callers must not compensate
// a failed finish by deleting the open commit.
func (c *Client) FinishCommitWithTimeout(id, description string, empty bool, timeout time.Duration) (Commit, error) {
	if timeout <= 0 {
		timeout = DefaultFinishTimeout
	}
	cp := *c.hc
	cp.Timeout = timeout
	var out Commit
	err := c.doClient(&cp, "POST", "/api/v1/commits/"+url.PathEscape(id)+"/finish",
		map[string]any{"description": description, "empty": empty}, &out)
	return out, err
}

func (c *Client) InspectCommit(id string) (Commit, error) {
	var out Commit
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(id), nil, &out)
}

// DeleteCommit removes a commit and everything derived from it across the
// DAG: the commit's record, every downstream commit whose provenance
// includes it, and the jobs that consumed them; surviving commits' parent
// links are repaired and branch heads that pointed at a removed commit
// move to the nearest surviving ancestor or disappear. Ref is a commit id
// or repo@branch (the branch head). Deleting a branch head supersedes an
// in-flight job processing it.
func (c *Client) DeleteCommit(ref string) error {
	return c.do("DELETE", "/api/v1/commits/"+url.PathEscape(ref), nil, nil)
}

func (c *Client) HeadCommit(repo, branch string) (Commit, error) {
	var out Commit
	return out, c.do("GET", "/api/v1/repos/"+url.PathEscape(repo)+"/branches/"+url.PathEscape(branch)+"/head", nil, &out)
}

// CreateBranch points a branch at an existing commit — creating the branch
// or retargeting it. A pipeline triggers only on commits on the branches
// it watches, and writes its output commits to its configured output
// branch (default "master"); because the output lands on a possibly
// non-watched branch, a downstream pipeline that watches the default
// branch does not run until that branch is promoted onto the output
// commit via this retargeting — scheduling keys off branch pointers
// rather than commit existence. Pipelines watching the branch process the
// commit exactly once.
func (c *Client) CreateBranch(repo, branch, head string) error {
	return c.do("POST", "/api/v1/repos/"+url.PathEscape(repo)+"/branches/"+url.PathEscape(branch), map[string]string{"head": head}, nil)
}

// Branch is a named pointer into a repo's commit history: Head is the id
// of the commit the branch currently points at.
type Branch struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
}

// ListBranches returns every branch of the repo with its head commit id.
func (c *Client) ListBranches(repo string) ([]Branch, error) {
	var out []Branch
	return out, c.do("GET", "/api/v1/repos/"+url.PathEscape(repo)+"/branches", nil, &out)
}

// InspectBranch returns the named branch's head commit id.
func (c *Client) InspectBranch(repo, branch string) (Branch, error) {
	var out Branch
	return out, c.do("GET", "/api/v1/repos/"+url.PathEscape(repo)+"/branches/"+url.PathEscape(branch), nil, &out)
}

// DeleteBranch removes the branch ref (the repo's default branch is
// protected). The branch's commits stay addressable by id.
func (c *Client) DeleteBranch(repo, branch string) error {
	return c.do("DELETE", "/api/v1/repos/"+url.PathEscape(repo)+"/branches/"+url.PathEscape(branch), nil, nil)
}

// CommitHistory walks the branch's commit chain oldest-first. The walk
// is brief-inspect (the server skips its per-commit subvenant scan, which
// is O(all commits) each — the unconditional form would make a commit
// list O(depth x total) of server work), and cycle-guarded: a corrupt
// parent chain (a record whose parent points back into the visited set)
// stops the walk instead of spinning forever.
func (c *Client) CommitHistory(repo, branch string) ([]Commit, error) {
	head, err := c.HeadCommit(repo, branch)
	if err != nil {
		return nil, err
	}
	var chain []Commit
	seen := map[string]bool{}
	for cur := &head; cur != nil && cur.ID != ""; {
		if seen[cur.ID] {
			return nil, fmt.Errorf("commit history of %s@%s: corrupt parent cycle at %s", repo, branch, cur.ID)
		}
		seen[cur.ID] = true
		chain = append(chain, *cur)
		if cur.ParentID == "" {
			break
		}
		next, err := c.inspectCommitBrief(cur.ParentID)
		if err != nil {
			return nil, err
		}
		cur = &next
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

// inspectCommitBrief is InspectCommit without the server's subvenant
// scan (the walkers' per-commit hot path).
func (c *Client) inspectCommitBrief(id string) (Commit, error) {
	var out Commit
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(id)+"?brief=1", nil, &out)
}
