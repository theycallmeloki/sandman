package backfill

// Durable backfill storage layout (sandman-9j9.2.24 / B9).
//
// A backfill is stored under <state>/backfills/ as:
//
//   <id>.json                         compact mutable manifest/header
//   <id>/gen-NNNNNN/plan/meta.json    immutable plan metadata + frozen snapshots
//   <id>/gen-NNNNNN/plan/chunk-NNNNNN.json
//   <id>/gen-NNNNNN/progress/NNNNNN.json
//
// The manifest holds record state, progress counters, the pending cursor, and
// the list of currently in-flight items; it is small and independent of item
// count. Immutable plan chunks are written once per generation and never
// rewritten. Mutable terminal item evidence lives in bounded progress chunks
// keyed by plan chunk, so a single-item update rewrites at most one progress
// chunk plus the compact manifest. A legacy single-record file (no
// storageLayout marker) is still readable and is migrated atomically into a
// fresh generation before the manifest replaces it.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

const (
	// StorageLayoutChunkedV1 identifies the manifest-based storage layout.
	StorageLayoutChunkedV1 = "chunked-v1"
	// DefaultPlanChunkSize bounds the number of items in one immutable plan
	// chunk and one mutable progress chunk.
	DefaultPlanChunkSize = 256

	// LegacyMaxRecordBytes bounds a legacy single-record backfill file read
	// or migrated in one piece. Legacy files are decoded fully; larger
	// records are refused explicitly instead of risking unbounded memory.
	LegacyMaxRecordBytes = 1 << 30 // 1 GiB
	// LegacyMaxItems bounds the item count of a legacy single-record file.
	LegacyMaxItems = 1_000_000
)

// ErrLegacyBackfill reports that the top-level record file is still in the
// legacy single-record format.
var ErrLegacyBackfill = errors.New("legacy single-record backfill")

// RecordKind describes the on-disk representation of a backfill id.
type RecordKind int

const (
	// RecordMissing means no top-level record file exists.
	RecordMissing RecordKind = iota
	// RecordLegacy means a full single-record JSON file exists.
	RecordLegacy
	// RecordChunked means a chunked-storage manifest exists.
	RecordChunked
)

// Store owns the durable backfill files beneath one backfills directory.
type Store struct {
	Dir string
}

// NewStore returns a store rooted at dir (<state>/backfills).
func NewStore(dir string) *Store { return &Store{Dir: dir} }

// Path returns the top-level record/manifest path for id.
func (s *Store) Path(id string) string { return filepath.Join(s.Dir, id+".json") }

// GenDir returns the generation directory for one committed layout version.
func (s *Store) GenDir(id string, gen int) string {
	return filepath.Join(s.Dir, id, fmt.Sprintf("gen-%06d", gen))
}

// ActiveItem is the compact manifest entry for one in-flight item.
type ActiveItem struct {
	Index   int    `json:"index"`
	State   string `json:"state"`
	JobID   string `json:"jobId,omitempty"`
	Started string `json:"started,omitempty"`
}

// PendingSkip records a bulk skip of every still-pending item (cancel or
// failure-policy stop) without materializing one file per item.
type PendingSkip struct {
	Reason   string `json:"reason"`
	Finished string `json:"finished"`
}

// Counts tracks the item buckets maintained incrementally by the manifest.
// Running is derived from len(Active); Total comes from Plan.Total.
type Counts struct {
	Pending int `json:"pending"`
	Success int `json:"success"`
	Failure int `json:"failure"`
	Killed  int `json:"killed"`
	Skipped int `json:"skipped"`
}

// PlanIndex describes the immutable chunked plan.
type PlanIndex struct {
	Total     int `json:"total"`
	ChunkSize int `json:"chunkSize"`
	Chunks    int `json:"chunks"`
}

// Manifest is the compact top-level mutable record header.
type Manifest struct {
	SchemaVersion     int                      `json:"schemaVersion"`
	StorageLayout     string                   `json:"storageLayout"`
	Generation        int                      `json:"generation"`
	ID                string                   `json:"id"`
	State             string                   `json:"state"`
	Repo              string                   `json:"repo"`
	Branches          []string                 `json:"branches"`
	From              string                   `json:"from"`
	To                string                   `json:"to"`
	FailedOnly        bool                     `json:"failedOnly"`
	MaxConcurrency    int                      `json:"maxConcurrency"`
	DownstreamPolicy  string                   `json:"downstreamPolicy"`
	DestinationBranch string                   `json:"destinationBranch"`
	FailurePolicy     string                   `json:"failurePolicy"`
	InputPolicy       string                   `json:"inputPolicy,omitempty"`
	CreatedAt         string                   `json:"createdAt"`
	StartedAt         string                   `json:"startedAt,omitempty"`
	FinishedAt        string                   `json:"finishedAt,omitempty"`
	CancelRequested   bool                     `json:"cancelRequested"`
	Warnings          []string                 `json:"warnings"`
	SideEffects       *client.SideEffectPolicy `json:"sideEffects,omitempty"`
	Plan              PlanIndex                `json:"plan"`
	Counts            Counts                   `json:"counts"`
	NextPending       int                      `json:"nextPending"`
	Active            []ActiveItem             `json:"active,omitempty"`
	PendingSkipped    *PendingSkip             `json:"pendingSkipped,omitempty"`
}

