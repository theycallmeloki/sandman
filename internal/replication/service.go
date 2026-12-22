package replication

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
)

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("replication: crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func validSecretRef(s string) bool {
	return validRepoName(s)
}

func normalizePeer(p client.ReplicationPeer) (client.ReplicationPeer, error) {
	if p.SchemaVersion == 0 {
		p.SchemaVersion = client.ReplicationSchemaVersion
	}
	if p.SchemaVersion != client.ReplicationSchemaVersion {
		return p, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("unsupported peer schemaVersion %d", p.SchemaVersion)}
	}
	if !validInstallationID(p.InstallationID) {
		return p, errInvalid("invalid peer installationId")
	}
	if p.PeerID == "" {
		p.PeerID = "peer-" + p.InstallationID
	}
	if !validPeerID(p.PeerID) {
		return p, errInvalid("invalid peerId")
	}
	if err := validateEndpoint(p.Endpoint); err != nil {
		return p, err
	}
	if p.TokenSecretRef != "" && !validSecretRef(p.TokenSecretRef) {
		return p, errInvalid("invalid tokenSecretRef")
	}
	if len(p.PinnedKeys) == 0 || len(p.PinnedKeys) > 8 {
		return p, errInvalid("peer must pin between 1 and 8 keys")
	}
	seen := map[string]bool{}
	for i := range p.PinnedKeys {
		k := &p.PinnedKeys[i]
		if k.Alg == "" {
			k.Alg = "ed25519"
		}
		if !validKeyID(k.KeyID) {
			return p, errInvalid("invalid pinned key id")
		}
		if seen[k.KeyID] {
			return p, errInvalid("duplicate pinned key id %q", k.KeyID)
		}
		seen[k.KeyID] = true
		if k.Alg != "ed25519" {
			return p, errInvalid("pinned key algorithm must be ed25519")
		}
		fp, err := KeyFingerprint(k.Alg, k.PublicKey)
		if err != nil {
			return p, errInvalid("invalid pinned public key for %s", k.KeyID)
		}
		if k.Fingerprint == "" {
			k.Fingerprint = fp
		} else if !constantStringEq(fp, k.Fingerprint) {
			return p, &Error{Code: CodeKeyMismatch, Message: fmt.Sprintf("pinned key %s fingerprint does not match public key", k.KeyID), Status: http.StatusBadRequest}
		}
		if k.ValidFrom != "" {
			if _, ok := parseRFC3339(k.ValidFrom); !ok {
				return p, errInvalid("invalid pinned key validFrom")
			}
		}
	}
	switch p.TLS.Mode {
	case "", "system-ca", "pinned-cert":
	default:
		return p, errInvalid("unsupported TLS mode %q", p.TLS.Mode)
	}
	if p.TLS.Mode == "pinned-cert" {
		if !validSHA256(strings.ToLower(p.TLS.PinnedCertSHA256)) {
			return p, errInvalid("pinned-cert TLS mode requires a 64-hex pinnedCertSha256")
		}
		p.TLS.PinnedCertSHA256 = strings.ToLower(p.TLS.PinnedCertSHA256)
	}
	if len(p.TLS.CAFile) > 1024 {
		return p, errInvalid("TLS caFile exceeds bound")
	}
	return p, nil
}

