package main

// Resumable upload completion durability regressions (audit C6):
//
//   - M10-C6-1/C6-4: permanent fixture for completion metadata persistence
//     failure (commit op applied, session metadata stale, staged part gone)
//     that converges on retry without duplicating an append;
//   - M10-C6-2/C6-3: durable upload-completion operation id connected to the
//     commit operation and restart reconciliation across never-applied,
//     prepared, applied, and unacknowledged outcomes;
//   - M10-C6-5: crash-window fault injection around verify/move/commit/
//     complete and commit finish.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/store"
)

func uploadCompletionSHA(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func uploadCompletionDaemon(t *testing.T, state string) (*daemon, http.Handler, *store.Store) {
	t.Helper()
	st := store.New(state)
	d := &daemon{state: state, store: st}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/commits/{id}/files/{path...}", d.instrument("files.put", hErr(d.putFileH)))
	d.registerUploadRoutes(mux)
	return d, mux, st
}

func uploadCompletionReq(h http.Handler, method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func uploadCompletionCreate(t *testing.T, h http.Handler, commitID, id, p string, payload []byte, appendFlag bool) uploadSessionView {
	t.Helper()
	initBody := fmt.Sprintf(`{"id":%q,"commit":%q,"path":%q,"size":%d,"sha256":%q,"append":%t}`,
		id, commitID, p, len(payload), uploadCompletionSHA(payload), appendFlag)
	rec := uploadCompletionReq(h, "POST", "/api/v1/uploads", strings.NewReader(initBody), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create upload %q = %d %s", id, rec.Code, rec.Body.String())
	}
	var view uploadSessionView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode create %q: %v", id, err)
	}
	if view.CompletionOpID == "" || view.CompletionState != uploadCompletionNeverApplied {
		t.Fatalf("create %q completion metadata = %+v", id, view)
	}
	return view
}

func uploadCompletionChunk(t *testing.T, h http.Handler, id string, payload []byte) {
	t.Helper()
	rec := uploadCompletionReq(h, "PATCH", "/api/v1/uploads/"+id, strings.NewReader(string(payload)), map[string]string{
		"Upload-Offset": "0",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk upload %q = %d %s", id, rec.Code, rec.Body.String())
	}
}

func uploadCompletionStatus(t *testing.T, h http.Handler, id string) uploadSessionView {
	t.Helper()
	rec := uploadCompletionReq(h, "GET", "/api/v1/uploads/"+id, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %q = %d %s", id, rec.Code, rec.Body.String())
	}
	var view uploadSessionView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode status %q: %v", id, err)
	}
	return view
}

func uploadCompletionMeta(t *testing.T, d *daemon, id string) uploadSessionMeta {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(d.store.StagingDir(), id+".json"))
	if err != nil {
		t.Fatalf("read session metadata %q: %v", id, err)
	}
	var meta uploadSessionMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("decode session metadata %q: %v", id, err)
	}
	return meta
}

func uploadCompletionOps(t *testing.T, st *store.Store, commitID string) int {
	t.Helper()
	rec, err := st.LoadCommitByID(commitID)
	if err != nil {
		t.Fatalf("load commit %q: %v", commitID, err)
	}
	return len(rec.Ops)
}

