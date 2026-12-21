package connectors

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Service is the source connector control plane: definition lifecycle,
// secret resolution, run admission/lease serialization, checkpoint updates,
// and redacted status. It is safe for concurrent use.
type Service struct {
	mu       sync.Mutex
	store    *Store
	repo     *repostore.Store
	lookup   SecretLookup
	adapters map[string]Adapter

	activeCancel map[string]context.CancelFunc
	activeRunID  map[string]string
	activeDone   map[string]chan struct{}

	commitNotifier func(repo, branch, commitID string)

	scheduler connectorScheduler

	now func() time.Time
}

// NewService creates the connector control plane rooted under stateDir.
func NewService(stateDir string, lookup SecretLookup) *Service {
	s := &Service{
		store:        NewStore(stateDir),
		repo:         repostore.New(stateDir),
		lookup:       lookup,
		adapters:     map[string]Adapter{},
		activeCancel: map[string]context.CancelFunc{},
		activeRunID:  map[string]string{},
		activeDone:   map[string]chan struct{}{},
		now:          time.Now,
	}
	// The built-in S3, GCS, Azure Blob, PostgreSQL, Parquet/Arrow dataset,
	// Hugging Face, HTTP API, and Kafka adapters are registered by default so
	// a connector service created directly (tests, embedded use) can run those
	// source types without extra wiring; RegisterAdapter may replace them.
	s.adapters["s3"] = NewS3Adapter(s.repo, s.store)
	s.adapters["gcs"] = NewObjectStoreAdapter(s.repo, s.store, NewGCSDriver())
	s.adapters["azure_blob"] = NewObjectStoreAdapter(s.repo, s.store, NewAzureBlobDriver())
	s.adapters["postgres"] = NewPostgresAdapter(s.repo, s.store)
	s.adapters["parquet"] = NewParquetAdapter(s.repo, s.store)
	s.adapters["arrow"] = NewArrowAdapter(s.repo, s.store)
	s.adapters["huggingface"] = NewHuggingFaceAdapter(s.repo, s.store)
	s.adapters["http"] = NewHTTPAdapter(s.repo, s.store)
	s.adapters["kafka"] = NewKafkaAdapter(s.repo, s.store)
	// Reconcile durable journals left by a previous process before any status
	// or admission observes a stale active run.
	_ = s.Recover()
	return s
}

// SetRepositoryStore replaces the repository store used by the built-in
// source adapters and recovery with the daemon's shared store instance.
func (s *Service) SetRepositoryStore(repo *repostore.Store) {
	if repo == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repo = repo
	if _, ok := s.adapters["s3"]; ok {
		s.adapters["s3"] = NewS3Adapter(repo, s.store)
	}
	if _, ok := s.adapters["gcs"]; ok {
		s.adapters["gcs"] = NewObjectStoreAdapter(repo, s.store, NewGCSDriver())
	}
	if _, ok := s.adapters["azure_blob"]; ok {
		s.adapters["azure_blob"] = NewObjectStoreAdapter(repo, s.store, NewAzureBlobDriver())
	}
	if _, ok := s.adapters["postgres"]; ok {
		s.adapters["postgres"] = NewPostgresAdapter(repo, s.store)
	}
	if _, ok := s.adapters["parquet"]; ok {
		s.adapters["parquet"] = NewParquetAdapter(repo, s.store)
	}
	if _, ok := s.adapters["arrow"]; ok {
		s.adapters["arrow"] = NewArrowAdapter(repo, s.store)
	}
	if _, ok := s.adapters["huggingface"]; ok {
		s.adapters["huggingface"] = NewHuggingFaceAdapter(repo, s.store)
	}
	if _, ok := s.adapters["http"]; ok {
		s.adapters["http"] = NewHTTPAdapter(repo, s.store)
	}
	if _, ok := s.adapters["kafka"]; ok {
		s.adapters["kafka"] = NewKafkaAdapter(repo, s.store)
	}
}

// SetCommitNotifier installs the daemon callback invoked after a connector
// commit is durable and its checkpoint has been persisted. The daemon uses it
// to publish the ordinary downstream delivery for the connector revision.
func (s *Service) SetCommitNotifier(fn func(repo, branch, commitID string)) {
	s.mu.Lock()
	s.commitNotifier = fn
	s.mu.Unlock()
}

func (s *Service) notifier() func(repo, branch, commitID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitNotifier
}

// Store returns the underlying durable store (for tests/diagnostics).
func (s *Service) Store() *Store { return s.store }

// RegisterAdapter registers a compiled-in source adapter by source type.
func (s *Service) RegisterAdapter(a Adapter) {
	if a == nil || a.Type() == "" {
		return
	}
	s.mu.Lock()
	s.adapters[a.Type()] = a
	s.mu.Unlock()
}

func (s *Service) stamp() string {
	if s.now != nil {
		return s.now().UTC().Format(time.RFC3339Nano)
	}
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func (s *Service) adapterFor(typ string) Adapter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adapters[typ]
}

