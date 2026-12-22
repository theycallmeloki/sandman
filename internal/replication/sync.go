package replication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/assessment"
)

// SyncLink performs one destination-initiated bounded pull sync for a link
// over the supplied transport. Per-link syncs are single-flight.
func (s *Service) SyncLink(linkID string, transport SourceTransport) (client.ReplicationSyncResult, error) {
	if transport == nil {
		return client.ReplicationSyncResult{}, errInvalid("sync transport is required")
	}
	if s.admissionCheck != nil {
		if err := s.admissionCheck(); err != nil {
			var re *Error
			if errors.As(err, &re) {
				return client.ReplicationSyncResult{}, re
			}
			return client.ReplicationSyncResult{}, &Error{Code: CodeDiskPressure, Message: "replication admission is paused", Status: http.StatusServiceUnavailable}
		}
	}
	_ = s.Reconcile()
	unlock := s.lockLink(linkID)
	defer unlock()
	link, err := s.GetLink(linkID)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	if !link.Enabled {
		return client.ReplicationSyncResult{}, &Error{Code: CodeLinkDisabled, Message: fmt.Sprintf("link %s is disabled", linkID), Status: http.StatusConflict}
	}
	peer, err := s.GetPeer(link.PeerID)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	if peer.RevokedAt != "" {
		return client.ReplicationSyncResult{}, &Error{Code: CodePeerRevoked, Message: fmt.Sprintf("peer %s is revoked", peer.PeerID), Status: http.StatusForbidden}
	}
	if peer.InstallationID != link.PeerInstallationID {
		return client.ReplicationSyncResult{}, &Error{Code: CodeKeyMismatch, Message: "link peer installation does not match enrolled peer"}
	}
	timeout, _, err := normalizeTimeout(link.Limits.Timeout)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	d, _ := time.ParseDuration(timeout)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()

	// Negotiate/verify the signed source descriptor before any transfer.
	descRaw, err := transport.Descriptor(ctx)
	if err != nil {
		s.recordSyncError(link, "", err)
		s.emit("replication.sync.failed", map[string]any{"linkId": link.ID, "code": errorCode(err)})
		return client.ReplicationSyncResult{}, err
	}
	if len(descRaw) > 1<<20 {
		err := &Error{Code: CodeBoundsExceeded, Message: "descriptor exceeds bound"}
		s.recordSyncError(link, "", err)
		return client.ReplicationSyncResult{}, err
	}
	desc, derr := DecodeDescriptor(descRaw)
	if derr != nil {
		s.recordSyncError(link, "", derr)
		s.emit("replication.sync.failed", map[string]any{"linkId": link.ID, "code": errorCode(derr)})
		return client.ReplicationSyncResult{}, derr
	}
	if verr := VerifyDescriptor(peer, desc); verr != nil {
		s.recordSyncError(link, "", verr)
		s.emit("replication.sync.failed", map[string]any{"linkId": link.ID, "code": errorCode(verr)})
		return client.ReplicationSyncResult{}, verr
	}

	res := client.ReplicationSyncResult{SchemaVersion: client.ReplicationSchemaVersion, LinkID: link.ID, Repos: []client.ReplicationSyncRepoResult{}}
	var firstErr error
	for _, mapping := range link.Repos {
		rr, rerr := s.syncRepo(ctx, link, peer, mapping, transport)
		res.Repos = append(res.Repos, rr)
		if rerr != nil {
			s.recordSyncError(link, mapping.SourceRepo, rerr)
			if firstErr == nil {
				firstErr = rerr
			}
			break
		}
	}
	if firstErr != nil {
		code := errorCode(firstErr)
		s.emit("replication.sync.failed", map[string]any{"linkId": link.ID, "code": code, "repos": len(res.Repos)})
		if code == CodeDiverged || code == CodeRewindDisallowed {
			s.emit("replication.diverged", map[string]any{"linkId": link.ID, "code": code})
		}
		return res, firstErr
	}
	lastSeq := int64(0)
	commits := 0
	blobs := 0
	var bytes int64
	for _, r := range res.Repos {
		if r.Sequence > lastSeq {
			lastSeq = r.Sequence
		}
		commits += r.CommitsApplied
		blobs += r.BlobsFetched
		bytes += r.BytesFetched
	}
	s.emit("replication.sync.completed", map[string]any{
		"linkId": link.ID, "sequence": lastSeq, "commits": commits, "blobs": blobs, "bytes": bytes,
	})
	return res, nil
}

// SyncLinkFromPeer resolves the peer token secret and performs an HTTP(S)
// pull sync. Secret values are resolved at attempt time and never logged.
func (s *Service) SyncLinkFromPeer(linkID string) (client.ReplicationSyncResult, error) {
	link, err := s.GetLink(linkID)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	peer, err := s.GetPeer(link.PeerID)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	inst, err := s.EnsureInstallation()
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	token := ""
	if peer.TokenSecretRef != "" {
		if s.secrets == nil {
			return client.ReplicationSyncResult{}, &Error{Code: CodeSecretUnavailable, Message: "destination secret resolver is unavailable"}
		}
		data, serr := s.secrets(peer.TokenSecretRef)
		if serr != nil {
			return client.ReplicationSyncResult{}, &Error{Code: CodeSecretUnavailable, Message: fmt.Sprintf("secret %q is unavailable", peer.TokenSecretRef)}
		}
		token = strings.TrimSpace(data["token"])
		if token == "" && len(data) == 1 {
			for _, v := range data {
				token = strings.TrimSpace(v)
			}
		}
		if token == "" {
			return client.ReplicationSyncResult{}, &Error{Code: CodeSecretUnavailable, Message: fmt.Sprintf("secret %q does not contain a token value", peer.TokenSecretRef)}
		}
	}
	_, dur, err := normalizeTimeout(link.Limits.Timeout)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	tr, err := NewHTTPTransport(peer, token, inst.InstallationID, dur, s.httpClient)
	if err != nil {
		return client.ReplicationSyncResult{}, err
	}
	return s.SyncLink(linkID, tr)
}

func (s *Service) lockLink(id string) func() {
	v, _ := s.linkLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func errorCode(err error) string {
	var re *Error
	if errors.As(err, &re) && re.Code != "" {
		return re.Code
	}
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeSourceTimeout
	}
	return "replication_failed"
}

