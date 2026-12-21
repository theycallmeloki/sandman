package connectors

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// CheckpointSchemaVersion is the current connector checkpoint/manifest schema.
const CheckpointSchemaVersion = 1

// MaxRunHistory bounds terminal run records retained per connector (active
// runs are always retained).
const MaxRunHistory = 200

// Error is a control-plane connector error carrying a stable code and HTTP
// status. Messages never contain secret values.
type Error struct {
	Code    string
	Message string
	Status  int
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// HTTPStatus lets the API error classifier map a connector error without
// parsing its message.
func (e *Error) HTTPStatus() int {
	if e.Status == 0 {
		return 400
	}
	return e.Status
}

// Adapter is the compiled-in source adapter extension point (ADR 0008 section
// 9). Only the shared core resolves credentials, owns leases/run journals,
// commits, checkpoints, and status; adapters receive narrow frozen inputs.
type Adapter interface {
	Type() string
	Sync(ctx context.Context, req SyncRequest) (SyncResult, error)
}

// SyncRequest is the frozen input to one adapter attempt.
type SyncRequest struct {
	Connector          client.Connector
	DefinitionVersion  int
	SpecHash           string
	SourceIdentityHash string
	RunID              string
	PriorCheckpoint    *Checkpoint
	Credentials        Credentials
}

// SyncResult is the adapter's successful outcome. The shared core persists
// the manifest/checkpoint and finishes the run; adapters never mutate branches
// or secret state directly.
type SyncResult struct {
	Counts                  client.ConnectorRunCounts
	TargetCommit            string
	TargetCommits           []string
	BranchHeadBefore        string
	BranchHeadAfter         string
	SourceCheckpoint        map[string]string
	CommittedManifestDigest string
	Manifest                []byte
}

// AdapterError is an adapter-classified failure (stable code, retryable, and
// a message that the core redacts before persisting).
type AdapterError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e *AdapterError) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// Checkpoint is the authoritative durable checkpoint reference for a
// connector. Secret values never appear here.
type Checkpoint struct {
	SchemaVersion           int               `json:"schemaVersion"`
	Connector               string            `json:"connector"`
	DefinitionVersion       int               `json:"definitionVersion"`
	SpecHash                string            `json:"specHash"`
	SourceIdentityHash      string            `json:"sourceIdentityHash"`
	SourceCheckpoint        map[string]string `json:"sourceCheckpoint,omitempty"`
	CommittedManifestDigest string            `json:"committedManifestDigest"`
	CommittedHead           string            `json:"committedHead"`
	LastRunID               string            `json:"lastRunId"`
	UpdatedAt               string            `json:"updatedAt"`
}

type connectorRecord struct {
	SchemaVersion         int                     `json:"schemaVersion"`
	Version               int                     `json:"version"`
	Name                  string                  `json:"name"`
	Definition            client.Connector        `json:"definition"`
	SpecHash              string                  `json:"specHash"`
	SourceIdentityHash    string                  `json:"sourceIdentityHash"`
	SourceType            string                  `json:"sourceType"`
	CreatedAt             string                  `json:"createdAt"`
	UpdatedAt             string                  `json:"updatedAt"`
	Enabled               bool                    `json:"enabled"`
	Paused                bool                    `json:"paused"`
	AutoPaused            bool                    `json:"autoPaused,omitempty"`
	ConsecutiveFailures   int                     `json:"consecutiveFailures,omitempty"`
	LastSuccessRunID      string                  `json:"lastSuccessRunId,omitempty"`
	LastSuccessAt         string                  `json:"lastSuccessAt,omitempty"`
	LastFailureRunID      string                  `json:"lastFailureRunId,omitempty"`
	LastFailureAt         string                  `json:"lastFailureAt,omitempty"`
	LastError             *client.ConnectorReason `json:"lastError,omitempty"`
	BlockedReason         *client.ConnectorReason `json:"blockedReason,omitempty"`
	NeedsReset            bool                    `json:"needsReset,omitempty"`
	NextRunAt             string                  `json:"nextRunAt,omitempty"`
	LastSlot              string                  `json:"lastSlot,omitempty"`
	LastUpdateKey         string                  `json:"lastUpdateKey,omitempty"`
	LastUpdateFingerprint string                  `json:"lastUpdateFingerprint,omitempty"`
	LastResetKey          string                  `json:"lastResetKey,omitempty"`
}

