package replication

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// authenticateSourceLocked resolves a destination bearer token to a live
// scoped grant. Tokens are compared by SHA-256 hash; plaintext token values
// never enter state or errors.
func (s *Service) authenticateSourceLocked(token, destInstallationID string) (storedGrant, error) {
	if strings.TrimSpace(token) == "" {
		return storedGrant{}, &Error{Code: CodeUnauthenticated, Message: "missing replication bearer token", Status: http.StatusUnauthorized}
	}
	hash := tokenHash(token)
	ids := s.listJSONIDsLocked("grants")
	var matched *storedGrant
	for _, id := range ids {
		var g storedGrant
		ok, err := readJSONFile(s.grantPath(id), &g)
		if err != nil || !ok {
			continue
		}
		if constantStringEq(hash, g.TokenHash) {
			cp := g
			matched = &cp
			break
		}
	}
	if matched == nil {
		return storedGrant{}, &Error{Code: CodeUnauthenticated, Message: "unknown replication token", Status: http.StatusUnauthorized}
	}
	if matched.Revoked {
		return storedGrant{}, &Error{Code: CodeTokenRevoked, Message: "replication token is revoked", Status: http.StatusForbidden}
	}
	if matched.ExpiresAt != "" {
		exp, ok := parseRFC3339(matched.ExpiresAt)
		if !ok || !s.clock().Before(exp) {
			return storedGrant{}, &Error{Code: CodeTokenExpired, Message: "replication token is expired", Status: http.StatusForbidden}
		}
	}
	if matched.PeerInstallationID != "" {
		if destInstallationID == "" || matched.PeerInstallationID != destInstallationID {
			return storedGrant{}, &Error{Code: CodeForbidden, Message: "grant is scoped to a different peer installation", Status: http.StatusForbidden}
		}
	}
	return *matched, nil
}

func authorizeRepoGrant(g storedGrant, repo string) error {
	for _, r := range g.Repos {
		if r == repo {
			return nil
		}
	}
	return &Error{Code: CodeForbidden, Message: "grant does not allow the requested repository", Status: http.StatusForbidden}
}

func authorizeRefsGrant(g storedGrant, refs []string) error {
	if len(g.Refs) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, r := range g.Refs {
		allowed[r] = true
	}
	for _, r := range refs {
		if !allowed[r] {
			return &Error{Code: CodeForbidden, Message: "grant does not allow the requested ref", Status: http.StatusForbidden}
		}
	}
	return nil
}

func authorizeEvidenceGrant(g storedGrant, evidence []string) error {
	for _, c := range evidence {
		if !evidenceAllowed(g.Evidence, c) {
			return &Error{Code: CodeForbidden, Message: "grant does not allow the requested evidence class", Status: http.StatusForbidden}
		}
	}
	return nil
}

// DescriptorFor authenticates a peer and returns the signed descriptor.
func (s *Service) DescriptorFor(token, destInstallationID string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.authenticateSourceLocked(token, destInstallationID); err != nil {
		return nil, err
	}
	return s.descriptorBytesLocked()
}

func validateExportRequest(req client.ReplicationExportRequest) (client.ReplicationExportRequest, error) {
	if req.SchemaVersion == 0 {
		req.SchemaVersion = client.ReplicationSchemaVersion
	}
	if req.SchemaVersion != client.ReplicationSchemaVersion {
		return req, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("unsupported export request schemaVersion %d", req.SchemaVersion)}
	}
	if req.Protocol != "" && req.Protocol != client.ReplicationProtocol {
		return req, &Error{Code: CodeProtocolUnsupported, Message: fmt.Sprintf("unsupported protocol %q", req.Protocol)}
	}
	if !validRepoName(req.Repo) {
		return req, errInvalid("invalid export repo")
	}
	if len(req.Refs) == 0 {
		req.Refs = []string{"master"}
	}
	req.Refs = uniqueSorted(req.Refs)
	if len(req.Refs) == 0 || len(req.Refs) > 128 {
		return req, errInvalid("export refs must be between 1 and 128")
	}
	for _, r := range req.Refs {
		if !validRefName(r) {
			return req, errInvalid("invalid export ref %q", r)
		}
	}
	evidence, err := normalizeEvidenceClasses(req.Evidence)
	if err != nil {
		return req, err
	}
	req.Evidence = evidence
	if len(req.KnownCommits) > 100000 {
		return req, &Error{Code: CodeBoundsExceeded, Message: "knownCommits exceeds 100000 entries"}
	}
	for id, digest := range req.KnownCommits {
		if !validCommitID(id) || !validAnchor(digest) {
			return req, errInvalid("invalid known commit entry")
		}
	}
	return req, nil
}