func (s *Service) recordSyncError(link client.ReplicationLink, sourceRepo string, err error) {
	if err == nil || link.ID == "" {
		return
	}
	code := errorCode(err)
	msg := boundedMessage(err.Error(), 256)
	if strings.TrimSpace(msg) == "" {
		msg = code
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, cerr := s.loadCursorLocked(link.ID, link.PeerInstallationID)
	if cerr != nil {
		return
	}
	if sourceRepo == "" && len(link.Repos) > 0 {
		sourceRepo = link.Repos[0].SourceRepo
	}
	cr := cur.Repos[sourceRepo]
	cr.LastAttemptAt = s.stamp()
	cr.LastErrorCode = code
	cr.LastError = msg
	cur.Repos[sourceRepo] = cr
	_ = s.saveCursorLocked(cur)
}

func (s *Service) knownCommitsForRepo(origin, repo string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	revs, err := s.listRevisionsLocked(origin, repo)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, r := range revs {
		if r.Status == "verified" && r.Complete {
			if tomb, _ := s.tombstoneTargetsCommitLocked(origin, repo, r.Commit); tomb {
				continue
			}
			out[r.Commit] = r.RecordDigest
		}
	}
	return out
}

func equalCursorRepo(a, b client.ReplicationCursorRepo) bool {
	return a.LastSequence == b.LastSequence && a.LastManifestDigest == b.LastManifestDigest
}

func (s *Service) findResumeJournalLocked(linkID, sourceRepo string, expected client.ReplicationCursorRepo) (journalRecord, bool) {
	ids, _ := listJSONFiles(s.path("journal"))
	var best journalRecord
	found := false
	for _, id := range ids {
		var j journalRecord
		ok, err := readJSONFile(s.journalPath(id), &j)
		if err != nil || !ok {
			continue
		}
		if j.Kind != "apply" || j.LinkID != linkID || j.SourceRepo != sourceRepo {
			continue
		}
		if j.State != "prepared" && j.State != "failed" {
			continue
		}
		if j.ManifestDigest == "" || j.ExportID == "" || !equalCursorRepo(j.ExpectedCursor, expected) {
			continue
		}
		if _, err := os.Stat(s.exportPath(j.ExportID)); err != nil {
			continue
		}
		if !found || j.Sequence > best.Sequence || (j.Sequence == best.Sequence && j.UpdatedAt > best.UpdatedAt) {
			best = j
			found = true
		}
	}
	return best, found
}

func (s *Service) expireApplyJournalLocked(j journalRecord, code, msg string) {
	j.State = "expired"
	j.ErrorCode = code
	j.Error = boundedMessage(msg, 256)
	_ = s.saveJournalLocked(j)
	_ = os.RemoveAll(s.path("staging", j.OpID))
}

func (s *Service) syncRepo(ctx context.Context, link client.ReplicationLink, peer client.ReplicationPeer, mapping client.ReplicationRepoMapping, transport SourceTransport) (client.ReplicationSyncRepoResult, error) {
	origin := peer.InstallationID
	sourceRepo := mapping.SourceRepo
	replica := mapping.Replica
	if replica == "" {
		replica = sourceRepo
	}
	emptyRes := client.ReplicationSyncRepoResult{SourceRepo: sourceRepo, Replica: replica}

	// Gather durable cursor and any resumable in-flight journal.
	s.mu.Lock()
	cur, err := s.loadCursorLocked(link.ID, link.PeerInstallationID)
	if err != nil {
		s.mu.Unlock()
		return emptyRes, err
	}
	curRepo := cur.Repos[sourceRepo]
	resumeJournal, hasResume := s.findResumeJournalLocked(link.ID, sourceRepo, curRepo)
	s.mu.Unlock()

	var rawManifest []byte
	var manifest client.ReplicationManifest
	var manifestDigest string
	var journal journalRecord
	usingResume := false

	if hasResume {
		b, rerr := os.ReadFile(s.exportPath(resumeJournal.ExportID))
		if rerr != nil {
			s.mu.Lock()
			s.expireApplyJournalLocked(resumeJournal, CodePinExpired, "persisted manifest is unavailable")
			s.mu.Unlock()
		} else {
			m, derr := DecodeManifest(b)
			var verr error
			if derr == nil {
				manifestDigest, verr = VerifyManifest(peer.PinnedKeys, m)
			} else {
				verr = derr
			}
			if verr == nil {
				verr = verifyManifestScope(b, m, link, peer, sourceRepo, manifestDigest)
			}
			if verr == nil && (manifestDigest != resumeJournal.ManifestDigest || m.Sequence != resumeJournal.Sequence || m.ExportID != resumeJournal.ExportID) {
				verr = &Error{Code: CodeManifestInvalid, Message: "resumed manifest does not match journal anchor"}
			}
			if verr != nil {
				s.mu.Lock()
				s.expireApplyJournalLocked(resumeJournal, errorCode(verr), verr.Error())
				s.mu.Unlock()
			} else {
				if m.Sequence < curRepo.LastSequence {
					return client.ReplicationSyncRepoResult{SourceRepo: sourceRepo, Replica: replica, Sequence: m.Sequence, ManifestDigest: manifestDigest, Status: "stale", Stale: true}, nil
				}
				if m.Sequence == curRepo.LastSequence {
					if manifestDigest != curRepo.LastManifestDigest {
						return emptyRes, &Error{Code: CodeCursorConflict, Message: "same manifest sequence with a different signed manifest digest", Status: http.StatusConflict}
					}
					return client.ReplicationSyncRepoResult{SourceRepo: sourceRepo, Replica: replica, ExportID: m.ExportID, Sequence: m.Sequence, ManifestDigest: manifestDigest, Status: "completed", Replayed: true}, nil
				}
				rawManifest, manifest, journal, usingResume = b, m, resumeJournal, true
			}
		}
	}

	if !usingResume {
		// Request a fresh signed manifest carrying durable known commits for
		// incremental transfer.
		req := client.ReplicationExportRequest{
			SchemaVersion: client.ReplicationSchemaVersion,
			Protocol:      client.ReplicationProtocol,
			Repo:          sourceRepo,
			Refs:          append([]string(nil), mapping.Refs...),
			Evidence:      append([]string(nil), mapping.Evidence...),
			KnownCommits:  s.knownCommitsForRepo(origin, sourceRepo),
		}
		raw, xerr := transport.Export(ctx, req)
		if xerr != nil {
			return emptyRes, mapTransportContextErr(ctx, xerr)
		}
		if int64(len(raw)) > link.Limits.MaxManifestBytes {
			return emptyRes, &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest exceeds maxManifestBytes %d", link.Limits.MaxManifestBytes), Status: http.StatusRequestEntityTooLarge}
		}
		m, derr := DecodeManifest(raw)
		if derr != nil {
			return emptyRes, derr
		}
		digest, verr := VerifyManifest(peer.PinnedKeys, m)
		if verr != nil {
			return emptyRes, verr
		}
		if err := verifyManifestScope(raw, m, link, peer, sourceRepo, digest); err != nil {
			return emptyRes, err
		}
		if m.Sequence < curRepo.LastSequence {
			return client.ReplicationSyncRepoResult{SourceRepo: sourceRepo, Replica: replica, Sequence: m.Sequence, ManifestDigest: digest, Status: "stale", Stale: true}, nil
		}
		if m.Sequence == curRepo.LastSequence {
			if digest == curRepo.LastManifestDigest {
				return client.ReplicationSyncRepoResult{SourceRepo: sourceRepo, Replica: replica, ExportID: m.ExportID, Sequence: m.Sequence, ManifestDigest: digest, Status: "completed", Replayed: true}, nil
			}
			return emptyRes, &Error{Code: CodeCursorConflict, Message: "same manifest sequence with a different signed manifest digest", Status: http.StatusConflict}
		}
		// Persist received verified manifest immutably (destination copy).
		s.mu.Lock()
		if existing, rerr := os.ReadFile(s.exportPath(m.ExportID)); rerr == nil {
			em, derr := DecodeManifest(existing)
			if derr != nil {
				s.mu.Unlock()
				return emptyRes, &Error{Code: CodeManifestInvalid, Message: "persisted export manifest is corrupt"}
			}
			ed, _ := VerifyManifest(peer.PinnedKeys, em)
			if ed != digest {
				s.mu.Unlock()
				return emptyRes, &Error{Code: CodeIdentityConflict, Message: "export id already exists with a different manifest digest", Status: http.StatusConflict}
			}
		} else if err := writeBytesAtomic(s.exportPath(m.ExportID), raw); err != nil {
			s.mu.Unlock()
			return emptyRes, err
		}
		s.mu.Unlock()
		opID := applyOpID(link.ID, digest)
		s.mu.Lock()
		j, ok, jerr := s.loadJournalLocked(opID)
		if jerr != nil {
			s.mu.Unlock()
			return emptyRes, jerr
		}
		if ok && j.State == "completed" {
			if j.Result != nil {
				cp := *j.Result
				cp.Replayed = true
				s.mu.Unlock()
				return cp, nil
			}
			res := client.ReplicationSyncRepoResult{
				SourceRepo: sourceRepo, Replica: replica, ExportID: m.ExportID, Sequence: m.Sequence,
				ManifestDigest: digest, CursorAdvanced: true, Status: "completed", Replayed: true,
			}
			s.mu.Unlock()
			return res, nil
		}
		for _, jid := range s.listJSONIDsLocked("journal") {
			if jid == opID {
				continue
			}
			var old journalRecord
			okOld, _ := readJSONFile(s.journalPath(jid), &old)
			if !okOld || old.Kind != "apply" || old.LinkID != link.ID || old.SourceRepo != sourceRepo {
				continue
			}
			if (old.State == "prepared" || old.State == "failed") && equalCursorRepo(old.ExpectedCursor, curRepo) {
				s.expireApplyJournalLocked(old, "superseded", "superseded by a newer manifest")
			}
		}
		if ok && (j.State == "prepared" || j.State == "failed") {
			j.State = "prepared"
			j.ErrorCode = ""
			j.Error = ""
			journal = j
		} else {
			now := s.stamp()
			journal = journalRecord{
				SchemaVersion:        client.ReplicationSchemaVersion,
				OpID:                 opID,
				Kind:                 "apply",
				LinkID:               link.ID,
				SourceRepo:           sourceRepo,
				Replica:              replica,
				OriginInstallationID: origin,
				ExportID:             m.ExportID,
				Sequence:             m.Sequence,
				ManifestDigest:       digest,
				ExpectedCursor:       curRepo,
				State:                "prepared",
				CreatedAt:            now,
				UpdatedAt:            now,
			}
		}
		if err := s.saveJournalLocked(journal); err != nil {
			s.mu.Unlock()
			return emptyRes, err
		}
		s.mu.Unlock()
		rawManifest, manifest, manifestDigest = raw, m, digest
		if ferr := s.callFault("sync:after-journal"); ferr != nil {
			s.markApplyJournalFailed(journal.OpID, ferr)
			return emptyRes, ferr
		}
	} else {
		s.mu.Lock()
		journal.State = "prepared"
		journal.ErrorCode = ""
		journal.Error = ""
		if err := s.saveJournalLocked(journal); err != nil {
			s.mu.Unlock()
			return emptyRes, err
		}
		s.mu.Unlock()
	}

	repoOut := manifest.Repos[0]
	if err := enforceManifestBounds(manifest, rawManifest, link.Limits); err != nil {
		s.failApplyJournal(journal, err)
		return emptyRes, err
	}
	// Identity conflict check against existing replica revisions.
	s.mu.Lock()
	existingRevs, err := s.listRevisionsLocked(origin, sourceRepo)
	if err != nil {
		s.mu.Unlock()
		return emptyRes, err
	}
	existingByID := map[string]client.ReplicationRevision{}
	for _, rv := range existingRevs {
		existingByID[rv.Commit] = rv
	}
	for _, mc := range repoOut.Commits {
		if ex, ok := existingByID[mc.Commit]; ok {
			if ex.RecordDigest != mc.RecordDigest || ex.ViewDigest != mc.ViewDigest {
				err := &Error{Code: CodeIdentityConflict, Message: fmt.Sprintf("origin commit %s already replicated with different digests", mc.Commit), Status: http.StatusConflict}
				s.failApplyJournalUnlocked(journal, err)
				s.mu.Unlock()
				return emptyRes, err
			}
		}
	}
	for _, ev := range repoOut.Evidence {
		kind := normalizeKind(ev.Kind)
		var meta client.ReplicationEvidenceEnvelope
		if ok, _ := readJSONFile(s.evidenceMetaPath(origin, kind, ev.ID), &meta); ok {
			if meta.Digest != ev.Digest || meta.Size != ev.Size {
				err := &Error{Code: CodeIdentityConflict, Message: fmt.Sprintf("evidence %s/%s already exists with a different digest", kind, ev.ID), Status: http.StatusConflict}
				s.failApplyJournalUnlocked(journal, err)
				s.mu.Unlock()
				return emptyRes, err
			}
		}
	}
	s.mu.Unlock()

	// Plan object transfer: reuse verified CAS blobs and evidence, fetch only
	// missing/corrupt objects.
	blobsFetched := 0
	blobsReused := 0
	var bytesFetched int64
	var evidenceCount int
	pendingBlobs := []client.ReplicationBlobSpec{}
	pendingEvidence := []client.ReplicationEvidenceItem{}
	var evidenceBytes int64
	for _, spec := range repoOut.Blobs {
		if spec.Size > uint64(link.Limits.MaxObjectBytes) {
			err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("blob exceeds maxObjectBytes %d", link.Limits.MaxObjectBytes), Status: http.StatusRequestEntityTooLarge}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		if existingBlobValid(s.store.ObjectPath(spec.SHA256), spec.SHA256, spec.Size) {
			blobsReused++
			continue
		}
		pendingBlobs = append(pendingBlobs, spec)
	}
	for _, ev := range repoOut.Evidence {
		kind := normalizeKind(ev.Kind)
		if ev.Size > link.Limits.MaxObjectBytes {
			err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("evidence exceeds maxObjectBytes %d", link.Limits.MaxObjectBytes), Status: http.StatusRequestEntityTooLarge}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		evidenceBytes += ev.Size
		if existingEvidenceValid(s.evidencePayloadPath(origin, kind, ev.ID), ev.Digest, ev.Size) {
			evidenceCount++
			continue
		}
		pendingEvidence = append(pendingEvidence, ev)
	}
	var pendingBlobBytes int64
	for _, b := range pendingBlobs {
		pendingBlobBytes += int64(b.Size)
	}
	plannedBytes := pendingBlobBytes + evidenceBytes
	if plannedBytes > link.Limits.MaxBytesPerSync {
		err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("planned transfer bytes %d exceed maxBytesPerSync %d", plannedBytes, link.Limits.MaxBytesPerSync), Status: http.StatusRequestEntityTooLarge}
		s.failApplyJournal(journal, err)
		return emptyRes, err
	}
	if len(pendingBlobs)+len(pendingEvidence) > link.Limits.MaxObjectsPerSync {
		err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("planned objects %d exceed maxObjectsPerSync %d", len(pendingBlobs)+len(pendingEvidence), link.Limits.MaxObjectsPerSync), Status: http.StatusRequestEntityTooLarge}
		s.failApplyJournal(journal, err)
		return emptyRes, err
	}
	if len(pendingEvidence) > link.Limits.MaxEvidencePerSync {
		err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("planned evidence %d exceeds maxEvidencePerSync %d", len(pendingEvidence), link.Limits.MaxEvidencePerSync), Status: http.StatusRequestEntityTooLarge}
		s.failApplyJournal(journal, err)
		return emptyRes, err
	}
	s.mu.Lock()
	stored := s.storedReplicaBytesLocked(origin, link.Repos)
	s.mu.Unlock()
	if stored+pendingBlobBytes+evidenceBytes > link.Limits.MaxStoredReplicaBytes {
		err := &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("replica storage bound %d would be exceeded", link.Limits.MaxStoredReplicaBytes), Status: http.StatusRequestEntityTooLarge}
		s.failApplyJournal(journal, err)
		return emptyRes, err
	}

	// Fetch missing blobs with staged resume and digest/size verification.
	for _, spec := range pendingBlobs {
		fetchedBytes, ferr := s.fetchVerifiedBlob(ctx, journal.OpID, spec, transport)
		if ferr != nil {
			if errorCode(ferr) == CodePinExpired {
				s.expireApplyAndFail(journal, ferr)
				return emptyRes, ferr
			}
			s.failApplyJournal(journal, ferr)
			return emptyRes, mapTransportContextErr(ctx, ferr)
		}
		blobsFetched++
		bytesFetched += int64(fetchedBytes)
		if ferr := s.callFault("sync:after-blob-promote"); ferr != nil {
			s.markApplyJournalFailed(journal.OpID, ferr)
			return emptyRes, ferr
		}
	}
	// Fetch evidence.
	for _, ev := range pendingEvidence {
		kind := normalizeKind(ev.Kind)
		b, ferr := transport.Evidence(ctx, kind, ev.ID)
		if ferr != nil {
			if errorCode(ferr) == CodePinExpired {
				s.expireApplyAndFail(journal, ferr)
				return emptyRes, ferr
			}
			s.failApplyJournal(journal, ferr)
			return emptyRes, mapTransportContextErr(ctx, ferr)
		}
		if int64(len(b)) != ev.Size {
			err := &Error{Code: CodeSizeMismatch, Message: fmt.Sprintf("evidence %s/%s size mismatch", kind, ev.ID), Status: http.StatusConflict}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		if DigestAnchor(b) != ev.Digest {
			err := &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("evidence %s/%s digest mismatch", kind, ev.ID), Status: http.StatusConflict}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		env := client.ReplicationEvidenceEnvelope{
			SchemaVersion:         client.ReplicationSchemaVersion,
			OriginInstallationID:  origin,
			Kind:                  kind,
			ID:                    ev.ID,
			Digest:                ev.Digest,
			Size:                  ev.Size,
			DeclaredSchemaVersion: ev.SchemaVersion,
			State:                 "verified",
			StoredAt:              s.stamp(),
		}
		if ev.SchemaVersion > client.ReplicationSchemaVersion {
			env.State = "unverified"
			env.Gaps = append(env.Gaps, client.ReplicationGap{Code: "evidence_schema_unsupported", Subject: kind + "/" + ev.ID, Message: "evidence schema version is newer than supported"})
		} else if !json.Valid(b) {
			env.State = "unverified"
			env.Gaps = append(env.Gaps, client.ReplicationGap{Code: "evidence_invalid_json", Subject: kind + "/" + ev.ID, Message: "evidence is not valid JSON"})
		} else if kind == "assessment" {
			a, aerr := assessment.Decode(b)
			if aerr != nil {
				env.State = "unverified"
				env.Gaps = append(env.Gaps, client.ReplicationGap{Code: "evidence_unverified", Subject: kind + "/" + ev.ID, Message: "assessment evidence failed verification"})
			} else if a.Subject.Repo != sourceRepo || a.Subject.JobID != ev.ID {
				env.State = "unverified"
				env.Gaps = append(env.Gaps, client.ReplicationGap{Code: "evidence_subject_mismatch", Subject: kind + "/" + ev.ID, Message: "assessment subject does not match the origin repository/job"})
			}
		}
		if err := writeBytesAtomic(s.evidencePayloadPath(origin, kind, ev.ID), b); err != nil {
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		if err := writeJSONAtomic(s.evidenceMetaPath(origin, kind, ev.ID), env); err != nil {
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		evidenceCount++
		bytesFetched += int64(len(b))
	}

	// Verify revision structure, provenance closure, and view digests.
	combined := map[string]*client.ReplicationCommitRecord{}
	for _, rv := range existingRevs {
		recCopy := rv.Record
		combined[rv.Commit] = &recCopy
	}
	for _, mc := range repoOut.Commits {
		var rec client.ReplicationCommitRecord
		if err := json.Unmarshal(mc.Record, &rec); err != nil {
			err := &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s record unreadable", mc.Commit)}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		recCopy := rec
		combined[rec.ID] = &recCopy
	}
	now := s.stamp()
	newRevisions := []client.ReplicationRevision{}
	gapSet := map[string]bool{}
	allGaps := []client.ReplicationGap{}
	addGap := func(g client.ReplicationGap) {
		key := g.Code + "\x00" + g.Subject
		if gapSet[key] {
			return
		}
		gapSet[key] = true
		allGaps = append(allGaps, g)
	}
	for _, mg := range repoOut.Gaps {
		addGap(mg)
	}
	for _, mc := range repoOut.Commits {
		var rec client.ReplicationCommitRecord
		if err := json.Unmarshal(mc.Record, &rec); err != nil {
			err := &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s record unreadable", mc.Commit)}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		_, closureGaps, complete := ResolveViewParts(combined, mc.Commit)
		revGapSeen := map[string]bool{}
		var revGaps []client.ReplicationGap
		addRevGap := func(g client.ReplicationGap) {
			key := g.Code + "\x00" + g.Subject
			if revGapSeen[key] {
				return
			}
			revGapSeen[key] = true
			revGaps = append(revGaps, g)
			addGap(g)
		}
		for _, g := range closureGaps {
			addRevGap(g)
		}
		for _, p := range rec.Provenance {
			if _, ok := combined[p]; !ok {
				complete = false
				addRevGap(client.ReplicationGap{Code: "missing_provenance", Subject: p, Message: "provenance commit is not present in the origin replica namespace"})
			}
		}
		for _, mg := range repoOut.Gaps {
			if mg.Subject != "" && (mg.Subject == rec.ParentID || mg.Subject == rec.ID || rec.ManagedJobID == mg.Subject || strings.HasPrefix(mg.Code, "evidence_") && rec.ManagedJobID != "") {
				complete = false
				addRevGap(mg)
			}
		}
		// Evidence bound to this revision must verify (subject/digest/schema)
		// before the revision can be considered complete for materialization.
		for _, evItem := range repoOut.Evidence {
			if rec.ManagedJobID == "" || evItem.ID != rec.ManagedJobID {
				continue
			}
			kind := normalizeKind(evItem.Kind)
			var env client.ReplicationEvidenceEnvelope
			if ok, _ := readJSONFile(s.evidenceMetaPath(origin, kind, evItem.ID), &env); ok {
				if env.State != "verified" {
					complete = false
					for _, g := range env.Gaps {
						addRevGap(g)
					}
					if len(env.Gaps) == 0 {
						addRevGap(client.ReplicationGap{Code: "evidence_unverified", Subject: kind + "/" + evItem.ID, Message: "evidence is unverified"})
					}
				}
			}
		}
		files := mc.Files
		if complete {
			computedFiles, computedDigest, vGaps, vComplete, err := ResolveViewFiles(combined, mc.Commit, func(sha string) string { return s.store.ObjectPath(sha) })
			if err != nil {
				s.failApplyJournal(journal, err)
				return emptyRes, err
			}
			for _, g := range vGaps {
				addRevGap(g)
			}
			if !vComplete {
				complete = false
			} else {
				if computedDigest != mc.ViewDigest {
					err := &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("commit %s resolved view digest mismatch", mc.Commit), Status: http.StatusConflict}
					s.failApplyJournal(journal, err)
					return emptyRes, err
				}
				files = computedFiles
			}
		}
		status := "verified"
		if !complete {
			status = "incomplete"
		}
		var revEvidence []client.ReplicationEvidenceItem
		for _, ev := range repoOut.Evidence {
			if rec.ManagedJobID != "" && ev.ID == rec.ManagedJobID {
				revEvidence = append(revEvidence, ev)
			}
		}
		rev := client.ReplicationRevision{
			SchemaVersion:        client.ReplicationSchemaVersion,
			OriginInstallationID: origin,
			Repo:                 sourceRepo,
			Replica:              replica,
			Commit:               mc.Commit,
			RecordDigest:         mc.RecordDigest,
			ViewDigest:           mc.ViewDigest,
			Record:               rec,
			Files:                files,
			Status:               status,
			Complete:             complete,
			Gaps:                 revGaps,
			Evidence:             revEvidence,
			ExportID:             manifest.ExportID,
			Sequence:             manifest.Sequence,
			AppliedAt:            now,
		}
		newRevisions = append(newRevisions, rev)
	}

	// Verify tombstones (signed by pinned source key) before durable apply.
	type tombApply struct {
		rec client.ReplicationTombstone
		id  string
	}
	tombApplies := []tombApply{}
	for _, t := range repoOut.Tombstones {
		if _, err := VerifyTombstone(peer.PinnedKeys, manifest.InstallationID, t); err != nil {
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		if t.Repo != sourceRepo || t.Sequence > manifest.Sequence {
			err := &Error{Code: CodeManifestInvalid, Message: "tombstone scope or sequence is invalid"}
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		digest, err := TombstoneDigest(t)
		if err != nil {
			s.failApplyJournal(journal, err)
			return emptyRes, err
		}
		s.mu.Lock()
		existing, ok, lerr := s.loadTombstoneLocked(origin, t.TombstoneID)
		s.mu.Unlock()
		if lerr != nil {
			s.failApplyJournal(journal, lerr)
			return emptyRes, lerr
		}
		if ok {
			oldDigest, _ := TombstoneDigest(existing)
			if oldDigest != digest {
				err := &Error{Code: CodeTombstoneConflict, Message: fmt.Sprintf("tombstone %s already exists with different content", t.TombstoneID), Status: http.StatusConflict}
				s.failApplyJournal(journal, err)
				return emptyRes, err
			}
			continue
		}
		applyState := "retained"
		switch link.Policy.OnTombstone {
		case "mark-unavailable":
			applyState = "mark-unavailable"
		case "purge-after-grace":
			applyState = "purge-after-grace"
		}
		t.ReceivedAt = now
		t.ApplyState = applyState
		tombApplies = append(tombApplies, tombApply{rec: t, id: t.TombstoneID})
	}

	// Durable apply under the replication write lock.
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err = s.loadCursorLocked(link.ID, link.PeerInstallationID)
	if err != nil {
		return emptyRes, err
	}
	if !equalCursorRepo(cur.Repos[sourceRepo], curRepo) {
		return emptyRes, &Error{Code: CodeCursorConflict, Message: "durable cursor changed during sync", Status: http.StatusConflict}
	}
	appliedRevs := 0
	for _, rev := range newRevisions {
		existing, ok, lerr := s.loadRevisionLocked(origin, sourceRepo, rev.Commit)
		if lerr != nil {
			return emptyRes, lerr
		}
		if ok {
			if existing.RecordDigest != rev.RecordDigest || existing.ViewDigest != rev.ViewDigest {
				err := &Error{Code: CodeIdentityConflict, Message: fmt.Sprintf("origin commit %s already replicated with different digests", rev.Commit), Status: http.StatusConflict}
				s.failApplyJournalUnlocked(journal, err)
				return emptyRes, err
			}
			if existing.Status == "verified" || rev.Status != "verified" {
				continue
			}
		}
		if err := writeJSONAtomic(s.revisionPath(origin, sourceRepo, rev.Commit), rev); err != nil {
			return emptyRes, err
		}
		appliedRevs++
	}
	if ferr := s.callFault("sync:after-revision-write"); ferr != nil {
		j := journal
		j.State = "failed"
		j.ErrorCode = errorCode(ferr)
		j.Error = boundedMessage(ferr.Error(), 256)
		_ = s.saveJournalLocked(j)
		return emptyRes, ferr
	}

	tombIDs := []string{}
	for _, ta := range tombApplies {
		if err := writeJSONAtomic(s.tombstonePath(origin, ta.id), ta.rec); err != nil {
			return emptyRes, err
		}
		tombIDs = append(tombIDs, ta.id)
	}
	for _, ta := range tombApplies {
		if ta.rec.Target.Kind != "ref" && ta.rec.Target.Kind != "tag" {
			continue
		}
		ref, ok, rerr := s.loadRefLocked(origin, sourceRepo, ta.rec.Target.Name)
		if rerr != nil || !ok {
			continue
		}
		ref.Status = "tombstoned"
		ref.Detail = "source tombstone " + ta.id + " (" + ta.rec.Reason + ")"
		ref.UpdatedAt = now
		if err := writeJSONAtomic(s.refPath(origin, sourceRepo, ref.Ref), ref); err != nil {
			return emptyRes, err
		}
	}

	res := client.ReplicationSyncRepoResult{
		SourceRepo:     sourceRepo,
		Replica:        replica,
		ExportID:       manifest.ExportID,
		Sequence:       manifest.Sequence,
		ManifestDigest: manifestDigest,
		CursorAdvanced: true,
		CommitsApplied: appliedRevs,
		BlobsFetched:   blobsFetched,
		BlobsReused:    blobsReused,
		BytesFetched:   bytesFetched,
		EvidenceCount:  evidenceCount,
		RefsObserved:   []string{},
		RefsMirrored:   []string{},
		Tombstones:     tombIDs,
		Gaps:           allGaps,
		Status:         "completed",
	}
	var refErr error
	for _, obs := range repoOut.Refs {
		res.RefsObserved = append(res.RefsObserved, obs.Name)
		if _, ok := combined[obs.Head]; !ok {
			if _, okExisting := existingByID[obs.Head]; !okExisting {
				err := &Error{Code: CodeEvidenceIncomplete, Message: fmt.Sprintf("observed ref %s head %s is not in the origin replica namespace", obs.Name, obs.Head), Status: http.StatusConflict}
				s.failApplyJournalUnlocked(journal, err)
				return emptyRes, err
			}
		}
		if tomb, _ := s.tombstoneTargetsRefLocked(origin, sourceRepo, obs.Name); tomb {
			if _, hasRef, _ := s.loadRefLocked(origin, sourceRepo, obs.Name); !hasRef {
				tombRef := client.ReplicationRefState{
					SchemaVersion:        client.ReplicationSchemaVersion,
					OriginInstallationID: origin,
					Repo:                 sourceRepo,
					Replica:              replica,
					Ref:                  obs.Name,
					Head:                 obs.Head,
					PriorHead:            obs.PriorHead,
					Sequence:             obs.Sequence,
					ObservationID:        obs.ObservationID,
					Status:               "tombstoned",
					Detail:               "origin tombstone retires ref",
					FollowBranch:         mapping.FollowBranch,
					UpdatedAt:            now,
				}
				if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), tombRef); err != nil {
					return emptyRes, err
				}
			}
			continue
		}
		existingRef, hasRef, rerr := s.loadRefLocked(origin, sourceRepo, obs.Name)
		if rerr != nil {
			return emptyRes, rerr
		}
		next := client.ReplicationRefState{
			SchemaVersion:        client.ReplicationSchemaVersion,
			OriginInstallationID: origin,
			Repo:                 sourceRepo,
			Replica:              replica,
			Ref:                  obs.Name,
			Head:                 obs.Head,
			PriorHead:            obs.PriorHead,
			Sequence:             obs.Sequence,
			ObservationID:        obs.ObservationID,
			FollowBranch:         mapping.FollowBranch,
			UpdatedAt:            now,
			Status:               "observed",
		}
		if mapping.FollowBranch {
			next.Status = "current"
		}
		if hasRef {
			switch existingRef.Status {
			case "tombstoned":
				existingRef.FollowBranch = mapping.FollowBranch
				existingRef.UpdatedAt = now
				existingRef.Repo = sourceRepo
				existingRef.Replica = replica
				if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), existingRef); err != nil {
					return emptyRes, err
				}
				continue
			case "diverged", "rewind_disallowed":
				existingRef.FollowBranch = mapping.FollowBranch
				existingRef.UpdatedAt = now
				if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), existingRef); err != nil {
					return emptyRes, err
				}
				code := CodeDiverged
				if existingRef.Status == "rewind_disallowed" {
					code = CodeRewindDisallowed
				}
				res.Divergences = append(res.Divergences, client.ReplicationDivergence{
					Ref: obs.Name, Code: code, Expected: existingRef.Head, Observed: obs.Head, Message: existingRef.Detail,
				})
				continue
			}
			if existingRef.Head != "" && obs.Head != existingRef.Head {
				descendant := isDescendant(combined, obs.Head, existingRef.Head)
				if !descendant {
					if !link.Policy.AllowSourceRewind {
						existingRef.Status = "rewind_disallowed"
						existingRef.Detail = "source head is not a descendant of the last observed head"
						existingRef.UpdatedAt = now
						existingRef.FollowBranch = mapping.FollowBranch
						if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), existingRef); err != nil {
							return emptyRes, err
						}
						div := client.ReplicationDivergence{Ref: obs.Name, Code: CodeRewindDisallowed, Expected: existingRef.Head, Observed: obs.Head, Message: existingRef.Detail}
						res.Divergences = append(res.Divergences, div)
						if refErr == nil {
							refErr = &Error{Code: CodeRewindDisallowed, Message: fmt.Sprintf("source rewind for ref %s is disallowed", obs.Name), Status: http.StatusConflict}
						}
						continue
					}
					if obs.PriorHead != "" && obs.PriorHead != existingRef.Head {
						existingRef.Status = "diverged"
						existingRef.Detail = "source rewrite CAS expected previous head does not match replica head"
						existingRef.UpdatedAt = now
						existingRef.FollowBranch = mapping.FollowBranch
						if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), existingRef); err != nil {
							return emptyRes, err
						}
						div := client.ReplicationDivergence{Ref: obs.Name, Code: CodeDiverged, Expected: existingRef.Head, Observed: obs.Head, Message: existingRef.Detail}
						res.Divergences = append(res.Divergences, div)
						if refErr == nil {
							refErr = &Error{Code: CodeDiverged, Message: fmt.Sprintf("replica ref %s diverged", obs.Name), Status: http.StatusConflict}
						}
						continue
					}
				} else if obs.PriorHead != "" && obs.PriorHead != existingRef.Head && !isDescendant(combined, obs.PriorHead, existingRef.Head) {
					existingRef.Status = "diverged"
					existingRef.Detail = "observation prior head is not on the replica ancestry"
					existingRef.UpdatedAt = now
					existingRef.FollowBranch = mapping.FollowBranch
					if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), existingRef); err != nil {
						return emptyRes, err
					}
					div := client.ReplicationDivergence{Ref: obs.Name, Code: CodeDiverged, Expected: existingRef.Head, Observed: obs.Head, Message: existingRef.Detail}
					res.Divergences = append(res.Divergences, div)
					if refErr == nil {
						refErr = &Error{Code: CodeDiverged, Message: fmt.Sprintf("replica ref %s diverged", obs.Name), Status: http.StatusConflict}
					}
					continue
				}
			}
		}
		if err := writeJSONAtomic(s.refPath(origin, sourceRepo, obs.Name), next); err != nil {
			return emptyRes, err
		}
		if mapping.FollowBranch && next.Status == "current" {
			res.RefsMirrored = append(res.RefsMirrored, obs.Name)
		}
	}

	cr := cur.Repos[sourceRepo]
	cr.LastSequence = manifest.Sequence
	cr.LastManifestDigest = manifestDigest
	cr.LastSuccessfulAt = now
	cr.LastAttemptAt = now
	cr.LastVerifiedBlobCount = len(repoOut.Blobs) + len(repoOut.Evidence)
	cr.LastErrorCode = ""
	cr.LastError = ""
	cur.Repos[sourceRepo] = cr
	if err := s.saveCursorLocked(cur); err != nil {
		return emptyRes, err
	}
	if ferr := s.callFault("sync:after-cursor"); ferr != nil {
		j := journal
		j.State = "prepared"
		j.ErrorCode = errorCode(ferr)
		j.Error = boundedMessage(ferr.Error(), 256)
		_ = s.saveJournalLocked(j)
		return emptyRes, ferr
	}
	journal.State = "completed"
	journal.ErrorCode = ""
	journal.Error = ""
	jr := res
	journal.Result = &jr
	if err := s.saveJournalLocked(journal); err != nil {
		return emptyRes, err
	}
	_ = os.RemoveAll(s.path("staging", journal.OpID))
	return res, refErr
}

