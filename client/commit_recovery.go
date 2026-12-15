package client

// Commit diff, rebase and finish-recovery operations.
//
// An open commit records a parent (the branch head it was opened on). When
// the branch moves before the commit finishes, finishing is refused with a
// stale-head conflict. These operations let a caller inspect the open
// commit's changes against a target branch/head, reparent the open commit
// onto that target when it is conflict-free, and finish an open commit
// after rebasing it onto its branch's current head.
//
// Rebase/recover preserve the open commit's identity: the commit id and
// recorded write operations are unchanged; only the parent link is moved.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// CommitChange is one path changed between two commits' resolved views.
// Kind is "added", "modified", or "deleted". NewHash is the path's content
// hash in the newer view (empty for a deletion); BaseHash is the hash in
// the comparison base (empty for an addition).
type CommitChange struct {
	Path     string `json:"path"`
	Kind     string `json:"kind"`
	BaseHash string `json:"baseHash,omitempty"`
	NewHash  string `json:"newHash,omitempty"`
}

// CommitConflict is one unresolved difference between an open commit and a
// rebase target. Resolution names the concrete action required before the
// rebase can succeed.
type CommitConflict struct {
	Path       string `json:"path"`
	OtherPath  string `json:"otherPath,omitempty"`
	Reason     string `json:"reason"`
	OpenKind   string `json:"openKind,omitempty"`
	TargetKind string `json:"targetKind,omitempty"`
	OpenHash   string `json:"openHash,omitempty"`
	TargetHash string `json:"targetHash,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

// CommitDiff is the diff of an open commit against a target branch or
// head: the open commit's changes relative to its recorded parent, the
// target's changes relative to that same parent, and the conflicts a
// rebase would hit.
type CommitDiff struct {
	CommitID      string           `json:"commitId"`
	Repo          string           `json:"repo"`
	Branch        string           `json:"branch"`
	ParentID      string           `json:"parentId,omitempty"`
	TargetRef     string           `json:"targetRef,omitempty"`
	TargetBranch  string           `json:"targetBranch,omitempty"`
	TargetHead    string           `json:"targetHead,omitempty"`
	CurrentHead   string           `json:"currentHead,omitempty"`
	HeadMoved     bool             `json:"headMoved"`
	Open          bool             `json:"open"`
	Finished      bool             `json:"finished"`
	Dirty         bool             `json:"dirty"`
	Clean         bool             `json:"clean"`
	Changes       []CommitChange   `json:"changes,omitempty"`
	TargetChanges []CommitChange   `json:"targetChanges,omitempty"`
	Conflicts     []CommitConflict `json:"conflicts,omitempty"`
	Unresolved    []string         `json:"unresolved,omitempty"`
	Resolution    string           `json:"resolution,omitempty"`
}

// RebaseRequest asks to reparent an open commit. Onto is a target branch
// name or commit id (empty means Branch, which defaults to the commit's own
// branch). When ExpectedHead is set, the target branch head must still equal
// it when the operation runs, refusing a concurrent branch change.
type RebaseRequest struct {
	Onto         string `json:"onto,omitempty"`
	Branch       string `json:"branch,omitempty"`
	ExpectedHead string `json:"expectedHead,omitempty"`
}

// RebaseResult is the outcome of a clean rebase. Commit is the same open
// commit with its parent moved; Diff describes the new state.
type RebaseResult struct {
	Rebased bool       `json:"rebased"`
	Commit  Commit     `json:"commit"`
	Diff    CommitDiff `json:"diff"`
}

// RecoverRequest asks to finish an open commit, rebasing it onto its
// branch's current head first when that rebase is conflict-free.
type RecoverRequest struct {
	Description  string `json:"description,omitempty"`
	Empty        bool   `json:"empty,omitempty"`
	ExpectedHead string `json:"expectedHead,omitempty"`
}

// RecoverResult is the outcome of a successful finish/recovery.
type RecoverResult struct {
	Commit  Commit     `json:"commit"`
	Diff    CommitDiff `json:"diff"`
	Rebased bool       `json:"rebased"`
}

// RebaseConflictError is the 409 conflict returned by rebase/recover when
// the open commit cannot be reparented without resolving conflicting paths.
// The commit and branch are left unchanged; Conflicts/Unresolved name what
// remains unresolved and Resolution names the working next command.
type RebaseConflictError struct {
	Status     int
	Message    string
	CommitID   string
	Repo       string
	Branch     string
	ParentID   string
	TargetHead string
	Conflicts  []CommitConflict
	Unresolved []string
	Resolution string
	Diff       CommitDiff
	api        *Error
}

func (e *RebaseConflictError) Error() string { return e.Message }
func (e *RebaseConflictError) Unwrap() error { return e.api }

// DiffCommit returns the diff of commit id against against (a branch name
// or commit id; empty means the commit's own branch head).
func (c *Client) DiffCommit(id, against string) (CommitDiff, error) {
	var out CommitDiff
	p := "/api/v1/commits/" + url.PathEscape(id) + "/diff"
	if against != "" {
		p += "?against=" + url.QueryEscape(against)
	}
	return out, c.do("GET", p, nil, &out)
}

// RebaseCommit reparents an open commit onto its target branch/head
// without changing the commit id or write operations. A conflict is a
// *RebaseConflictError; a target branch that moved past ExpectedHead is a
// *ConflictError.
func (c *Client) RebaseCommit(id string, req RebaseRequest) (RebaseResult, error) {
	var out RebaseResult
	err := c.doRecoveryPOST("/api/v1/commits/"+url.PathEscape(id)+"/rebase", req, &out)
	return out, err
}

// RecoverCommit finishes an open commit after rebasing it onto its branch's
// current head when clean. Unresolved conflicts leave the commit open and
// the branch unchanged and return a *RebaseConflictError.
func (c *Client) RecoverCommit(id string, req RecoverRequest) (RecoverResult, error) {
	var out RecoverResult
	err := c.doRecoveryPOST("/api/v1/commits/"+url.PathEscape(id)+"/recover", req, &out)
	return out, err
}

// rebaseConflictResponse mirrors the server's structured 409 body.
type rebaseConflictResponse struct {
	Error      string           `json:"error"`
	Code       string           `json:"code"`
	CommitID   string           `json:"commitId"`
	Repo       string           `json:"repo"`
	Branch     string           `json:"branch"`
	ParentID   string           `json:"parentId"`
	TargetHead string           `json:"targetHead"`
	Conflicts  []CommitConflict `json:"conflicts"`
	Unresolved []string         `json:"unresolved"`
	Resolution string           `json:"resolution"`
	Diff       CommitDiff       `json:"diff"`
}

// doRecoveryPOST posts a recovery request and decodes both the structured
// rebase-conflict refusal and the regular API error form. It is separate
// from do/decodeError because the conflict body carries the full diff,
// conflicts, and resolution guidance the other 409 body does not.
func (c *Client) doRecoveryPOST(path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", c.base+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var cf rebaseConflictResponse
		if json.Unmarshal(body, &cf) == nil && cf.Code == "rebase_conflict" && cf.Error != "" {
			base := &Error{Status: resp.StatusCode, Message: cf.Error}
			return &RebaseConflictError{
				Status:     resp.StatusCode,
				Message:    cf.Error,
				CommitID:   cf.CommitID,
				Repo:       cf.Repo,
				Branch:     cf.Branch,
				ParentID:   cf.ParentID,
				TargetHead: cf.TargetHead,
				Conflicts:  cf.Conflicts,
				Unresolved: cf.Unresolved,
				Resolution: cf.Resolution,
				Diff:       cf.Diff,
				api:        base,
			}
		}
		return decodeError(resp.StatusCode, body)
	}
	if out == nil {
		return nil
	}
	if len(body) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}
