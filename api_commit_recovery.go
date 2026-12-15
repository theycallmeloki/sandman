package main

// HTTP surface for commit diff, rebase/reparent, and finish/recovery.
// Register with d.registerCommitRecoveryRoutes(mux) from apiHandler.

import (
	"encoding/json"
	"errors"
	"net/http"

	"sandman/client"
	"sandman/internal/store"
)

// registerCommitRecoveryRoutes adds the recovery endpoints to the API mux.
// Parent integration: call this from apiHandler with the server mux.
func (d *daemon) registerCommitRecoveryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/commits/{id}/diff", d.instrument("commits.diff", hCommitRecoveryErr(d.commitDiffH)))
	mux.HandleFunc("POST /api/v1/commits/{id}/rebase", d.instrument("commits.rebase", hCommitRecoveryErr(d.commitRebaseH)))
	mux.HandleFunc("POST /api/v1/commits/{id}/recover", d.instrument("commits.recover", hCommitRecoveryErr(d.commitRecoverH)))
}

// commitDiffH reports an open commit's changes and conflicts against a
// target branch/head (?against=branch-or-commit; default the commit's own
// branch head). A conflicting diff is still a 200 response with Clean=false
// and the Conflicts/Resolution fields.
func (d *daemon) commitDiffH(w http.ResponseWriter, r *http.Request) error {
	diff, err := d.store.DiffCommit(r.PathValue("id"), r.URL.Query().Get("against"))
	if err != nil {
		return err
	}
	writeJSON(w, diff)
	return nil
}

// commitRebaseH reparents a clean open commit onto a target branch/head.
// Conflicts answer 409 with the full structured diff; a concurrent branch
// change past expectedHead answers 409 stale_head.
func (d *daemon) commitRebaseH(w http.ResponseWriter, r *http.Request) error {
	var req client.RebaseRequest
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	res, err := d.store.RebaseCommit(r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}

// commitRecoverH finishes an open commit after a conflict-free rebase onto
// its branch's current head. Conflicts answer 409 with structured conflicts
// and resolution requirements; unresolved conflicts leave state unchanged.
func (d *daemon) commitRecoverH(w http.ResponseWriter, r *http.Request) error {
	var req client.RecoverRequest
	if err := decodeBody(r, &req); err != nil {
		return err
	}
	res, err := d.recoverCommit(r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}

// hCommitRecoveryErr classifies recovery refusals: a rebase conflict is a
// structured 409 (code rebase_conflict), while stale-head/unfinished/not-
// found responses keep the shared hErr contract.
func hCommitRecoveryErr(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		var conflict *store.RebaseConflictError
		if errors.As(err, &conflict) {
			writeRebaseConflictErr(w, conflict)
			return
		}
		hErr(func(http.ResponseWriter, *http.Request) error { return err })(w, r)
	}
}

// rebaseConflictBody is the stable 409 payload for an unresolved rebase
// conflict. Conflicts/Unresolved name what must still be resolved, and
// Resolution names the working command sequence.
type rebaseConflictBody struct {
	Error      string                  `json:"error"`
	Code       string                  `json:"code"`
	CommitID   string                  `json:"commitId"`
	Repo       string                  `json:"repo"`
	Branch     string                  `json:"branch"`
	ParentID   string                  `json:"parentId,omitempty"`
	TargetHead string                  `json:"targetHead,omitempty"`
	Conflicts  []client.CommitConflict `json:"conflicts"`
	Unresolved []string                `json:"unresolved,omitempty"`
	Resolution string                  `json:"resolution,omitempty"`
	Diff       client.CommitDiff       `json:"diff"`
}

func writeRebaseConflictErr(w http.ResponseWriter, conflict *store.RebaseConflictError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(rebaseConflictBody{
		Error:      conflict.Error(),
		Code:       "rebase_conflict",
		CommitID:   conflict.CommitID,
		Repo:       conflict.Repo,
		Branch:     conflict.Branch,
		ParentID:   conflict.ParentID,
		TargetHead: conflict.TargetHead,
		Conflicts:  conflict.Conflicts,
		Unresolved: conflict.Unresolved,
		Resolution: conflict.Diff.Resolution,
		Diff:       conflict.Diff,
	})
}