func (s *Service) tombstoneTargetsRefLocked(origin, repo, ref string) (bool, error) {
	ids, err := listJSONFiles(s.path("tombstones", origin))
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		var t client.ReplicationTombstone
		ok, err := readJSONFile(s.tombstonePath(origin, id), &t)
		if err != nil {
			return false, err
		}
		if !ok || t.Repo != repo {
			continue
		}
		if (t.Target.Kind == "ref" || t.Target.Kind == "tag") && t.Target.Name == ref {
			return true, nil
		}
	}
	return false, nil
}

func containsString(in []string, want string) bool {
	for _, v := range in {
		if v == want {
			return true
		}
	}
	return false
}

func isDescendant(records map[string]*client.ReplicationCommitRecord, head, ancestor string) bool {
	if head == "" || ancestor == "" {
		return false
	}
	if head == ancestor {
		return true
	}
	seen := map[string]bool{}
	cur := head
	for cur != "" {
		if seen[cur] {
			return false
		}
		seen[cur] = true
		if cur == ancestor {
			return true
		}
		rec, ok := records[cur]
		if !ok {
			return false
		}
		cur = rec.ParentID
	}
	return false
}

func applyOpID(linkID, manifestDigest string) string {
	return "repl-" + SHA256Hex([]byte("sandman-replication\x00" + linkID + "\x00" + manifestDigest))[:32]
}

