package replication

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

const rootName = "replication"

// Options configures a replication service. Production leaves the test
// seams (Fault, clock, deterministic installation seed) unset.
type Options struct {
	StateDir       string
	Store          *store.Store
	Secrets        func(name string) (map[string]string, error)
	Now            func() time.Time
	InstallationID string
	SigningSeed    []byte
	SourceLimits   *SourceLimits
	Fault          func(step string) error
	OnEvent        func(kind string, fields map[string]any)
	StagingTTL     time.Duration
	PinTTL         time.Duration
	AdmissionCheck func() error
	HTTPClient     *http.Client
}

// Service owns the local replication state under <state>/replication and
// provides both source-side read/export and destination-side pull/apply
// operations. All methods are safe for concurrent use; per-link syncs are
// single-flight.
type Service struct {
	stateDir string
	root     string
	store    *store.Store
	secrets  func(string) (map[string]string, error)
	now      func() time.Time
	limits   SourceLimits

	faultMu sync.Mutex
	fault   func(string) error
	onEvent func(string, map[string]any)

	stagingTTL     time.Duration
	pinTTL         time.Duration
	admissionCheck func() error
	httpClient     *http.Client

	mu          sync.Mutex
	linkLocks   sync.Map
	installOpts installOptions
	// expiredStaging is cleaned opportunistically on reconcile/sync.
}

// NewService constructs a replication service rooted at stateDir/replication.
func NewService(stateDir string, opts Options) *Service {
	s := &Service{
		stateDir:       stateDir,
		root:           filepath.Join(stateDir, rootName),
		store:          opts.Store,
		secrets:        opts.Secrets,
		now:            opts.Now,
		limits:         defaultSourceLimits(),
		fault:          opts.Fault,
		onEvent:        opts.OnEvent,
		stagingTTL:     opts.StagingTTL,
		pinTTL:         opts.PinTTL,
		admissionCheck: opts.AdmissionCheck,
		httpClient:     opts.HTTPClient,
	}
	if opts.SourceLimits != nil {
		s.limits = *opts.SourceLimits
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.stagingTTL <= 0 {
		s.stagingTTL = 24 * time.Hour
	}
	if s.pinTTL <= 0 {
		s.pinTTL = time.Hour
	}
	if s.limits.MaxPinTTL <= 0 {
		s.limits.MaxPinTTL = 24 * time.Hour
	}
	if s.limits.MaxPinCount <= 0 {
		s.limits.MaxPinCount = 10000
	}
	if s.store == nil {
		s.store = store.New(stateDir)
	}
	s.installOpts = installOptions{
		installationID: opts.InstallationID,
		signingSeed:    append([]byte(nil), opts.SigningSeed...),
	}
	return s
}

type installOptions struct {
	installationID string
	signingSeed    []byte
}

// BaseDir returns the replication state root.
func (s *Service) BaseDir() string { return s.root }

// SetFault installs a crash-injection seam for tests. Production leaves it
// nil. Steps are documented in docs/guides/dataset-replication.md.
func (s *Service) SetFault(fn func(step string) error) {
	s.faultMu.Lock()
	s.fault = fn
	s.faultMu.Unlock()
}

// SetOnEvent installs the local observation sink (daemon event log).
func (s *Service) SetOnEvent(fn func(kind string, fields map[string]any)) {
	s.mu.Lock()
	s.onEvent = fn
	s.mu.Unlock()
}

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) stamp() string { return nowString(s.clock()) }

func (s *Service) callFault(step string) error {
	s.faultMu.Lock()
	fn := s.fault
	s.faultMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(step)
}

func (s *Service) emit(kind string, fields map[string]any) {
	s.mu.Lock()
	fn := s.onEvent
	s.mu.Unlock()
	if fn != nil {
		fn(kind, fields)
	}
}

func (s *Service) ensureRoot() error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	for _, sub := range []string{"keys", "peers", "grants", "links", "cursors", "exports", "pins", "revisions", "refs", "evidence", "tombstones", "imports", "journal", "staging"} {
		if err := os.MkdirAll(filepath.Join(s.root, sub), 0o755); err != nil {
			return err
		}
	}
	if err := os.Chmod(filepath.Join(s.root, "keys"), 0o700); err != nil {
		return err
	}
	return nil
}

func (s *Service) path(parts ...string) string {
	return filepath.Join(append([]string{s.root}, parts...)...)
}