// CreateExportFor authenticates, snapshots, pins, and signs an immutable
// export manifest. It allocates durable source sequence/pin state only; no
// source repository, ref, job, or promotion data is modified.
func (s *Service) CreateExportFor(token, destInstallationID string, req client.ReplicationExportRequest) ([]byte, error) {
	req, err := validateExportRequest(req)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, err := s.authenticateSourceLocked(token, destInstallationID)
	if err != nil {
		return nil, err
	}
	if err := authorizeRepoGrant(grant, req.Repo); err != nil {
		return nil, err
	}
	if err := authorizeRefsGrant(grant, req.Refs); err != nil {
		return nil, err
	}
	if err := authorizeEvidenceGrant(grant, req.Evidence); err != nil {
		return nil, err
	}
	if err := s.ensureRoot(); err != nil {
		return nil, err
	}
	inst, err := s.ensureInstallationLocked()
	if err != nil {
		return nil, err
	}
	// Bounded active pin count.
	now := s.clock()
	activePins := 0
	for _, id := range s.listJSONIDsLocked("pins") {
		var p pinRecord
		if ok, _ := readJSONFile(s.pinPath(id), &p); ok {
			if exp, ok := parseRFC3339(p.ExpiresAt); ok && now.Before(exp) {
				activePins++
			}
		}
	}
	if activePins >= s.limits.MaxPinCount {
		return nil, &Error{Code: CodeQuotaExceeded, Message: "source pin limit reached", Status: http.StatusRequestEntityTooLarge}
	}
	// Source refs/heads.
	refs, err := s.store.BranchRefs(req.Repo)
	if err != nil {
		return nil, &Error{Code: CodeRepoNotFound, Message: fmt.Sprintf("source repository %q not found", req.Repo), Status: http.StatusNotFound}
	}
	headByRef := map[string]string{}
	for _, r := range refs {
		headByRef[r.Branch] = r.Head
	}
	st, err := s.loadSourceStateLocked()
	if err != nil {
		return nil, err
	}
	seq := st.NextSequence[req.Repo] + 1
	manifest := client.ReplicationManifest{
		SchemaVersion:  client.ReplicationSchemaVersion,
		Protocol:       client.ReplicationProtocol,
		ExportID:       fmt.Sprintf("exp-%s-%06d", inst.InstallationID, seq),
		InstallationID: inst.InstallationID,
		Sequence:       seq,
		CreatedAt:      s.stamp(),
		PinID:          "pin-" + randomHex(16),
	}
	pinTTL := s.pinTTL
	if pinTTL > s.limits.MaxPinTTL {
		pinTTL = s.limits.MaxPinTTL
	}
	manifest.PinExpiresAt = nowString(now.Add(pinTTL))

	repoOut := client.ReplicationManifestRepo{
		Repo:       req.Repo,
		Refs:       []client.ReplicationRefObservation{},
		Commits:    []client.ReplicationManifestCommit{},
		Evidence:   []client.ReplicationEvidenceItem{},
		Blobs:      []client.ReplicationBlobSpec{},
		Tombstones: []client.ReplicationTombstone{},
	}
	recordCache := map[string]*client.ReplicationCommitRecord{}
	blobSizes := map[string]uint64{}
	blobList := []client.ReplicationBlobSpec{}
	includeCommits := map[string]client.ReplicationManifestCommit{}
	var totalCommits int
	var gapSeen = map[string]bool{}
	addGap := func(g client.ReplicationGap) {
		key := g.Code + "\x00" + g.Subject
		if gapSeen[key] {
			return
		}
		gapSeen[key] = true
		repoOut.Gaps = append(repoOut.Gaps, g)
	}

	loadSourceRecord := func(id string) (*client.ReplicationCommitRecord, error) {
		if rec, ok := recordCache[id]; ok {
			return rec, nil
		}
		srec, err := s.store.LoadCommit(req.Repo, id)
		if err != nil {
			return nil, err
		}
		conv, err := CommitRecordFromStore(srec)
		if err != nil {
			return nil, err
		}
		if err := ValidateCommitRecord(conv, req.Repo); err != nil {
			return nil, err
		}
		recordCache[id] = &conv
		return &conv, nil
	}

	// Walk the closure from each requested ref head, loading every
	// reachable origin record into the view-resolution cache first.
	// Destination-known commits with matching digests are not re-exported,
	// but their ancestry is still loaded so views of new descendants
	// resolve against the full origin namespace.
	visited := map[string]bool{}
	var queue []string
	for _, ref := range req.Refs {
		head, ok := headByRef[ref]
		if !ok || head == "" {
			addGap(client.ReplicationGap{Code: "ref_missing", Subject: ref, Message: "requested source ref does not exist"})
			continue
		}
		queue = append(queue, head)
	}
	includeOrder := []string{}
	includeSet := map[string]bool{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if visited[id] {
			continue
		}
		visited[id] = true
		if !validCommitID(id) {
			addGap(client.ReplicationGap{Code: "invalid_commit_ref", Subject: id, Message: "invalid commit id"})
			continue
		}
		rec, err := loadSourceRecord(id)
		if err != nil {
			addGap(client.ReplicationGap{Code: "missing_commit", Subject: id, Message: "referenced commit is unavailable at the source"})
			continue
		}
		digest, err := CommitRecordDigest(*rec)
		if err != nil {
			return nil, err
		}
		if knownDigest, known := req.KnownCommits[id]; known && knownDigest == digest {
			// Destination already has this commit complete; do not re-export.
			// Still traverse its ancestry so source views resolve.
		} else if !rec.Finished {
			addGap(client.ReplicationGap{Code: "unfinished_commit", Subject: id, Message: "only finished commits are exportable"})
		} else if !includeSet[id] {
			includeSet[id] = true
			includeOrder = append(includeOrder, id)
		}
		if rec.ParentID != "" && !visited[rec.ParentID] {
			queue = append(queue, rec.ParentID)
		}
		for _, p := range rec.Provenance {
			if !visited[p] {
				queue = append(queue, p)
			}
		}
	}
	sort.Strings(includeOrder)
	for _, id := range includeOrder {
		rec := recordCache[id]
		if rec == nil {
			continue
		}
		digest, err := CommitRecordDigest(*rec)
		if err != nil {
			return nil, err
		}
		files, viewDigest, gaps, _, err := ResolveViewFiles(recordCache, id, func(sha string) string { return s.store.ObjectPath(sha) })
		if err != nil {
			return nil, err
		}
		for _, g := range gaps {
			key := g.Code + "\x00" + g.Subject
			if !gapSeen[key] {
				gapSeen[key] = true
				repoOut.Gaps = append(repoOut.Gaps, g)
			}
		}
		canonicalRec, err := CanonicalJSON(*rec)
		if err != nil {
			return nil, err
		}
		mc := client.ReplicationManifestCommit{
			Commit:       id,
			RecordDigest: digest,
			ViewDigest:   viewDigest,
			Record:       canonicalRec,
			Finished:     rec.Finished,
			Empty:        rec.Empty,
			Parent:       rec.ParentID,
			Provenance:   append([]string(nil), rec.Provenance...),
			Files:        files,
			CreatedAt:    rec.CreatedAt,
		}
		includeCommits[id] = mc
		totalCommits++
		if totalCommits > s.limits.MaxCommits {
			return nil, &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("export commit count exceeds %d", s.limits.MaxCommits), Status: http.StatusRequestEntityTooLarge}
		}
		for _, op := range rec.Ops {
			if op.Delete {
				continue
			}
			if op.Size > uint64(s.limits.MaxBlobBytes) {
				return nil, &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("blob size exceeds maxBlobBytes %d", s.limits.MaxBlobBytes), Status: http.StatusRequestEntityTooLarge}
			}
			if prev, ok := blobSizes[op.SHA]; ok {
				if prev != op.Size {
					return nil, &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("source blob %s size mismatch across ops", op.SHA)}
				}
				continue
			}
			info, statErr := os.Stat(s.store.ObjectPath(op.SHA))
			if statErr != nil || info.Size() != int64(op.Size) {
				return nil, &Error{Code: CodeEvidenceIncomplete, Message: fmt.Sprintf("source blob %s unavailable for commit %s", op.SHA, id), Status: http.StatusInternalServerError}
			}
			blobSizes[op.SHA] = op.Size
			blobList = append(blobList, client.ReplicationBlobSpec{SHA256: op.SHA, Size: op.Size})
		}
	}
	commitIDs := append([]string(nil), includeOrder...)
	for _, id := range commitIDs {
		repoOut.Commits = append(repoOut.Commits, includeCommits[id])
	}
	sort.Slice(blobList, func(i, j int) bool { return blobList[i].SHA256 < blobList[j].SHA256 })
	repoOut.Blobs = blobList

	// Ref observations.
	st.LastHeads[req.Repo] = ensureMap(st.LastHeads[req.Repo])
	for _, ref := range req.Refs {
		head, ok := headByRef[ref]
		if !ok || head == "" {
			continue
		}
		if _, included := includeCommits[head]; !included {
			if knownDigest, known := req.KnownCommits[head]; known {
				// Head unchanged and destination already has it; still emit
				// the observation so sequences/cursors advance.
				_ = knownDigest
			} else {
				// Head may be a missing/unfinished commit gap; skip obs.
				continue
			}
		}
		prior := st.LastHeads[req.Repo][ref]
		obsID := "obs-" + SHA256Hex([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d\x00%s", inst.InstallationID, req.Repo, ref, seq, head)))[:32]
		repoOut.Refs = append(repoOut.Refs, client.ReplicationRefObservation{
			Name:          ref,
			Head:          head,
			ObservationID: obsID,
			Sequence:      seq,
			PriorHead:     prior,
		})
	}
	// Source-side signed tombstones (local origin only).
	tombIDs, _ := listJSONFiles(s.path("tombstones", inst.InstallationID))
	for _, id := range tombIDs {
		var t client.ReplicationTombstone
		ok, err := readJSONFile(s.tombstonePath(inst.InstallationID, id), &t)
		if err != nil {
			return nil, err
		}
		if ok && t.Repo == req.Repo && t.OriginInstallationID == inst.InstallationID {
			// A tombstone with a sequence beyond this manifest cannot be
			// included; allocation ordering prevents this in practice.
			if t.Sequence <= seq {
				repoOut.Tombstones = append(repoOut.Tombstones, t)
			}
		}
	}
	sort.Slice(repoOut.Tombstones, func(i, j int) bool { return repoOut.Tombstones[i].TombstoneID < repoOut.Tombstones[j].TombstoneID })

	// Optional evidence: assessments tied to included commits' managed job
	// ids when the requested scope allows assessments.
	evidenceSeen := map[string]bool{}
	if evidenceAllowed(req.Evidence, "assessment") {
		for _, id := range commitIDs {
			rec := includeCommits[id]
			var cr client.ReplicationCommitRecord
			if err := json.Unmarshal(rec.Record, &cr); err != nil {
				continue
			}
			if cr.ManagedJobID == "" {
				continue
			}
			jobID := cr.ManagedJobID
			if !validSafeID(jobID, 128) {
				addGap(client.ReplicationGap{Code: "evidence_invalid", Subject: jobID, Message: "managed job id is not a safe evidence id"})
				continue
			}
			key := "assessment\x00" + jobID
			if evidenceSeen[key] {
				continue
			}
			evidenceSeen[key] = true
			p := filepath.Join(s.stateDir, stateinventory.RootAssessments, jobID+".json")
			b, rerr := os.ReadFile(p)
			if rerr != nil {
				addGap(client.ReplicationGap{Code: "evidence_unavailable", Subject: jobID, Message: "origin assessment evidence is unavailable"})
				continue
			}
			var schema struct {
				SchemaVersion int `json:"schemaVersion"`
			}
			_ = json.Unmarshal(b, &schema)
			repoOut.Evidence = append(repoOut.Evidence, client.ReplicationEvidenceItem{
				Kind:          "assessment",
				ID:            jobID,
				Digest:        DigestAnchor(b),
				Size:          int64(len(b)),
				SchemaVersion: schema.SchemaVersion,
			})
		}
	}
	sort.Slice(repoOut.Evidence, func(i, j int) bool {
		if repoOut.Evidence[i].Kind != repoOut.Evidence[j].Kind {
			return repoOut.Evidence[i].Kind < repoOut.Evidence[j].Kind
		}
		return repoOut.Evidence[i].ID < repoOut.Evidence[j].ID
	})
	// Bounds check manifest totals.
	var totalBytes int64
	for _, b := range repoOut.Blobs {
		totalBytes += int64(b.Size)
	}
	for _, e := range repoOut.Evidence {
		totalBytes += e.Size
		if e.Size > s.limits.MaxBlobBytes {
			return nil, &Error{Code: CodeQuotaExceeded, Message: "evidence exceeds source size bound", Status: http.StatusRequestEntityTooLarge}
		}
	}
	if len(repoOut.Commits) > s.limits.MaxCommits {
		return nil, &Error{Code: CodeQuotaExceeded, Message: "export commits exceed source bound", Status: http.StatusRequestEntityTooLarge}
	}
	if len(repoOut.Blobs)+len(repoOut.Evidence) > s.limits.MaxObjects {
		return nil, &Error{Code: CodeQuotaExceeded, Message: "export objects exceed source bound", Status: http.StatusRequestEntityTooLarge}
	}
	if len(repoOut.Evidence) > s.limits.MaxEvidence {
		return nil, &Error{Code: CodeQuotaExceeded, Message: "export evidence exceeds source bound", Status: http.StatusRequestEntityTooLarge}
	}
	if totalBytes > s.limits.MaxBytes {
		return nil, &Error{Code: CodeQuotaExceeded, Message: "export bytes exceed source bound", Status: http.StatusRequestEntityTooLarge}
	}
	manifest.Limits = client.ReplicationManifestLimits{
		Bytes:    totalBytes,
		Objects:  len(repoOut.Blobs) + len(repoOut.Evidence),
		Commits:  len(repoOut.Commits),
		Evidence: len(repoOut.Evidence),
	}
	manifest.Repos = []client.ReplicationManifestRepo{repoOut}
	keyID, priv, err := s.activeSigningKeyLocked()
	if err != nil {
		return nil, err
	}
	if err := SignManifest(priv, keyID, &manifest); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > s.limits.MaxManifestBytes {
		return nil, &Error{Code: CodeQuotaExceeded, Message: fmt.Sprintf("manifest size %d exceeds maxManifestBytes %d", len(raw), s.limits.MaxManifestBytes), Status: http.StatusRequestEntityTooLarge}
	}
	// Persist the allocated sequence before issuing any immutable export
	// record so a crash can never reuse an export id/manifest path.
	st.NextSequence[req.Repo] = seq
	if err := s.saveSourceStateLocked(st); err != nil {
		return nil, err
	}
	// Durable pin + immutable manifest (checkpoint before issuing).
	pinEvidence := append([]client.ReplicationEvidenceItem(nil), repoOut.Evidence...)
	pin := pinRecord{
		SchemaVersion:      client.ReplicationSchemaVersion,
		PinID:              manifest.PinID,
		ExportID:           manifest.ExportID,
		InstallationID:     inst.InstallationID,
		PeerInstallationID: destInstallationID,
		Repo:               req.Repo,
		Digests:            append([]client.ReplicationBlobSpec(nil), repoOut.Blobs...),
		Evidence:           pinEvidence,
		CreatedAt:          manifest.CreatedAt,
		ExpiresAt:          manifest.PinExpiresAt,
	}
	if err := writeJSONAtomic(s.pinPath(pin.PinID), pin); err != nil {
		return nil, err
	}
	if err := writeBytesAtomic(s.exportPath(manifest.ExportID), raw); err != nil {
		return nil, err
	}
	for _, obs := range repoOut.Refs {
		if st.LastHeads[req.Repo] == nil {
			st.LastHeads[req.Repo] = map[string]string{}
		}
		st.LastHeads[req.Repo][obs.Name] = obs.Head
	}
	if err := s.saveSourceStateLocked(st); err != nil {
		return nil, err
	}
	return raw, nil
}

func ensureMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// ManifestFor authenticates and returns immutable manifest bytes.
func (s *Service) ManifestFor(token, destInstallationID, exportID string) ([]byte, error) {
	if !validSafeID(exportID, 256) {
		return nil, errInvalid("invalid export id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, err := s.authenticateSourceLocked(token, destInstallationID)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.exportPath(exportID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errNotFound("manifest %s not found", exportID)
		}
		return nil, err
	}
	var m client.ReplicationManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, &Error{Code: CodeManifestInvalid, Message: "stored manifest is corrupt"}
	}
	if len(m.Repos) != 1 {
		return nil, &Error{Code: CodeManifestInvalid, Message: "stored manifest is corrupt"}
	}
	if err := authorizeRepoGrant(grant, m.Repos[0].Repo); err != nil {
		return nil, err
	}
	return b, nil
}