func verifyManifestScope(raw []byte, m client.ReplicationManifest, link client.ReplicationLink, peer client.ReplicationPeer, sourceRepo, digest string) error {
	if m.InstallationID != peer.InstallationID {
		return &Error{Code: CodeKeyMismatch, Message: "manifest installation id does not match enrolled peer"}
	}
	if err := ValidateManifestBasic(m, sourceRepo); err != nil {
		return err
	}
	computed, err := ManifestDigest(m)
	if err != nil {
		return err
	}
	if computed != digest {
		return &Error{Code: CodeDigestMismatch, Message: "manifest digest mismatch"}
	}
	repoOut := m.Repos[0]
	for _, ev := range repoOut.Evidence {
		kind, ok := normalizeEvidenceClass(ev.Kind)
		if !ok {
			return &Error{Code: CodeManifestInvalid, Message: "unsupported evidence kind in manifest"}
		}
		allowed := false
		for _, reqCls := range link.Repos {
			if reqCls.SourceRepo != sourceRepo {
				continue
			}
			if evidenceAllowed(reqCls.Evidence, kind) {
				allowed = true
			}
		}
		if !allowed {
			return &Error{Code: CodeForbidden, Message: "manifest includes evidence outside the link scope", Status: http.StatusForbidden}
		}
	}
	return nil
}