type versionArchive struct {
	SchemaVersion      int              `json:"schemaVersion"`
	Version            int              `json:"version"`
	Connector          string           `json:"connector"`
	CreatedAt          string           `json:"createdAt"`
	SpecHash           string           `json:"specHash"`
	SourceIdentityHash string           `json:"sourceIdentityHash"`
	Declaration        client.Connector `json:"declaration"`
}

type resetHistoryRecord struct {
	At                        string `json:"at"`
	PreviousCheckpointDigest  string `json:"previousCheckpointDigest,omitempty"`
	PreviousCommittedManifest string `json:"previousCommittedManifestDigest,omitempty"`
	PreviousCommittedHead     string `json:"previousCommittedHead,omitempty"`
}

// Store persists connector definitions, immutable versions, checkpoints,
// manifests, and run journals under <state>/connectors.
type Store struct {
	base string
	now  func() time.Time
}

// NewStore returns a store rooted at <state>/connectors.
func NewStore(stateDir string) *Store {
	return &Store{base: filepath.Join(stateDir, stateinventory.RootConnectors), now: time.Now}
}

// Base returns the connectors state root.
func (s *Store) Base() string { return s.base }

func (s *Store) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Store) stamp() string {
	return s.clock().UTC().Format(time.RFC3339Nano)
}

func (s *Store) connDir(name string) string {
	return filepath.Join(s.base, name)
}
func (s *Store) definitionPath(name string) string {
	return filepath.Join(s.connDir(name), "definition.json")
}
func (s *Store) versionPath(name string, version int) string {
	return filepath.Join(s.connDir(name), "versions", fmt.Sprintf("%d.json", version))
}
func (s *Store) checkpointPath(name string) string {
	return filepath.Join(s.connDir(name), "checkpoint.json")
}
func (s *Store) runsDir(name string) string {
	return filepath.Join(s.connDir(name), "runs")
}
func (s *Store) runPath(name, runID string) string {
	return filepath.Join(s.runsDir(name), runID+".json")
}
func (s *Store) leasePath(name string) string {
	return filepath.Join(s.connDir(name), "lease.json")
}
func (s *Store) manifestsDir(name string) string {
	return filepath.Join(s.connDir(name), "manifests")
}
func (s *Store) stagingDir(name string) string {
	return filepath.Join(s.connDir(name), "staging")
}
func (s *Store) resetsPath(name string) string {
	return filepath.Join(s.connDir(name), "resets.jsonl")
}

func writeJSONAtomic(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writeBytesAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (s *Store) loadRecord(name string) (*connectorRecord, error) {
	b, err := os.ReadFile(s.definitionPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &Error{Code: "not_found", Message: fmt.Sprintf("connector %q not found", name), Status: 404}
		}
		return nil, err
	}
	var rec connectorRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, &Error{Code: "invalid_connector", Message: fmt.Sprintf("connector %q record is corrupt: %v", name, err), Status: 500}
	}
	if rec.SchemaVersion > client.ConnectorSchemaVersion {
		return nil, &Error{Code: "checkpoint_incompatible", Message: fmt.Sprintf("connector %q was written by a newer sandman schema version %d", name, rec.SchemaVersion), Status: 409}
	}
	if rec.Name == "" {
		rec.Name = name
	}
	return &rec, nil
}

func (s *Store) saveRecord(rec *connectorRecord) error {
	rec.SchemaVersion = client.ConnectorSchemaVersion
	return writeJSONAtomic(s.definitionPath(rec.Name), rec, 0o644)
}

func (s *Store) saveVersion(rec *connectorRecord) error {
	archive := versionArchive{
		SchemaVersion:      client.ConnectorSchemaVersion,
		Version:            rec.Version,
		Connector:          rec.Name,
		CreatedAt:          rec.UpdatedAt,
		SpecHash:           rec.SpecHash,
		SourceIdentityHash: rec.SourceIdentityHash,
		Declaration:        rec.Definition,
	}
	return writeJSONAtomic(s.versionPath(rec.Name, rec.Version), archive, 0o644)
}