func writeBytesAtomicMode(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeBytesAtomic(path string, data []byte) error {
	return writeBytesAtomicMode(path, data, 0o644)
}

func writeJSONAtomicMode(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeBytesAtomicMode(path, b, mode)
}

func writeJSONAtomic(path string, v any) error {
	return writeJSONAtomicMode(path, v, 0o644)
}

func readJSONFile(path string, v any) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return true, fmt.Errorf("decode %s: %w", filepath.Base(path), err)
	}
	return true, nil
}

func removeFileIgnore(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ---- installation ----

func (s *Service) installationPath() string { return s.path("installation.json") }

// EnsureInstallation loads or creates the local installation identity and
// signing key. The private key is written 0600 in a 0700 directory and is
// never returned.
func (s *Service) EnsureInstallation() (client.ReplicationInstallation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensureInstallationLocked()
}

func (s *Service) ensureInstallationLocked() (client.ReplicationInstallation, error) {
	if err := s.ensureRoot(); err != nil {
		return client.ReplicationInstallation{}, err
	}
	var inst client.ReplicationInstallation
	ok, err := readJSONFile(s.installationPath(), &inst)
	if err != nil {
		return client.ReplicationInstallation{}, err
	}
	if ok {
		if inst.SchemaVersion > client.ReplicationSchemaVersion {
			return client.ReplicationInstallation{}, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("installation schemaVersion %d is newer than supported %d", inst.SchemaVersion, client.ReplicationSchemaVersion)}
		}
		if !validInstallationID(inst.InstallationID) || len(inst.Keys) == 0 {
			return client.ReplicationInstallation{}, fmt.Errorf("replication installation record is invalid")
		}
		return inst, nil
	}
	id := strings.TrimSpace(s.installOpts.installationID)
	if id == "" {
		id = NewInstallationID()
	}
	if !validInstallationID(id) {
		return client.ReplicationInstallation{}, errInvalid("installation id must be a safe id containing inst")
	}
	var keyID string
	var pub ed25519.PublicKey
	var priv ed25519.PrivateKey
	var fp string
	if len(s.installOpts.signingSeed) > 0 {
		keyID, pub, priv, fp, err = keyFromSeed(s.installOpts.signingSeed)
	} else {
		keyID, pub, priv, fp, err = NewSigningKey()
	}
	if err != nil {
		return client.ReplicationInstallation{}, err
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	inst = client.ReplicationInstallation{
		SchemaVersion:  client.ReplicationSchemaVersion,
		InstallationID: id,
		Protocols:      []string{client.ReplicationProtocol},
		Capabilities:   []string{"manifest-v1", "signed-descriptor-v1", "resumable-blob-v1", "provenance-sidecar-v1", "tombstones-v1"},
		Keys: []client.ReplicationInstallationKey{{
			KeyID:       keyID,
			Alg:         "ed25519",
			PublicKey:   pubB64,
			Fingerprint: fp,
			Status:      "active",
			CreatedAt:   s.stamp(),
		}},
		Limits: client.ReplicationLimits{
			MaxManifestBytes:   s.limits.MaxManifestBytes,
			MaxBytesPerSync:    s.limits.MaxBytes,
			MaxObjectsPerSync:  s.limits.MaxObjects,
			MaxObjectBytes:     s.limits.MaxBlobBytes,
			MaxCommitsPerSync:  s.limits.MaxCommits,
			MaxEvidencePerSync: s.limits.MaxEvidence,
		},
	}
	if err := writeSecretKey(s.stateDir, keyID, priv); err != nil {
		return client.ReplicationInstallation{}, err
	}
	if err := writeJSONAtomic(s.installationPath(), inst); err != nil {
		return client.ReplicationInstallation{}, err
	}
	return inst, nil
}

func (s *Service) activeSigningKeyLocked() (string, ed25519.PrivateKey, error) {
	inst, err := s.ensureInstallationLocked()
	if err != nil {
		return "", nil, err
	}
	for _, k := range inst.Keys {
		if k.Status == "active" || k.Status == "" {
			priv, err := loadSecretKey(s.stateDir, k.KeyID)
			if err != nil {
				return "", nil, fmt.Errorf("load signing key %s: %w", k.KeyID, err)
			}
			return k.KeyID, priv, nil
		}
	}
	return "", nil, fmt.Errorf("installation has no active signing key")
}

func (s *Service) descriptorBytesLocked() ([]byte, error) {
	inst, err := s.ensureInstallationLocked()
	if err != nil {
		return nil, err
	}
	keyID, priv, err := s.activeSigningKeyLocked()
	if err != nil {
		return nil, err
	}
	desc := client.ReplicationDescriptor{
		SchemaVersion: client.ReplicationSchemaVersion,
		Protocol:      client.ReplicationProtocol,
		Installation:  inst,
	}
	payload, err := canonicalWithoutField(desc, "signature")
	if err != nil {
		return nil, err
	}
	sig, err := signPayload(priv, keyID, payload)
	if err != nil {
		return nil, err
	}
	desc.Signature = sig
	return json.Marshal(desc)
}

// DescriptorJSON returns the signed installation descriptor bytes.
func (s *Service) DescriptorJSON() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.descriptorBytesLocked()
}