func TestFourthAuditC6ResumableUploadCompletionPersistenceFailureFixture(t *testing.T) {
	state := t.TempDir()
	_, h, st := uploadCompletionDaemon(t, state)
	cm := uploadTestCommit(t, st)

	// Append target: a duplicated retry would change the committed bytes.
	if err := st.OverwriteFile(cm.ID, "c6.bin", []byte("prefix:")); err != nil {
		t.Fatalf("seed append target: %v", err)
	}
	payload := []byte("resumable-body-that-must-append-exactly-once")
	sha := uploadCompletionSHA(payload)
	id := "c6-persist-failure"
	created := uploadCompletionCreate(t, h, cm.ID, id, "c6.bin", payload, true)
	uploadCompletionChunk(t, h, id, payload)

	// Inject the C6 failure: the commit operation and CAS object are applied,
	// then the upload completed-status metadata write fails.
	uploadCompleteFault = func(step string) error {
		if step == uploadCompleteFaultComplete {
			return errors.New("injected completion metadata persistence failure")
		}
		return nil
	}
	rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
	uploadCompleteFault = nil
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "save upload metadata") {
		t.Fatalf("complete under persistence fault = %d %s", rec.Code, rec.Body.String())
	}

	// Crash state: commit data/op recorded, session metadata still incomplete,
	// staged part missing (moved into CAS).
	wantCombined := "prefix:" + string(payload)
	if got, err := st.GetFile(cm.ID, "c6.bin"); err != nil || string(got) != wantCombined {
		t.Fatalf("committed bytes after fault = %q (%v), want %q", got, err, wantCombined)
	}
	op, found, err := st.CommitOperationByID(cm.ID, created.CompletionOpID)
	if err != nil || !found {
		t.Fatalf("commit operation %q after fault found=%t err=%v", created.CompletionOpID, found, err)
	}
	if op.Path != "c6.bin" || op.SHA != sha || op.Size != uint64(len(payload)) || op.Overwrite || op.OperationID != created.CompletionOpID {
		t.Fatalf("persisted upload operation = %+v", op)
	}
	if ops := uploadCompletionOps(t, st, cm.ID); ops != 2 {
		t.Fatalf("commit ops after fault = %d, want seeded overwrite + upload", ops)
	}
	rawMeta := uploadCompletionMeta(t, &daemon{store: st}, id)
	if rawMeta.Complete || !rawMeta.CompletionPrepared {
		t.Fatalf("crash metadata = complete=%t prepared=%t, want false/true", rawMeta.Complete, rawMeta.CompletionPrepared)
	}
	if _, err := os.Stat(filepath.Join(st.StagingDir(), id+".part")); !os.IsNotExist(err) {
		t.Fatalf("staged part after fault stat err=%v, want missing", err)
	}
	if _, err := os.Stat(st.ObjectPath(sha)); err != nil {
		t.Fatalf("CAS object missing after fault: %v", err)
	}

	// Restart over the same state and retry complete directly: reconciliation
	// rolls the applied-but-unacknowledged operation into the session without
	// a duplicate append or a staged-part-missing failure.
	d2, h2, st2 := uploadCompletionDaemon(t, state)
	rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry complete after restart = %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Content-SHA256") != sha || rec.Header().Get("X-Content-Size") != fmt.Sprint(len(payload)) {
		t.Fatalf("retry complete headers = %v", rec.Header())
	}
	if got, err := st2.GetFile(cm.ID, "c6.bin"); err != nil || string(got) != wantCombined {
		t.Fatalf("committed bytes after retry = %q (%v), want unchanged %q", got, err, wantCombined)
	}
	if ops := uploadCompletionOps(t, st2, cm.ID); ops != 2 {
		t.Fatalf("commit ops after retry = %d, want 2 (no duplicate append)", ops)
	}
	view := uploadCompletionStatus(t, h2, id)
	if !view.Complete || view.CompletionState != uploadCompletionApplied || view.CompletionOpID != created.CompletionOpID ||
		view.SHA256 != sha || view.Size == nil || *view.Size != int64(len(payload)) {
		t.Fatalf("reconciled session view = %+v", view)
	}
	// Repeating complete stays idempotent after reconciliation.
	rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Content-SHA256") != sha {
		t.Fatalf("repeated complete = %d %v", rec.Code, rec.Header())
	}
	if ops := uploadCompletionOps(t, st2, cm.ID); ops != 2 {
		t.Fatalf("commit ops after repeated complete = %d, want 2", ops)
	}
	// Finish records the operation id on the immutable revision too.
	if _, err := st2.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatalf("finish commit: %v", err)
	}
	if _, found, err := st2.CommitOperationByID(cm.ID, created.CompletionOpID); err != nil || !found {
		t.Fatalf("operation id survived commit finish found=%t err=%v", found, err)
	}
	if got := st2.HeadCommit(cm.Repo, cm.Branch); got != cm.ID {
		t.Fatalf("branch head after finish = %q, want %q", got, cm.ID)
	}
	if rec := uploadCompletionReq(h2, "DELETE", "/api/v1/uploads/"+id, nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("delete completed session = %d %s", rec.Code, rec.Body.String())
	}
	if files := stagingFiles(t, d2); len(files) != 0 {
		t.Fatalf("staging files left after fixture cleanup: %v", files)
	}
}