func enforceManifestBounds(m client.ReplicationManifest, raw []byte, limits client.ReplicationLimits) error {
	repo := m.Repos[0]
	if int64(len(raw)) > limits.MaxManifestBytes {
		return &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest bytes exceed maxManifestBytes %d", limits.MaxManifestBytes), Status: http.StatusRequestEntityTooLarge}
	}
	if len(repo.Commits) > limits.MaxCommitsPerSync {
		return &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest commits exceed maxCommitsPerSync %d", limits.MaxCommitsPerSync), Status: http.StatusRequestEntityTooLarge}
	}
	if len(repo.Blobs)+len(repo.Evidence) > limits.MaxObjectsPerSync {
		return &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest objects exceed maxObjectsPerSync %d", limits.MaxObjectsPerSync), Status: http.StatusRequestEntityTooLarge}
	}
	if len(repo.Evidence) > limits.MaxEvidencePerSync {
		return &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest evidence exceeds maxEvidencePerSync %d", limits.MaxEvidencePerSync), Status: http.StatusRequestEntityTooLarge}
	}
	var total int64
	for _, b := range repo.Blobs {
		if int64(b.Size) > limits.MaxObjectBytes {
			return &Error{Code: CodeQuotaExceeded, Message: "blob exceeds maxObjectBytes", Status: http.StatusRequestEntityTooLarge}
		}
		total += int64(b.Size)
	}
	for _, ev := range repo.Evidence {
		if ev.Size > limits.MaxObjectBytes {
			return &Error{Code: CodeQuotaExceeded, Message: "evidence exceeds maxObjectBytes", Status: http.StatusRequestEntityTooLarge}
		}
		total += ev.Size
	}
	if total > limits.MaxBytesPerSync {
		return &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest bytes %d exceed maxBytesPerSync %d", total, limits.MaxBytesPerSync), Status: http.StatusRequestEntityTooLarge}
	}
	return nil
}