// ---- peers ----

func (s *Service) peerPath(peerID string) string { return s.path("peers", peerID+".json") }

func (s *Service) loadPeerLocked(peerID string) (client.ReplicationPeer, error) {
	if !validPeerID(peerID) {
		return client.ReplicationPeer{}, &Error{Code: CodePeerUnknown, Message: "invalid peer id", Status: http.StatusNotFound}
	}
	var p client.ReplicationPeer
	ok, err := readJSONFile(s.peerPath(peerID), &p)
	if err != nil {
		return client.ReplicationPeer{}, err
	}
	if !ok {
		return client.ReplicationPeer{}, &Error{Code: CodePeerUnknown, Message: fmt.Sprintf("peer %s is not enrolled", peerID), Status: http.StatusNotFound}
	}
	if p.SchemaVersion > client.ReplicationSchemaVersion {
		return client.ReplicationPeer{}, &Error{Code: CodeSchemaUnsupported, Message: "peer record schemaVersion is newer than supported"}
	}
	return p, nil
}

func (s *Service) loadLinkLocked(linkID string) (client.ReplicationLink, error) {
	if !validLinkID(linkID) {
		return client.ReplicationLink{}, errNotFound("link %s not found", linkID)
	}
	var l client.ReplicationLink
	ok, err := readJSONFile(s.path("links", linkID+".json"), &l)
	if err != nil {
		return client.ReplicationLink{}, err
	}
	if !ok {
		return client.ReplicationLink{}, errNotFound("link %s not found", linkID)
	}
	if l.SchemaVersion > client.ReplicationSchemaVersion {
		return client.ReplicationLink{}, &Error{Code: CodeSchemaUnsupported, Message: fmt.Sprintf("link schemaVersion %d is newer than supported %d", l.SchemaVersion, client.ReplicationSchemaVersion)}
	}
	return l, nil
}

func (s *Service) cursorPath(linkID string) string { return s.path("cursors", linkID+".json") }

func (s *Service) loadCursorLocked(linkID string, peerInstallationID string) (client.ReplicationCursor, error) {
	cur := client.ReplicationCursor{
		SchemaVersion:      client.ReplicationSchemaVersion,
		LinkID:             linkID,
		PeerInstallationID: peerInstallationID,
		Repos:              map[string]client.ReplicationCursorRepo{},
	}
	ok, err := readJSONFile(s.cursorPath(linkID), &cur)
	if err != nil {
		return client.ReplicationCursor{}, err
	}
	if !ok {
		return cur, nil
	}
	if cur.SchemaVersion > client.ReplicationSchemaVersion {
		return client.ReplicationCursor{}, &Error{Code: CodeSchemaUnsupported, Message: "cursor schemaVersion newer than supported"}
	}
	if cur.Repos == nil {
		cur.Repos = map[string]client.ReplicationCursorRepo{}
	}
	return cur, nil
}

func (s *Service) saveCursorLocked(cur client.ReplicationCursor) error {
	cur.SchemaVersion = client.ReplicationSchemaVersion
	if cur.Repos == nil {
		cur.Repos = map[string]client.ReplicationCursorRepo{}
	}
	return writeJSONAtomic(s.cursorPath(cur.LinkID), cur)
}

// ---- source state, pins, exports ----

type sourceState struct {
	SchemaVersion int                          `json:"schemaVersion"`
	NextSequence  map[string]int64             `json:"nextSequence"`
	LastHeads     map[string]map[string]string `json:"lastHeads,omitempty"`
}

