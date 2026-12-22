package replication

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	"sandman/client"
	"sandman/internal/store"
)

// CommitRecordFromStore converts a store commit record into the replicated
// wire record using its JSON shape (the store converts legacy file/deleted
// records to ordered ops on load).
func CommitRecordFromStore(rec *store.CommitRec) (client.ReplicationCommitRecord, error) {
	if rec == nil {
		return client.ReplicationCommitRecord{}, fmt.Errorf("nil commit record")
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return client.ReplicationCommitRecord{}, err
	}
	var out client.ReplicationCommitRecord
	if err := json.Unmarshal(b, &out); err != nil {
		return client.ReplicationCommitRecord{}, err
	}
	return out, nil
}

// CommitRecordDigest returns the canonical record digest anchor.
func CommitRecordDigest(rec client.ReplicationCommitRecord) (string, error) {
	b, err := CanonicalJSON(rec)
	if err != nil {
		return "", err
	}
	return DigestAnchor(b), nil
}

// ValidateCommitRecord checks structural fields of a replicated commit record.
func ValidateCommitRecord(rec client.ReplicationCommitRecord, expectedRepo string) error {
	if !validCommitID(rec.ID) {
		return errInvalid("commit id %q is not 16 lowercase hex", rec.ID)
	}
	if !validRepoName(rec.Repo) {
		return errInvalid("commit record repo %q is invalid", rec.Repo)
	}
	if expectedRepo != "" && rec.Repo != expectedRepo {
		return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s repo %q does not match manifest repo %q", rec.ID, rec.Repo, expectedRepo)}
	}
	if rec.Branch != "" && !validRefName(rec.Branch) {
		return errInvalid("commit %s branch %q is invalid", rec.ID, rec.Branch)
	}
	if rec.ParentID != "" && !validCommitID(rec.ParentID) {
		return errInvalid("commit %s parent id %q is invalid", rec.ID, rec.ParentID)
	}
	for _, p := range rec.Provenance {
		if !validCommitID(p) {
			return errInvalid("commit %s provenance id %q is invalid", rec.ID, p)
		}
	}
	for i, op := range rec.Ops {
		if !validPathName(op.Path) {
			return &Error{Code: CodePathInvalid, Message: fmt.Sprintf("commit %s op %d path is invalid", rec.ID, i)}
		}
		if op.Delete {
			if op.SHA != "" || op.Size != 0 {
				return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s delete op at %q carries content", rec.ID, op.Path)}
			}
			continue
		}
		if !validSHA256(op.SHA) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s op at %q has invalid content digest", rec.ID, op.Path)}
		}
	}
	return nil
}

// ViewPart is one ordered contribution to a resolved path.
type ViewPart struct {
	SHA       string
	Size      uint64
	Overwrite bool
}

// ResolveViewParts resolves a commit's accumulated ordered parts using only
// the provided origin-namespace commit records. Missing ancestors yield an
// explicit gap and complete=false; the partial view still reflects available
// records only when callers request best-effort resolution.
func ResolveViewParts(records map[string]*client.ReplicationCommitRecord, commitID string) (parts map[string][]ViewPart, gaps []client.ReplicationGap, complete bool) {
	complete = true
	var chain []*client.ReplicationCommitRecord
	seen := map[string]bool{}
	cur := commitID
	for cur != "" {
		if seen[cur] {
			gaps = append(gaps, client.ReplicationGap{Code: "ancestry_cycle", Subject: cur, Message: "commit ancestry contains a cycle"})
			complete = false
			break
		}
		seen[cur] = true
		rec, ok := records[cur]
		if !ok {
			gaps = append(gaps, client.ReplicationGap{Code: "missing_ancestor", Subject: cur, Message: "referenced commit record is not present in the origin replica namespace"})
			complete = false
			break
		}
		if rec.Empty {
			chain = nil
			break
		}
		chain = append(chain, rec)
		if rec.ParentID == "" {
			break
		}
		cur = rec.ParentID
	}
	parts = map[string][]ViewPart{}
	for i := len(chain) - 1; i >= 0; i-- {
		for _, op := range chain[i].Ops {
			if op.Delete {
				delete(parts, op.Path)
				continue
			}
			if op.Overwrite {
				parts[op.Path] = []ViewPart{{SHA: op.SHA, Size: op.Size, Overwrite: true}}
				continue
			}
			parts[op.Path] = append(parts[op.Path], ViewPart{SHA: op.SHA, Size: op.Size})
		}
	}
	return parts, gaps, complete
}