func (s *Service) failApplyJournal(j journalRecord, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failApplyJournalUnlocked(j, err)
}

func (s *Service) failApplyJournalUnlocked(j journalRecord, err error) {
	if j.OpID == "" {
		return
	}
	j.State = "failed"
	j.ErrorCode = errorCode(err)
	j.Error = boundedMessage(err.Error(), 256)
	_ = s.saveJournalLocked(j)
}

func (s *Service) markApplyJournalFailed(opID string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok, lerr := s.loadJournalLocked(opID)
	if lerr != nil || !ok {
		return
	}
	j.State = "failed"
	j.ErrorCode = errorCode(err)
	j.Error = boundedMessage(err.Error(), 256)
	_ = s.saveJournalLocked(j)
}

func (s *Service) expireApplyAndFail(j journalRecord, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j.State = "expired"
	j.ErrorCode = errorCode(err)
	j.Error = boundedMessage(err.Error(), 256)
	_ = s.saveJournalLocked(j)
	_ = os.RemoveAll(s.path("staging", j.OpID))
}

func mapTransportContextErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var re *Error
	if errors.As(err, &re) {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Code: CodeSourceTimeout, Message: "source request timed out", Status: http.StatusBadGateway}
	}
	return &Error{Code: CodeSourceUnreachable, Message: "source transfer failed", Status: http.StatusBadGateway}
}