func TestFourthAuditC6UploadCompletionReconciliationOutcomes(t *testing.T) {
	payload := []byte("reconciliation-payload")

	t.Run("never-applied", func(t *testing.T) {
		state := t.TempDir()
		_, h, st := uploadCompletionDaemon(t, state)
		cm := uploadTestCommit(t, st)
		id := "recon-never"
		uploadCompletionCreate(t, h, cm.ID, id, "never.bin", payload, false)
		view := uploadCompletionStatus(t, h, id)
		if view.Complete || view.CompletionState != uploadCompletionNeverApplied {
			t.Fatalf("never-applied view = %+v", view)
		}
		uploadCompletionChunk(t, h, id, payload)
		rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("complete never-applied = %d %s", rec.Code, rec.Body.String())
		}
		view = uploadCompletionStatus(t, h, id)
		if !view.Complete || view.CompletionState != uploadCompletionApplied {
			t.Fatalf("applied view = %+v", view)
		}
		if ops := uploadCompletionOps(t, st, cm.ID); ops != 1 {
			t.Fatalf("ops = %d, want 1", ops)
		}
	})

	t.Run("prepared", func(t *testing.T) {
		state := t.TempDir()
		_, h, st := uploadCompletionDaemon(t, state)
		cm := uploadTestCommit(t, st)
		id := "recon-prepared"
		created := uploadCompletionCreate(t, h, cm.ID, id, "prepared.bin", payload, false)
		uploadCompletionChunk(t, h, id, payload)
		uploadCompleteFault = func(step string) error {
			if step == uploadCompleteFaultPrepared {
				return errors.New("injected stop after prepare")
			}
			return nil
		}
		rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		uploadCompleteFault = nil
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("prepared complete = %d %s", rec.Code, rec.Body.String())
		}
		if ops, found, err := st.CommitOperationByID(cm.ID, created.CompletionOpID); err != nil || found {
			t.Fatalf("prepared state unexpectedly applied: %+v found=%t err=%v", ops, found, err)
		}
		// Restart sees prepared with the staged part still available.
		_, h2, st2 := uploadCompletionDaemon(t, state)
		view := uploadCompletionStatus(t, h2, id)
		if view.Complete || view.CompletionState != uploadCompletionPrepared {
			t.Fatalf("prepared view = %+v", view)
		}
		rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-SHA256") != uploadCompletionSHA(payload) {
			t.Fatalf("complete from prepared = %d %v %s", rec.Code, rec.Header(), rec.Body.String())
		}
		if ops := uploadCompletionOps(t, st2, cm.ID); ops != 1 {
			t.Fatalf("ops after prepared recovery = %d, want 1", ops)
		}
		if got, err := st2.GetFile(cm.ID, "prepared.bin"); err != nil || string(got) != string(payload) {
			t.Fatalf("prepared content = %q (%v)", got, err)
		}
	})

	t.Run("applied-unacknowledged", func(t *testing.T) {
		state := t.TempDir()
		_, h, st := uploadCompletionDaemon(t, state)
		cm := uploadTestCommit(t, st)
		id := "recon-unacked"
		created := uploadCompletionCreate(t, h, cm.ID, id, "unacked.bin", payload, false)
		uploadCompletionChunk(t, h, id, payload)
		uploadCompleteFault = func(step string) error {
			if step == uploadCompleteFaultComplete {
				return errors.New("injected stop before ack")
			}
			return nil
		}
		rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		uploadCompleteFault = nil
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("unacked complete = %d %s", rec.Code, rec.Body.String())
		}
		if _, found, err := st.CommitOperationByID(cm.ID, created.CompletionOpID); err != nil || !found {
			t.Fatalf("commit op missing in unacked state found=%t err=%v", found, err)
		}
		if meta := uploadCompletionMeta(t, &daemon{store: st}, id); meta.Complete || !meta.CompletionPrepared {
			t.Fatalf("unacked crash metadata = complete=%t prepared=%t", meta.Complete, meta.CompletionPrepared)
		}

		// Direct restart reconciliation classifies unacknowledged, then
		// acknowledges the applied operation into the session metadata.
		d2, h2, st2 := uploadCompletionDaemon(t, state)
		dir, err := d2.uploadDir()
		if err != nil {
			t.Fatalf("upload dir: %v", err)
		}
		sess := d2.uploadManager().handle(id, dir)
		sess.mu.Lock()
		if !sess.loadLocked() {
			sess.mu.Unlock()
			t.Fatal("restart could not load session")
		}
		stateName, err := d2.reconcileUploadCompletionLocked(sess)
		if err != nil {
			sess.mu.Unlock()
			t.Fatalf("reconcile unacked: %v", err)
		}
		complete := sess.meta.Complete
		sha := sess.meta.SHA256
		sess.mu.Unlock()
		if stateName != uploadCompletionUnacknowledged || !complete || sha != uploadCompletionSHA(payload) {
			t.Fatalf("reconcile classification=%q complete=%t sha=%q", stateName, complete, sha)
		}
		view := uploadCompletionStatus(t, h2, id)
		if !view.Complete || view.CompletionState != uploadCompletionApplied {
			t.Fatalf("reconciled view = %+v", view)
		}
		rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-SHA256") != uploadCompletionSHA(payload) {
			t.Fatalf("complete after unacked reconciliation = %d %v", rec.Code, rec.Header())
		}
		if ops := uploadCompletionOps(t, st2, cm.ID); ops != 1 {
			t.Fatalf("ops after unacked recovery = %d, want 1", ops)
		}
	})

	t.Run("inspect-reconciles-applied", func(t *testing.T) {
		state := t.TempDir()
		_, h, st := uploadCompletionDaemon(t, state)
		cm := uploadTestCommit(t, st)
		id := "recon-inspect"
		created := uploadCompletionCreate(t, h, cm.ID, id, "inspect.bin", payload, false)
		uploadCompletionChunk(t, h, id, payload)
		uploadCompleteFault = func(step string) error {
			if step == uploadCompleteFaultComplete {
				return errors.New("injected stop before ack")
			}
			return nil
		}
		rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		uploadCompleteFault = nil
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("faulted complete = %d", rec.Code)
		}
		// A restarted GET is enough to reconcile applied -> acknowledged.
		_, h2, st2 := uploadCompletionDaemon(t, state)
		view := uploadCompletionStatus(t, h2, id)
		if !view.Complete || view.CompletionState != uploadCompletionApplied || view.CompletionOpID != created.CompletionOpID {
			t.Fatalf("inspect-reconciled view = %+v", view)
		}
		if ops := uploadCompletionOps(t, st2, cm.ID); ops != 1 {
			t.Fatalf("ops after inspect reconcile = %d, want 1", ops)
		}
	})
}