// EnrollPeer pins a source installation/key out of band. There is no trust
// on first use: the operator supplies installation id, public key, and
// fingerprint, and a mismatched fingerprint or differing re-enrollment is
// refused.
func (s *Service) EnrollPeer(peer client.ReplicationPeer) (client.ReplicationPeer, error) {
	peer, err := normalizePeer(peer)
	if err != nil {
		return client.ReplicationPeer{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRoot(); err != nil {
		return client.ReplicationPeer{}, err
	}
	var existing client.ReplicationPeer
	ok, err := readJSONFile(s.peerPath(peer.PeerID), &existing)
	if err != nil {
		return client.ReplicationPeer{}, err
	}
	if ok {
		if existing.InstallationID != peer.InstallationID || !samePinnedKeys(existing.PinnedKeys, peer.PinnedKeys) {
			return client.ReplicationPeer{}, &Error{Code: CodeKeyMismatch, Message: "peer identity or pinned keys differ from the enrolled record"}
		}
		if existing.RevokedAt != "" {
			return existing, nil
		}
		if peer.Endpoint != "" {
			existing.Endpoint = peer.Endpoint
		}
		if peer.TokenSecretRef != "" {
			existing.TokenSecretRef = peer.TokenSecretRef
		}
		if peer.TLS.Mode != "" {
			existing.TLS = peer.TLS
		}
		// Idempotent identical enrollment or explicit endpoint/token repair.
		if err := writeJSONAtomic(s.peerPath(peer.PeerID), existing); err != nil {
			return client.ReplicationPeer{}, err
		}
		return existing, nil
	}
	// Refuse a second peer pinned to the same installation under a different id.
	for _, id := range s.listJSONIDsLocked("peers") {
		var p client.ReplicationPeer
		ok, _ := readJSONFile(s.peerPath(id), &p)
		if ok && p.InstallationID == peer.InstallationID && p.PeerID != peer.PeerID {
			return client.ReplicationPeer{}, &Error{Code: CodeMappingConflict, Message: "installation is already enrolled under another peerId"}
		}
	}
	if peer.CreatedAt == "" {
		peer.CreatedAt = s.stamp()
	}
	if err := writeJSONAtomic(s.peerPath(peer.PeerID), peer); err != nil {
		return client.ReplicationPeer{}, err
	}
	return peer, nil
}

func samePinnedKeys(a, b []client.ReplicationPinnedKey) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		found := false
		for _, y := range b {
			if x.KeyID == y.KeyID && x.PublicKey == y.PublicKey && constantStringEq(x.Fingerprint, y.Fingerprint) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (s *Service) listJSONIDsLocked(kind string) []string {
	ids, _ := listJSONFiles(s.path(kind))
	return ids
}

// ListPeers returns enrolled peers in deterministic order.
func (s *Service) ListPeers() ([]client.ReplicationPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.listJSONIDsLocked("peers")
	out := make([]client.ReplicationPeer, 0, len(ids))
	for _, id := range ids {
		var p client.ReplicationPeer
		ok, err := readJSONFile(s.peerPath(id), &p)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

// GetPeer returns one enrolled peer.
func (s *Service) GetPeer(id string) (client.ReplicationPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadPeerLocked(id)
}

// RevokePeer revokes a peer and its pinned keys; future syncs fail closed.
func (s *Service) RevokePeer(id string) (client.ReplicationPeer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.loadPeerLocked(id)
	if err != nil {
		return p, err
	}
	if p.RevokedAt != "" {
		return p, nil
	}
	p.RevokedAt = s.stamp()
	for i := range p.PinnedKeys {
		p.PinnedKeys[i].Revoked = true
	}
	if err := writeJSONAtomic(s.peerPath(p.PeerID), p); err != nil {
		return p, err
	}
	return p, nil
}

// storedGrant is the source-side grant record; only the token hash is
// persisted, never the token value.
type storedGrant struct {
	SchemaVersion      int      `json:"schemaVersion"`
	ID                 string   `json:"id"`
	PeerInstallationID string   `json:"peerInstallationId,omitempty"`
	TokenSecretRef     string   `json:"tokenSecretRef,omitempty"`
	TokenHash          string   `json:"tokenHash"`
	Repos              []string `json:"repos"`
	Refs               []string `json:"refs,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	ExpiresAt          string   `json:"expiresAt,omitempty"`
	Revoked            bool     `json:"revoked,omitempty"`
	CreatedAt          string   `json:"createdAt,omitempty"`
}

func (g storedGrant) public() client.ReplicationGrant {
	return client.ReplicationGrant{
		SchemaVersion:      g.SchemaVersion,
		ID:                 g.ID,
		PeerInstallationID: g.PeerInstallationID,
		TokenSecretRef:     g.TokenSecretRef,
		Repos:              append([]string(nil), g.Repos...),
		Refs:               append([]string(nil), g.Refs...),
		Evidence:           append([]string(nil), g.Evidence...),
		ExpiresAt:          g.ExpiresAt,
		Revoked:            g.Revoked,
		CreatedAt:          g.CreatedAt,
	}
}

func (s *Service) grantPath(id string) string { return s.path("grants", id+".json") }

// CreateGrant creates a scoped read-only source grant. The token value is
// resolved from a source secret and only its SHA-256 hash is stored.
func (s *Service) CreateGrant(req client.ReplicationGrantRequest) (client.ReplicationGrant, error) {
	if req.SchemaVersion != 0 && req.SchemaVersion != client.ReplicationSchemaVersion {
		return client.ReplicationGrant{}, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("unsupported grant schemaVersion %d", req.SchemaVersion)}
	}
	if req.TokenSecretRef == "" || !validSecretRef(req.TokenSecretRef) {
		return client.ReplicationGrant{}, errInvalid("tokenSecretRef is required and must name a valid secret")
	}
	if len(req.Repos) == 0 {
		return client.ReplicationGrant{}, errInvalid("grant must scope at least one repository")
	}
	repos := uniqueSorted(req.Repos)
	for _, r := range repos {
		if !validRepoName(r) {
			return client.ReplicationGrant{}, errInvalid("invalid grant repository %q", r)
		}
	}
	for _, r := range req.Refs {
		if !validRefName(r) {
			return client.ReplicationGrant{}, errInvalid("invalid grant ref %q", r)
		}
	}
	refs := uniqueSorted(req.Refs)
	evidence, err := normalizeEvidenceClasses(req.Evidence)
	if err != nil {
		return client.ReplicationGrant{}, err
	}
	if req.PeerInstallationID != "" && !validInstallationID(req.PeerInstallationID) {
		return client.ReplicationGrant{}, errInvalid("invalid grant peerInstallationId")
	}
	if req.ExpiresAt != "" {
		if _, ok := parseRFC3339(req.ExpiresAt); !ok {
			return client.ReplicationGrant{}, errInvalid("invalid grant expiresAt")
		}
	}
	id := req.ID
	if id == "" {
		id = "grant-" + randomHex(16)
	}
	if !validGrantID(id) {
		return client.ReplicationGrant{}, errInvalid("invalid grant id")
	}
	if s.secrets == nil {
		return client.ReplicationGrant{}, &Error{Code: CodeSecretUnavailable, Message: "source secret resolver is unavailable"}
	}
	data, err := s.secrets(req.TokenSecretRef)
	if err != nil {
		return client.ReplicationGrant{}, &Error{Code: CodeSecretUnavailable, Message: fmt.Sprintf("secret %q is unavailable on the source", req.TokenSecretRef)}
	}
	token := strings.TrimSpace(data["token"])
	if token == "" && len(data) == 1 {
		for _, v := range data {
			token = strings.TrimSpace(v)
		}
	}
	if token == "" {
		return client.ReplicationGrant{}, &Error{Code: CodeSecretUnavailable, Message: fmt.Sprintf("secret %q does not contain a token value", req.TokenSecretRef)}
	}
	hash := tokenHash(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRoot(); err != nil {
		return client.ReplicationGrant{}, err
	}
	var existing storedGrant
	ok, err := readJSONFile(s.grantPath(id), &existing)
	if err != nil {
		return client.ReplicationGrant{}, err
	}
	if ok {
		if existing.TokenHash == hash && strings.Join(uniqueSorted(existing.Repos), ",") == strings.Join(repos, ",") &&
			strings.Join(uniqueSorted(existing.Refs), ",") == strings.Join(refs, ",") &&
			strings.Join(uniqueSorted(existing.Evidence), ",") == strings.Join(evidence, ",") &&
			existing.PeerInstallationID == req.PeerInstallationID && existing.ExpiresAt == req.ExpiresAt {
			return existing.public(), nil
		}
		return client.ReplicationGrant{}, &Error{Code: CodeIdempotencyConflict, Message: "grant id already exists with different scope or token"}
	}
	g := storedGrant{
		SchemaVersion:      client.ReplicationSchemaVersion,
		ID:                 id,
		PeerInstallationID: req.PeerInstallationID,
		TokenSecretRef:     req.TokenSecretRef,
		TokenHash:          hash,
		Repos:              repos,
		Refs:               refs,
		Evidence:           evidence,
		ExpiresAt:          req.ExpiresAt,
		CreatedAt:          s.stamp(),
	}
	if err := writeJSONAtomicMode(s.grantPath(id), g, 0o600); err != nil {
		return client.ReplicationGrant{}, err
	}
	return g.public(), nil
}

// ListGrants returns public grant metadata (never token hashes).
func (s *Service) ListGrants() ([]client.ReplicationGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.listJSONIDsLocked("grants")
	out := make([]client.ReplicationGrant, 0, len(ids))
	for _, id := range ids {
		var g storedGrant
		ok, err := readJSONFile(s.grantPath(id), &g)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, g.public())
		}
	}
	return out, nil
}

// DeleteGrant removes (revokes) a grant.
func (s *Service) DeleteGrant(id string) error {
	if !validGrantID(id) {
		return errInvalid("invalid grant id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := removeFileIgnore(s.grantPath(id)); err != nil {
		return err
	}
	return nil
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func normalizeLink(l client.ReplicationLink) (client.ReplicationLink, error) {
	if l.SchemaVersion == 0 {
		l.SchemaVersion = client.ReplicationSchemaVersion
	}
	if l.SchemaVersion != client.ReplicationSchemaVersion {
		return l, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("unsupported link schemaVersion %d", l.SchemaVersion)}
	}
	if !validLinkID(l.ID) {
		return l, errInvalid("link id is required and must be a safe identifier")
	}
	if l.Direction == "" {
		l.Direction = "pull"
	}
	if l.Direction != "pull" {
		return l, errInvalid("only destination-initiated pull links are supported")
	}
	if len(l.Repos) == 0 || len(l.Repos) > 128 {
		return l, errInvalid("link must map between 1 and 128 repositories")
	}
	seenSource := map[string]bool{}
	seenReplica := map[string]bool{}
	for i := range l.Repos {
		m := &l.Repos[i]
		if !validRepoName(m.SourceRepo) {
			return l, errInvalid("invalid sourceRepo %q", m.SourceRepo)
		}
		if m.Replica == "" {
			m.Replica = m.SourceRepo
		}
		if !validRepoName(m.Replica) {
			return l, errInvalid("invalid replica name %q", m.Replica)
		}
		if seenSource[m.SourceRepo] {
			return l, errInvalid("duplicate sourceRepo mapping %q", m.SourceRepo)
		}
		if seenReplica[m.Replica] {
			return l, errInvalid("duplicate replica mapping %q", m.Replica)
		}
		seenSource[m.SourceRepo] = true
		seenReplica[m.Replica] = true
		if len(m.Refs) == 0 {
			m.Refs = []string{"master"}
		}
		m.Refs = uniqueSorted(m.Refs)
		for _, r := range m.Refs {
			if !validRefName(r) {
				return l, errInvalid("invalid ref %q", r)
			}
		}
		ev, err := normalizeEvidenceClasses(m.Evidence)
		if err != nil {
			return l, err
		}
		m.Evidence = ev
	}
	if l.Policy.OnIdentityConflict == "" {
		l.Policy.OnIdentityConflict = "reject"
	}
	if l.Policy.OnIdentityConflict != "reject" {
		return l, errInvalid("policy.onIdentityConflict must be reject")
	}
	if l.Policy.OnDivergence == "" {
		l.Policy.OnDivergence = "stop"
	}
	if l.Policy.OnDivergence != "stop" {
		return l, errInvalid("policy.onDivergence must be stop")
	}
	if l.Policy.OnTombstone == "" {
		l.Policy.OnTombstone = "retain"
	}
	switch l.Policy.OnTombstone {
	case "retain", "mark-unavailable", "purge-after-grace":
	default:
		return l, errInvalid("policy.onTombstone must be retain, mark-unavailable, or purge-after-grace")
	}
	lim, err := normalizeLimits(l.Limits)
	if err != nil {
		return l, err
	}
	l.Limits = lim
	if l.Retry.MaxAttempts == 0 {
		l.Retry.MaxAttempts = 6
	}
	if l.Retry.MaxAttempts < 1 || l.Retry.MaxAttempts > 10 {
		return l, errInvalid("retry.maxAttempts must be within 1..10")
	}
	if l.Retry.InitialBackoff == "" {
		l.Retry.InitialBackoff = "2s"
	}
	if l.Retry.MaxBackoff == "" {
		l.Retry.MaxBackoff = "10m"
	}
	ib, err := time.ParseDuration(l.Retry.InitialBackoff)
	if err != nil || ib <= 0 {
		return l, errInvalid("retry.initialBackoff must be a positive duration")
	}
	mb, err := time.ParseDuration(l.Retry.MaxBackoff)
	if err != nil || mb <= 0 || mb < ib {
		return l, errInvalid("retry.maxBackoff must be a positive duration >= initialBackoff")
	}
	timeout, _, err := normalizeTimeout(l.Limits.Timeout)
	if err != nil {
		return l, err
	}
	l.Limits.Timeout = timeout
	return l, nil
}

func (s *Service) linkPath(id string) string { return s.path("links", id+".json") }

// CreateLink validates and stores a destination pull link. Mapping conflicts
// (two links mapping the same origin repo/replica) fail closed.
func (s *Service) CreateLink(link client.ReplicationLink) (client.ReplicationLink, error) {
	link, err := normalizeLink(link)
	if err != nil {
		return client.ReplicationLink{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRoot(); err != nil {
		return client.ReplicationLink{}, err
	}
	var peer client.ReplicationPeer
	if link.PeerID != "" {
		peer, err = s.loadPeerLocked(link.PeerID)
		if err != nil {
			return client.ReplicationLink{}, err
		}
		if link.PeerInstallationID != "" && link.PeerInstallationID != peer.InstallationID {
			return client.ReplicationLink{}, &Error{Code: CodeKeyMismatch, Message: "link peerInstallationId does not match enrolled peer"}
		}
		link.PeerInstallationID = peer.InstallationID
		link.PeerID = peer.PeerID
	} else if link.PeerInstallationID != "" {
		if !validInstallationID(link.PeerInstallationID) {
			return client.ReplicationLink{}, errInvalid("invalid peerInstallationId")
		}
		found := false
		for _, id := range s.listJSONIDsLocked("peers") {
			var p client.ReplicationPeer
			ok, _ := readJSONFile(s.peerPath(id), &p)
			if ok && p.InstallationID == link.PeerInstallationID {
				peer = p
				link.PeerID = p.PeerID
				found = true
				break
			}
		}
		if !found {
			return client.ReplicationLink{}, &Error{Code: CodePeerUnknown, Message: "no enrolled peer matches peerInstallationId"}
		}
	} else {
		return client.ReplicationLink{}, errInvalid("peerId or peerInstallationId is required")
	}
	if peer.RevokedAt != "" {
		return client.ReplicationLink{}, &Error{Code: CodePeerRevoked, Message: fmt.Sprintf("peer %s is revoked", peer.PeerID)}
	}
	var existing client.ReplicationLink
	ok, err := readJSONFile(s.linkPath(link.ID), &existing)
	if err != nil {
		return client.ReplicationLink{}, err
	}
	if ok {
		if sameLinkConfig(existing, link) {
			return existing, nil
		}
		return client.ReplicationLink{}, &Error{Code: CodeMappingConflict, Message: fmt.Sprintf("link %s already exists with different configuration", link.ID)}
	}
	// Exclusive mapping: one origin repository/replica per link.
	for _, id := range s.listJSONIDsLocked("links") {
		var other client.ReplicationLink
		ok, _ := readJSONFile(s.linkPath(id), &other)
		if !ok {
			continue
		}
		if other.PeerInstallationID != link.PeerInstallationID {
			continue
		}
		for _, om := range other.Repos {
			for _, nm := range link.Repos {
				if om.SourceRepo == nm.SourceRepo || om.Replica == nm.Replica {
					return client.ReplicationLink{}, &Error{Code: CodeMappingConflict, Message: fmt.Sprintf("link %s conflicts with link %s mapping for origin repository %s", link.ID, other.ID, nm.SourceRepo)}
				}
			}
		}
	}
	if link.CreatedAt == "" {
		link.CreatedAt = s.stamp()
	}
	if err := writeJSONAtomic(s.linkPath(link.ID), link); err != nil {
		return client.ReplicationLink{}, err
	}
	return link, nil
}

func sameLinkConfig(a, b client.ReplicationLink) bool {
	ac, bc := a, b
	ac.CreatedAt, bc.CreatedAt = "", ""
	ab, _ := json.Marshal(ac)
	bb, _ := json.Marshal(bc)
	return string(ab) == string(bb)
}

// ListLinks returns configured links in deterministic order.
func (s *Service) ListLinks() ([]client.ReplicationLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.listJSONIDsLocked("links")
	out := make([]client.ReplicationLink, 0, len(ids))
	for _, id := range ids {
		var l client.ReplicationLink
		ok, err := readJSONFile(s.linkPath(id), &l)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, l)
		}
	}
	return out, nil
}

// GetLink returns one link.
func (s *Service) GetLink(id string) (client.ReplicationLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLinkLocked(id)
}

// SetLinkEnabled enables or disables a link.
func (s *Service) SetLinkEnabled(id string, enabled bool) (client.ReplicationLink, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.loadLinkLocked(id)
	if err != nil {
		return l, err
	}
	l.Enabled = enabled
	if err := writeJSONAtomic(s.linkPath(l.ID), l); err != nil {
		return l, err
	}
	return l, nil
}

// CreateTombstone creates a signed source-side retirement record.
func (s *Service) CreateTombstone(t client.ReplicationTombstone) (client.ReplicationTombstone, error) {
	if t.SchemaVersion == 0 {
		t.SchemaVersion = client.ReplicationSchemaVersion
	}
	if t.SchemaVersion != client.ReplicationSchemaVersion {
		return t, &Error{Code: CodeSchemaUnsupported, Message: "unsupported tombstone schemaVersion"}
	}
	if !validRepoName(t.Repo) {
		return t, errInvalid("invalid tombstone repo")
	}
	if !validTombstoneTarget(t.Target.Kind) {
		return t, errInvalid("tombstone target kind must be ref, commit, or tag")
	}
	switch t.Target.Kind {
	case "ref", "tag":
		if !validRefName(t.Target.Name) {
			return t, errInvalid("invalid tombstone target name")
		}
		if t.Target.Commit != "" {
			return t, errInvalid("ref/tag tombstone must not carry a commit")
		}
	case "commit":
		if !validCommitID(t.Target.Commit) || t.Target.Name != "" {
			return t, errInvalid("commit tombstone must carry a 16-hex commit id")
		}
	}
	if strings.TrimSpace(t.TombstoneID) == "" {
		t.TombstoneID = "tomb-" + randomHex(16)
	}
	if !validSafeID(t.TombstoneID, 128) {
		return t, errInvalid("invalid tombstoneId")
	}
	if len(t.Reason) > 256 {
		return t, errInvalid("tombstone reason exceeds bound")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ensureRoot(); err != nil {
		return t, err
	}
	inst, err := s.ensureInstallationLocked()
	if err != nil {
		return t, err
	}
	if t.OriginInstallationID == "" {
		t.OriginInstallationID = inst.InstallationID
	}
	if t.OriginInstallationID != inst.InstallationID {
		return t, errInvalid("source tombstone origin must be the local installation")
	}
	if existing, ok, err := s.loadTombstoneLocked(t.OriginInstallationID, t.TombstoneID); err != nil {
		return t, err
	} else if ok {
		od, _ := TombstoneDigest(existing)
		nd, _ := TombstoneDigest(t)
		if od == nd {
			return existing, nil
		}
		return t, &Error{Code: CodeTombstoneConflict, Message: "tombstone id already exists with different content"}
	}
	st, err := s.loadSourceStateLocked()
	if err != nil {
		return t, err
	}
	seq := st.NextSequence[t.Repo] + 1
	st.NextSequence[t.Repo] = seq
	t.Sequence = seq
	if t.RequestedAt == "" {
		t.RequestedAt = s.stamp()
	} else if _, ok := parseRFC3339(t.RequestedAt); !ok {
		return t, errInvalid("invalid tombstone requestedAt")
	}
	keyID, priv, err := s.activeSigningKeyLocked()
	if err != nil {
		return t, err
	}
	if err := s.saveSourceStateLocked(st); err != nil {
		return t, err
	}
	if err := SignTombstone(priv, keyID, &t); err != nil {
		return t, err
	}
	if err := writeJSONAtomic(s.tombstonePath(t.OriginInstallationID, t.TombstoneID), t); err != nil {
		return t, err
	}
	return t, nil
}

// ListTombstones lists local tombstone records (source- and destination-side).
func (s *Service) ListTombstones() ([]client.ReplicationTombstone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []client.ReplicationTombstone{}
	origins, err := os.ReadDir(s.path("tombstones"))
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, o := range origins {
		if !o.IsDir() || !validInstallationID(o.Name()) {
			continue
		}
		ids, _ := listJSONFiles(s.path("tombstones", o.Name()))
		for _, id := range ids {
			var t client.ReplicationTombstone
			ok, err := readJSONFile(s.tombstonePath(o.Name(), id), &t)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, t)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OriginInstallationID != out[j].OriginInstallationID {
			return out[i].OriginInstallationID < out[j].OriginInstallationID
		}
		return out[i].TombstoneID < out[j].TombstoneID
	})
	return out, nil
}

// Revision returns one replica revision, overlaying tombstone visibility.
func (s *Service) Revision(origin, repo, commit string) (client.ReplicationRevision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok, err := s.loadRevisionLocked(origin, repo, commit)
	if err != nil {
		return r, err
	}
	if !ok {
		return r, errNotFound("replica revision %s/%s@%s not found", origin, repo, commit)
	}
	if !r.Tombstoned {
		if tomb, err := s.tombstoneTargetsCommitLocked(origin, repo, commit); err == nil && tomb {
			r.Tombstoned = true
		}
	}
	return r, nil
}

func (s *Service) tombstoneTargetsCommitLocked(origin, repo, commit string) (bool, error) {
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
		if t.Target.Kind == "commit" && t.Target.Commit == commit {
			return true, nil
		}
	}
	return false, nil
}

// Revisions lists replica revisions for one origin repository.
func (s *Service) Revisions(origin, repo string) ([]client.ReplicationRevision, error) {
	if !validInstallationID(origin) || !validRepoName(repo) {
		return nil, errInvalid("invalid origin or repo")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ids, err := listJSONFiles(s.path("revisions", origin, repo))
	if err != nil {
		return nil, err
	}
	out := make([]client.ReplicationRevision, 0, len(ids))
	for _, id := range ids {
		var r client.ReplicationRevision
		ok, err := readJSONFile(s.revisionPath(origin, repo, id), &r)
		if err != nil {
			return nil, err
		}
		if ok {
			if !r.Tombstoned {
				if tomb, _ := s.tombstoneTargetsCommitLocked(origin, repo, id); tomb {
					r.Tombstoned = true
				}
			}
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Commit < out[j].Commit })
	return out, nil
}

// Import returns one materialization provenance sidecar.
func (s *Service) Import(id string) (client.ReplicationImport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	imp, ok, err := s.loadImportLocked(id)
	if err != nil {
		return imp, err
	}
	if !ok {
		return imp, errNotFound("replication import %s not found", id)
	}
	return imp, nil
}

// LinkStatus builds the bounded operator status for a link.
func (s *Service) LinkStatus(linkID string) (client.ReplicationLinkStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	link, err := s.loadLinkLocked(linkID)
	if err != nil {
		return client.ReplicationLinkStatus{}, err
	}
	peer, err := s.loadPeerLocked(link.PeerID)
	if err != nil {
		// A link with a missing peer is still inspectable; surface empty peer.
		peer = client.ReplicationPeer{PeerID: link.PeerID, InstallationID: link.PeerInstallationID}
	}
	cur, err := s.loadCursorLocked(link.ID, link.PeerInstallationID)
	if err != nil {
		return client.ReplicationLinkStatus{}, err
	}
	out := client.ReplicationLinkStatus{
		SchemaVersion: client.ReplicationSchemaVersion,
		Link:          link,
		Peer:          peer,
		Cursors:       []client.ReplicationCursorStatus{},
		Refs:          []client.ReplicationRefState{},
		Tombstones:    []client.ReplicationTombstone{},
	}
	for _, m := range link.Repos {
		cr := cur.Repos[m.SourceRepo]
		out.Cursors = append(out.Cursors, client.ReplicationCursorStatus{
			SourceRepo:            m.SourceRepo,
			Replica:               m.Replica,
			LastSequence:          cr.LastSequence,
			LastManifestDigest:    cr.LastManifestDigest,
			LastSuccessfulAt:      cr.LastSuccessfulAt,
			LastAttemptAt:         cr.LastAttemptAt,
			LastVerifiedBlobCount: cr.LastVerifiedBlobCount,
			LastErrorCode:         cr.LastErrorCode,
			LastError:             cr.LastError,
		})
		if out.LastErrorCode == "" && cr.LastErrorCode != "" {
			out.LastErrorCode = cr.LastErrorCode
			out.LastError = cr.LastError
		}
		refs, err := s.listRefsLocked(link.PeerInstallationID, m.SourceRepo)
		if err != nil {
			return client.ReplicationLinkStatus{}, err
		}
		out.Refs = append(out.Refs, refs...)
		revs, err := s.listRevisionsLocked(link.PeerInstallationID, m.SourceRepo)
		if err != nil {
			return client.ReplicationLinkStatus{}, err
		}
		out.Revisions += len(revs)
	}
	tombs, err := s.tombstonesForOriginLocked(link.PeerInstallationID)
	if err != nil {
		return client.ReplicationLinkStatus{}, err
	}
	out.Tombstones = tombs
	out.StoredBytes = s.storedReplicaBytesLocked(link.PeerInstallationID, link.Repos)
	return out, nil
}

func (s *Service) listRefsLocked(origin, repo string) ([]client.ReplicationRefState, error) {
	if !validInstallationID(origin) || !validRepoName(repo) {
		return nil, nil
	}
	ids, err := listJSONFiles(s.path("refs", origin, repo))
	if err != nil {
		return nil, err
	}
	out := make([]client.ReplicationRefState, 0, len(ids))
	for _, id := range ids {
		var r client.ReplicationRefState
		ok, err := readJSONFile(s.refPath(origin, repo, id), &r)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out, nil
}

func (s *Service) listRevisionsLocked(origin, repo string) ([]client.ReplicationRevision, error) {
	if !validInstallationID(origin) || !validRepoName(repo) {
		return nil, nil
	}
	ids, err := listJSONFiles(s.path("revisions", origin, repo))
	if err != nil {
		return nil, err
	}
	out := make([]client.ReplicationRevision, 0, len(ids))
	for _, id := range ids {
		var r client.ReplicationRevision
		ok, err := readJSONFile(s.revisionPath(origin, repo, id), &r)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Service) tombstonesForOriginLocked(origin string) ([]client.ReplicationTombstone, error) {
	if !validInstallationID(origin) {
		return nil, nil
	}
	ids, err := listJSONFiles(s.path("tombstones", origin))
	if err != nil {
		return nil, err
	}
	out := make([]client.ReplicationTombstone, 0, len(ids))
	for _, id := range ids {
		var t client.ReplicationTombstone
		ok, err := readJSONFile(s.tombstonePath(origin, id), &t)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TombstoneID < out[j].TombstoneID })
	return out, nil
}

func (s *Service) storedReplicaBytesLocked(origin string, mappings []client.ReplicationRepoMapping) int64 {
	seen := map[string]bool{}
	var total int64
	for _, m := range mappings {
		revs, _ := s.listRevisionsLocked(origin, m.SourceRepo)
		for _, r := range revs {
			for _, op := range r.Record.Ops {
				if op.Delete || op.SHA == "" || seen[op.SHA] {
					continue
				}
				seen[op.SHA] = true
				total += int64(op.Size)
			}
			for _, e := range r.Evidence {
				total += e.Size
			}
		}
	}
	return total
}

// Overview returns aggregate local replication state for `replication status`.
func (s *Service) Overview() (client.ReplicationOverview, error) {
	inst, err := s.EnsureInstallation()
	if err != nil {
		return client.ReplicationOverview{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	peers, err := s.ListPeers()
	if err != nil {
		return client.ReplicationOverview{}, err
	}
	links, err := s.ListLinks()
	if err != nil {
		return client.ReplicationOverview{}, err
	}
	grants, err := s.ListGrants()
	if err != nil {
		return client.ReplicationOverview{}, err
	}
	out := client.ReplicationOverview{
		SchemaVersion: client.ReplicationSchemaVersion,
		Installation:  inst,
		Peers:         peers,
		Links:         links,
		Grants:        grants,
	}
	origins, _ := os.ReadDir(s.path("revisions"))
	seen := map[string]bool{}
	for _, o := range origins {
		if !o.IsDir() || !validInstallationID(o.Name()) {
			continue
		}
		repos, _ := os.ReadDir(s.path("revisions", o.Name()))
		for _, rp := range repos {
			if !rp.IsDir() || !validRepoName(rp.Name()) {
				continue
			}
			revs, _ := s.listRevisionsLocked(o.Name(), rp.Name())
			out.Revisions += len(revs)
			for _, r := range revs {
				for _, op := range r.Record.Ops {
					if op.Delete || op.SHA == "" || seen[op.SHA] {
						continue
					}
					seen[op.SHA] = true
					out.StoredBytes += int64(op.Size)
				}
			}
		}
	}
	imports, _ := listJSONFiles(s.path("imports"))
	out.Imports = len(imports)
	return out, nil
}

// cleanupStagingLocked removes staging subtrees whose journal is completed
// or whose session is older than stagingTTL.
func (s *Service) cleanupStagingLocked() {
	dir := s.path("staging")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := s.clock()
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		opID := e.Name()
		j, ok, _ := s.loadJournalLocked(opID)
		remove := false
		if ok && (j.State == "completed" || j.State == "expired") {
			remove = true
		}
		if !remove {
			info, err := e.Info()
			if err == nil && now.Sub(info.ModTime()) > s.stagingTTL {
				remove = true
			}
		}
		if remove {
			_ = os.RemoveAll(filepath.Join(dir, opID))
		}
	}
}