func canonicalize(decl client.Connector) (client.Connector, string, string, error) {
	b, err := json.Marshal(decl)
	if err != nil {
		return client.Connector{}, "", "", &Error{Code: DiagInvalidConnector, Message: err.Error(), Status: 400}
	}
	parsed, rep := Parse("request", b)
	if !rep.Valid {
		code := DiagInvalidConnector
		if len(rep.Diagnostics) > 0 && rep.Diagnostics[0].Code != "" {
			code = rep.Diagnostics[0].Code
		}
		msg := DiagnosticsError(rep).Error()
		msg = strings.TrimPrefix(msg, code+": ")
		return client.Connector{}, "", "", &Error{Code: code, Message: msg, Status: 400}
	}
	return *parsed, rep.SpecHash, rep.SourceIdentityHash, nil
}

func recordInfo(rec *connectorRecord) client.ConnectorInfo {
	return client.ConnectorInfo{
		SchemaVersion:      client.ConnectorSchemaVersion,
		Name:               rec.Name,
		Description:        rec.Definition.Description,
		Version:            rec.Version,
		SpecHash:           rec.SpecHash,
		SourceIdentityHash: rec.SourceIdentityHash,
		SourceType:         rec.SourceType,
		Enabled:            rec.Enabled,
		Paused:             rec.Paused,
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
		Definition:         rec.Definition,
	}
}