func existingBlobValid(path, sha string, size uint64) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() != int64(size) {
		return false
	}
	return fileSHA256Matches(path, sha)
}

func fileSHA256Matches(path, sha string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == sha
}

func existingEvidenceValid(path, digest string, size int64) bool {
	info, err := os.Stat(path)
	if err != nil || info.Size() != size {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return DigestAnchor(b) == digest
}

// fetchVerifiedBlob downloads/stages one blob with offset resume, verifies
// exact size and SHA-256, and atomically promotes it into the CAS. Partial
// staging survives retryable interruptions; mismatch discards staging.
func (s *Service) fetchVerifiedBlob(ctx context.Context, opID string, spec client.ReplicationBlobSpec, transport SourceTransport) (int64, error) {
	stagingDir := s.path("staging", opID)
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return 0, err
	}
	partPath := filepath.Join(stagingDir, spec.SHA256+".part")
	sessionPath := filepath.Join(stagingDir, spec.SHA256+".json")
	type session struct {
		SHA256    string `json:"sha256"`
		Size      uint64 `json:"size"`
		Bytes     uint64 `json:"bytes"`
		UpdatedAt string `json:"updatedAt"`
	}
	var offset uint64
	if info, err := os.Stat(partPath); err == nil {
		if info.Size() < 0 || uint64(info.Size()) > spec.Size {
			_ = os.Remove(partPath)
			_ = os.Remove(sessionPath)
		} else {
			offset = uint64(info.Size())
		}
	}
	h := sha256.New()
	if offset > 0 {
		f, err := os.Open(partPath)
		if err != nil {
			return 0, err
		}
		if _, err := io.Copy(h, f); err != nil {
			f.Close()
			_ = os.Remove(partPath)
			_ = os.Remove(sessionPath)
			return 0, err
		}
		f.Close()
	}
	if offset == spec.Size {
		sum := hex.EncodeToString(h.Sum(nil))
		if sum != spec.SHA256 {
			_ = os.Remove(partPath)
			_ = os.Remove(sessionPath)
			return 0, &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("staged blob %s digest mismatch", spec.SHA256), Status: http.StatusConflict}
		}
		if err := s.promoteBlob(partPath, spec); err != nil {
			return 0, err
		}
		_ = os.Remove(sessionPath)
		return 0, nil
	}
	rc, err := transport.Blob(ctx, spec.SHA256, int64(offset))
	if err != nil {
		return 0, err
	}
	fileFlags := os.O_CREATE | os.O_WRONLY
	if offset == 0 {
		fileFlags |= os.O_TRUNC
	} else {
		fileFlags |= os.O_APPEND
	}
	f, err := os.OpenFile(partPath, fileFlags, 0o644)
	if err != nil {
		rc.Close()
		return 0, err
	}
	remaining := spec.Size - offset
	copyN, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(rc, int64(remaining)+1))
	rc.Close()
	closeErr := f.Close()
	writtenTotal := offset + uint64(copyN)
	if copyErr == nil && closeErr != nil {
		copyErr = closeErr
	}
	if writtenTotal > spec.Size || copyN > int64(remaining) {
		_ = os.Remove(partPath)
		_ = os.Remove(sessionPath)
		return 0, &Error{Code: CodeSizeMismatch, Message: fmt.Sprintf("blob %s exceeds declared size %d", spec.SHA256, spec.Size), Status: http.StatusConflict}
	}
	if copyErr != nil {
		_ = writeJSONAtomic(sessionPath, session{SHA256: spec.SHA256, Size: spec.Size, Bytes: writtenTotal, UpdatedAt: s.stamp()})
		var re *Error
		if errors.As(copyErr, &re) {
			return 0, copyErr
		}
		if errors.Is(copyErr, context.DeadlineExceeded) {
			return 0, &Error{Code: CodeSourceTimeout, Message: "blob transfer timed out", Status: http.StatusBadGateway}
		}
		return 0, &Error{Code: CodePartial, Message: fmt.Sprintf("blob %s transfer interrupted at %d/%d bytes", spec.SHA256, writtenTotal, spec.Size), Status: http.StatusBadGateway}
	}
	if writtenTotal < spec.Size {
		_ = writeJSONAtomic(sessionPath, session{SHA256: spec.SHA256, Size: spec.Size, Bytes: writtenTotal, UpdatedAt: s.stamp()})
		return 0, &Error{Code: CodePartial, Message: fmt.Sprintf("blob %s transfer incomplete at %d/%d bytes", spec.SHA256, writtenTotal, spec.Size), Status: http.StatusBadGateway}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if sum != spec.SHA256 {
		_ = os.Remove(partPath)
		_ = os.Remove(sessionPath)
		return 0, &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("blob %s digest mismatch", spec.SHA256), Status: http.StatusConflict}
	}
	if err := s.promoteBlob(partPath, spec); err != nil {
		return 0, err
	}
	_ = os.Remove(sessionPath)
	return int64(copyN), nil
}