func (s *Service) findActivePinForBlobLocked(grant storedGrant, destID, sha string) (pinRecord, error) {
	now := s.clock()
	pinIDs := s.listJSONIDsLocked("pins")
	var expiredMatch bool
	for _, id := range pinIDs {
		var p pinRecord
		ok, err := readJSONFile(s.pinPath(id), &p)
		if err != nil || !ok {
			continue
		}
		if p.PeerInstallationID != "" && destID != "" && p.PeerInstallationID != destID {
			continue
		}
		if authorizeRepoGrant(grant, p.Repo) != nil {
			continue
		}
		found := false
		for _, d := range p.Digests {
			if d.SHA256 == sha {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		exp, ok := parseRFC3339(p.ExpiresAt)
		if !ok || !now.Before(exp) {
			expiredMatch = true
			continue
		}
		return p, nil
	}
	if expiredMatch {
		return pinRecord{}, &Error{Code: CodePinExpired, Message: "source pin for object has expired", Status: http.StatusConflict}
	}
	return pinRecord{}, &Error{Code: CodeForbidden, Message: "object is not covered by an active export pin", Status: http.StatusForbidden}
}

// AuthorizeBlob resolves an allowed pinned blob to its local CAS path/size.
func (s *Service) AuthorizeBlob(token, destInstallationID, sha string) (string, int64, error) {
	if !validSHA256(sha) {
		return "", 0, &Error{Code: CodePathInvalid, Message: "invalid blob digest"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, err := s.authenticateSourceLocked(token, destInstallationID)
	if err != nil {
		return "", 0, err
	}
	p, err := s.findActivePinForBlobLocked(grant, destInstallationID, sha)
	if err != nil {
		return "", 0, err
	}
	var want uint64
	for _, d := range p.Digests {
		if d.SHA256 == sha {
			want = d.Size
		}
	}
	path := s.store.ObjectPath(sha)
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, &Error{Code: CodePinExpired, Message: "pinned source object is unavailable", Status: http.StatusNotFound}
	}
	if uint64(info.Size()) != want {
		return "", 0, &Error{Code: CodeSizeMismatch, Message: "pinned source object size mismatch", Status: http.StatusConflict}
	}
	return path, info.Size(), nil
}

// sourceEvidencePath resolves supported allowlisted evidence kinds under the
// source state directory.
func (s *Service) sourceEvidencePath(kind, id string) (string, error) {
	if !validSafeID(id, 128) && kind != "contract" {
		return "", errInvalid("invalid evidence id")
	}
	switch kind {
	case "assessment":
		if !validSafeID(id, 128) {
			return "", errInvalid("invalid assessment id")
		}
		return filepath.Join(s.stateDir, stateinventory.RootAssessments, id+".json"), nil
	case "promotion":
		if !validSafeID(id, 128) {
			return "", errInvalid("invalid promotion id")
		}
		return filepath.Join(s.stateDir, stateinventory.RootPromotions, id+".json"), nil
	case "contract":
		at := strings.LastIndexByte(id, '@')
		if at <= 0 || at == len(id)-1 {
			return "", errInvalid("contract evidence id must be name@version")
		}
		name, ver := id[:at], id[at+1:]
		if !validRepoName(name) {
			return "", errInvalid("invalid contract evidence name")
		}
		for _, r := range ver {
			if r < '0' || r > '9' {
				return "", errInvalid("invalid contract evidence version")
			}
		}
		return filepath.Join(s.stateDir, stateinventory.RootContracts, name, "versions", ver+".json"), nil
	}
	return "", &Error{Code: CodeForbidden, Message: "unsupported evidence kind", Status: http.StatusForbidden}
}

// EvidenceFor authenticates, checks pin coverage, and returns evidence bytes.
func (s *Service) EvidenceFor(token, destInstallationID, kind, id string) ([]byte, error) {
	nk, ok := normalizeEvidenceClass(kind)
	if !ok {
		return nil, &Error{Code: CodeForbidden, Message: "unsupported evidence kind", Status: http.StatusForbidden}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, err := s.authenticateSourceLocked(token, destInstallationID)
	if err != nil {
		return nil, err
	}
	if !evidenceAllowed(grant.Evidence, nk) {
		return nil, &Error{Code: CodeForbidden, Message: "grant does not allow the requested evidence class", Status: http.StatusForbidden}
	}
	now := s.clock()
	var expiredMatch bool
	for _, pid := range s.listJSONIDsLocked("pins") {
		var p pinRecord
		ok, err := readJSONFile(s.pinPath(pid), &p)
		if err != nil || !ok {
			continue
		}
		if p.PeerInstallationID != "" && destInstallationID != "" && p.PeerInstallationID != destInstallationID {
			continue
		}
		if authorizeRepoGrant(grant, p.Repo) != nil {
			continue
		}
		var item *client.ReplicationEvidenceItem
		for i := range p.Evidence {
			if normalizeKind(p.Evidence[i].Kind) == nk && p.Evidence[i].ID == id {
				item = &p.Evidence[i]
				break
			}
		}
		if item == nil {
			continue
		}
		exp, ok := parseRFC3339(p.ExpiresAt)
		if !ok || !now.Before(exp) {
			expiredMatch = true
			continue
		}
		path, err := s.sourceEvidencePath(nk, id)
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, &Error{Code: CodePinExpired, Message: "pinned source evidence is unavailable", Status: http.StatusNotFound}
		}
		if DigestAnchor(b) != item.Digest || int64(len(b)) != item.Size {
			return nil, &Error{Code: CodeDigestMismatch, Message: "source evidence changed since export"}
		}
		return b, nil
	}
	if expiredMatch {
		return nil, &Error{Code: CodePinExpired, Message: "source pin for evidence has expired", Status: http.StatusConflict}
	}
	return nil, &Error{Code: CodeForbidden, Message: "evidence is not covered by an active export pin", Status: http.StatusForbidden}
}

func normalizeKind(kind string) string {
	if n, ok := normalizeEvidenceClass(kind); ok {
		return n
	}
	return kind
}

// RenewPinFor extends a bounded pin lease for an active export.
func (s *Service) RenewPinFor(token, destInstallationID, pinID string) (client.ReplicationPinLease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	grant, err := s.authenticateSourceLocked(token, destInstallationID)
	if err != nil {
		return client.ReplicationPinLease{}, err
	}
	p, err := s.loadPinLocked(pinID)
	if err != nil {
		return client.ReplicationPinLease{}, err
	}
	if err := authorizeRepoGrant(grant, p.Repo); err != nil {
		return client.ReplicationPinLease{}, err
	}
	if p.PeerInstallationID != "" && destInstallationID != "" && p.PeerInstallationID != destInstallationID {
		return client.ReplicationPinLease{}, &Error{Code: CodeForbidden, Message: "pin belongs to another peer installation", Status: http.StatusForbidden}
	}
	now := s.clock()
	if oldExp, ok := parseRFC3339(p.ExpiresAt); !ok || !now.Before(oldExp) {
		return client.ReplicationPinLease{}, &Error{Code: CodePinExpired, Message: "pin lease has expired and cannot be renewed", Status: http.StatusConflict}
	}
	created, ok := parseRFC3339(p.CreatedAt)
	if !ok {
		created = now
	}
	maxExp := created.Add(s.limits.MaxPinTTL)
	newExp := now.Add(s.pinTTL)
	if newExp.After(maxExp) {
		newExp = maxExp
	}
	if !newExp.After(now) {
		return client.ReplicationPinLease{}, &Error{Code: CodePinExpired, Message: "pin lease cannot be extended", Status: http.StatusConflict}
	}
	p.ExpiresAt = nowString(newExp)
	p.RenewedAt = nowString(now)
	if err := writeJSONAtomic(s.pinPath(p.PinID), p); err != nil {
		return client.ReplicationPinLease{}, err
	}
	return client.ReplicationPinLease{
		SchemaVersion: client.ReplicationSchemaVersion,
		PinID:         p.PinID,
		ExportID:      p.ExportID,
		ExpiresAt:     p.ExpiresAt,
	}, nil
}

// ReplicationBlobSHAs returns blob digests protected by replication state:
// unique non-deleted ops in destination replica revision records, active
// source pin digests, and immutable source export manifests already covered
// by pins. Expired pins are excluded.
func (s *Service) ReplicationBlobSHAs() []string {
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	add := func(sha string) {
		if validSHA256(sha) {
			seen[sha] = true
		}
	}
	// Destination replica revisions.
	origins, _ := os.ReadDir(s.path("revisions"))
	for _, o := range origins {
		if !o.IsDir() || !validInstallationID(o.Name()) {
			continue
		}
		repos, _ := os.ReadDir(s.path("revisions", o.Name()))
		for _, rp := range repos {
			if !rp.IsDir() || !validRepoName(rp.Name()) {
				continue
			}
			ids, _ := listJSONFiles(s.path("revisions", o.Name(), rp.Name()))
			for _, id := range ids {
				var r client.ReplicationRevision
				ok, err := readJSONFile(s.revisionPath(o.Name(), rp.Name(), id), &r)
				if err != nil || !ok {
					continue
				}
				for _, op := range r.Record.Ops {
					if !op.Delete {
						add(op.SHA)
					}
				}
			}
		}
	}
	// Active source pins.
	pinIDs, _ := listJSONFiles(s.path("pins"))
	for _, id := range pinIDs {
		var p pinRecord
		ok, err := readJSONFile(s.pinPath(id), &p)
		if err != nil || !ok {
			continue
		}
		if exp, ok := parseRFC3339(p.ExpiresAt); ok && now.Before(exp) {
			for _, d := range p.Digests {
				add(d.SHA256)
			}
		}
	}
	out := make([]string, 0, len(seen))
	for sha := range seen {
		out = append(out, sha)
	}
	sort.Strings(out)
	return out
}

// SourcePinCount reports active and expired pin counts for status/tests.
func (s *Service) SourcePinCounts() (active, expired int) {
	now := s.clock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.listJSONIDsLocked("pins") {
		var p pinRecord
		ok, err := readJSONFile(s.pinPath(id), &p)
		if err != nil || !ok {
			continue
		}
		if exp, ok := parseRFC3339(p.ExpiresAt); ok && now.Before(exp) {
			active++
		} else {
			expired++
		}
	}
	return
}

// ReferencedBlobSHAs scans replication state under stateDir without
// creating identity or mutating state. It is safe for retention/GC planning.
func ReferencedBlobSHAs(stateDir string, now time.Time) []string {
	s := &Service{stateDir: stateDir, root: filepath.Join(stateDir, rootName), now: func() time.Time { return now }}
	return s.ReplicationBlobSHAs()
}