// Create validates and persists a new connector definition (version 1).
func (s *Service) Create(decl client.Connector) (client.ConnectorInfo, error) {
	decl, specHash, identityHash, err := canonicalize(decl)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, collision := caseNameCollision(s.store.Base(), decl.Name); collision {
		return client.ConnectorInfo{}, &Error{Code: "already_exists", Message: fmt.Sprintf("connector name %q collides with existing connector %q (names are unique case-insensitively)", decl.Name, existing), Status: 409}
	}
	if _, err := os.Stat(s.store.definitionPath(decl.Name)); err == nil {
		return client.ConnectorInfo{}, &Error{Code: "already_exists", Message: fmt.Sprintf("connector %q already exists", decl.Name), Status: 409}
	} else if !os.IsNotExist(err) {
		return client.ConnectorInfo{}, err
	}
	now := s.stamp()
	rec := &connectorRecord{
		SchemaVersion:      client.ConnectorSchemaVersion,
		Version:            1,
		Name:               decl.Name,
		Definition:         decl,
		SpecHash:           specHash,
		SourceIdentityHash: identityHash,
		SourceType:         decl.Source.Type,
		CreatedAt:          now,
		UpdatedAt:          now,
		Enabled:            true,
		Paused:             false,
		NextRunAt:          s.nextRunAtLocked(decl, now),
	}
	if err := s.store.saveVersion(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	if err := s.store.saveRecord(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	s.wakeScheduler()
	return recordInfo(rec), nil
}

func (s *Service) nextRunAtLocked(decl client.Connector, now string) string {
	t, err := time.Parse(time.RFC3339Nano, now)
	if err != nil {
		t = s.now().UTC()
	}
	return nextRunAtFor(decl, t)
}

// Update archives a new immutable definition version. Changing source
// identity or target while a checkpoint exists requires an explicit
// reset-checkpoint first; updating while a run is active is refused.
func (s *Service) Update(name string, decl client.Connector, idempotencyKey string) (client.ConnectorInfo, error) {
	if decl.Name == "" {
		decl.Name = name
	}
	if decl.Name != name {
		return client.ConnectorInfo{}, &Error{Code: DiagInvalidConnector, Message: fmt.Sprintf("declaration name %q does not match URL connector %q", decl.Name, name), Status: 400}
	}
	decl, specHash, identityHash, err := canonicalize(decl)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	if active, err := s.store.activeRun(name); err != nil {
		return client.ConnectorInfo{}, err
	} else if active != nil {
		return client.ConnectorInfo{}, &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q has an active sync run %q", name, active.RunID), Status: 409}
	}
	fingerprint := sha256Hex(specHash + "|" + identityHash)
	if idempotencyKey != "" && rec.LastUpdateKey == idempotencyKey {
		if rec.LastUpdateFingerprint == fingerprint {
			return recordInfo(rec), nil
		}
		return client.ConnectorInfo{}, &Error{Code: "idempotency_conflict", Message: fmt.Sprintf("idempotency key %q was already used with a different update request", idempotencyKey), Status: 409}
	}
	if identityHash != rec.SourceIdentityHash {
		cp, err := s.store.loadCheckpoint(name)
		if err != nil {
			return client.ConnectorInfo{}, err
		}
		if cp != nil {
			return client.ConnectorInfo{}, &Error{
				Code:    "needs_reset",
				Message: fmt.Sprintf("connector %q source identity or target changed; run `sandman connector reset-checkpoint %s --confirm` before updating", name, name),
				Status:  409,
			}
		}
	}
	rec.Version++
	rec.Definition = decl
	rec.SpecHash = specHash
	rec.SourceIdentityHash = identityHash
	rec.SourceType = decl.Source.Type
	rec.UpdatedAt = s.stamp()
	rec.NextRunAt = s.nextRunAtLocked(decl, rec.UpdatedAt)
	if idempotencyKey != "" {
		rec.LastUpdateKey = idempotencyKey
		rec.LastUpdateFingerprint = fingerprint
	}
	if err := s.store.saveVersion(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	if err := s.store.saveRecord(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	s.wakeScheduler()
	return recordInfo(rec), nil
}

// List lists connector definitions sorted by name.
func (s *Service) List() (client.ConnectorList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := client.ConnectorList{SchemaVersion: client.ConnectorSchemaVersion, Connectors: []client.ConnectorInfo{}}
	entries, err := os.ReadDir(s.store.Base())
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		rec, err := s.store.loadRecord(name)
		if err != nil {
			if _, ok := err.(*Error); ok { // corrupt record still surfaces? skip missing only
				if err.Error() != "" && strings.Contains(err.Error(), "not found") {
					continue
				}
			}
			return out, err
		}
		out.Connectors = append(out.Connectors, recordInfo(rec))
	}
	return out, nil
}

// Inspect returns one connector definition and metadata.
func (s *Service) Inspect(name string) (client.ConnectorInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	return recordInfo(rec), nil
}

// Pause stops new scheduled/manual admissions; an active run may finish.
func (s *Service) Pause(name string) (client.ConnectorInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	rec.Paused = true
	rec.Enabled = false
	rec.AutoPaused = false
	rec.BlockedReason = nil
	rec.UpdatedAt = s.stamp()
	if err := s.store.saveRecord(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	s.wakeScheduler()
	return recordInfo(rec), nil
}

// Resume restores scheduling/manual admissions.
func (s *Service) Resume(name string) (client.ConnectorInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return client.ConnectorInfo{}, err
	}
	rec.Paused = false
	rec.Enabled = true
	rec.AutoPaused = false
	if rec.BlockedReason != nil && rec.BlockedReason.Code == "consecutive_failures" {
		rec.BlockedReason = nil
	}
	rec.UpdatedAt = s.stamp()
	if rec.Definition.Schedule != nil && rec.Definition.Schedule.Mode != "manual" && rec.Definition.Schedule.Mode != "" {
		rec.NextRunAt = s.nextRunAtLocked(rec.Definition, rec.UpdatedAt)
	}
	if err := s.store.saveRecord(rec); err != nil {
		return client.ConnectorInfo{}, err
	}
	s.wakeScheduler()
	return recordInfo(rec), nil
}

// Delete removes a connector definition, versions, checkpoint, manifests,
// and run history. It refuses while a sync is active. Produced commits and
// branches remain ordinary immutable Sandman data.
func (s *Service) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.loadRecord(name); err != nil {
		return err
	}
	if active, err := s.store.activeRun(name); err != nil {
		return err
	} else if active != nil {
		return &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q has an active sync run %q", name, active.RunID), Status: 409}
	}
	s.store.clearLease(name, "")
	err := os.RemoveAll(s.store.connDir(name))
	s.wakeScheduler()
	return err
}

// ResetCheckpoint records the previous checkpoint digest and clears the
// checkpoint and committed-manifest references; prior commits/branches stay
// untouched. It requires explicit confirm and no active run.
func (s *Service) ResetCheckpoint(name string, confirm bool, keyOp ...string) (client.ConnectorStatus, error) {
	if !confirm {
		return client.ConnectorStatus{}, &Error{Code: "invalid_request", Message: "reset-checkpoint requires explicit confirmation (confirm: true)", Status: 400}
	}
	key := ""
	if len(keyOp) > 0 {
		key = keyOp[0]
	}
	s.mu.Lock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	if active, err := s.store.activeRun(name); err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	} else if active != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q has an active sync run %q", name, active.RunID), Status: 409}
	}
	if key != "" && rec.LastResetKey == key {
		s.mu.Unlock()
		return s.Status(name)
	}
	cp, _ := s.store.loadCheckpoint(name)
	hist := resetHistoryRecord{At: s.stamp()}
	if cp != nil {
		if raw, err := json.Marshal(cp); err == nil {
			hist.PreviousCheckpointDigest = sha256Hex(string(raw))
		}
		hist.PreviousCommittedManifest = cp.CommittedManifestDigest
		hist.PreviousCommittedHead = cp.CommittedHead
	}
	if err := s.store.appendResetHistory(name, hist); err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	if err := os.Remove(s.store.checkpointPath(name)); err != nil && !os.IsNotExist(err) {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	if err := os.RemoveAll(s.store.manifestsDir(name)); err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	if err := os.RemoveAll(s.store.stagingDir(name)); err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	rec.NeedsReset = false
	if key != "" {
		rec.LastResetKey = key
	}
	if rec.BlockedReason != nil && (rec.BlockedReason.Code == "needs_reset" || rec.BlockedReason.Code == "checkpoint_incompatible") {
		rec.BlockedReason = nil
	}
	if rec.LastError != nil && (rec.LastError.Code == "needs_reset" || rec.LastError.Code == "checkpoint_incompatible") {
		rec.LastError = nil
	}
	rec.UpdatedAt = s.stamp()
	if err := s.store.saveRecord(rec); err != nil {
		s.mu.Unlock()
		return client.ConnectorStatus{}, err
	}
	s.mu.Unlock()
	return s.Status(name)
}

// Runs returns bounded run history, newest first.
func (s *Service) Runs(name string, limit int) (client.ConnectorRunList, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.loadRecord(name); err != nil {
		return client.ConnectorRunList{}, err
	}
	runs, err := s.store.listRuns(name)
	if err != nil {
		return client.ConnectorRunList{}, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > MaxRunHistory {
		limit = MaxRunHistory
	}
	if len(runs) > limit {
		runs = runs[:limit]
	}
	if runs == nil {
		runs = []client.ConnectorRun{}
	}
	return client.ConnectorRunList{SchemaVersion: client.ConnectorSchemaVersion, Runs: runs}, nil
}

// RunRecord returns one run record.
func (s *Service) RunRecord(name, runID string) (client.ConnectorRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.store.loadRecord(name); err != nil {
		return client.ConnectorRun{}, err
	}
	run, err := s.store.loadRun(name, runID)
	if err != nil {
		return client.ConnectorRun{}, err
	}
	return *run, nil
}

// Status builds the deterministic, redacted connector status document.
func (s *Service) Status(name string) (client.ConnectorStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusLocked(name)
}

func (s *Service) statusLocked(name string) (client.ConnectorStatus, error) {
	rec, err := s.store.loadRecord(name)
	if err != nil {
		return client.ConnectorStatus{}, err
	}
	runs, _ := s.store.listRuns(name)
	var active *client.ConnectorRun
	for i := range runs {
		if !terminalRunState(runs[i].State) {
			active = &runs[i]
			break
		}
	}
	var lastSuccess *client.ConnectorRun
	for i := range runs {
		if runs[i].State == "succeeded" {
			lastSuccess = &runs[i]
			break
		}
	}
	st := client.ConnectorStatus{
		SchemaVersion:       client.ConnectorSchemaVersion,
		Name:                rec.Name,
		Description:         rec.Definition.Description,
		Enabled:             rec.Enabled,
		Paused:              rec.Paused,
		Version:             rec.Version,
		SpecHash:            rec.SpecHash,
		SourceIdentityHash:  rec.SourceIdentityHash,
		SourceType:          rec.SourceType,
		Target:              rec.Definition.Target,
		LastSuccessRunID:    rec.LastSuccessRunID,
		LastSuccessAt:       rec.LastSuccessAt,
		LastFailureRunID:    rec.LastFailureRunID,
		LastFailureAt:       rec.LastFailureAt,
		ConsecutiveFailures: rec.ConsecutiveFailures,
		Secrets:             []client.ConnectorSecretStatus{},
		UpdatedAt:           rec.UpdatedAt,
	}
	if rec.Definition.Schedule != nil {
		st.Schedule = client.ConnectorScheduleStatus{
			Mode:      rec.Definition.Schedule.Mode,
			Interval:  rec.Definition.Schedule.Interval,
			Cron:      rec.Definition.Schedule.Cron,
			Timezone:  rec.Definition.Schedule.Timezone,
			Jitter:    rec.Definition.Schedule.Jitter,
			NextRunAt: rec.NextRunAt,
			LastSlot:  rec.LastSlot,
		}
	}
	if active != nil {
		st.ActiveRunID = active.RunID
		st.ActivePhase = active.State
	}
	cp, cpErr := s.store.loadCheckpoint(name)
	if cpErr == nil && cp != nil {
		st.Checkpoint = client.ConnectorCheckpointSummary{
			SchemaVersion:           cp.SchemaVersion,
			DefinitionVersion:       cp.DefinitionVersion,
			CommittedManifestDigest: cp.CommittedManifestDigest,
			CommittedHead:           cp.CommittedHead,
			LastRunID:               cp.LastRunID,
			UpdatedAt:               cp.UpdatedAt,
		}
		if len(cp.SourceCheckpoint) > 0 {
			st.Checkpoint.CursorMetadata = map[string]string{}
			for k, v := range cp.SourceCheckpoint {
				st.Checkpoint.CursorMetadata[k] = checkpointValueType(v)
			}
		}
		if lastSuccess != nil {
			counts := lastSuccess.Counts
			st.Checkpoint.LastChangeCounts = &counts
		}
	}
	if rec.LastError != nil {
		e := *rec.LastError
		e.Message = RedactText(e.Message)
		st.LastError = &e
	}
	// Secret resolution outcome: names and outcomes only, never values.
	st.Secrets = CheckSecretStatuses(rec.Definition, s.lookup)
	var secretBlock *client.ConnectorReason
	for _, sec := range st.Secrets {
		if !sec.Resolved {
			st.Warnings = append(st.Warnings, fmt.Sprintf("secret %q (%s) is not resolvable: %s", sec.Name, sec.Field, sec.Outcome))
			if secretBlock == nil {
				code := sec.Outcome
				msg := fmt.Sprintf("secret %q required for %s is not resolvable", sec.Name, sec.Field)
				secretBlock = &client.ConnectorReason{Code: code, Message: msg}
			}
		}
	}
	if rec.Definition.Source.Type == "s3" && rec.Definition.Source.AllowInsecureHTTP {
		st.Warnings = append(st.Warnings, "S3 source permits plaintext HTTP for loopback endpoints (allowInsecureHttp: true)")
	}
	if rec.Definition.Source.Type == "gcs" && rec.Definition.Source.AllowInsecureHTTP {
		st.Warnings = append(st.Warnings, "GCS source permits plaintext HTTP for loopback endpoints (allowInsecureHttp: true)")
	}
	if rec.Definition.Source.Type == "azure_blob" && rec.Definition.Source.AllowInsecureHTTP {
		st.Warnings = append(st.Warnings, "Azure Blob source permits plaintext HTTP for loopback endpoints (allowInsecureHttp: true)")
	}
	if rec.Definition.Source.Type == "huggingface" && rec.Definition.Source.AllowInsecureHTTP {
		st.Warnings = append(st.Warnings, "Hugging Face source permits plaintext HTTP for loopback endpoints (allowInsecureHttp: true)")
	}
	if rec.Definition.Source.Type == "http" && rec.Definition.Source.AllowInsecureHTTP {
		st.Warnings = append(st.Warnings, "HTTP source permits plaintext HTTP for loopback endpoints (allowInsecureHttp: true)")
	}
	if rec.Definition.Source.Type == "kafka" {
		protocol := "PLAINTEXT"
		if sec := rec.Definition.Source.Security; sec != nil && sec.Protocol != "" {
			protocol = sec.Protocol
		}
		if protocol == "PLAINTEXT" || protocol == "SASL_PLAINTEXT" {
			st.Warnings = append(st.Warnings, fmt.Sprintf("Kafka source uses plaintext transport (security.protocol: %s); use SSL or SASL_SSL outside local development", protocol))
		}
	}
	if len(st.Warnings) == 0 {
		st.Warnings = nil
	}

	switch {
	case rec.NeedsReset:
		st.State = "needs_reset"
		st.BlockedReason = &client.ConnectorReason{Code: "needs_reset", Message: "source identity or target changed; reset checkpoint to continue"}
	case cpErr != nil:
		st.State = "blocked"
		st.BlockedReason = &client.ConnectorReason{Code: "checkpoint_incompatible", Message: RedactText(cpErr.Error())}
	case active != nil:
		st.State = "syncing"
	case rec.AutoPaused:
		st.State = "blocked"
		st.BlockedReason = &client.ConnectorReason{Code: "consecutive_failures", Message: fmt.Sprintf("run paused after %d consecutive failures", rec.ConsecutiveFailures)}
	case rec.Paused:
		st.State = "paused"
	case rec.LastError != nil:
		st.State = "error"
	case secretBlock != nil:
		st.State = "blocked"
		st.BlockedReason = secretBlock
	default:
		st.State = "idle"
	}
	if rec.BlockedReason != nil && st.BlockedReason == nil {
		b := *rec.BlockedReason
		b.Message = RedactText(b.Message)
		st.BlockedReason = &b
	}
	return st, nil
}

func checkpointValueType(v string) string {
	if v == "" {
		return "null"
	}
	if _, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return "timestamp"
	}
	if _, err := fmt.Sscanf(v, "%d", new(int64)); err == nil {
		// Sscanf succeeds only when the input starts with a number; confirm
		// the whole string is numeric.
		if len(strings.Trim(v, "0123456789+-")) == 0 {
			return "number"
		}
	}
	if v == "true" || v == "false" {
		return "boolean"
	}
	return "string"
}

// Run admits one serialized manual sync run, resolves credentials, and runs
// the registered source adapter. Missing secrets fail closed before any
// adapter call. Same idempotencyKey + same request returns the existing run.
func (s *Service) Run(ctx context.Context, name string, req client.ConnectorRunRequest) (client.ConnectorRun, error) {
	return s.runWithTrigger(ctx, name, req, "manual", "")
}

func (s *Service) runWithTrigger(ctx context.Context, name string, req client.ConnectorRunRequest, trigger, idempotencyKey string) (client.ConnectorRun, error) {
	var reqTimeout time.Duration
	if strings.TrimSpace(req.Timeout) != "" {
		d, err := time.ParseDuration(req.Timeout)
		if err != nil || d <= 0 || d > maxRunTimeout {
			return client.ConnectorRun{}, &Error{Code: DiagInvalidValue, Message: fmt.Sprintf("timeout %q must be positive and at most 24h", req.Timeout), Status: 400}
		}
		reqTimeout = d
	}
	s.mu.Lock()
	rec, err := s.store.loadRecord(name)
	if err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	}
	if idempotencyKey == "" {
		idempotencyKey = req.IdempotencyKey
	}
	req.IdempotencyKey = idempotencyKey
	requestHash := sha256Hex(rec.SpecHash + "|" + rec.SourceIdentityHash + "|" + trigger)
	if key := req.IdempotencyKey; key != "" {
		runs, err := s.store.listRuns(name)
		if err != nil {
			s.mu.Unlock()
			return client.ConnectorRun{}, err
		}
		for i := range runs {
			if runs[i].IdempotencyKey != key {
				continue
			}
			if runs[i].RequestHash == requestHash {
				existing := runs[i]
				s.mu.Unlock()
				return existing, nil
			}
			s.mu.Unlock()
			return client.ConnectorRun{}, &Error{Code: "idempotency_conflict", Message: fmt.Sprintf("idempotency key %q was already used with a different connector request", key), Status: 409}
		}
	}
	if rec.Paused {
		s.mu.Unlock()
		return client.ConnectorRun{}, &Error{Code: "connector_paused", Message: fmt.Sprintf("connector %q is paused; resume it before running", name), Status: 409}
	}
	if active, err := s.store.activeRun(name); err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	} else if active != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q already has an active sync run %q", name, active.RunID), Status: 409}
	}
	if runID := s.activeRunID[name]; runID != "" {
		s.mu.Unlock()
		return client.ConnectorRun{}, &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q already has an active sync run %q", name, runID), Status: 409}
	}
	now := s.stamp()
	runID, err := newRunID()
	if err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	}
	run := client.ConnectorRun{
		SchemaVersion:      client.ConnectorSchemaVersion,
		RunID:              runID,
		Connector:          name,
		Trigger:            trigger,
		DefinitionVersion:  rec.Version,
		SpecHash:           rec.SpecHash,
		SourceIdentityHash: rec.SourceIdentityHash,
		LeaseOwner:         "daemon",
		State:              "queued",
		IdempotencyKey:     req.IdempotencyKey,
		RequestHash:        requestHash,
		Attempts:           1,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if rec.Definition.Limits != nil {
		run.Bounds = client.ConnectorRunBounds{
			MaxPages:   rec.Definition.Limits.MaxPages,
			MaxObjects: rec.Definition.Limits.MaxObjects,
			MaxBytes:   rec.Definition.Limits.MaxBytes,
		}
	}
	timeout := 30 * time.Minute
	if rec.Definition.Policy != nil {
		if rec.Definition.Policy.Timeout != "" {
			run.Bounds.Timeout = rec.Definition.Policy.Timeout
			if d, err := time.ParseDuration(rec.Definition.Policy.Timeout); err == nil && d > 0 {
				timeout = d
			}
		}
		if rec.Definition.Policy.PauseAfterConsecutiveFailures > 0 {
			if rec.ConsecutiveFailures >= rec.Definition.Policy.PauseAfterConsecutiveFailures {
				rec.AutoPaused = true
				rec.Paused = true
				rec.Enabled = false
				rec.BlockedReason = &client.ConnectorReason{Code: "consecutive_failures", Message: fmt.Sprintf("run paused after %d consecutive failures", rec.ConsecutiveFailures)}
				_ = s.store.saveRecord(rec)
				s.mu.Unlock()
				return client.ConnectorRun{}, &Error{Code: "connector_busy", Message: fmt.Sprintf("connector %q is blocked after %d consecutive failures; resume it before running", name, rec.ConsecutiveFailures), Status: 409}
			}
		}
	}
	if reqTimeout > 0 && reqTimeout < timeout {
		timeout = reqTimeout
	}
	if err := s.store.saveRun(&run); err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	}
	if err := s.store.writeLease(name, run.RunID, run.LeaseOwner); err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	done := make(chan struct{})
	s.activeCancel[name] = cancel
	s.activeRunID[name] = run.RunID
	s.activeDone[name] = done
	s.mu.Unlock()
	return s.execute(runCtx, rec, run, cancel, done)
}