// Progress projects the manifest counters into the public progress shape.
func (m *Manifest) Progress() client.BackfillProgress {
	p := client.BackfillProgress{
		Total:       m.Plan.Total,
		Pending:     m.Counts.Pending,
		Running:     len(m.Active),
		Success:     m.Counts.Success,
		Failure:     m.Counts.Failure,
		Killed:      m.Counts.Killed,
		Skipped:     m.Counts.Skipped,
		RunningJobs: []string{},
	}
	for _, a := range m.Active {
		if a.JobID != "" {
			p.RunningJobs = append(p.RunningJobs, a.JobID)
		}
	}
	return p
}

// ActiveCount reports the number of in-flight items in O(len(active)).
func (m *Manifest) ActiveCount() int { return len(m.Active) }

// PendingCount reports the remaining pending item count in O(1).
func (m *Manifest) PendingCount() int { return m.Counts.Pending }

// HasFailure reports whether any failed or killed item exists in O(1).
func (m *Manifest) HasFailure() bool { return m.Counts.Failure+m.Counts.Killed > 0 }

// NextPendingIndex returns the pending cursor in O(1).
func (m *Manifest) NextPendingIndex() int { return m.NextPending }

// FindActive returns the active entry for index idx, if any.
func (m *Manifest) FindActive(idx int) (ActiveItem, bool) {
	for _, a := range m.Active {
		if a.Index == idx {
			return a, true
		}
	}
	return ActiveItem{}, false
}

// HeaderRecord returns a BackfillRecord carrying the manifest identity and
// progress counters but no items. It is used by bounded operations that only
// need record metadata.
func (m *Manifest) HeaderRecord(frozen []client.BackfillPipelineSnapshot) *client.BackfillRecord {
	rec := &client.BackfillRecord{
		SchemaVersion:     m.SchemaVersion,
		ID:                m.ID,
		State:             m.State,
		Repo:              m.Repo,
		Branches:          cloneStringsNonNil(m.Branches),
		From:              m.From,
		To:                m.To,
		FailedOnly:        m.FailedOnly,
		MaxConcurrency:    m.MaxConcurrency,
		DownstreamPolicy:  m.DownstreamPolicy,
		DestinationBranch: m.DestinationBranch,
		FailurePolicy:     m.FailurePolicy,
		InputPolicy:       m.InputPolicy,
		CreatedAt:         m.CreatedAt,
		StartedAt:         m.StartedAt,
		FinishedAt:        m.FinishedAt,
		CancelRequested:   m.CancelRequested,
		Items:             []client.BackfillItem{},
		Progress:          m.Progress(),
		Warnings:          cloneStringsNonNil(m.Warnings),
		SideEffects:       cloneSideEffectPolicy(m.SideEffects),
		FrozenPipelines:   cloneSnapshots(frozen),
	}
	return rec
}

// PlanMeta is immutable plan metadata for one generation.
type PlanMeta struct {
	SchemaVersion   int                               `json:"schemaVersion"`
	ID              string                            `json:"id"`
	Generation      int                               `json:"generation"`
	Plan            PlanIndex                         `json:"plan"`
	FrozenPipelines []client.BackfillPipelineSnapshot `json:"frozenPipelines,omitempty"`
}

// Snapshot returns the frozen snapshot for pipeline name.
func (p *PlanMeta) Snapshot(name string) (client.BackfillPipelineSnapshot, bool) {
	for _, snap := range p.FrozenPipelines {
		if snap.Name == name {
			return snap, true
		}
	}
	return client.BackfillPipelineSnapshot{}, false
}

// PlanItem is the immutable planning portion of one backfill item. The
// frozen pipeline snapshot is stored once in PlanMeta and referenced by
// Pipeline; a legacy plan patch may carry an embedded snapshot.
type PlanItem struct {
	Pipeline          string                           `json:"pipeline"`
	Revision          string                           `json:"revision"`
	Branch            string                           `json:"branch"`
	DestinationBranch string                           `json:"destinationBranch,omitempty"`
	Provenance        []string                         `json:"provenance"`
	Frozen            bool                             `json:"frozen,omitempty"`
	InputPolicy       string                           `json:"inputPolicy,omitempty"`
	InputBindings     []client.BackfillInputBinding    `json:"inputBindings,omitempty"`
	PipelineVersion   int                              `json:"pipelineVersion,omitempty"`
	SpecCommit        string                           `json:"specCommit,omitempty"`
	ImageDigest       *string                          `json:"imageDigest,omitempty"`
	FrozenPipeline    *client.BackfillPipelineSnapshot `json:"frozenPipeline,omitempty"`
}