func (s *Store) loadCheckpoint(name string) (*Checkpoint, error) {
	b, err := os.ReadFile(s.checkpointPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return nil, &Error{Code: "checkpoint_incompatible", Message: fmt.Sprintf("connector %q checkpoint is corrupt: %v", name, err), Status: 409}
	}
	if cp.SchemaVersion > CheckpointSchemaVersion {
		return nil, &Error{Code: "checkpoint_incompatible", Message: fmt.Sprintf("connector %q checkpoint schema version %d is newer than supported %d", name, cp.SchemaVersion, CheckpointSchemaVersion), Status: 409}
	}
	return &cp, nil
}

func (s *Store) saveCheckpoint(cp *Checkpoint) error {
	cp.SchemaVersion = CheckpointSchemaVersion
	return writeJSONAtomic(s.checkpointPath(cp.Connector), cp, 0o644)
}

func (s *Store) saveRun(run *client.ConnectorRun) error {
	return writeJSONAtomic(s.runPath(run.Connector, run.RunID), run, 0o644)
}

func (s *Store) loadRun(name, runID string) (*client.ConnectorRun, error) {
	if strings.ContainsAny(runID, `/\`) || runID == "" || strings.HasPrefix(runID, ".") {
		return nil, &Error{Code: "invalid_connector", Message: fmt.Sprintf("invalid run id %q", runID), Status: 400}
	}
	b, err := os.ReadFile(s.runPath(name, runID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &Error{Code: "not_found", Message: fmt.Sprintf("connector run %q not found", runID), Status: 404}
		}
		return nil, err
	}
	var run client.ConnectorRun
	if err := json.Unmarshal(b, &run); err != nil {
		return nil, &Error{Code: "invalid_connector", Message: fmt.Sprintf("connector run %q record is corrupt", runID), Status: 500}
	}
	if run.RunID == "" {
		run.RunID = runID
	}
	return &run, nil
}

func (s *Store) listRuns(name string) ([]client.ConnectorRun, error) {
	entries, err := os.ReadDir(s.runsDir(name))
	if err != nil {
		if os.IsNotExist(err) {
			return []client.ConnectorRun{}, nil
		}
		return nil, err
	}
	var runs []client.ConnectorRun
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		runID := strings.TrimSuffix(e.Name(), ".json")
		run, err := s.loadRun(name, runID)
		if err != nil {
			continue
		}
		runs = append(runs, *run)
	}
	sort.Slice(runs, func(i, j int) bool {
		if runs[i].CreatedAt != runs[j].CreatedAt {
			return runs[i].CreatedAt > runs[j].CreatedAt
		}
		return runs[i].RunID > runs[j].RunID
	})
	return runs, nil
}

func terminalRunState(state string) bool {
	switch state {
	case "succeeded", "failed", "cancelled":
		return true
	}
	return false
}

func (s *Store) activeRun(name string) (*client.ConnectorRun, error) {
	runs, err := s.listRuns(name)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if !terminalRunState(runs[i].State) {
			return &runs[i], nil
		}
	}
	return nil, nil
}

func (s *Store) pruneRuns(name string) {
	runs, err := s.listRuns(name)
	if err != nil {
		return
	}
	terminal := 0
	for _, run := range runs { // newest first
		if !terminalRunState(run.State) {
			continue
		}
		terminal++
		if terminal > MaxRunHistory {
			_ = os.Remove(s.runPath(name, run.RunID))
		}
	}
}

func (s *Store) writeLease(name, runID, owner string) error {
	lease := map[string]string{
		"connector": name,
		"runId":     runID,
		"owner":     owner,
		"heartbeat": s.stamp(),
	}
	return writeJSONAtomic(s.leasePath(name), lease, 0o644)
}

func (s *Store) clearLease(name, runID string) {
	b, err := os.ReadFile(s.leasePath(name))
	if err != nil {
		return
	}
	var lease map[string]string
	if json.Unmarshal(b, &lease) == nil && (runID == "" || lease["runId"] == runID) {
		_ = os.Remove(s.leasePath(name))
	}
}

func (s *Store) appendResetHistory(name string, rec resetHistoryRecord) error {
	if err := os.MkdirAll(s.connDir(name), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(s.resetsPath(name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// readResetHistory is exposed for tests and diagnostics.
func (s *Store) readResetHistory(name string) ([]resetHistoryRecord, error) {
	f, err := os.Open(s.resetsPath(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []resetHistoryRecord
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec resetHistoryRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, sc.Err()
}

func caseNameCollision(base, name string) (string, bool) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != name && strings.EqualFold(e.Name(), name) {
			return e.Name(), true
		}
	}
	return "", false
}