func newRunID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run-" + hex.EncodeToString(b[:]), nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *Service) setRunState(run *client.ConnectorRun, state string) error {
	run.State = state
	run.UpdatedAt = s.stamp()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.saveRun(run)
}

func (s *Service) execute(ctx context.Context, rec *connectorRecord, run client.ConnectorRun, cancel context.CancelFunc, done chan struct{}) (client.ConnectorRun, error) {
	defer func() {
		cancel()
		s.mu.Lock()
		if s.activeRunID[run.Connector] == run.RunID {
			delete(s.activeCancel, run.Connector)
			delete(s.activeRunID, run.Connector)
			delete(s.activeDone, run.Connector)
		}
		s.store.clearLease(run.Connector, run.RunID)
		s.store.pruneRuns(run.Connector)
		s.mu.Unlock()
		select {
		case <-done:
		default:
			close(done)
		}
	}()

	run.State = "planning"
	run.StartedAt = s.stamp()
	run.UpdatedAt = run.StartedAt
	if err := s.setRunState(&run, "planning"); err != nil {
		return run, err
	}

	creds, _, resErr := ResolveSecrets(rec.Definition, s.lookup)
	if resErr != nil {
		resErr.Message = creds.Redact(resErr.Message)
		return s.settleFailure(rec, run, creds, resErr, false)
	}
	if err := ctx.Err(); err != nil {
		return s.settleContext(rec, run, creds, err)
	}

	cp, cpErr := s.store.loadCheckpoint(run.Connector)
	if cpErr != nil {
		return s.settleCheckpointIncompatible(rec, run, creds, cpErr.Error())
	}
	if cp != nil {
		if cp.SourceIdentityHash != run.SourceIdentityHash {
			return s.settleCheckpointIncompatible(rec, run, creds, "checkpoint source identity does not match the current connector; reset checkpoint required")
		}
		if cp.SchemaVersion > CheckpointSchemaVersion {
			return s.settleCheckpointIncompatible(rec, run, creds, fmt.Sprintf("checkpoint schema version %d is newer than supported %d", cp.SchemaVersion, CheckpointSchemaVersion))
		}
	}

	adapter := s.adapterFor(rec.SourceType)
	if adapter == nil {
		return s.settleFailure(rec, run, creds, &client.ConnectorRunError{
			Code:      "adapter_unavailable",
			Message:   fmt.Sprintf("no source adapter is registered for type %q", rec.SourceType),
			Retryable: false,
		}, false)
	}

	if err := s.setRunState(&run, "staging"); err != nil {
		return run, err
	}
	result, syncErr := adapter.Sync(ctx, SyncRequest{
		Connector:          rec.Definition,
		DefinitionVersion:  run.DefinitionVersion,
		SpecHash:           run.SpecHash,
		SourceIdentityHash: run.SourceIdentityHash,
		RunID:              run.RunID,
		PriorCheckpoint:    cp,
		Credentials:        creds,
	})
	if syncErr != nil {
		if cerr := ctx.Err(); cerr != nil {
			return s.settleContext(rec, run, creds, cerr)
		}
		runErr := &client.ConnectorRunError{Code: "commit_failed", Message: creds.Redact(syncErr.Error()), Retryable: true}
		var ae *AdapterError
		if errors.As(syncErr, &ae) {
			code := ae.Code
			if code == "" {
				code = "commit_failed"
			}
			runErr.Code = code
			runErr.Message = creds.Redact(ae.Message)
			runErr.Retryable = ae.Retryable
		}
		return s.settleFailure(rec, run, creds, runErr, false)
	}

	run.Counts = result.Counts
	run.TargetCommit = result.TargetCommit
	run.BranchHeadBefore = result.BranchHeadBefore
	run.BranchHeadAfter = result.BranchHeadAfter
	if result.Manifest != nil && len(result.Manifest) > 0 {
		digest := result.CommittedManifestDigest
		if !isSafeDigest(digest) {
			digest = sha256Hex(string(result.Manifest))
		}
		if err := writeBytesAtomic(filepath.Join(s.store.manifestsDir(run.Connector), digest+".json"), result.Manifest, 0o644); err != nil {
			return s.settleFailure(rec, run, creds, &client.ConnectorRunError{Code: "persistence_failed", Message: creds.Redact("persist manifest: " + err.Error()), Retryable: true}, false)
		}
		if result.CommittedManifestDigest == "" {
			result.CommittedManifestDigest = digest
		}
	}
	if err := s.setRunState(&run, "committing"); err != nil {
		return run, err
	}
	now := s.stamp()
	newCP := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               run.Connector,
		DefinitionVersion:       run.DefinitionVersion,
		SpecHash:                run.SpecHash,
		SourceIdentityHash:      run.SourceIdentityHash,
		SourceCheckpoint:        result.SourceCheckpoint,
		CommittedManifestDigest: result.CommittedManifestDigest,
		CommittedHead:           result.BranchHeadAfter,
		LastRunID:               run.RunID,
		UpdatedAt:               now,
	}
	if newCP.CommittedHead == "" {
		newCP.CommittedHead = result.TargetCommit
	}
	if err := s.store.saveCheckpoint(newCP); err != nil {
		return s.settleFailure(rec, run, creds, &client.ConnectorRunError{Code: "persistence_failed", Message: creds.Redact("persist checkpoint: " + err.Error()), Retryable: true}, false)
	}
	if err := s.setRunState(&run, "checkpointed"); err != nil {
		return run, err
	}
	run.State = "succeeded"
	run.FinishedAt = s.stamp()
	run.UpdatedAt = run.FinishedAt
	run.Error = nil
	s.mu.Lock()
	if err := s.store.saveRun(&run); err != nil {
		s.mu.Unlock()
		return run, err
	}
	if fresh, err := s.store.loadRecord(run.Connector); err == nil {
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
		if err := s.store.saveRecord(fresh); err != nil {
			s.mu.Unlock()
			return run, err
		}
	}
	s.mu.Unlock()
	// The checkpoint now durably records this finished commit; the pending
	// adapter hand-off is no longer needed.
	_ = clearPendingSyncResult(s.store, run.Connector, run.RunID)
	s.wakeScheduler()
	if notify := s.notifier(); notify != nil && result.BranchHeadAfter != "" {
		notified := map[string]bool{}
		ids := append([]string(nil), result.TargetCommits...)
		if result.TargetCommit != "" && !targetCommitListContains(ids, result.TargetCommit) {
			ids = append(ids, result.TargetCommit)
		}
		for _, id := range ids {
			if id == "" || notified[id] {
				continue
			}
			notified[id] = true
			notify(rec.Definition.Target.Repository, rec.Definition.Target.Branch, id)
		}
	}
	return run, nil
}