// PlanChunk is one immutable bounded chunk of planned items.
type PlanChunk struct {
	Chunk int        `json:"chunk"`
	Start int        `json:"start"`
	Items []PlanItem `json:"items"`
}

// ProgressEntry is the mutable terminal/override evidence for one item.
type ProgressEntry struct {
	Index        int      `json:"index"`
	State        string   `json:"state"`
	JobID        string   `json:"jobId,omitempty"`
	OutputCommit string   `json:"outputCommit,omitempty"`
	Provenance   []string `json:"provenance"`
	Reason       string   `json:"reason,omitempty"`
	Started      string   `json:"started,omitempty"`
	Finished     string   `json:"finished,omitempty"`
}

// ProgressChunk is one bounded mutable progress shard aligned with a plan
// chunk.
type ProgressChunk struct {
	Chunk   int             `json:"chunk"`
	Entries []ProgressEntry `json:"entries"`
}

// ProgressEntryFromItem builds a complete progress entry from an item.
func ProgressEntryFromItem(idx int, it client.BackfillItem) ProgressEntry {
	return ProgressEntry{
		Index:        idx,
		State:        it.State,
		JobID:        it.JobID,
		OutputCommit: it.OutputCommit,
		Provenance:   cloneStringsNonNil(it.Provenance),
		Reason:       it.Reason,
		Started:      it.Started,
		Finished:     it.Finished,
	}
}

// ApplyProgressEntry merges a progress entry onto an item.
func ApplyProgressEntry(it *client.BackfillItem, pe ProgressEntry) {
	it.State = pe.State
	it.JobID = pe.JobID
	it.OutputCommit = pe.OutputCommit
	it.Provenance = cloneStringsNonNil(pe.Provenance)
	it.Reason = pe.Reason
	it.Started = pe.Started
	it.Finished = pe.Finished
}

// Kind reports whether id is missing, legacy single-record, or chunked.
func (s *Store) Kind(id string) (RecordKind, error) {
	info, err := os.Stat(s.Path(id))
	if err != nil {
		if os.IsNotExist(err) {
			return RecordMissing, nil
		}
		return RecordMissing, err
	}
	if info.Size() > LegacyMaxRecordBytes {
		return RecordLegacy, nil
	}
	chunked, err := s.hasChunkedMarker(id, info.Size())
	if err != nil {
		return RecordMissing, err
	}
	if chunked {
		return RecordChunked, nil
	}
	return RecordLegacy, nil
}

// hasChunkedMarker checks for the layout marker without reading a large
// legacy single-record file in full. The marker is emitted near the top of
// every manifest this package writes.
func (s *Store) hasChunkedMarker(id string, size int64) (bool, error) {
	path := s.Path(id)
	const probeBytes = 4096
	var b []byte
	var err error
	if size <= probeBytes {
		b, err = os.ReadFile(path)
		if err != nil {
			return false, err
		}
	} else {
		f, oerr := os.Open(path)
		if oerr != nil {
			return false, oerr
		}
		defer func() { _ = f.Close() }()
		b = make([]byte, probeBytes)
		n, rerr := f.Read(b)
		if rerr != nil && n == 0 {
			return false, rerr
		}
		b = b[:n]
	}
	text := string(b)
	return strings.Contains(text, `"storageLayout": "`+StorageLayoutChunkedV1+`"`) ||
		strings.Contains(text, `"storageLayout":"`+StorageLayoutChunkedV1+`"`), nil
}

