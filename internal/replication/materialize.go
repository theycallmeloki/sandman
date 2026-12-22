package replication

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"sandman/client"
	"sandman/internal/store"
)

// ViewPartWire is the persisted ordered part form in a materialization
// journal (resume after a crash between local commit finish and sidecar).
type ViewPartWire struct {
	SHA       string `json:"sha"`
	Size      uint64 `json:"size"`
	Overwrite bool   `json:"overwrite,omitempty"`
}

// materializePlan stores everything needed to idempotently resume an
// explicit materialization after a crash.
type materializePlan struct {
	TargetRepo   string                            `json:"targetRepo"`
	TargetBranch string                            `json:"targetBranch"`
	Description  string                            `json:"description"`
	Empty        bool                              `json:"empty,omitempty"`
	ParentID     string                            `json:"parentId,omitempty"`
	Parts        map[string][]ViewPartWire         `json:"parts"`
	Source       client.ReplicationImportSource    `json:"source"`
	Evidence     client.ReplicationEvidenceState   `json:"evidenceState"`
	Validation   client.ReplicationValidationState `json:"validation"`
}

func viewEntriesFromPlan(parts map[string][]ViewPartWire) (map[string]store.ViewEntry, error) {
	out := make(map[string]store.ViewEntry, len(parts))
	for p, wp := range parts {
		if !validPathName(p) {
			return nil, &Error{Code: CodePathInvalid, Message: fmt.Sprintf("invalid materialization path %q", p)}
		}
		if len(wp) == 0 {
			return nil, &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("materialization path %q has no parts", p)}
		}
		sp := make([]store.ViewPart, 0, len(wp))
		for _, part := range wp {
			if !validSHA256(part.SHA) {
				return nil, &Error{Code: CodeManifestInvalid, Message: "materialization part has invalid digest"}
			}
			sp = append(sp, store.ViewPart{SHA: part.SHA, Size: part.Size, Overwrite: part.Overwrite})
		}
		out[p] = store.NewViewEntry(sp)
	}
	return out, nil
}

// Materialize explicitly materializes a verified origin-qualified replica
// revision into a local repository/branch as a new local commit with an
// immutable replication provenance sidecar. It is never automatic from sync
// and never claims source assessments are local production eligibility.
func (s *Service) Materialize(req client.ReplicationMaterializeRequest) (client.ReplicationImport, error) {
	if s.admissionCheck != nil {
		if err := s.admissionCheck(); err != nil {
			var re *Error
			if errors.As(err, &re) {
				return client.ReplicationImport{}, re
			}
			return client.ReplicationImport{}, &Error{Code: CodeDiskPressure, Message: "replication admission is paused", Status: http.StatusServiceUnavailable}
		}
	}
	if req.SchemaVersion != 0 && req.SchemaVersion != client.ReplicationSchemaVersion {
		return client.ReplicationImport{}, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("unsupported materialize schemaVersion %d", req.SchemaVersion)}
	}
	req.LinkID = strings.TrimSpace(req.LinkID)
	req.SourceRepo = strings.TrimSpace(req.SourceRepo)
	req.Commit = strings.TrimSpace(req.Commit)
	req.TargetRepo = strings.TrimSpace(req.TargetRepo)
	req.TargetBranch = strings.TrimSpace(req.TargetBranch)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.TargetBranch == "" {
		req.TargetBranch = store.DefaultBranch
	}
	if !validLinkID(req.LinkID) || !validRepoName(req.SourceRepo) || !validCommitID(req.Commit) {
		return client.ReplicationImport{}, errInvalid("materialize requires valid linkId, sourceRepo, and 16-hex commit")
	}
	if !validRepoName(req.TargetRepo) {
		return client.ReplicationImport{}, errInvalid("invalid targetRepo")
	}
	if !validRefName(req.TargetBranch) {
		return client.ReplicationImport{}, errInvalid("invalid targetBranch")
	}
	if req.IdempotencyKey == "" || len(req.IdempotencyKey) > 256 || strings.ContainsAny(req.IdempotencyKey, "\x00\r\n") {
		return client.ReplicationImport{}, errInvalid("idempotencyKey is required and bounded to 256 bytes")
	}
	if req.ExpectedTargetHead != "" && !validCommitID(req.ExpectedTargetHead) {
		return client.ReplicationImport{}, errInvalid("expectedTargetHead must be a 16-hex commit id")
	}
	if req.OriginInstallationID != "" && !validInstallationID(req.OriginInstallationID) {
		return client.ReplicationImport{}, errInvalid("invalid originInstallationId")
	}
	unlock := s.lockLink(req.LinkID)
	defer unlock()

	reqHash, err := CanonicalDigest(struct {
		LinkID       string `json:"linkId"`
		SourceRepo   string `json:"sourceRepo"`
		Commit       string `json:"commit"`
		TargetRepo   string `json:"targetRepo"`
		TargetBranch string `json:"targetBranch"`
		ExpectedHead string `json:"expectedTargetHead,omitempty"`
		Origin       string `json:"originInstallationId,omitempty"`
	}{req.LinkID, req.SourceRepo, req.Commit, req.TargetRepo, req.TargetBranch, req.ExpectedTargetHead, req.OriginInstallationID})
	if err != nil {
		return client.ReplicationImport{}, err
	}
	importID := "imp-" + SHA256Hex([]byte("sandman-replication-materialize\x00" + req.LinkID + "\x00" + req.IdempotencyKey))[:32]

	s.mu.Lock()
	imp, replayed, err := s.materializeLocked(req, reqHash, importID)
	s.mu.Unlock()
	if err != nil {
		return client.ReplicationImport{}, err
	}
	if replayed {
		imp.Replayed = true
	}
	s.emit("replication.materialized", map[string]any{
		"importId": imp.ImportID, "localRepo": imp.LocalRepo, "localBranch": imp.LocalBranch,
		"localCommit": imp.LocalCommit, "originInstallationId": imp.Source.OriginInstallationID,
		"repo": imp.Source.Repo, "commit": imp.Source.Commit, "replayed": replayed,
	})
	return imp, nil
}