// ResolveViewFiles computes the resolved view manifest and replica-view-v1
// digest for a commit from origin-namespace records and CAS blob paths.
// Missing blobs are a closure failure (never silently skipped).
func ResolveViewFiles(records map[string]*client.ReplicationCommitRecord, commitID string, blobPath func(sha string) string) ([]client.ReplicationFile, string, []client.ReplicationGap, bool, error) {
	parts, gaps, complete := ResolveViewParts(records, commitID)
	paths := make([]string, 0, len(parts))
	for p := range parts {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	files := make([]client.ReplicationFile, 0, len(paths))
	for _, p := range paths {
		h := sha256.New()
		var total uint64
		for _, part := range parts[p] {
			if part.Overwrite {
				h.Reset()
				total = 0
			}
			f, err := os.Open(blobPath(part.SHA))
			if err != nil {
				return nil, "", gaps, false, &Error{Code: CodeEvidenceIncomplete, Message: fmt.Sprintf("blob %s referenced by %s is unavailable", part.SHA, commitID), Status: 400}
			}
			n, err := io.Copy(h, f)
			ferr := f.Close()
			if err != nil || ferr != nil {
				return nil, "", gaps, false, &Error{Code: CodeEvidenceIncomplete, Message: fmt.Sprintf("blob %s referenced by %s is unreadable", part.SHA, commitID), Status: 400}
			}
			if uint64(n) != part.Size {
				return nil, "", gaps, false, &Error{Code: CodeSizeMismatch, Message: fmt.Sprintf("blob %s size mismatch for %s", part.SHA, commitID), Status: 400}
			}
			total += uint64(n)
		}
		files = append(files, client.ReplicationFile{Path: p, SHA256: hex.EncodeToString(h.Sum(nil)), Size: total})
	}
	digest, err := ComputeViewDigest(files)
	if err != nil {
		return nil, "", gaps, false, err
	}
	return files, digest, gaps, complete, nil
}

// ComputeViewDigest computes replica-view-v1 over sorted resolved entries.
func ComputeViewDigest(files []client.ReplicationFile) (string, error) {
	entries := append([]client.ReplicationFile(nil), files...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	if entries == nil {
		entries = []client.ReplicationFile{}
	}
	payload := struct {
		Version string                   `json:"version"`
		Entries []client.ReplicationFile `json:"entries"`
	}{Version: "replica-view-v1", Entries: entries}
	b, err := CanonicalJSON(payload)
	if err != nil {
		return "", err
	}
	return DigestAnchor(b), nil
}

// ValidateViewFiles checks canonical sorted/unique path and blob fields.
func ValidateViewFiles(files []client.ReplicationFile) error {
	if len(files) > 1_000_000 {
		return &Error{Code: CodeBoundsExceeded, Message: "resolved view exceeds file bound"}
	}
	prev := ""
	folded := map[string]bool{}
	for _, f := range files {
		if !validPathName(f.Path) {
			return &Error{Code: CodePathInvalid, Message: fmt.Sprintf("invalid resolved view path %q", f.Path)}
		}
		if f.Path <= prev {
			return &Error{Code: CodeManifestInvalid, Message: "resolved view paths are not sorted/unique"}
		}
		prev = f.Path
		lower := stringsLower(f.Path)
		if folded[lower] {
			return &Error{Code: CodePathInvalid, Message: fmt.Sprintf("case-colliding path %q", f.Path)}
		}
		folded[lower] = true
		if !validSHA256(f.SHA256) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("invalid resolved view digest for %q", f.Path)}
		}
	}
	return nil
}

func stringsLower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// ManifestDigest computes the canonical signed-payload digest.
func ManifestDigest(m client.ReplicationManifest) (string, error) {
	payload, err := canonicalWithoutField(m, "signature")
	if err != nil {
		return "", err
	}
	return DigestAnchor(payload), nil
}