func (s *Service) loadSourceStateLocked() (sourceState, error) {
	st := sourceState{SchemaVersion: client.ReplicationSchemaVersion, NextSequence: map[string]int64{}, LastHeads: map[string]map[string]string{}}
	ok, err := readJSONFile(s.path("source.json"), &st)
	if err != nil {
		return st, err
	}
	if !ok {
		return st, nil
	}
	if st.SchemaVersion > client.ReplicationSchemaVersion {
		return st, &Error{Code: CodeSchemaUnsupported, Message: "source state schemaVersion is newer than supported"}
	}
	if st.NextSequence == nil {
		st.NextSequence = map[string]int64{}
	}
	if st.LastHeads == nil {
		st.LastHeads = map[string]map[string]string{}
	}
	return st, nil
}

func (s *Service) saveSourceStateLocked(st sourceState) error {
	st.SchemaVersion = client.ReplicationSchemaVersion
	return writeJSONAtomic(s.path("source.json"), st)
}

type pinRecord struct {
	SchemaVersion      int                              `json:"schemaVersion"`
	PinID              string                           `json:"pinId"`
	ExportID           string                           `json:"exportId"`
	InstallationID     string                           `json:"installationId"`
	PeerInstallationID string                           `json:"peerInstallationId,omitempty"`
	Repo               string                           `json:"repo"`
	Digests            []client.ReplicationBlobSpec     `json:"digests"`
	Evidence           []client.ReplicationEvidenceItem `json:"evidence,omitempty"`
	CreatedAt          string                           `json:"createdAt"`
	ExpiresAt          string                           `json:"expiresAt"`
	RenewedAt          string                           `json:"renewedAt,omitempty"`
}

func (s *Service) pinPath(pinID string) string { return s.path("pins", pinID+".json") }

func (s *Service) loadPinLocked(pinID string) (pinRecord, error) {
	if !validSafeID(pinID, 128) {
		return pinRecord{}, &Error{Code: CodePinExpired, Message: "invalid pin id", Status: http.StatusNotFound}
	}
	var p pinRecord
	ok, err := readJSONFile(s.pinPath(pinID), &p)
	if err != nil {
		return pinRecord{}, err
	}
	if !ok {
		return pinRecord{}, &Error{Code: CodePinExpired, Message: "pin not found", Status: http.StatusNotFound}
	}
	if p.SchemaVersion > client.ReplicationSchemaVersion {
		return pinRecord{}, &Error{Code: CodeSchemaUnsupported, Message: "pin record schemaVersion is newer than supported"}
	}
	return p, nil
}

func (s *Service) exportPath(exportID string) string {
	return s.path("exports", exportID, "manifest.json")
}

// ---- revisions, refs, evidence, tombstones, imports, journal ----

func (s *Service) revisionPath(origin, repo, commit string) string {
	return s.path("revisions", origin, repo, commit+".json")
}

func (s *Service) refPath(origin, repo, ref string) string {
	return s.path("refs", origin, repo, ref+".json")
}

func (s *Service) evidenceMetaPath(origin, kind, id string) string {
	return s.path("evidence", origin, kind, id+".json")
}

func (s *Service) evidencePayloadPath(origin, kind, id string) string {
	return s.path("evidence", origin, kind, id+".payload")
}

func (s *Service) tombstonePath(origin, tombstoneID string) string {
	return s.path("tombstones", origin, tombstoneID+".json")
}

func (s *Service) importPath(importID string) string {
	return s.path("imports", importID+".json")
}

func (s *Service) journalPath(opID string) string {
	return s.path("journal", opID+".json")
}