func TestFourthAuditC6UploadCompletionCrashWindowsAndCommitFinish(t *testing.T) {
	payload := []byte("crash-window-payload")

	cases := []struct {
		name      string
		install   func(t *testing.T, st *store.Store) func()
		wantState string
		partGone  bool
		opsAfter  int
	}{
		{
			name: "verify",
			install: func(t *testing.T, st *store.Store) func() {
				uploadCompleteFault = func(step string) error {
					if step == uploadCompleteFaultVerify {
						return errors.New("injected verify failure")
					}
					return nil
				}
				return func() { uploadCompleteFault = nil }
			},
			wantState: uploadCompletionNeverApplied,
			partGone:  false,
			opsAfter:  0,
		},
		{
			name: "move",
			install: func(t *testing.T, st *store.Store) func() {
				st.SetStagedCommitFault(func(step string) error {
					if step == store.StagedCommitFaultBeforeSave {
						return errors.New("injected move failure")
					}
					return nil
				})
				return func() { st.SetStagedCommitFault(nil) }
			},
			wantState: uploadCompletionPrepared,
			partGone:  true,
			opsAfter:  0,
		},
		{
			name: "commit",
			install: func(t *testing.T, st *store.Store) func() {
				st.SetStagedCommitFault(func(step string) error {
					if step == store.StagedCommitFaultAfterSave {
						return errors.New("injected commit ack failure")
					}
					return nil
				})
				return func() { st.SetStagedCommitFault(nil) }
			},
			wantState: uploadCompletionPrepared,
			partGone:  true,
			opsAfter:  1,
		},
		{
			name: "complete",
			install: func(t *testing.T, st *store.Store) func() {
				uploadCompleteFault = func(step string) error {
					if step == uploadCompleteFaultComplete {
						return errors.New("injected complete metadata failure")
					}
					return nil
				}
				return func() { uploadCompleteFault = nil }
			},
			wantState: uploadCompletionPrepared,
			partGone:  true,
			opsAfter:  1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			_, h, st := uploadCompletionDaemon(t, state)
			cm := uploadTestCommit(t, st)
			id := "crash-" + tc.name
			uploadCompletionCreate(t, h, cm.ID, id, tc.name+".bin", payload, false)
			uploadCompletionChunk(t, h, id, payload)
			cleanup := tc.install(t, st)
			rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
			cleanup()
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("faulted complete = %d %s", rec.Code, rec.Body.String())
			}
			meta := uploadCompletionMeta(t, &daemon{store: st}, id)
			if meta.Complete {
				t.Fatalf("session marked complete despite crash: %+v", meta)
			}
			if tc.partGone {
				if _, err := os.Stat(filepath.Join(st.StagingDir(), id+".part")); !os.IsNotExist(err) {
					t.Fatalf("staged part after crash stat err=%v, want missing", err)
				}
			} else {
				if _, err := os.Stat(filepath.Join(st.StagingDir(), id+".part")); err != nil {
					t.Fatalf("staged part after verify crash: %v", err)
				}
			}
			if got := uploadCompletionOps(t, st, cm.ID); got != tc.opsAfter {
				t.Fatalf("commit ops after crash = %d, want %d", got, tc.opsAfter)
			}

			// Restart: inspect reports the durable state, and retrying complete
			// converges to one operation with exact bytes.
			_, h2, st2 := uploadCompletionDaemon(t, state)
			view := uploadCompletionStatus(t, h2, id)
			switch {
			case tc.wantState == uploadCompletionNeverApplied:
				if view.Complete || view.CompletionState != uploadCompletionNeverApplied {
					t.Fatalf("restart view = %+v, want never-applied", view)
				}
			case tc.opsAfter == 0:
				if view.Complete || view.CompletionState != uploadCompletionPrepared {
					t.Fatalf("restart view = %+v, want prepared", view)
				}
			default:
				if !view.Complete || view.CompletionState != uploadCompletionApplied {
					t.Fatalf("restart view = %+v, want applied reconciliation", view)
				}
			}
			rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
			if rec.Code != http.StatusOK || rec.Header().Get("X-Content-SHA256") != uploadCompletionSHA(payload) {
				t.Fatalf("retry complete = %d %v %s", rec.Code, rec.Header(), rec.Body.String())
			}
			if ops := uploadCompletionOps(t, st2, cm.ID); ops != 1 {
				t.Fatalf("commit ops after recovery = %d, want 1", ops)
			}
			got, err := st2.GetFile(cm.ID, tc.name+".bin")
			if err != nil || string(got) != string(payload) {
				t.Fatalf("recovered content = %q (%v)", got, err)
			}
		})
	}

	t.Run("commit-finish", func(t *testing.T) {
		state := t.TempDir()
		_, h, st := uploadCompletionDaemon(t, state)
		cm := uploadTestCommit(t, st)
		id := "crash-finish"
		created := uploadCompletionCreate(t, h, cm.ID, id, "finish.bin", payload, false)
		uploadCompletionChunk(t, h, id, payload)
		uploadCompleteFault = func(step string) error {
			if step == uploadCompleteFaultComplete {
				return errors.New("injected stop before ack")
			}
			return nil
		}
		rec := uploadCompletionReq(h, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		uploadCompleteFault = nil
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("faulted complete = %d", rec.Code)
		}
		// Commit finish happens while the upload session still carries the
		// unacknowledged completion; the operation id must survive finish.
		if _, err := st.FinishCommit(cm.ID, "finished after upload", false); err != nil {
			t.Fatalf("finish commit: %v", err)
		}
		if _, found, err := st.CommitOperationByID(cm.ID, created.CompletionOpID); err != nil || !found {
			t.Fatalf("upload op after finish found=%t err=%v", found, err)
		}
		_, h2, st2 := uploadCompletionDaemon(t, state)
		view := uploadCompletionStatus(t, h2, id)
		if !view.Complete || view.CompletionState != uploadCompletionApplied {
			t.Fatalf("view after finish reconciliation = %+v", view)
		}
		rec = uploadCompletionReq(h2, "POST", "/api/v1/uploads/"+id+"/complete", nil, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("X-Content-SHA256") != uploadCompletionSHA(payload) {
			t.Fatalf("idempotent complete after finish = %d %v", rec.Code, rec.Header())
		}
		if ops := uploadCompletionOps(t, st2, cm.ID); ops != 1 {
			t.Fatalf("ops after finish recovery = %d, want 1", ops)
		}
		if got := st2.HeadCommit(cm.Repo, cm.Branch); got != cm.ID {
			t.Fatalf("head = %q, want %q", got, cm.ID)
		}
		if got, err := st2.GetFile(cm.ID, "finish.bin"); err != nil || string(got) != string(payload) {
			t.Fatalf("finished content = %q (%v)", got, err)
		}
	})
}
