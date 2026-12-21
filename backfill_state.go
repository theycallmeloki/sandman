package main

// Bounded state operations over the chunked backfill layout
// (sandman-9j9.2.24). Callers must hold backfillStateMu for mutations; the
// storage layer performs every file replacement atomically.

import (
	"errors"
	"fmt"
	"os"

	"sandman/client"
	"sandman/internal/backfill"
)

type backfillItemOutcome struct {
	Index        int
	State        string
	JobID        string
	OutputCommit string
	Reason       string
	Provenance   []string
	Started      string
	Finished     string
}

// migrateLegacyBackfillLocked converts a legacy single-record backfill file
// into a fresh chunked generation. The legacy file stays authoritative until
// the manifest rename commits; repeated calls after a crash are idempotent.
func (d *daemon) migrateLegacyBackfillLocked(id string) error {
	st := d.backfillStore()
	rec, err := st.LoadLegacyRecord(id)
	if err != nil {
		if os.IsNotExist(err) {
			return notFound("backfill %q not found", id)
		}
		return err
	}
	migrateBackfillRecord(rec)
	normalizeBackfillRecord(rec)
	if err := st.SaveRecord(rec); err != nil {
		d.recordMetadataWriteFailure()
		return fmt.Errorf("migrate legacy backfill %s: %w", id, err)
	}
	return nil
}

// migrateLegacyBackfill migrates one legacy file atomically. It returns
// true when a legacy file was converted and false when the record was already
// chunked.
func (d *daemon) migrateLegacyBackfill(id string) (bool, error) {
	backfillStateMu.Lock()
	defer backfillStateMu.Unlock()
	kind, err := d.backfillStore().Kind(id)
	if err != nil {
		return false, err
	}
	switch kind {
	case backfill.RecordMissing:
		return false, notFound("backfill %q not found", id)
	case backfill.RecordChunked:
		return false, nil
	default:
		if err := d.migrateLegacyBackfillLocked(id); err != nil {
			return false, err
		}
		return true, nil
	}
}

// loadBackfillManifestLocked loads the compact manifest and plan metadata,
// migrating a legacy file first. Caller holds backfillStateMu.
func (d *daemon) loadBackfillManifestLocked(id string) (*backfill.Manifest, *backfill.PlanMeta, error) {
	st := d.backfillStore()
	kind, err := st.Kind(id)
	if err != nil {
		return nil, nil, err
	}
	switch kind {
	case backfill.RecordMissing:
		return nil, nil, notFound("backfill %q not found", id)
	case backfill.RecordLegacy:
		if err := d.migrateLegacyBackfillLocked(id); err != nil {
			return nil, nil, err
		}
	}
	m, err := st.LoadManifest(id)
	if err != nil {
		if errors.Is(err, backfill.ErrLegacyBackfill) {
			// A concurrent migration may have raced; retry once.
			if merr := d.migrateLegacyBackfillLocked(id); merr != nil {
				return nil, nil, merr
			}
			m, err = st.LoadManifest(id)
		}
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil, notFound("backfill %q not found", id)
			}
			return nil, nil, err
		}
	}
	if m.StorageLayout != backfill.StorageLayoutChunkedV1 {
		return nil, nil, fmt.Errorf("backfill %q has unsupported storage layout %q", id, m.StorageLayout)
	}
	meta, err := st.LoadPlanMeta(id, m.Generation)
	if err != nil {
		return nil, nil, err
	}
	// Repair a cursor that points past the plan or onto a non-pending item
	// (for example after a crash between a progress write and the manifest
	// commit). Normal records already satisfy this in O(1).
	if m.NextPending < 0 {
		m.NextPending = 0
	}
	if m.NextPending > m.Plan.Total {
		m.NextPending = m.Plan.Total
	}
	return m, meta, nil
}

func (d *daemon) loadBackfillStateLocked(id string) (*backfill.Manifest, *backfill.PlanMeta, *client.BackfillRecord, error) {
	m, meta, err := d.loadBackfillManifestLocked(id)
	if err != nil {
		return nil, nil, nil, err
	}
	return m, meta, m.HeaderRecord(meta.FrozenPipelines), nil
}