// SignManifest signs the canonical manifest payload in place.
func SignManifest(priv ed25519.PrivateKey, keyID string, m *client.ReplicationManifest) error {
	payload, err := canonicalWithoutField(*m, "signature")
	if err != nil {
		return err
	}
	sig, err := signPayload(priv, keyID, payload)
	if err != nil {
		return err
	}
	m.Signature = sig
	return nil
}

// DecodeManifest strictly decodes manifest JSON (no unknown fields, no
// trailing data).
func DecodeManifest(raw []byte) (client.ReplicationManifest, error) {
	var m client.ReplicationManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("decode manifest: %v", err)}
	}
	if err := ensureEOF(dec); err != nil {
		return m, &Error{Code: CodeManifestInvalid, Message: "manifest contains trailing data"}
	}
	return m, nil
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return fmt.Errorf("trailing JSON value")
	}
	return err
}

// VerifyManifest checks schema/protocol/signature against pinned keys and
// returns the canonical manifest digest.
func VerifyManifest(keys []client.ReplicationPinnedKey, m client.ReplicationManifest) (string, error) {
	if m.SchemaVersion != client.ReplicationSchemaVersion {
		if m.SchemaVersion > client.ReplicationSchemaVersion {
			return "", &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("manifest schemaVersion %d is newer than supported %d", m.SchemaVersion, client.ReplicationSchemaVersion)}
		}
		return "", &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("unsupported manifest schemaVersion %d", m.SchemaVersion)}
	}
	if m.Protocol != client.ReplicationProtocol {
		return "", &Error{Code: CodeProtocolUnsupported, Message: fmt.Sprintf("unsupported protocol %q", m.Protocol)}
	}
	payload, err := canonicalWithoutField(m, "signature")
	if err != nil {
		return "", err
	}
	if err := verifyPayload(keys, m.Signature, payload); err != nil {
		return "", err
	}
	return DigestAnchor(payload), nil
}

func tombstoneSignedPayload(t client.ReplicationTombstone) ([]byte, error) {
	t.ReceivedAt = ""
	t.ApplyState = ""
	return canonicalWithoutField(t, "signature")
}

// TombstoneDigest returns the canonical signed-payload digest of a tombstone.
func TombstoneDigest(t client.ReplicationTombstone) (string, error) {
	payload, err := tombstoneSignedPayload(t)
	if err != nil {
		return "", err
	}
	return DigestAnchor(payload), nil
}

// SignTombstone signs a tombstone in place.
func SignTombstone(priv ed25519.PrivateKey, keyID string, t *client.ReplicationTombstone) error {
	payload, err := tombstoneSignedPayload(*t)
	if err != nil {
		return err
	}
	sig, err := signPayload(priv, keyID, payload)
	if err != nil {
		return err
	}
	t.Signature = sig
	return nil
}

// VerifyTombstone checks signature and origin binding for a tombstone.
func VerifyTombstone(keys []client.ReplicationPinnedKey, expectedOrigin string, t client.ReplicationTombstone) (string, error) {
	if t.SchemaVersion != client.ReplicationSchemaVersion {
		return "", &Error{Code: CodeManifestInvalid, Message: "unsupported tombstone schemaVersion"}
	}
	if !validInstallationID(t.OriginInstallationID) || t.OriginInstallationID != expectedOrigin {
		return "", &Error{Code: CodeManifestInvalid, Message: "tombstone origin does not match manifest origin"}
	}
	if !validSafeID(t.TombstoneID, 128) || !validRepoName(t.Repo) || !validTombstoneTarget(t.Target.Kind) {
		return "", &Error{Code: CodeManifestInvalid, Message: "tombstone identity is invalid"}
	}
	if t.Sequence <= 0 {
		return "", &Error{Code: CodeManifestInvalid, Message: "tombstone sequence must be positive"}
	}
	payload, err := tombstoneSignedPayload(t)
	if err != nil {
		return "", err
	}
	if err := verifyPayload(keys, t.Signature, payload); err != nil {
		return "", err
	}
	return DigestAnchor(payload), nil
}