func (s *Service) promoteBlob(partPath string, spec client.ReplicationBlobSpec) error {
	dst := s.store.ObjectPath(spec.SHA256)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	info, err := os.Stat(partPath)
	if err != nil {
		return err
	}
	if uint64(info.Size()) != spec.Size {
		return &Error{Code: CodeSizeMismatch, Message: "staged blob size mismatch", Status: http.StatusConflict}
	}
	if err := os.Rename(partPath, dst); err != nil {
		tmp := dst + ".tmp-repl"
		src, oerr := os.Open(partPath)
		if oerr != nil {
			return err
		}
		out, cerr := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if cerr != nil {
			src.Close()
			return err
		}
		_, cpErr := io.Copy(out, src)
		src.Close()
		closeErr := out.Close()
		if cpErr != nil || closeErr != nil {
			_ = os.Remove(tmp)
			return err
		}
		if rerr := os.Rename(tmp, dst); rerr != nil {
			_ = os.Remove(tmp)
			return rerr
		}
		_ = os.Remove(partPath)
	}
	_ = os.Remove(filepath.Dir(partPath))
	return nil
}

// Reconcile recovers interrupted replication operations. It never blocks
// daemon startup and is safe to call repeatedly.
func (s *Service) Reconcile() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupStagingLocked()
	ids := s.listJSONIDsLocked("journal")
	var firstErr error
	for _, id := range ids {
		j, ok, err := s.loadJournalLocked(id)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !ok {
			continue
		}
		switch j.Kind {
		case "apply":
			if j.State == "completed" || j.State == "expired" {
				_ = os.RemoveAll(s.path("staging", j.OpID))
				continue
			}
			cur, cerr := s.loadCursorLocked(j.LinkID, j.OriginInstallationID)
			if cerr != nil {
				if firstErr == nil {
					firstErr = cerr
				}
				continue
			}
			cr := cur.Repos[j.SourceRepo]
			if cr.LastManifestDigest == j.ManifestDigest && cr.LastSequence >= j.Sequence {
				res := j.Result
				if res == nil {
					r := client.ReplicationSyncRepoResult{
						SourceRepo: j.SourceRepo, Replica: j.Replica, ExportID: j.ExportID,
						Sequence: j.Sequence, ManifestDigest: j.ManifestDigest, CursorAdvanced: true,
						Status: "completed", Replayed: true,
					}
					res = &r
				} else {
					cp := *res
					cp.Replayed = true
					res = &cp
				}
				j.State = "completed"
				j.ErrorCode = ""
				j.Error = ""
				j.Result = res
				if err := s.saveJournalLocked(j); err != nil && firstErr == nil {
					firstErr = err
				}
				_ = os.RemoveAll(s.path("staging", j.OpID))
			}
		case "materialize":
			if j.State == "completed" || j.State == "expired" {
				continue
			}
			if j.LocalCommit == "" || j.Import == nil {
				continue
			}
			commit, lerr := s.store.LoadCommitByID(j.LocalCommit)
			if lerr != nil || commit == nil || !commit.Finished {
				continue
			}
			if _, serr := os.Stat(s.importPath(j.Import.ImportID)); os.IsNotExist(serr) {
				imp := *j.Import
				if err := writeJSONAtomic(s.importPath(imp.ImportID), imp); err != nil && firstErr == nil {
					firstErr = err
				}
			}
			j.State = "completed"
			j.ErrorCode = ""
			j.Error = ""
			if err := s.saveJournalLocked(j); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func listStringFilesSorted(dir string) []string {
	ids, _ := listJSONFiles(dir)
	sort.Strings(ids)
	return ids
}