func targetCommitListContains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func isSafeDigest(s string) bool {
	if len(s) < 16 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

func (s *Service) settleCheckpointIncompatible(rec *connectorRecord, run client.ConnectorRun, creds Credentials, message string) (client.ConnectorRun, error) {
	s.mu.Lock()
	if fresh, err := s.store.loadRecord(run.Connector); err == nil {
		fresh.NeedsReset = true
		fresh.UpdatedAt = s.stamp()
		_ = s.store.saveRecord(fresh)
	}
	s.mu.Unlock()
	return s.settleFailure(rec, run, creds, &client.ConnectorRunError{
		Code:      "checkpoint_incompatible",
		Message:   creds.Redact(message),
		Retryable: false,
	}, false)
}

func (s *Service) settleContext(rec *connectorRecord, run client.ConnectorRun, creds Credentials, ctxErr error) (client.ConnectorRun, error) {
	if errors.Is(ctxErr, context.DeadlineExceeded) {
		return s.settleFailure(rec, run, creds, &client.ConnectorRunError{
			Code:      "source_timeout",
			Message:   "sync run exceeded its timeout",
			Retryable: true,
		}, false)
	}
	run.State = "cancelled"
	run.Error = &client.ConnectorRunError{Code: "cancelled", Message: "sync run cancelled", Retryable: false}
	run.UpdatedAt = s.stamp()
	run.FinishedAt = run.UpdatedAt
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.saveRun(&run); err != nil {
		return run, err
	}
	return run, nil
}

func (s *Service) settleFailure(rec *connectorRecord, run client.ConnectorRun, creds Credentials, runErr *client.ConnectorRunError, cancelled bool) (client.ConnectorRun, error) {
	now := s.stamp()
	run.State = "failed"
	if cancelled {
		run.State = "cancelled"
	}
	runErr.Message = creds.Redact(runErr.Message)
	run.Error = runErr
	run.UpdatedAt = now
	run.FinishedAt = now
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.saveRun(&run); err != nil {
		return run, err
	}
	if fresh, err := s.store.loadRecord(run.Connector); err == nil {
		fresh.LastFailureRunID = run.RunID
		fresh.LastFailureAt = now
		fresh.UpdatedAt = now
		if runErr != nil {
			fresh.LastError = &client.ConnectorReason{Code: runErr.Code, Message: runErr.Message}
			if runErr.Code == "checkpoint_incompatible" {
				fresh.NeedsReset = true
			}
		}
		if !cancelled {
			fresh.ConsecutiveFailures++
			if fresh.Definition.Policy != nil && fresh.Definition.Policy.PauseAfterConsecutiveFailures > 0 &&
				fresh.ConsecutiveFailures >= fresh.Definition.Policy.PauseAfterConsecutiveFailures {
				fresh.AutoPaused = true
				fresh.Paused = true
				fresh.Enabled = false
				fresh.BlockedReason = &client.ConnectorReason{
					Code:    "consecutive_failures",
					Message: fmt.Sprintf("run paused after %d consecutive failures", fresh.ConsecutiveFailures),
				}
			}
		}
		if err := s.store.saveRecord(fresh); err != nil {
			return run, err
		}
	}
	return run, nil
}

// Cancel requests cancellation of the active sync run and waits briefly for
// it to settle. When the daemon restarted with a stale non-terminal run,
// the run is settled cancelled directly.
func (s *Service) Cancel(name string) (client.ConnectorRun, error) {
	s.mu.Lock()
	if _, err := s.store.loadRecord(name); err != nil {
		s.mu.Unlock()
		return client.ConnectorRun{}, err
	}
	cancel := s.activeCancel[name]
	runID := s.activeRunID[name]
	done := s.activeDone[name]
	if runID == "" {
		active, err := s.store.activeRun(name)
		if err != nil {
			s.mu.Unlock()
			return client.ConnectorRun{}, err
		}
		if active == nil {
			s.mu.Unlock()
			return client.ConnectorRun{}, &Error{Code: "not_found", Message: fmt.Sprintf("connector %q has no active run", name), Status: 404}
		}
		active.State = "cancelled"
		active.Error = &client.ConnectorRunError{Code: "cancelled", Message: "sync run cancelled", Retryable: false}
		active.UpdatedAt = s.stamp()
		active.FinishedAt = active.UpdatedAt
		if err := s.store.saveRun(active); err != nil {
			s.mu.Unlock()
			return client.ConnectorRun{}, err
		}
		s.store.clearLease(name, active.RunID)
		final := *active
		s.mu.Unlock()
		return final, nil
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.store.loadRun(name, runID)
	if err != nil {
		return client.ConnectorRun{}, err
	}
	return *run, nil
}