// VerifyDescriptor checks the signed source descriptor against a pinned peer.
func VerifyDescriptor(peer client.ReplicationPeer, desc client.ReplicationDescriptor) error {
	if desc.SchemaVersion != client.ReplicationSchemaVersion {
		return &Error{Code: CodeSchemaUnsupported, Message: "descriptor schemaVersion unsupported"}
	}
	if desc.Protocol != client.ReplicationProtocol {
		return &Error{Code: CodeProtocolUnsupported, Message: "descriptor protocol unsupported"}
	}
	if desc.Installation.InstallationID != peer.InstallationID {
		return &Error{Code: CodeKeyMismatch, Message: "descriptor installation id does not match enrolled peer"}
	}
	foundProtocol := false
	for _, p := range desc.Installation.Protocols {
		if p == client.ReplicationProtocol {
			foundProtocol = true
		}
	}
	if !foundProtocol {
		return &Error{Code: CodeProtocolUnsupported, Message: "source does not advertise sandman-replication/1"}
	}
	payload, err := canonicalWithoutField(desc, "signature")
	if err != nil {
		return err
	}
	if err := verifyPayload(peer.PinnedKeys, desc.Signature, payload); err != nil {
		return err
	}
	// The descriptor must also publicly present the pinned key the signature
	// was made with: a key that verifies but is absent from the record is a
	// trust anomaly.
	for _, k := range desc.Installation.Keys {
		if k.KeyID == desc.Signature.KeyID {
			if k.Alg != "ed25519" {
				return &Error{Code: CodeKeyMismatch, Message: "descriptor key algorithm mismatch"}
			}
			fp, ferr := KeyFingerprint(k.Alg, k.PublicKey)
			if ferr != nil || !constantStringEq(fp, k.Fingerprint) {
				return &Error{Code: CodeKeyMismatch, Message: "descriptor key fingerprint mismatch"}
			}
			for _, pk := range peer.PinnedKeys {
				if pk.KeyID == k.KeyID && constantStringEq(pk.Fingerprint, k.Fingerprint) && constantStringEq(pk.PublicKey, k.PublicKey) {
					return nil
				}
			}
			return &Error{Code: CodeKeyMismatch, Message: "descriptor key does not match enrolled pinned key"}
		}
	}
	return &Error{Code: CodeKeyMismatch, Message: "descriptor signature key is absent from installation record"}
}

// DecodeDescriptor strictly decodes descriptor bytes.
func DecodeDescriptor(raw []byte) (client.ReplicationDescriptor, error) {
	var d client.ReplicationDescriptor
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return d, &Error{Code: CodeManifestInvalid, Message: "decode descriptor failed"}
	}
	if err := ensureEOF(dec); err != nil {
		return d, &Error{Code: CodeManifestInvalid, Message: "descriptor contains trailing data"}
	}
	return d, nil
}

