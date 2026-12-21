package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Recover reconciles durable connector journals left by a previous daemon
// process (or an earlier failed attempt):
//
//   - a pending finished commit recorded by a source adapter (S3, GCS, Azure
//     Blob, PostgreSQL, Parquet/Arrow dataset, Hugging Face, HTTP API, Kafka)
//     is applied to the connector checkpoint and its run is marked succeeded,
//     exactly once;
//   - a pending result whose commit did not finish or whose target branch no
//     longer points at it is discarded and the run settles failed without
//     advancing the checkpoint;
//   - an active run with no live owner (lease/run left by a dead process) is
//     settled failed as interrupted so the connector is not stuck busy.
//
// It is idempotent and safe to call at startup and before status/admission.
func (s *Service) Recover() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.store.Base())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	for _, name := range names {
		if s.activeRunID[name] != "" {
			continue
		}
		rec, err := s.store.loadRecord(name)
		if err != nil {
			continue
		}
		pending, _ := s.store.listPendingSyncResults(name)
		for _, j := range pending {
			s.reconcilePendingLocked(rec, j)
		}
		if rec, err = s.store.loadRecord(name); err != nil {
			continue
		}
		active, err := s.store.activeRun(name)
		if err != nil {
			continue
		}
		if active != nil && s.activeRunID[name] == "" {
			s.interruptStaleRunLocked(rec, active)
		} else if active == nil {
			s.store.clearLease(name, "")
		}
	}
	return nil
}

func (s *Service) pendingManifestValid(connector string, j pendingSyncResult) bool {
	if !isSHA256Hex(j.CommittedManifestDigest) {
		return false
	}
	b, err := os.ReadFile(filepath.Join(s.store.manifestsDir(connector), j.CommittedManifestDigest+".json"))
	if err != nil {
		return false
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]) == j.CommittedManifestDigest
}

func (s *Service) reconcilePendingLocked(rec *connectorRecord, j pendingSyncResult) {
	if j.Connector != rec.Name || !validPendingRunID(j.RunID) || j.TargetCommit == "" {
		_ = clearPendingSyncResult(s.store, rec.Name, j.RunID)
		return
	}
	run, runErr := s.store.loadRun(rec.Name, j.RunID)
	if runErr != nil {
		_ = clearPendingSyncResult(s.store, rec.Name, j.RunID)
		return
	}

	published := false
	commitFinished := false
	if s.repo != nil {
		if cm, err := s.repo.LoadCommitByID(j.TargetCommit); err == nil && cm.Finished && cm.Started {
			commitFinished = true
			head, herr := s.repo.BranchHead(cm.Repo, cm.Branch)
			if errors.Is(herr, repostore.ErrNotFound) {
				head, herr = "", nil
			}
			head = strings.TrimSpace(head)
			if herr == nil && head == j.TargetCommit && s.pendingManifestValid(rec.Name, j) {
				published = true
			} else if herr == nil && head == j.BranchHeadBefore && s.pendingManifestValid(rec.Name, j) {
				// Crash between saving the finished commit record and moving
				// the branch ref: complete the move against the expected head.
				if _, rerr := s.repo.RetargetBranchExpected(cm.Repo, cm.Branch, j.TargetCommit, j.BranchHeadBefore); rerr == nil {
					published = true
				}
			}
		}
	}
	if published {
		now := s.stamp()
		headAfter := j.BranchHeadAfter
		if headAfter == "" {
			headAfter = j.TargetCommit
		}
		cp := &Checkpoint{
			SchemaVersion:           CheckpointSchemaVersion,
			Connector:               rec.Name,
			DefinitionVersion:       j.DefinitionVersion,
			SpecHash:                j.SpecHash,
			SourceIdentityHash:      j.SourceIdentityHash,
			SourceCheckpoint:        j.SourceCheckpoint,
			CommittedManifestDigest: j.CommittedManifestDigest,
			CommittedHead:           headAfter,
			LastRunID:               j.RunID,
			UpdatedAt:               now,
		}
		if err := s.store.saveCheckpoint(cp); err != nil {
			return // keep the journal for the next recovery attempt
		}
		_ = s.store.clearScanProgress(rec.Name)
		if runErr == nil {
			run.Counts = j.Counts
			run.TargetCommit = j.TargetCommit
			run.BranchHeadBefore = j.BranchHeadBefore
			run.BranchHeadAfter = headAfter
			run.State = "succeeded"
			run.Error = nil
			if run.FinishedAt == "" {
				run.FinishedAt = now
			}
			run.UpdatedAt = now
			if err := s.store.saveRun(run); err == nil {
				if fresh, derr := s.store.loadRecord(rec.Name); derr == nil {
					fresh.LastSuccessRunID = run.RunID
					fresh.LastSuccessAt = run.FinishedAt
					fresh.LastError = nil
					fresh.ConsecutiveFailures = 0
					fresh.UpdatedAt = run.FinishedAt
					if fresh.Definition.Schedule != nil && fresh.NextRunAt == "" {
						fresh.NextRunAt = s.nextRunAtLocked(fresh.Definition, run.FinishedAt)
					}
					if fresh.AutoPaused {
						fresh.AutoPaused = false
						fresh.Paused = false
						fresh.Enabled = true
					}
					if fresh.BlockedReason != nil && fresh.BlockedReason.Code == "consecutive_failures" {
						fresh.BlockedReason = nil
					}
					_ = s.store.saveRecord(fresh)
				}
			}
		}
		_ = clearPendingSyncResult(s.store, rec.Name, j.RunID)
		return
	}

	// No published commit to adopt: discard the hand-off. The staged blobs
	// are unreferenced scratch; the committed checkpoint is unchanged.
	_ = clearPendingSyncResult(s.store, rec.Name, j.RunID)
	_ = s.store.clearScanProgress(rec.Name)
	if runErr != nil || terminalRunState(run.State) {
		return
	}
	code := "interrupted"
	msg := "connector sync interrupted before publication"
	if commitFinished {
		code = "target_head_changed"
		msg = "connector commit finished but the target branch head changed before checkpointing"
	}
	now := s.stamp()
	run.State = "failed"
	run.Error = &client.ConnectorRunError{Code: code, Message: msg, Retryable: code == "interrupted"}
	run.UpdatedAt = now
	run.FinishedAt = now
	if err := s.store.saveRun(run); err != nil {
		return
	}
	if fresh, err := s.store.loadRecord(rec.Name); err == nil {
		fresh.LastFailureRunID = run.RunID
		fresh.LastFailureAt = now
		fresh.LastError = &client.ConnectorReason{Code: code, Message: msg}
		fresh.UpdatedAt = now
		_ = s.store.saveRecord(fresh)
	}
}

func (s *Service) interruptStaleRunLocked(rec *connectorRecord, run *client.ConnectorRun) {
	now := s.stamp()
	run.State = "failed"
	run.Error = &client.ConnectorRunError{
		Code:      "interrupted",
		Message:   "connector sync interrupted by daemon restart; checkpoint unchanged",
		Retryable: true,
	}
	run.UpdatedAt = now
	run.FinishedAt = now
	_ = s.store.saveRun(run)
	s.store.clearLease(rec.Name, run.RunID)
	rec.LastFailureRunID = run.RunID
	rec.LastFailureAt = now
	rec.LastError = &client.ConnectorReason{Code: "interrupted", Message: "connector sync interrupted by daemon restart; checkpoint unchanged"}
	rec.UpdatedAt = now
	_ = s.store.saveRecord(rec)
}