// LoadManifest reads the compact top-level manifest. A legacy record returns
// ErrLegacyBackfill.
func (s *Store) LoadManifest(id string) (*Manifest, error) {
	info, err := os.Stat(s.Path(id))
	if err != nil {
		return nil, err
	}
	if info.Size() > LegacyMaxRecordBytes {
		return nil, fmt.Errorf("backfill record %q is %d bytes, exceeding the %d-byte legacy migration limit", id, info.Size(), LegacyMaxRecordBytes)
	}
	chunked, err := s.hasChunkedMarker(id, info.Size())
	if err != nil {
		return nil, err
	}
	if !chunked {
		return nil, ErrLegacyBackfill
	}
	b, err := os.ReadFile(s.Path(id))
	if err != nil {
		return nil, err
	}
	var probe struct {
		StorageLayout string `json:"storageLayout"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, fmt.Errorf("backfill %q has a corrupted record: %w", id, err)
	}
	if probe.StorageLayout != StorageLayoutChunkedV1 {
		return nil, ErrLegacyBackfill
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("backfill %q has a corrupted record: %w", id, err)
	}
	if m.ID == "" {
		m.ID = id
	}
	if m.Branches == nil {
		m.Branches = []string{}
	}
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
	sortActive(&m)
	return &m, nil
}

// LoadLegacyRecord reads a legacy full single-record backfill file. It
// enforces the explicit legacy size/item limits.
func (s *Store) LoadLegacyRecord(id string) (*client.BackfillRecord, error) {
	path := s.Path(id)
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > LegacyMaxRecordBytes {
		return nil, fmt.Errorf("legacy backfill record %q is %d bytes, exceeding the %d-byte legacy migration limit; split or reduce the planning range", id, info.Size(), LegacyMaxRecordBytes)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var probe struct {
		StorageLayout string `json:"storageLayout"`
	}
	if err := json.Unmarshal(b, &probe); err == nil && probe.StorageLayout == StorageLayoutChunkedV1 {
		return nil, fmt.Errorf("backfill %q is already chunked, not legacy", id)
	}
	var rec client.BackfillRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, fmt.Errorf("backfill %q has a corrupted record: %w", id, err)
	}
	if len(rec.Items) > LegacyMaxItems {
		return nil, fmt.Errorf("legacy backfill record %q has %d items, exceeding the %d-item legacy migration limit", id, len(rec.Items), LegacyMaxItems)
	}
	if rec.ID == "" {
		rec.ID = id
	}
	return &rec, nil
}

// LoadPlanMeta reads immutable plan metadata for one generation.
func (s *Store) LoadPlanMeta(id string, gen int) (*PlanMeta, error) {
	path := filepath.Join(s.GenDir(id, gen), "plan", "meta.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("backfill %q plan meta: %w", id, err)
	}
	var meta PlanMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, fmt.Errorf("backfill %q has corrupted plan metadata: %w", id, err)
	}
	return &meta, nil
}

func (s *Store) planChunkPath(id string, gen, chunk int) string {
	return filepath.Join(s.GenDir(id, gen), "plan", fmt.Sprintf("chunk-%06d.json", chunk))
}

// LoadPlanChunk reads one immutable plan chunk.
func (s *Store) LoadPlanChunk(id string, gen, chunk int) (*PlanChunk, error) {
	b, err := os.ReadFile(s.planChunkPath(id, gen, chunk))
	if err != nil {
		return nil, fmt.Errorf("backfill %q plan chunk %d: %w", id, chunk, err)
	}
	var pc PlanChunk
	if err := json.Unmarshal(b, &pc); err != nil {
		return nil, fmt.Errorf("backfill %q has corrupted plan chunk %d: %w", id, chunk, err)
	}
	return &pc, nil
}

func (s *Store) progressChunkPath(id string, gen, chunk int) string {
	return filepath.Join(s.GenDir(id, gen), "progress", fmt.Sprintf("%06d.json", chunk))
}

func (s *Store) patchPath(id string, gen, idx int) string {
	return filepath.Join(s.GenDir(id, gen), "plan", "patches", fmt.Sprintf("%06d.json", idx))
}

// LoadProgressChunk reads one mutable progress chunk. A missing chunk is an
// empty chunk.
func (s *Store) LoadProgressChunk(id string, gen, chunk int) (*ProgressChunk, error) {
	b, err := os.ReadFile(s.progressChunkPath(id, gen, chunk))
	if err != nil {
		if os.IsNotExist(err) {
			return &ProgressChunk{Chunk: chunk, Entries: []ProgressEntry{}}, nil
		}
		return nil, fmt.Errorf("backfill %q progress chunk %d: %w", id, chunk, err)
	}
	var pc ProgressChunk
	if err := json.Unmarshal(b, &pc); err != nil {
		return nil, fmt.Errorf("backfill %q has corrupted progress chunk %d: %w", id, chunk, err)
	}
	if pc.Entries == nil {
		pc.Entries = []ProgressEntry{}
	}
	return &pc, nil
}

// WriteProgressEntry atomically updates one entry in its bounded progress
// chunk. The caller must serialize writers for the same record.
func (s *Store) WriteProgressEntry(id string, gen, chunkSize int, entry ProgressEntry) error {
	if chunkSize <= 0 {
		return fmt.Errorf("backfill %q: invalid plan chunk size %d", id, chunkSize)
	}
	if entry.Index < 0 {
		return fmt.Errorf("backfill %q: negative item index %d", id, entry.Index)
	}
	entry.Provenance = cloneStringsNonNil(entry.Provenance)
	chunk := entry.Index / chunkSize
	pc, err := s.LoadProgressChunk(id, gen, chunk)
	if err != nil {
		return err
	}
	updated := false
	for i := range pc.Entries {
		if pc.Entries[i].Index == entry.Index {
			pc.Entries[i] = entry
			updated = true
			break
		}
	}
	if !updated {
		pc.Entries = append(pc.Entries, entry)
	}
	sort.Slice(pc.Entries, func(i, j int) bool { return pc.Entries[i].Index < pc.Entries[j].Index })
	pc.Chunk = chunk
	return s.writeJSONFile(s.progressChunkPath(id, gen, chunk), pc, false)
}

// WritePlanPatch persists one immutable legacy-plan patch (a reconstructed
// frozen plan for a legacy item) without rewriting its plan chunk.
func (s *Store) WritePlanPatch(id string, gen, idx int, item PlanItem, snapshot *client.BackfillPipelineSnapshot) error {
	if idx < 0 {
		return fmt.Errorf("backfill %q: negative item index %d", id, idx)
	}
	item.Frozen = true
	if snapshot != nil {
		cp := cloneSnapshot(*snapshot)
		item.FrozenPipeline = &cp
	}
	return s.writeJSONFile(s.patchPath(id, gen, idx), item, false)
}

// LoadPlanPatch reads a legacy-plan patch, if present.
func (s *Store) LoadPlanPatch(id string, gen, idx int) (*PlanItem, bool, error) {
	b, err := os.ReadFile(s.patchPath(id, gen, idx))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("backfill %q plan patch %d: %w", id, idx, err)
	}
	var pi PlanItem
	if err := json.Unmarshal(b, &pi); err != nil {
		return nil, false, fmt.Errorf("backfill %q has corrupted plan patch %d: %w", id, idx, err)
	}
	return &pi, true, nil
}

// LoadItemPlan loads one immutable plan item (chunk + optional legacy patch).
func (s *Store) LoadItemPlan(id string, m *Manifest, idx int) (PlanItem, error) {
	if idx < 0 || idx >= m.Plan.Total {
		return PlanItem{}, fmt.Errorf("item index %d out of range", idx)
	}
	chunkSize := m.Plan.ChunkSize
	if chunkSize <= 0 {
		return PlanItem{}, fmt.Errorf("backfill %q has invalid plan chunk size %d", id, chunkSize)
	}
	chunk := idx / chunkSize
	pc, err := s.LoadPlanChunk(id, m.Generation, chunk)
	if err != nil {
		return PlanItem{}, err
	}
	off := idx - chunk*chunkSize
	if off < 0 || off >= len(pc.Items) {
		return PlanItem{}, fmt.Errorf("backfill %q plan chunk %d missing item %d", id, chunk, idx)
	}
	pi := pc.Items[off]
	if patch, ok, err := s.LoadPlanPatch(id, m.Generation, idx); err != nil {
		return PlanItem{}, err
	} else if ok {
		pi = *patch
	}
	if pi.Provenance == nil {
		pi.Provenance = []string{}
	}
	return pi, nil
}

// LoadItem loads one item's plan merged with progress evidence and manifest
// active/skip overlays. All operations are bounded by one plan chunk and one
// progress chunk.
func (s *Store) LoadItem(id string, m *Manifest, meta *PlanMeta, idx int) (client.BackfillItem, error) {
	pi, err := s.LoadItemPlan(id, m, idx)
	if err != nil {
		return client.BackfillItem{}, err
	}
	it := planItemToClient(pi, meta)
	chunkSize := m.Plan.ChunkSize
	chunk := idx / chunkSize
	progress, err := s.LoadProgressChunk(id, m.Generation, chunk)
	if err != nil {
		return client.BackfillItem{}, err
	}
	for _, pe := range progress.Entries {
		if pe.Index == idx {
			ApplyProgressEntry(&it, pe)
			break
		}
	}
	if a, ok := m.FindActive(idx); ok {
		it.State = a.State
		it.JobID = a.JobID
		if a.Started != "" {
			it.Started = a.Started
		}
	}
	if m.PendingSkipped != nil && it.State == client.BackfillItemPending {
		it.State = client.BackfillItemSkipped
		it.Reason = m.PendingSkipped.Reason
		it.Finished = m.PendingSkipped.Finished
	}
	if it.Provenance == nil {
		it.Provenance = []string{}
	}
	return it, nil
}

func planItemToClient(pi PlanItem, meta *PlanMeta) client.BackfillItem {
	it := client.BackfillItem{
		Pipeline:          pi.Pipeline,
		Revision:          pi.Revision,
		Branch:            pi.Branch,
		DestinationBranch: pi.DestinationBranch,
		State:             client.BackfillItemPending,
		Provenance:        cloneStringsNonNil(pi.Provenance),
		InputPolicy:       pi.InputPolicy,
		InputBindings:     cloneBindings(pi.InputBindings),
		PipelineVersion:   pi.PipelineVersion,
		SpecCommit:        pi.SpecCommit,
		ImageDigest:       cloneString(pi.ImageDigest),
	}
	if pi.FrozenPipeline != nil {
		snap := cloneSnapshot(*pi.FrozenPipeline)
		it.FrozenPipeline = &snap
	} else if pi.Frozen && meta != nil {
		if snap, ok := meta.Snapshot(pi.Pipeline); ok {
			cp := cloneSnapshot(snap)
			it.FrozenPipeline = &cp
		}
	}
	return it
}

// WriteManifest atomically replaces the compact top-level manifest.
func (s *Store) WriteManifest(m *Manifest) error {
	if m.StorageLayout == "" {
		m.StorageLayout = StorageLayoutChunkedV1
	}
	if m.Branches == nil {
		m.Branches = []string{}
	}
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
	sortActive(m)
	return s.writeJSONFile(s.Path(m.ID), m, true)
}

// SaveRecord writes a full record as a fresh generation: immutable plan
// chunks, compact manifest, and only the progress chunks that hold non-default
// item evidence. The manifest rename is the commit point; an interrupted
// write leaves the previous generation or legacy file authoritative and can
// be repeated idempotently.
func (s *Store) SaveRecord(rec *client.BackfillRecord) error {
	if rec == nil {
		return fmt.Errorf("nil backfill record")
	}
	if rec.ID == "" {
		return fmt.Errorf("backfill record has no id")
	}
	items := rec.Items
	if items == nil {
		items = []client.BackfillItem{}
	}
	if rec.Branches == nil {
		rec.Branches = []string{}
	}
	if rec.Warnings == nil {
		rec.Warnings = []string{}
	}
	oldGen := 0
	if old, err := s.LoadManifest(rec.ID); err == nil {
		oldGen = old.Generation
	}
	newGen := oldGen + 1
	if newGen < 1 {
		newGen = 1
	}

	chunkSize := DefaultPlanChunkSize
	chunks := (len(items) + chunkSize - 1) / chunkSize
	planIdx := PlanIndex{Total: len(items), ChunkSize: chunkSize, Chunks: chunks}

	meta := PlanMeta{
		SchemaVersion: rec.SchemaVersion,
		ID:            rec.ID,
		Generation:    newGen,
		Plan:          planIdx,
	}
	seenSnap := map[string]bool{}
	for _, snap := range rec.FrozenPipelines {
		if snap.Name != "" && seenSnap[snap.Name] {
			continue
		}
		seenSnap[snap.Name] = true
		meta.FrozenPipelines = append(meta.FrozenPipelines, cloneSnapshot(snap))
	}
	for _, it := range items {
		if it.FrozenPipeline == nil {
			continue
		}
		if it.Pipeline != "" && seenSnap[it.Pipeline] {
			continue
		}
		seenSnap[it.Pipeline] = true
		meta.FrozenPipelines = append(meta.FrozenPipelines, cloneSnapshot(*it.FrozenPipeline))
	}

	manifest := &Manifest{
		SchemaVersion:     rec.SchemaVersion,
		StorageLayout:     StorageLayoutChunkedV1,
		Generation:        newGen,
		ID:                rec.ID,
		State:             rec.State,
		Repo:              rec.Repo,
		Branches:          cloneStringsNonNil(rec.Branches),
		From:              rec.From,
		To:                rec.To,
		FailedOnly:        rec.FailedOnly,
		MaxConcurrency:    rec.MaxConcurrency,
		DownstreamPolicy:  rec.DownstreamPolicy,
		DestinationBranch: rec.DestinationBranch,
		FailurePolicy:     rec.FailurePolicy,
		InputPolicy:       rec.InputPolicy,
		CreatedAt:         rec.CreatedAt,
		StartedAt:         rec.StartedAt,
		FinishedAt:        rec.FinishedAt,
		CancelRequested:   rec.CancelRequested,
		Warnings:          cloneStringsNonNil(rec.Warnings),
		SideEffects:       cloneSideEffectPolicy(rec.SideEffects),
		Plan:              planIdx,
		NextPending:       len(items),
	}
	progressChunks := map[int][]ProgressEntry{}
	for i, it := range items {
		switch it.State {
		case client.BackfillItemPending:
			manifest.Counts.Pending++
			if manifest.NextPending == len(items) {
				manifest.NextPending = i
			}
		case client.BackfillItemDispatching, client.BackfillItemRunning:
			manifest.Active = append(manifest.Active, ActiveItem{Index: i, State: it.State, JobID: it.JobID, Started: it.Started})
		case client.BackfillItemSuccess:
			manifest.Counts.Success++
		case client.BackfillItemFailure:
			manifest.Counts.Failure++
		case client.BackfillItemKilled:
			manifest.Counts.Killed++
		case client.BackfillItemSkipped:
			manifest.Counts.Skipped++
		default:
			// Preserve unknown state as an explicit progress entry; it is not
			// counted as pending or terminal.
		}
		if itemNeedsProgressEntry(it) {
			pe := ProgressEntryFromItem(i, it)
			chunk := i / chunkSize
			progressChunks[chunk] = append(progressChunks[chunk], pe)
		}
	}
	sortActive(manifest)

	staging := filepath.Join(s.Dir, fmt.Sprintf(".%s.staging-%06d", rec.ID, newGen))
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(staging, "plan"), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(staging, "progress"), 0o755); err != nil {
		return err
	}
	if err := s.writeJSONFile(filepath.Join(staging, "plan", "meta.json"), meta, false); err != nil {
		return err
	}
	for c := 0; c < chunks; c++ {
		start := c * chunkSize
		end := start + chunkSize
		if end > len(items) {
			end = len(items)
		}
		pc := PlanChunk{Chunk: c, Start: start, Items: make([]PlanItem, 0, end-start)}
		for _, it := range items[start:end] {
			pc.Items = append(pc.Items, planItemFromClient(it))
		}
		if err := s.writeJSONFile(filepath.Join(staging, "plan", fmt.Sprintf("chunk-%06d.json", c)), pc, false); err != nil {
			return err
		}
	}
	for c, entries := range progressChunks {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Index < entries[j].Index })
		pc := ProgressChunk{Chunk: c, Entries: entries}
		if err := s.writeJSONFile(filepath.Join(staging, "progress", fmt.Sprintf("%06d.json", c)), pc, false); err != nil {
			return err
		}
	}

	parent := filepath.Join(s.Dir, rec.ID)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	target := s.GenDir(rec.ID, newGen)
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	if err := os.Rename(staging, target); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}

	if err := s.WriteManifest(manifest); err != nil {
		return err
	}
	// Best-effort cleanup of superseded generations and stale staging dirs;
	// the committed manifest already points at the complete new generation.
	if entries, err := os.ReadDir(parent); err == nil {
		keep := filepath.Base(target)
		for _, e := range entries {
			if e.Name() == keep {
				continue
			}
			_ = os.RemoveAll(filepath.Join(parent, e.Name()))
		}
	}
	return nil
}

// LoadRecord materializes the full public record from the chunked layout.
func (s *Store) LoadRecord(id string) (*client.BackfillRecord, error) {
	m, err := s.LoadManifest(id)
	if err != nil {
		return nil, err
	}
	meta, err := s.LoadPlanMeta(id, m.Generation)
	if err != nil {
		return nil, err
	}
	items := make([]client.BackfillItem, m.Plan.Total)
	for c := 0; c < m.Plan.Chunks; c++ {
		pc, err := s.LoadPlanChunk(id, m.Generation, c)
		if err != nil {
			return nil, err
		}
		for off, pi := range pc.Items {
			idx := pc.Start + off
			if idx < 0 || idx >= len(items) {
				return nil, fmt.Errorf("backfill %q plan chunk %d contains out-of-range item %d", id, c, idx)
			}
			items[idx] = planItemToClient(pi, meta)
		}
	}
	progress := map[int]ProgressEntry{}
	if entries, err := os.ReadDir(filepath.Join(s.GenDir(id, m.Generation), "progress")); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.GenDir(id, m.Generation), "progress", e.Name()))
			if err != nil {
				return nil, err
			}
			var pc ProgressChunk
			if err := json.Unmarshal(b, &pc); err != nil {
				return nil, fmt.Errorf("backfill %q has corrupted progress chunk %s: %w", id, e.Name(), err)
			}
			for _, pe := range pc.Entries {
				if pe.Index < 0 || pe.Index >= len(items) {
					return nil, fmt.Errorf("backfill %q progress chunk %s has out-of-range item %d", id, e.Name(), pe.Index)
				}
				progress[pe.Index] = pe
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	patches := []PlanItem{}
	if entries, err := os.ReadDir(filepath.Join(s.GenDir(id, m.Generation), "plan", "patches")); err == nil {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			idx, perr := strconv.Atoi(strings.TrimSuffix(name, ".json"))
			if perr != nil || idx < 0 || idx >= len(items) {
				return nil, fmt.Errorf("backfill %q has invalid plan patch %q", id, name)
			}
			b, err := os.ReadFile(filepath.Join(s.GenDir(id, m.Generation), "plan", "patches", name))
			if err != nil {
				return nil, err
			}
			var pi PlanItem
			if err := json.Unmarshal(b, &pi); err != nil {
				return nil, fmt.Errorf("backfill %q has corrupted plan patch %s: %w", id, name, err)
			}
			if pi.Provenance == nil {
				pi.Provenance = []string{}
			}
			items[idx] = planItemToClient(pi, meta)
			patches = append(patches, pi)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	for idx, it := range items {
		if pe, ok := progress[idx]; ok {
			ApplyProgressEntry(&it, pe)
		}
		if a, ok := m.FindActive(idx); ok {
			it.State = a.State
			it.JobID = a.JobID
			if a.Started != "" {
				it.Started = a.Started
			}
		}
		if m.PendingSkipped != nil && it.State == client.BackfillItemPending {
			it.State = client.BackfillItemSkipped
			it.Reason = m.PendingSkipped.Reason
			it.Finished = m.PendingSkipped.Finished
		}
		if it.Provenance == nil {
			it.Provenance = []string{}
		}
		items[idx] = it
	}
	rec := m.HeaderRecord(meta.FrozenPipelines)
	rec.Items = items
	for _, pi := range patches {
		if pi.FrozenPipeline == nil {
			continue
		}
		found := false
		for _, snap := range rec.FrozenPipelines {
			if snap.Name == pi.FrozenPipeline.Name {
				found = true
				break
			}
		}
		if !found {
			rec.FrozenPipelines = append(rec.FrozenPipelines, cloneSnapshot(*pi.FrozenPipeline))
		}
	}
	return rec, nil
}

// CleanupOrphans removes staging directories and unreferenced generations
// for id. It is safe after an interrupted write or migration; the committed
// manifest/legacy file is never touched.
func (s *Store) CleanupOrphans(id string) {
	if entries, err := os.ReadDir(s.Dir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "."+id+".staging-") {
				_ = os.RemoveAll(filepath.Join(s.Dir, e.Name()))
			}
		}
	}
	m, err := s.LoadManifest(id)
	if err != nil {
		// Legacy/missing: any generation dir is uncommitted staging from an
		// interrupted migration.
		_ = os.RemoveAll(filepath.Join(s.Dir, id))
		return
	}
	parent := filepath.Join(s.Dir, id)
	keep := filepath.Base(s.GenDir(id, m.Generation))
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		_ = os.RemoveAll(filepath.Join(parent, e.Name()))
	}
}

// ListIDs returns sorted backfill ids found as top-level record files.
func (s *Store) ListIDs() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *Store) writeJSONFile(path string, v any, indent bool) error {
	var b []byte
	var err error
	if indent {
		b, err = json.MarshalIndent(v, "", "  ")
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func planItemFromClient(it client.BackfillItem) PlanItem {
	return PlanItem{
		Pipeline:          it.Pipeline,
		Revision:          it.Revision,
		Branch:            it.Branch,
		DestinationBranch: it.DestinationBranch,
		Provenance:        cloneStringsNonNil(it.Provenance),
		Frozen:            it.FrozenPipeline != nil,
		InputPolicy:       it.InputPolicy,
		InputBindings:     cloneBindings(it.InputBindings),
		PipelineVersion:   it.PipelineVersion,
		SpecCommit:        it.SpecCommit,
		ImageDigest:       cloneString(it.ImageDigest),
	}
}

// PlanItemFromClient converts an item's immutable fields into a PlanItem;
// callers persisting a legacy patch pass the reconstructed snapshot
// separately.
func PlanItemFromClient(it client.BackfillItem) PlanItem {
	return planItemFromClient(it)
}

func itemNeedsProgressEntry(it client.BackfillItem) bool {
	return it.State != client.BackfillItemPending ||
		it.JobID != "" || it.OutputCommit != "" || it.Reason != "" ||
		it.Started != "" || it.Finished != ""
}

func sortActive(m *Manifest) {
	sort.Slice(m.Active, func(i, j int) bool { return m.Active[i].Index < m.Active[j].Index })
}

func cloneStringsNonNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneString(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBindings(in []client.BackfillInputBinding) []client.BackfillInputBinding {
	if in == nil {
		return nil
	}
	out := make([]client.BackfillInputBinding, len(in))
	for i, b := range in {
		out[i] = b
		if len(b.Path) > 0 {
			out[i].Path = append([]int(nil), b.Path...)
		} else {
			out[i].Path = nil
		}
	}
	return out
}

func cloneSideEffectPolicy(p *client.SideEffectPolicy) *client.SideEffectPolicy {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func cloneSnapshots(in []client.BackfillPipelineSnapshot) []client.BackfillPipelineSnapshot {
	if in == nil {
		return nil
	}
	out := make([]client.BackfillPipelineSnapshot, len(in))
	for i, snap := range in {
		out[i] = cloneSnapshot(snap)
	}
	return out
}

func cloneSnapshot(in client.BackfillPipelineSnapshot) client.BackfillPipelineSnapshot {
	out := in
	out.ImageDigest = cloneString(in.ImageDigest)
	if in.ResourceRequests != nil {
		cp := *in.ResourceRequests
		out.ResourceRequests = &cp
	}
	if in.ResourceLimits != nil {
		cp := *in.ResourceLimits
		out.ResourceLimits = &cp
	}
	return out
}