// ValidateManifestBasic performs scope/path/signature-independent structural
// validation before a destination plans transfer.
func ValidateManifestBasic(m client.ReplicationManifest, expectedRepo string) error {
	if len(m.Repos) != 1 {
		return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("manifest must contain exactly one repository, got %d", len(m.Repos))}
	}
	repo := m.Repos[0]
	if !validRepoName(repo.Repo) || repo.Repo != expectedRepo {
		return &Error{Code: CodeManifestInvalid, Message: "manifest repository scope mismatch"}
	}
	if !validSafeID(m.ExportID, 256) {
		return &Error{Code: CodeManifestInvalid, Message: "invalid manifest export id"}
	}
	if m.Sequence <= 0 {
		return &Error{Code: CodeManifestInvalid, Message: "manifest sequence must be positive"}
	}
	if _, ok := parseRFC3339(m.CreatedAt); !ok {
		return &Error{Code: CodeManifestInvalid, Message: "manifest createdAt invalid"}
	}
	if _, ok := parseRFC3339(m.PinExpiresAt); !ok {
		return &Error{Code: CodeManifestInvalid, Message: "manifest pinExpiresAt invalid"}
	}
	commitSeen := map[string]bool{}
	commitIDs := map[string]bool{}
	for _, c := range repo.Commits {
		if !validCommitID(c.Commit) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("invalid commit id %q", c.Commit)}
		}
		if commitSeen[c.Commit] {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("duplicate commit %s in manifest", c.Commit)}
		}
		commitSeen[c.Commit] = true
		commitIDs[c.Commit] = true
		if !validAnchor(c.RecordDigest) || !validAnchor(c.ViewDigest) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s has invalid digest anchors", c.Commit)}
		}
		if len(c.Record) == 0 {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s is missing its record", c.Commit)}
		}
		var rec client.ReplicationCommitRecord
		if err := json.Unmarshal(c.Record, &rec); err != nil {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s record is unreadable", c.Commit)}
		}
		if err := ValidateCommitRecord(rec, repo.Repo); err != nil {
			return err
		}
		if rec.ID != c.Commit {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s record id %s mismatch", c.Commit, rec.ID)}
		}
		if rec.ParentID != c.Parent {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s parent mismatch", c.Commit)}
		}
		if len(rec.Provenance) != len(c.Provenance) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s provenance mismatch", c.Commit)}
		}
		for i := range rec.Provenance {
			if rec.Provenance[i] != c.Provenance[i] {
				return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s provenance mismatch", c.Commit)}
			}
		}
		if rec.Finished != c.Finished || rec.Empty != c.Empty {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s state mismatch", c.Commit)}
		}
		if rec.CreatedAt != c.CreatedAt {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s createdAt mismatch", c.Commit)}
		}
		digest, err := CommitRecordDigest(rec)
		if err != nil {
			return err
		}
		if digest != c.RecordDigest {
			return &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("commit %s record digest mismatch", c.Commit)}
		}
		if err := ValidateViewFiles(c.Files); err != nil {
			return err
		}
		computed, err := ComputeViewDigest(c.Files)
		if err != nil {
			return err
		}
		if computed != c.ViewDigest {
			return &Error{Code: CodeDigestMismatch, Message: fmt.Sprintf("commit %s view digest mismatch", c.Commit)}
		}
	}
	blobSeen := map[string]uint64{}
	for _, b := range repo.Blobs {
		if !validSHA256(b.SHA256) {
			return &Error{Code: CodeManifestInvalid, Message: "manifest blob digest invalid"}
		}
		if _, dup := blobSeen[b.SHA256]; dup {
			return &Error{Code: CodeManifestInvalid, Message: "duplicate manifest blob"}
		}
		blobSeen[b.SHA256] = b.Size
	}
	for _, c := range repo.Commits {
		var rec client.ReplicationCommitRecord
		if err := json.Unmarshal(c.Record, &rec); err != nil {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s record is unreadable", c.Commit)}
		}
		for _, op := range rec.Ops {
			if op.Delete {
				continue
			}
			if sz, ok := blobSeen[op.SHA]; !ok || sz != op.Size {
				return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("commit %s references blob %s absent or mismatched in manifest", c.Commit, op.SHA)}
			}
		}
	}
	refSeen := map[string]bool{}
	for _, r := range repo.Refs {
		if !validRefName(r.Name) {
			return &Error{Code: CodeManifestInvalid, Message: "manifest ref name invalid"}
		}
		if refSeen[r.Name] {
			return &Error{Code: CodeManifestInvalid, Message: "duplicate manifest ref"}
		}
		refSeen[r.Name] = true
		if !validCommitID(r.Head) || !commitIDs[r.Head] {
			// The head may be a previously-replicated commit omitted from
			// this incremental manifest; closure verification checks it
			// against existing replica records later.
			if !validCommitID(r.Head) {
				return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("ref %s head is not a commit id", r.Name)}
			}
		}
		if !validSafeID(r.ObservationID, 128) {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("ref %s observation id invalid", r.Name)}
		}
		if r.Sequence <= 0 || r.Sequence > m.Sequence {
			return &Error{Code: CodeManifestInvalid, Message: fmt.Sprintf("ref %s sequence %d is invalid for manifest sequence %d", r.Name, r.Sequence, m.Sequence)}
		}
	}
	for _, e := range repo.Evidence {
		kind, ok := normalizeEvidenceClass(e.Kind)
		if !ok || !validSafeID(e.ID, 128) || !validAnchor(e.Digest) || e.Size < 0 {
			return &Error{Code: CodeManifestInvalid, Message: "manifest evidence entry is invalid"}
		}
		if kind == "evaluation" || kind == "quality" {
			// selected path stores these as opaque evidence when present
		}
	}
	return nil
}