func (d *daemon) saveManifestLocked(m *backfill.Manifest) error {
	if err := d.backfillStore().WriteManifest(m); err != nil {
		d.recordMetadataWriteFailure()
		return fmt.Errorf("write backfill manifest %s: %w", m.ID, err)
	}
	d.emitBackfillManifestEvent(m)
	return nil
}

func backfillBucket(state string) int {
	switch state {
	case client.BackfillItemPending:
		return 0
	case client.BackfillItemSuccess:
		return 1
	case client.BackfillItemFailure:
		return 2
	case client.BackfillItemKilled:
		return 3
	case client.BackfillItemSkipped:
		return 4
	default:
		return -1
	}
}

func backfillDecCount(c *backfill.Counts, bucket int) {
	switch bucket {
	case 0:
		c.Pending--
	case 1:
		c.Success--
	case 2:
		c.Failure--
	case 3:
		c.Killed--
	case 4:
		c.Skipped--
	}
}

func backfillIncCount(c *backfill.Counts, bucket int) {
	switch bucket {
	case 0:
		c.Pending++
	case 1:
		c.Success++
	case 2:
		c.Failure++
	case 3:
		c.Killed++
	case 4:
		c.Skipped++
	}
}

// advanceNextPendingLocked advances the pending cursor past non-pending items.
// On normal records the cursor already points at a pending item.
func (d *daemon) advanceNextPendingLocked(id string, m *backfill.Manifest, meta *backfill.PlanMeta) error {
	if m.NextPending < 0 {
		m.NextPending = 0
	}
	if m.Counts.Pending == 0 {
		m.NextPending = m.Plan.Total
		return nil
	}
	st := d.backfillStore()
	for m.NextPending < m.Plan.Total {
		it, err := st.LoadItem(id, m, meta, m.NextPending)
		if err != nil {
			return err
		}
		if it.State == client.BackfillItemPending {
			return nil
		}
		m.NextPending++
	}
	return nil
}

// finishBackfillItemsLocked applies terminal item outcomes: it writes the
// bounded progress entries first and then the compact manifest, updating
// counters, active entries, and the pending cursor. Replaying the same
// outcomes is idempotent.
func (d *daemon) finishBackfillItemsLocked(id string, m *backfill.Manifest, meta *backfill.PlanMeta, outcomes []backfillItemOutcome) error {
	if len(outcomes) == 0 {
		return nil
	}
	st := d.backfillStore()
	for _, o := range outcomes {
		if o.Index < 0 || o.Index >= m.Plan.Total {
			continue
		}
		cur, err := st.LoadItem(id, m, meta, o.Index)
		if err != nil {
			return err
		}
		prev := cur.State
		if o.State != "" {
			cur.State = o.State
		}
		if o.JobID != "" {
			cur.JobID = o.JobID
		}
		if o.OutputCommit != "" {
			cur.OutputCommit = o.OutputCommit
		}
		if o.Reason != "" {
			cur.Reason = o.Reason
		}
		if o.Provenance != nil {
			cur.Provenance = append([]string{}, o.Provenance...)
		}
		if o.Started != "" {
			cur.Started = o.Started
		}
		if o.Finished != "" {
			cur.Finished = o.Finished
		}
		for i := range m.Active {
			if m.Active[i].Index == o.Index {
				m.Active = append(m.Active[:i], m.Active[i+1:]...)
				break
			}
		}
		if oldBucket := backfillBucket(prev); oldBucket >= 0 {
			backfillDecCount(&m.Counts, oldBucket)
		}
		if newBucket := backfillBucket(cur.State); newBucket >= 0 {
			backfillIncCount(&m.Counts, newBucket)
		}
		if prev == client.BackfillItemPending && cur.State != client.BackfillItemPending && m.NextPending == o.Index {
			m.NextPending = o.Index + 1
		}
		if cur.Provenance == nil {
			cur.Provenance = []string{}
		}
		pe := backfill.ProgressEntryFromItem(o.Index, cur)
		if err := st.WriteProgressEntry(id, m.Generation, m.Plan.ChunkSize, pe); err != nil {
			d.recordMetadataWriteFailure()
			return fmt.Errorf("write backfill progress %s item %d: %w", id, o.Index, err)
		}
	}
	if err := d.advanceNextPendingLocked(id, m, meta); err != nil {
		return err
	}
	return d.saveManifestLocked(m)
}