type journalRecord struct {
	SchemaVersion        int                               `json:"schemaVersion"`
	OpID                 string                            `json:"opId"`
	Kind                 string                            `json:"kind"` // apply | materialize
	LinkID               string                            `json:"linkId,omitempty"`
	SourceRepo           string                            `json:"sourceRepo,omitempty"`
	Replica              string                            `json:"replica,omitempty"`
	OriginInstallationID string                            `json:"originInstallationId,omitempty"`
	ExportID             string                            `json:"exportId,omitempty"`
	Sequence             int64                             `json:"sequence,omitempty"`
	ManifestDigest       string                            `json:"manifestDigest,omitempty"`
	ExpectedCursor       client.ReplicationCursorRepo      `json:"expectedCursor,omitempty"`
	State                string                            `json:"state"` // prepared | completed | failed | expired
	ErrorCode            string                            `json:"errorCode,omitempty"`
	Error                string                            `json:"error,omitempty"`
	Result               *client.ReplicationSyncRepoResult `json:"result,omitempty"`
	Import               *client.ReplicationImport         `json:"import,omitempty"`
	LocalCommit          string                            `json:"localCommit,omitempty"`
	RequestHash          string                            `json:"requestHash,omitempty"`
	Plan                 *materializePlan                  `json:"plan,omitempty"`
	CreatedAt            string                            `json:"createdAt"`
	UpdatedAt            string                            `json:"updatedAt"`
}

func (s *Service) loadJournalLocked(opID string) (journalRecord, bool, error) {
	var j journalRecord
	ok, err := readJSONFile(s.journalPath(opID), &j)
	if err != nil {
		return j, ok, err
	}
	if ok && j.SchemaVersion > client.ReplicationSchemaVersion {
		return j, ok, &Error{Code: CodeSchemaUnsupported, Message: "journal schemaVersion is newer than supported"}
	}
	return j, ok, nil
}

func (s *Service) saveJournalLocked(j journalRecord) error {
	j.SchemaVersion = client.ReplicationSchemaVersion
	j.UpdatedAt = s.stamp()
	if j.CreatedAt == "" {
		j.CreatedAt = j.UpdatedAt
	}
	return writeJSONAtomic(s.journalPath(j.OpID), j)
}

func (s *Service) loadRevisionLocked(origin, repo, commit string) (client.ReplicationRevision, bool, error) {
	var r client.ReplicationRevision
	if !validInstallationID(origin) || !validRepoName(repo) || !validCommitID(commit) {
		return r, false, errInvalid("invalid replica revision identity")
	}
	ok, err := readJSONFile(s.revisionPath(origin, repo, commit), &r)
	if err != nil {
		return r, ok, err
	}
	if ok && r.SchemaVersion > client.ReplicationSchemaVersion {
		return r, ok, &Error{Code: CodeSchemaUnsupported, Message: "replica revision schemaVersion is newer than supported"}
	}
	return r, ok, nil
}

func (s *Service) loadRefLocked(origin, repo, ref string) (client.ReplicationRefState, bool, error) {
	var r client.ReplicationRefState
	if !validInstallationID(origin) || !validRepoName(repo) || !validRefName(ref) {
		return r, false, errInvalid("invalid replica ref identity")
	}
	ok, err := readJSONFile(s.refPath(origin, repo, ref), &r)
	if err != nil {
		return r, ok, err
	}
	if ok && r.SchemaVersion > client.ReplicationSchemaVersion {
		return r, ok, &Error{Code: CodeSchemaUnsupported, Message: "replica ref schemaVersion is newer than supported"}
	}
	return r, ok, nil
}

func (s *Service) loadImportLocked(importID string) (client.ReplicationImport, bool, error) {
	var imp client.ReplicationImport
	if !validSafeID(importID, 128) {
		return imp, false, errInvalid("invalid import id")
	}
	ok, err := readJSONFile(s.importPath(importID), &imp)
	if err != nil {
		return imp, ok, err
	}
	if ok && imp.SchemaVersion > client.ReplicationSchemaVersion {
		return imp, ok, &Error{Code: CodeSchemaUnsupported, Message: "replication import schemaVersion is newer than supported"}
	}
	return imp, ok, nil
}

func (s *Service) loadTombstoneLocked(origin, tombstoneID string) (client.ReplicationTombstone, bool, error) {
	var t client.ReplicationTombstone
	if !validInstallationID(origin) || !validSafeID(tombstoneID, 128) {
		return t, false, errInvalid("invalid tombstone identity")
	}
	ok, err := readJSONFile(s.tombstonePath(origin, tombstoneID), &t)
	if err != nil {
		return t, ok, err
	}
	if ok && t.SchemaVersion > client.ReplicationSchemaVersion {
		return t, ok, &Error{Code: CodeSchemaUnsupported, Message: "tombstone schemaVersion is newer than supported"}
	}
	return t, ok, nil
}

func listJSONFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(names)
	return names, nil
}

func isNotExist(err error) bool { return errors.Is(err, os.ErrNotExist) }

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