func (s *Service) materializeLocked(req client.ReplicationMaterializeRequest, reqHash, importID string) (client.ReplicationImport, bool, error) {
	if existing, ok, err := s.loadImportLocked(importID); err != nil {
		return client.ReplicationImport{}, false, err
	} else if ok {
		if existing.RequestHash != "" && existing.RequestHash != reqHash {
			return client.ReplicationImport{}, false, &Error{Code: CodeIdempotencyConflict, Message: "idempotency key reused with a different materialization request", Status: http.StatusConflict}
		}
		return existing, true, nil
	}
	link, err := s.loadLinkLocked(req.LinkID)
	if err != nil {
		return client.ReplicationImport{}, false, err
	}
	var mapping *client.ReplicationRepoMapping
	for i := range link.Repos {
		if link.Repos[i].SourceRepo == req.SourceRepo {
			mapping = &link.Repos[i]
			break
		}
	}
	if mapping == nil {
		return client.ReplicationImport{}, false, errNotFound("link %s does not map source repo %s", req.LinkID, req.SourceRepo)
	}
	origin := link.PeerInstallationID
	if req.OriginInstallationID != "" && req.OriginInstallationID != origin {
		return client.ReplicationImport{}, false, &Error{Code: CodeKeyMismatch, Message: "materialize origin does not match link peer installation"}
	}

	// Resume an in-flight journal for this idempotency key.
	j, hasJournal, jerr := s.loadJournalLocked(importID)
	if jerr != nil {
		return client.ReplicationImport{}, false, jerr
	}
	if hasJournal {
		if j.RequestHash != "" && j.RequestHash != reqHash {
			return client.ReplicationImport{}, false, &Error{Code: CodeIdempotencyConflict, Message: "idempotency key reused with a different materialization request", Status: http.StatusConflict}
		}
		if j.Kind == "materialize" && j.LocalCommit != "" && j.Import != nil && j.Plan != nil {
			commit, lerr := s.store.LoadCommitByID(j.LocalCommit)
			if lerr != nil || commit == nil {
				return client.ReplicationImport{}, false, &Error{Code: CodeMaterializationConflict, Message: "materialization journal references a missing local commit", Status: http.StatusConflict}
			}
			if !commit.Finished {
				entries, everr := viewEntriesFromPlan(j.Plan.Parts)
				if everr != nil {
					return client.ReplicationImport{}, false, everr
				}
				if err := s.store.PublishView(j.LocalCommit, entries); err != nil {
					s.failMaterializeJournalUnlocked(j, err)
					return client.ReplicationImport{}, false, err
				}
				if _, ferr := s.store.FinishCommitWithProvenance(j.LocalCommit, j.Plan.Description, j.Plan.Empty, nil); ferr != nil {
					s.failMaterializeJournalUnlocked(j, ferr)
					return client.ReplicationImport{}, false, ferr
				}
			}
			imp := *j.Import
			if imp.LocalCommit == "" {
				imp.LocalCommit = j.LocalCommit
			}
			if _, serr := os.Stat(s.importPath(imp.ImportID)); os.IsNotExist(serr) {
				if err := writeJSONAtomic(s.importPath(imp.ImportID), imp); err != nil {
					return client.ReplicationImport{}, false, err
				}
			}
			j.State = "completed"
			j.ErrorCode = ""
			j.Error = ""
			_ = s.saveJournalLocked(j)
			return imp, true, nil
		}
	}

	// Require a verified, complete replica revision (replicated evidence is
	// origin-bound; tombstoned revisions are not materializable).
	rev, ok, rerr := s.loadRevisionLocked(origin, req.SourceRepo, req.Commit)
	if rerr != nil {
		return client.ReplicationImport{}, false, rerr
	}
	if !ok {
		return client.ReplicationImport{}, false, errNotFound("replica revision %s/%s@%s not found", origin, req.SourceRepo, req.Commit)
	}
	if tomb, _ := s.tombstoneTargetsCommitLocked(origin, req.SourceRepo, req.Commit); tomb {
		return client.ReplicationImport{}, false, &Error{Code: CodeTombstoneConflict, Message: "replica revision is tombstoned by the origin", Status: http.StatusConflict}
	}
	revs, err := s.listRevisionsLocked(origin, req.SourceRepo)
	if err != nil {
		return client.ReplicationImport{}, false, err
	}
	records := map[string]*client.ReplicationCommitRecord{}
	for _, rv := range revs {
		cp := rv.Record
		records[rv.Commit] = &cp
	}
	if _, present := records[req.Commit]; !present {
		cp := rev.Record
		records[req.Commit] = &cp
	}
	parts, gaps, complete := ResolveViewParts(records, req.Commit)
	if complete {
		for _, p := range rev.Record.Provenance {
			if _, ok := records[p]; !ok {
				complete = false
				gaps = append(gaps, client.ReplicationGap{Code: "missing_provenance", Subject: p, Message: "provenance commit is not present"})
			}
		}
	}
	if rev.Status != "verified" || !rev.Complete || !complete {
		msg := "replica revision is not verified/complete"
		if len(rev.Gaps) > 0 {
			msg += ": " + rev.Gaps[0].Code
		}
		return client.ReplicationImport{}, false, &Error{Code: CodeEvidenceIncomplete, Message: msg, Status: http.StatusConflict}
	}
	planParts := make(map[string][]ViewPartWire, len(parts))
	for path, pp := range parts {
		wire := make([]ViewPartWire, 0, len(pp))
		for _, p := range pp {
			wire = append(wire, ViewPartWire{SHA: p.SHA, Size: p.Size, Overwrite: p.Overwrite})
		}
		planParts[path] = wire
	}
	entries, err := viewEntriesFromPlan(planParts)
	if err != nil {
		return client.ReplicationImport{}, false, err
	}

	// Local target branch CAS/precondition.
	currentHead, herr := s.store.BranchHead(req.TargetRepo, req.TargetBranch)
	if herr != nil {
		if errors.Is(herr, store.ErrNotFound) {
			currentHead = ""
		} else {
			return client.ReplicationImport{}, false, herr
		}
	}
	if req.ExpectedTargetHead != "" && req.ExpectedTargetHead != currentHead {
		return client.ReplicationImport{}, false, &Error{Code: CodeMaterializationConflict, Message: fmt.Sprintf("target head is %s, expected %s", currentHead, req.ExpectedTargetHead), Status: http.StatusConflict}
	}

	now := s.stamp()
	description := fmt.Sprintf("replication materialize %s/%s@%s", origin, req.SourceRepo, req.Commit)
	src := client.ReplicationImportSource{
		OriginInstallationID: origin,
		Repo:                 req.SourceRepo,
		Commit:               req.Commit,
		RecordDigest:         rev.RecordDigest,
		ViewDigest:           rev.ViewDigest,
	}
	evidenceState := client.ReplicationEvidenceState{
		Complete:                rev.Complete && len(rev.Gaps) == 0,
		Gaps:                    append([]client.ReplicationGap(nil), rev.Gaps...),
		AcceptSourceAssessments: link.Policy.AcceptSourceAssessments,
	}
	validation := client.ReplicationValidationState{
		Policy:             "require",
		Outcome:            "pending-local-evaluation",
		ProductionEligible: false,
	}
	imp := client.ReplicationImport{
		SchemaVersion: client.ReplicationSchemaVersion,
		ImportID:      importID,
		LocalRepo:     req.TargetRepo,
		LocalBranch:   req.TargetBranch,
		Source:        src,
		EvidenceState: evidenceState,
		Validation:    validation,
		RequestHash:   reqHash,
		CreatedAt:     now,
	}
	plan := &materializePlan{
		TargetRepo:   req.TargetRepo,
		TargetBranch: req.TargetBranch,
		Description:  description,
		Empty:        rev.Record.Empty,
		ParentID:     currentHead,
		Parts:        planParts,
		Source:       src,
		Evidence:     evidenceState,
		Validation:   validation,
	}
	j = journalRecord{
		SchemaVersion:        client.ReplicationSchemaVersion,
		OpID:                 importID,
		Kind:                 "materialize",
		LinkID:               req.LinkID,
		SourceRepo:           req.SourceRepo,
		Replica:              mapping.Replica,
		OriginInstallationID: origin,
		State:                "prepared",
		Import:               &imp,
		RequestHash:          reqHash,
		Plan:                 plan,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	// Durable intent before any local mutation.
	if err := s.saveJournalLocked(j); err != nil {
		return client.ReplicationImport{}, false, err
	}
	cm, err := s.store.StartCommit(req.TargetRepo, req.TargetBranch, description)
	if err != nil {
		s.failMaterializeJournalUnlocked(j, err)
		return client.ReplicationImport{}, false, err
	}
	j.LocalCommit = cm.ID
	plan.ParentID = cm.ParentID
	imp.LocalCommit = cm.ID
	if err := s.saveJournalLocked(j); err != nil {
		return client.ReplicationImport{}, false, err
	}
	if ferr := s.callFault("materialize:after-journal"); ferr != nil {
		s.failMaterializeJournalUnlocked(j, ferr)
		return client.ReplicationImport{}, false, ferr
	}
	if err := s.store.PublishView(cm.ID, entries); err != nil {
		s.failMaterializeJournalUnlocked(j, err)
		return client.ReplicationImport{}, false, err
	}
	if _, ferr := s.store.FinishCommitWithProvenance(cm.ID, description, plan.Empty, nil); ferr != nil {
		s.failMaterializeJournalUnlocked(j, ferr)
		return client.ReplicationImport{}, false, ferr
	}
	if ferr := s.callFault("materialize:after-local-commit"); ferr != nil {
		// The local commit is finished; the journal retains the import
		// draft so restart reconciliation writes the sidecar exactly once.
		j.ErrorCode = errorCode(ferr)
		j.Error = boundedMessage(ferr.Error(), 256)
		_ = s.saveJournalLocked(j)
		return client.ReplicationImport{}, false, ferr
	}
	if err := writeJSONAtomic(s.importPath(imp.ImportID), imp); err != nil {
		return client.ReplicationImport{}, false, err
	}
	j.State = "completed"
	j.ErrorCode = ""
	j.Error = ""
	if err := s.saveJournalLocked(j); err != nil {
		return client.ReplicationImport{}, false, err
	}
	if ferr := s.callFault("materialize:after-import"); ferr != nil {
		return client.ReplicationImport{}, false, ferr
	}
	return imp, false, nil
}

func (s *Service) failMaterializeJournalUnlocked(j journalRecord, err error) {
	j.State = "failed"
	j.ErrorCode = errorCode(err)
	j.Error = boundedMessage(err.Error(), 256)
	_ = s.saveJournalLocked(j)
}

// ResetReplicaRef explicitly CAS-resets a destination replica ref
// observation. A mismatched expected head marks the ref diverged and refuses;
// no force/merge path exists.
func (s *Service) ResetReplicaRef(linkID string, req client.ReplicationRefResetRequest) (client.ReplicationRefState, error) {
	req.SourceRepo = strings.TrimSpace(req.SourceRepo)
	req.Ref = strings.TrimSpace(req.Ref)
	if !validLinkID(linkID) || !validRepoName(req.SourceRepo) || !validRefName(req.Ref) {
		return client.ReplicationRefState{}, errInvalid("invalid replica ref reset request")
	}
	if req.Head != "" && !validCommitID(req.Head) {
		return client.ReplicationRefState{}, errInvalid("reset head must be empty or a 16-hex commit id")
	}
	if req.ExpectedHead != "" && !validCommitID(req.ExpectedHead) {
		return client.ReplicationRefState{}, errInvalid("expectedHead must be a 16-hex commit id")
	}
	unlock := s.lockLink(linkID)
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	link, err := s.loadLinkLocked(linkID)
	if err != nil {
		return client.ReplicationRefState{}, err
	}
	var mapping *client.ReplicationRepoMapping
	for i := range link.Repos {
		if link.Repos[i].SourceRepo == req.SourceRepo {
			mapping = &link.Repos[i]
			break
		}
	}
	if mapping == nil {
		return client.ReplicationRefState{}, errNotFound("link %s does not map source repo %s", linkID, req.SourceRepo)
	}
	origin := link.PeerInstallationID
	existing, has, err := s.loadRefLocked(origin, req.SourceRepo, req.Ref)
	if err != nil {
		return client.ReplicationRefState{}, err
	}
	currentHead := ""
	if has {
		currentHead = existing.Head
	}
	if req.ExpectedHead != currentHead {
		if has {
			existing.Status = "diverged"
			existing.Detail = "explicit replica ref reset expected head mismatch"
			existing.UpdatedAt = s.stamp()
			_ = writeJSONAtomic(s.refPath(origin, req.SourceRepo, req.Ref), existing)
		}
		return client.ReplicationRefState{}, &Error{Code: CodeDiverged, Message: fmt.Sprintf("replica ref %s expected head %s, current head %s", req.Ref, req.ExpectedHead, currentHead), Status: http.StatusConflict}
	}
	if req.Head != "" {
		rev, ok, rerr := s.loadRevisionLocked(origin, req.SourceRepo, req.Head)
		if rerr != nil {
			return client.ReplicationRefState{}, rerr
		}
		if !ok {
			return client.ReplicationRefState{}, errNotFound("replica revision %s/%s@%s not found", origin, req.SourceRepo, req.Head)
		}
		if rev.Status != "verified" || !rev.Complete {
			return client.ReplicationRefState{}, &Error{Code: CodeEvidenceIncomplete, Message: "replica revision is not verified/complete", Status: http.StatusConflict}
		}
	}
	next := client.ReplicationRefState{
		SchemaVersion:        client.ReplicationSchemaVersion,
		OriginInstallationID: origin,
		Repo:                 req.SourceRepo,
		Replica:              mapping.Replica,
		Ref:                  req.Ref,
		Head:                 req.Head,
		PriorHead:            currentHead,
		Sequence:             existing.Sequence,
		ObservationID:        "reset-" + randomHex(8),
		Status:               "observed",
		Detail:               "explicit replica ref reset",
		FollowBranch:         mapping.FollowBranch,
		UpdatedAt:            s.stamp(),
	}
	if mapping.FollowBranch {
		next.Status = "current"
	}
	if has {
		next.Sequence = existing.Sequence
	}
	if err := writeJSONAtomic(s.refPath(origin, req.SourceRepo, req.Ref), next); err != nil {
		return client.ReplicationRefState{}, err
	}
	return next, nil
}