func (d *daemon) applyBackfillItemOutcomes(id string, outcomes []backfillItemOutcome) (backfill.Manifest, error) {
	backfillStateMu.Lock()
	defer backfillStateMu.Unlock()
	m, meta, err := d.loadBackfillManifestLocked(id)
	if err != nil {
		return backfill.Manifest{}, err
	}
	if err := d.finishBackfillItemsLocked(id, m, meta, outcomes); err != nil {
		return backfill.Manifest{}, err
	}
	return *m, nil
}

// applyCancelLocked performs bounded graceful cancellation: mark the record,
// bulk-skip pending items, and skip dispatching items whose durable job
// record was never created. Running jobs are never killed.
func (d *daemon) applyCancelLocked(id string) (*backfill.Manifest, error) {
	m, meta, err := d.loadBackfillManifestLocked(id)
	if err != nil {
		return nil, err
	}
	if backfillTerminal(m.State) {
		return m, nil
	}
	nowAt := now()
	m.CancelRequested = true
	if m.State != client.BackfillStateCancelled {
		m.State = client.BackfillStateCancelling
	}
	if m.Counts.Pending > 0 {
		m.PendingSkipped = &backfill.PendingSkip{Reason: "cancelled before dispatch", Finished: nowAt}
		m.Counts.Skipped += m.Counts.Pending
		m.Counts.Pending = 0
		m.NextPending = m.Plan.Total
	}
	var outcomes []backfillItemOutcome
	active := append([]backfill.ActiveItem(nil), m.Active...)
	for _, a := range active {
		if a.State != client.BackfillItemDispatching {
			continue
		}
		missing := a.JobID == ""
		if !missing {
			if _, jerr := d.loadJobRec(a.JobID); os.IsNotExist(jerr) {
				missing = true
			}
		}
		if missing {
			outcomes = append(outcomes, backfillItemOutcome{
				Index:    a.Index,
				State:    client.BackfillItemSkipped,
				Reason:   "cancelled before durable job record was created",
				Finished: nowAt,
			})
		}
	}
	if len(outcomes) == 0 {
		if len(m.Active) == 0 && m.Counts.Pending == 0 {
			m.State = client.BackfillStateCancelled
			m.FinishedAt = nowAt
		}
		if err := d.saveManifestLocked(m); err != nil {
			return nil, err
		}
		return m, nil
	}
	remainingActive := len(m.Active) - len(outcomes)
	if remainingActive == 0 {
		m.State = client.BackfillStateCancelled
		m.FinishedAt = nowAt
	}
	if err := d.finishBackfillItemsLocked(id, m, meta, outcomes); err != nil {
		return nil, err
	}
	return m, nil
}

// applyFailureStopLocked bulk-skips remaining pending items after a failed or
// killed item under the stop policy and finalizes when nothing is active.
func (d *daemon) applyFailureStopLocked(id string) (*backfill.Manifest, error) {
	m, _, err := d.loadBackfillManifestLocked(id)
	if err != nil {
		return nil, err
	}
	if backfillTerminal(m.State) || m.FailurePolicy != backfill.FailureStop || !m.HasFailure() {
		return m, nil
	}
	nowAt := now()
	changed := false
	if m.Counts.Pending > 0 {
		m.PendingSkipped = &backfill.PendingSkip{Reason: "not dispatched: failure policy stop", Finished: nowAt}
		m.Counts.Skipped += m.Counts.Pending
		m.Counts.Pending = 0
		m.NextPending = m.Plan.Total
		changed = true
	}
	if len(m.Active) == 0 && m.Counts.Pending == 0 {
		m.State = client.BackfillStateFailed
		m.FinishedAt = nowAt
		changed = true
	}
	if changed {
		if err := d.saveManifestLocked(m); err != nil {
			return nil, err
		}
	}
	return m, nil
}
