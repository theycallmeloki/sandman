// Size-based commit triggers: bytes newly committed to a watched
// branch accumulate durably, and every completed threshold unit commits
// the accumulated data to the input's dedicated accumulation branch and
// runs the pipeline on it. The branch name is deterministic (pipeline +
// input position) and reused across updates, so accumulated state is
// never orphaned.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

// Trigger delivery failures. A firing either snapshots a resolvable source
// revision onto the accumulation branch (a delivery) or leaves the debited
// threshold unit in the ledger for a later retry; the sentinels let callers
// tell an unreadable source from a revision that was not published.
var (
	// errTriggerSource marks a firing whose source revision could not be
	// resolved: nothing was accumulated or delivered for it, and the ledger
	// keeps its prior pending bytes.
	errTriggerSource = errors.New("trigger source revision unavailable")
	// errTriggerCommit marks a firing whose trigger revision was not
	// published (start, snapshot, or finish failed): nothing was delivered,
	// so the threshold unit returns to the ledger.
	errTriggerCommit = errors.New("trigger revision not published")
	// errTriggerPendingJournal marks an unreadable pending-delivery journal;
	// the caller must not compute new threshold units from an unknown set of
	// already-debited deliveries.
	errTriggerPendingJournal = errors.New("trigger pending delivery journal unavailable")
)

// Trigger fault-injection seam. Tests stop a firing at each durability
// boundary to prove the restart path neither loses nor double-counts a
// threshold unit. Production leaves it unset. The hooks are daemon-scoped
// (keyed by the daemon pointer) so two daemons in one test process never
// observe each other's seam.
const (
	triggerStepPendingBeforeWrite  = "pending-before-write"
	triggerStepPendingAfterTemp    = "pending-after-temp"
	triggerStepPendingBeforeRename = "pending-before-rename"
	triggerStepPendingAfterRename  = "pending-after-rename"
	triggerStepLedgerBeforeMkdir   = "ledger-before-mkdir"
	triggerStepLedgerBeforeWrite   = "ledger-before-write"
	triggerStepLedgerAfterTemp     = "ledger-after-temp"
	triggerStepLedgerBeforeRename  = "ledger-before-rename"
	triggerStepLedgerAfterRename   = "ledger-after-rename"

	triggerStepAfterAccumLedger    = "after-accumulate-ledger"
	triggerStepAfterPendingRecord  = "after-pending-record"
	triggerStepAfterDebitLedger    = "after-debit-ledger"
	triggerStepAfterEnsureDebit    = "after-ensure-debit"
	triggerStepAfterPublish        = "after-publish"
	triggerStepAfterCompleteLedger = "after-complete-ledger"
	triggerStepAfterPendingRemove  = "after-pending-remove"
	triggerStepAfterRestoreLedger  = "after-restore-ledger"
)

func (d *daemon) setTriggerFault(fn func(step string) error) {
	rt := d.runtime()
	rt.triggerFaultMu.Lock()
	rt.triggerFault = fn
	rt.triggerFaultMu.Unlock()
}

func (d *daemon) triggerFault(step string) error {
	rt := d.runtime()
	rt.triggerFaultMu.Lock()
	fn := rt.triggerFault
	rt.triggerFaultMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(step)
}

// triggerBranch is a trigger input's deterministic accumulation branch:
// the pipeline name plus the input's position, stable across pipeline
// updates.
func triggerBranch(pipeline string, pos int) string {
	return fmt.Sprintf("%s-%d", pipeline, pos)
}

// deriveTriggerBranches resolves a pipeline spec's trigger inputs: the
// input's branch becomes its accumulation branch, and the trigger keeps
// the watched branch (default master).
func (d *daemon) deriveTriggerBranches(p *client.Pipeline) {
	pos := 0
	walkInputs(p.Input, func(in *client.Input) {
		if in.Trigger != nil && in.Trigger.SizeBytes > 0 {
			if in.Trigger.Branch == "" {
				in.Trigger.Branch = inputBranch(*in)
			}
			in.Branch = triggerBranch(p.Name, pos)
		}
		pos++
	})
}

// triggerLedgerPath is a trigger's durable accounting state: the bytes
// accumulated since the last firing, the threshold units reserved by
// pending deliveries, and the source publication deliveries already
// counted. All three live in one file so one atomic rename transitions
// them together.
func (d *daemon) triggerLedgerPath(pipeline string, pos int) string {
	return filepath.Join(d.state, "triggers", triggerBranch(pipeline, pos)+".json")
}

const (
	triggerLedgerVersion = 2
	// triggerProcessedCompactionFloor is the minimum recent processed source
	// window retained even after publication acknowledgement. The ledger
	// compacts only acknowledged, non-pending source deliveries above this
	// floor; unresolved or redeliverable ids are never dropped.
	triggerProcessedCompactionFloor = 1024
)

// triggerProcessed is one source publication delivery already counted by
// the ledger. Delivery is the publication delivery identity (repo+branch+
// commit) and CommitID is kept for diagnostics and legacy migration.
type triggerProcessed struct {
	Delivery string `json:"delivery,omitempty"`
	CommitID string `json:"commitId,omitempty"`
}

// triggerLedgerState is a trigger's durable ledger:
//   - Accum: bytes accumulated since the last firing;
//   - Debits: pending threshold units already subtracted from Accum, keyed
//     by the pending delivery id;
//   - Processed: source publication delivery identities whose bytes were
//     already counted, making redelivery idempotent without a bounded
//     replay window.
//
// All fields are written in one atomic ledger transition, so the delta and
// its replay acknowledgement, or a pending unit's debit and its journal
// marker, cannot be observed half-applied.
type triggerLedgerState struct {
	Version   int                `json:"version,omitempty"`
	Accum     int64              `json:"accum"`
	Debits    []string           `json:"debits,omitempty"`
	Processed []triggerProcessed `json:"processed,omitempty"`
}

// triggerSourceDeliveryKey is the processed identity of a source revision:
// its publication delivery key (repo+branch+commit). Callers that lack a
// repo/branch fall back to the raw commit id.
func triggerSourceDeliveryKey(repo, branch, commitID string) string {
	if repo == "" || branch == "" || commitID == "" {
		return ""
	}
	return publicationKey(repo, branch, commitID)
}

// triggerProcessedMatches reports whether p already covers the source
// revision. New entries are matched by publication delivery identity so
// the same commit retargeted to another watched branch is a distinct
// delivery; legacy raw-id entries match by commit id.
func triggerProcessedMatches(p triggerProcessed, delivery, commitID string) bool {
	if delivery != "" {
		if p.Delivery != "" {
			return p.Delivery == delivery
		}
		// Entries migrated from the old replay window carry only a commit
		// id, so they continue to match the legacy raw-id identity.
		return commitID != "" && p.CommitID == commitID
	}
	return commitID != "" && p.CommitID == commitID
}

func (st triggerLedgerState) processedHas(repo, branch, commitID string) bool {
	delivery := triggerSourceDeliveryKey(repo, branch, commitID)
	for _, p := range st.Processed {
		if triggerProcessedMatches(p, delivery, commitID) {
			return true
		}
	}
	return false
}

// triggerProcessedAdd records a source delivery once. It reports whether
// the set changed.
func triggerProcessedAdd(st *triggerLedgerState, repo, branch, commitID string) bool {
	if st.processedHas(repo, branch, commitID) {
		return false
	}
	entry := triggerProcessed{CommitID: commitID}
	if key := triggerSourceDeliveryKey(repo, branch, commitID); key != "" {
		entry.Delivery = key
	}
	st.Processed = append(st.Processed, entry)
	return true
}

// triggerProcessedAddLegacy migrates one id from the pre-ledger `.seen`
// sidecar. The legacy window stored bare commit ids, so the entry matches
// by commit id until the ledger is rewritten.
func triggerProcessedAddLegacy(st *triggerLedgerState, commitID string) {
	if commitID == "" {
		return
	}
	for _, p := range st.Processed {
		if p.CommitID == commitID {
			return
		}
	}
	st.Processed = append(st.Processed, triggerProcessed{CommitID: commitID})
}

func normalizeTriggerLedger(st *triggerLedgerState) {
	if st == nil {
		return
	}
	seenDebits := make(map[string]struct{}, len(st.Debits))
	keptDebits := st.Debits[:0]
	for _, id := range st.Debits {
		if id == "" {
			continue
		}
		if _, ok := seenDebits[id]; ok {
			continue
		}
		seenDebits[id] = struct{}{}
		keptDebits = append(keptDebits, id)
	}
	st.Debits = keptDebits

	seenProcessed := make(map[triggerProcessed]struct{}, len(st.Processed))
	keptProcessed := st.Processed[:0]
	for _, p := range st.Processed {
		if p.Delivery == "" && p.CommitID == "" {
			continue
		}
		if _, ok := seenProcessed[p]; ok {
			continue
		}
		seenProcessed[p] = struct{}{}
		keptProcessed = append(keptProcessed, p)
	}
	st.Processed = keptProcessed
}

// readTriggerLedger decodes the explicit ledger formats. Legacy files are:
//   - the original bare accumulated-byte count (a JSON number);
//   - a version-less object holding Accum/Debits;
//   - the `.seen.json` replay window (a JSON array of commit ids), which is
//     merged into Processed and removed after the next ledger write.
//
// It returns whether a legacy format was observed and whether the seen
// sidecar still exists, so the authoritative loader can persist the
// migration explicitly.
func (d *daemon) readTriggerLedger(pipeline string, pos int) (triggerLedgerState, bool, bool, error) {
	var st triggerLedgerState
	legacy := false
	b, err := os.ReadFile(d.triggerLedgerPath(pipeline, pos))
	switch {
	case err == nil:
		var legacyAccum int64
		if uerr := json.Unmarshal(b, &legacyAccum); uerr == nil {
			st = triggerLedgerState{Accum: legacyAccum}
			legacy = true
		} else {
			var decoded triggerLedgerState
			if uerr := json.Unmarshal(b, &decoded); uerr != nil {
				return triggerLedgerState{}, false, false, fmt.Errorf("decode trigger ledger: %w", uerr)
			}
			st = decoded
			if st.Version < triggerLedgerVersion {
				legacy = true
			}
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return triggerLedgerState{}, false, false, fmt.Errorf("read trigger ledger: %w", err)
	}

	seenExists := false
	sb, serr := os.ReadFile(d.triggerSeenPath(pipeline, pos))
	switch {
	case serr == nil:
		var seen []string
		if uerr := json.Unmarshal(sb, &seen); uerr != nil {
			return triggerLedgerState{}, false, false, fmt.Errorf("decode legacy trigger replay guard: %w", uerr)
		}
		seenExists = true
		legacy = true
		for _, id := range seen {
			triggerProcessedAddLegacy(&st, id)
		}
	case errors.Is(serr, os.ErrNotExist):
	default:
		return triggerLedgerState{}, false, false, fmt.Errorf("read legacy trigger replay guard: %w", serr)
	}
	normalizeTriggerLedger(&st)
	return st, legacy, seenExists, nil
}

// loadTriggerLedgerChecked loads the authoritative ledger for a
// read-modify-write, persisting an explicit migration when a legacy file
// or seen sidecar is present. Failures (including migration write
// failures) are returned instead of silently starting from zero.
func (d *daemon) loadTriggerLedgerChecked(pipeline string, pos int) (triggerLedgerState, error) {
	st, legacy, seenExists, err := d.readTriggerLedger(pipeline, pos)
	if err != nil {
		return triggerLedgerState{}, err
	}
	if legacy || seenExists {
		if err := d.saveTriggerLedger(pipeline, pos, st); err != nil {
			return triggerLedgerState{}, fmt.Errorf("migrate trigger ledger: %w", err)
		}
		if seenExists {
			if err := os.Remove(d.triggerSeenPath(pipeline, pos)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return triggerLedgerState{}, fmt.Errorf("remove legacy trigger replay guard: %w", err)
			}
		}
	}
	return st, nil
}

func (d *daemon) loadTriggerLedger(pipeline string, pos int) triggerLedgerState {
	st, _, _, err := d.readTriggerLedger(pipeline, pos)
	if err != nil {
		return triggerLedgerState{}
	}
	return st
}

func (d *daemon) saveTriggerLedger(pipeline string, pos int, st triggerLedgerState) error {
	st.Version = triggerLedgerVersion
	normalizeTriggerLedger(&st)
	if err := d.triggerFault(triggerStepLedgerBeforeMkdir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := d.triggerFault(triggerStepLedgerBeforeWrite); err != nil {
		return err
	}
	path := d.triggerLedgerPath(pipeline, pos)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := d.triggerFault(triggerStepLedgerAfterTemp); err != nil {
		return err
	}
	if err := d.triggerFault(triggerStepLedgerBeforeRename); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := d.triggerFault(triggerStepLedgerAfterRename); err != nil {
		return err
	}
	return nil
}
func (d *daemon) loadTriggerAccum(pipeline string, pos int) int64 {
	return d.loadTriggerLedger(pipeline, pos).Accum
}

func triggerLedgerHasDebit(st triggerLedgerState, id string) bool {
	for _, d := range st.Debits {
		if d == id {
			return true
		}
	}
	return false
}

// triggerLedgerDropDebit removes a delivery id from the debit set,
// reporting whether the set changed.
func triggerLedgerDropDebit(st *triggerLedgerState, id string) bool {
	for i, d := range st.Debits {
		if d == id {
			st.Debits = append(st.Debits[:i], st.Debits[i+1:]...)
			return true
		}
	}
	return false
}

// triggerDelivery is one threshold unit's durable intent to publish a
// trigger commit: persisted before the ledger is debited, so a crash
// between the debit and the publication can retry the firing, and marked
// delivered (removed) only after the trigger commit is finished. Its ID is
// written into the trigger commit's description, so recovery can tell
// whether the publication already happened without relying on the
// commit's random id surviving the crash.
type triggerDelivery struct {
	ID             string `json:"id"`
	Pipeline       string `json:"pipeline"`
	Position       int    `json:"position"`
	InputKey       string `json:"inputKey"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Source         string `json:"source"`
	SourceBranch   string `json:"sourceBranch,omitempty"`
	SourceDelivery string `json:"sourceDelivery,omitempty"`
	Threshold      int64  `json:"threshold"`
	Ordinal        int    `json:"ordinal"`
}

const triggerPendingMarker = ".pending."

// triggerDeliveryDescription is the trigger commit's recoverable identity:
// derived from the pending record, so a restart can find the published
// revision by walking the accumulation branch rather than remembering a
// random commit id that died with the process.
func triggerDeliveryDescription(id string) string {
	return "sandman-trigger-delivery:" + id
}

func newTriggerDeliveryID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid())
	}
	return hex.EncodeToString(b[:])
}

func (d *daemon) triggerPendingPrefix(pipeline string, pos int) string {
	return triggerBranch(pipeline, pos) + triggerPendingMarker
}

func (d *daemon) triggerPendingPath(pipeline string, pos int, id string) string {
	return filepath.Join(d.state, "triggers", d.triggerPendingPrefix(pipeline, pos)+id+".json")
}

func (d *daemon) saveTriggerDelivery(rec triggerDelivery) error {
	if err := d.triggerFault(triggerStepPendingBeforeWrite); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(d.state, "triggers"), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	p := d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := d.triggerFault(triggerStepPendingAfterTemp); err != nil {
		return err
	}
	if err := d.triggerFault(triggerStepPendingBeforeRename); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := d.triggerFault(triggerStepPendingAfterRename); err != nil {
		return err
	}
	return nil
}

func (d *daemon) removeTriggerDelivery(rec triggerDelivery) error {
	err := os.Remove(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (d *daemon) readTriggerDeliveryChecked(path string) (triggerDelivery, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return triggerDelivery{}, err
	}
	if err != nil {
		return triggerDelivery{}, fmt.Errorf("read trigger delivery %s: %w", filepath.Base(path), err)
	}
	var rec triggerDelivery
	if err := json.Unmarshal(b, &rec); err != nil {
		return triggerDelivery{}, fmt.Errorf("decode trigger delivery %s: %w", filepath.Base(path), err)
	}
	if rec.ID == "" || rec.Threshold <= 0 || rec.Pipeline == "" {
		return triggerDelivery{}, fmt.Errorf("decode trigger delivery %s: incomplete record", filepath.Base(path))
	}
	return rec, nil
}

// loadTriggerDeliveriesChecked lists a trigger's outstanding deliveries,
// oldest ordinal first. Read/decode errors are returned rather than
// treated as an empty journal, because computing new threshold units
// against an unknown pending set could double-count.
func (d *daemon) loadTriggerDeliveriesChecked(pipeline string, pos int) ([]triggerDelivery, error) {
	dir := filepath.Join(d.state, "triggers")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	prefix := d.triggerPendingPrefix(pipeline, pos)
	var out []triggerDelivery
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".json") {
			continue
		}
		rec, err := d.readTriggerDeliveryChecked(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rec.InputKey = triggerBranch(rec.Pipeline, rec.Position)
		out = append(out, rec)
	}
	sortTriggerDeliveries(out)
	return out, nil
}

// sortTriggerDeliveries orders pending deliveries oldest ordinal first,
// ties by id, matching the trigger's drain order.
func sortTriggerDeliveries(recs []triggerDelivery) {
	sort.Slice(recs, func(i, j int) bool {
		if recs[i].Ordinal != recs[j].Ordinal {
			return recs[i].Ordinal < recs[j].Ordinal
		}
		return recs[i].ID < recs[j].ID
	})
}

// allTriggerDeliveries lists every outstanding delivery under the state
// directory, for startup reconciliation.
func (d *daemon) allTriggerDeliveriesChecked() ([]triggerDelivery, error) {
	dir := filepath.Join(d.state, "triggers")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []triggerDelivery
	for _, e := range entries {
		name := e.Name()
		if !strings.Contains(name, triggerPendingMarker) || !strings.HasSuffix(name, ".json") {
			continue
		}
		rec, err := d.readTriggerDeliveryChecked(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rec.InputKey = triggerBranch(rec.Pipeline, rec.Position)
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (d *daemon) allTriggerDeliveries() []triggerDelivery {
	out, err := d.allTriggerDeliveriesChecked()
	if err != nil {
		return nil
	}
	return out
}

// compactTriggerLedger releases state that can no longer affect
// accounting while retaining replay protection that can still be
// exercised:
//   - debit ids whose pending journal record no longer exists are pruned
//     (the pending record is authoritative for an unresolved unit);
//   - processed source deliveries are compacted only once their
//     publication delivery is delivered (no longer redeliverable) and no
//     pending trigger unit still references that source, keeping a
//     bounded recent floor. Unresolved or redeliverable ids are never
//     dropped.
func (d *daemon) compactTriggerLedger(st *triggerLedgerState, pipeline string, pos int) {
	pending, err := d.loadTriggerDeliveriesChecked(pipeline, pos)
	if err != nil {
		return
	}
	if len(st.Debits) > 0 {
		live := make(map[string]struct{}, len(pending))
		for _, rec := range pending {
			live[rec.ID] = struct{}{}
		}
		kept := st.Debits[:0]
		for _, id := range st.Debits {
			if _, ok := live[id]; ok {
				kept = append(kept, id)
			}
		}
		st.Debits = kept
	}
	if len(st.Processed) <= triggerProcessedCompactionFloor {
		return
	}
	pendingSources := make(map[string]struct{}, len(pending))
	pendingDeliveries := make(map[string]struct{}, len(pending))
	for _, rec := range pending {
		if rec.Source != "" {
			pendingSources[rec.Source] = struct{}{}
		}
		if rec.SourceDelivery != "" {
			pendingDeliveries[rec.SourceDelivery] = struct{}{}
		}
	}
	excess := len(st.Processed) - triggerProcessedCompactionFloor
	kept := make([]triggerProcessed, 0, len(st.Processed))
	for _, p := range st.Processed {
		if excess > 0 && p.Delivery != "" {
			if _, busy := pendingDeliveries[p.Delivery]; !busy {
				if _, busy := pendingSources[p.CommitID]; !busy {
					if rec, ok := d.loadCommitDelivery(p.Delivery); ok && rec.State == deliveryDelivered {
						excess--
						continue
					}
				}
			}
		}
		kept = append(kept, p)
	}
	st.Processed = kept
}

// triggerDeliveryPublished reports whether the delivery's deterministic
// trigger commit exists on its accumulation branch. Walking the branch
// chain (rather than remembering the commit id in the pending record)
// survives a crash after the commit finished but before it was marked.
func (d *daemon) triggerDeliveryPublished(rec triggerDelivery) bool {
	if d.store == nil || rec.Repo == "" || rec.Branch == "" {
		return false
	}
	want := triggerDeliveryDescription(rec.ID)
	for _, id := range d.store.ChainFromHead(rec.Repo, rec.Branch, "") {
		info, err := d.store.InspectCommit(id)
		if err == nil && info.Finished && info.Description == want {
			return true
		}
	}
	return false
}

// publishTriggerSnapshot writes and finishes one revision on the
// accumulation branch, then triggers its consumers. The description is
// the delivery identity, which is how recovery recognizes a publication
// that happened before its pending record was cleaned up.
func (d *daemon) publishTriggerSnapshot(repo, branch, description string, snapshot map[string]store.ViewEntry) error {
	if d.store == nil {
		return errors.New("no store")
	}
	_, err := d.publishCommit(&commitPublication{
		Repo:        repo,
		Branch:      branch,
		Description: description,
		Notify:      true,
		Write: func(commitID string) error {
			return d.store.PublishView(commitID, snapshot)
		},
	})
	return err
}

// ensureTriggerDebit makes the pending delivery's threshold unit paid
// exactly once: a record already in the ledger's debit set is a no-op,
// while one whose process died before persisting the debit removes its
// unit now. It reports whether the unit is backed by the ledger.
func (d *daemon) ensureTriggerDebit(rec triggerDelivery) (bool, error) {
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	defer rt.triggerLedgerMu.Unlock()
	st, err := d.loadTriggerLedgerChecked(rec.Pipeline, rec.Position)
	if err != nil {
		return false, err
	}
	if triggerLedgerHasDebit(st, rec.ID) {
		return true, nil
	}
	if st.Accum < rec.Threshold {
		return false, nil
	}
	st.Accum -= rec.Threshold
	st.Debits = append(st.Debits, rec.ID)
	d.compactTriggerLedger(&st, rec.Pipeline, rec.Position)
	if err := d.saveTriggerLedger(rec.Pipeline, rec.Position, st); err != nil {
		return false, fmt.Errorf("trigger ledger debit: %w", err)
	}
	if err := d.triggerFault(triggerStepAfterEnsureDebit); err != nil {
		return false, err
	}
	return true, nil
}

// restoreTriggerDelivery returns a failed delivery's unit to the ledger
// and drops its debit marker, keeping the pending record for a later
// retry. This is the durable form of the existing failed-firing rule: the
// undelivered threshold unit stays accumulated. It is idempotent: a unit
// that was never debited (or was already restored) is not added twice.
func (d *daemon) restoreTriggerDelivery(rec triggerDelivery) error {
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	defer rt.triggerLedgerMu.Unlock()
	st, err := d.loadTriggerLedgerChecked(rec.Pipeline, rec.Position)
	if err != nil {
		return err
	}
	if !triggerLedgerHasDebit(st, rec.ID) {
		return nil
	}
	st.Accum += rec.Threshold
	triggerLedgerDropDebit(&st, rec.ID)
	d.compactTriggerLedger(&st, rec.Pipeline, rec.Position)
	if err := d.saveTriggerLedger(rec.Pipeline, rec.Position, st); err != nil {
		return fmt.Errorf("trigger ledger restore: %w", err)
	}
	if err := d.triggerFault(triggerStepAfterRestoreLedger); err != nil {
		return err
	}
	return nil
}

// completeTriggerDelivery acknowledges a published delivery in the
// ledger (dropping its debit marker) before removing the pending journal
// record. A crash between the two leaves a published record with no debit
// marker; recovery recognizes the deterministic trigger commit and clears
// the record without publishing again. The reverse order would leave an
// orphan debit marker if the crash landed between the writes.
func (d *daemon) completeTriggerDelivery(rec triggerDelivery) error {
	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	st, err := d.loadTriggerLedgerChecked(rec.Pipeline, rec.Position)
	if err != nil {
		rt.triggerLedgerMu.Unlock()
		return err
	}
	if triggerLedgerDropDebit(&st, rec.ID) {
		d.compactTriggerLedger(&st, rec.Pipeline, rec.Position)
		if err := d.saveTriggerLedger(rec.Pipeline, rec.Position, st); err != nil {
			rt.triggerLedgerMu.Unlock()
			return fmt.Errorf("trigger ledger complete: %w", err)
		}
	}
	rt.triggerLedgerMu.Unlock()
	if err := d.triggerFault(triggerStepAfterCompleteLedger); err != nil {
		return err
	}
	if err := d.removeTriggerDelivery(rec); err != nil {
		return fmt.Errorf("remove trigger delivery: %w", err)
	}
	if err := d.triggerFault(triggerStepAfterPendingRemove); err != nil {
		return err
	}
	return nil
}

// deliverTrigger publishes one pending delivery, unless its deterministic
// trigger commit is already on the branch. On success the record is
// marked delivered; on failure it stays pending (and the caller restores
// its unit to the ledger) so a restart can retry without double-firing.
func (d *daemon) deliverTrigger(rec triggerDelivery) error {
	if d.triggerDeliveryPublished(rec) {
		return d.completeTriggerDelivery(rec)
	}
	snapshot, err := d.store.ResolveViewByID(rec.Source)
	if err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q: %w", errTriggerSource, rec.Pipeline, rec.Source, err)
	}
	if err := d.publishTriggerSnapshot(rec.Repo, rec.Branch, triggerDeliveryDescription(rec.ID), snapshot); err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s: %w",
			errTriggerCommit, rec.Pipeline, rec.Source, rec.Repo, rec.Branch, err)
	}
	if err := d.triggerFault(triggerStepAfterPublish); err != nil {
		return err
	}
	return d.completeTriggerDelivery(rec)
}

// retryTriggerDeliveries drains outstanding deliveries for one trigger,
// returning how many remain (accounting for their units when new
// thresholds are computed) and the errors of the attempts that failed.
// The input, when supplied, refreshes the destination in the pending
// records so a pipeline update that fixes an unusable repo takes effect.
func (d *daemon) retryTriggerDeliveries(pipeline string, pos int, in *client.Input) (int, error) {
	recs, err := d.loadTriggerDeliveriesChecked(pipeline, pos)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errTriggerPendingJournal, err)
	}
	if len(recs) == 0 {
		return 0, nil
	}
	return d.retryTriggerDeliveriesLoaded(recs, in)
}

// retryTriggerDeliveriesLoaded drains already-loaded pending deliveries for
// one trigger in ordinal order. Callers that have many pending records for
// the same trigger (startup reconciliation) use this to avoid rescanning and
// re-reading the shared triggers directory once per record.
func (d *daemon) retryTriggerDeliveriesLoaded(recs []triggerDelivery, in *client.Input) (int, error) {
	if len(recs) == 0 {
		return 0, nil
	}
	remaining := 0
	var errs []error
	for _, rec := range recs {
		if in != nil && in.Repo != "" && in.Repo != rec.Repo {
			rec.Repo = in.Repo
			if err := d.saveTriggerDelivery(rec); err != nil {
				remaining++
				errs = append(errs, fmt.Errorf("update trigger delivery %s: %w", rec.ID, err))
				continue
			}
		}
		// A record left behind after its commit finished is delivered
		// already, whatever its debit marker says; mark it and move on
		// before the debit check can misread the missing unit.
		if d.triggerDeliveryPublished(rec) {
			if err := d.completeTriggerDelivery(rec); err != nil {
				remaining++
				errs = append(errs, err)
			}
			continue
		}
		debited, err := d.ensureTriggerDebit(rec)
		if err != nil {
			remaining++
			errs = append(errs, err)
			continue
		}
		if !debited {
			remaining++
			continue
		}
		if !d.claimTriggerDelivery(rec.ID) {
			remaining++
			continue
		}
		err = d.deliverTrigger(rec)
		d.releaseTriggerDelivery(rec.ID)
		if err != nil {
			if settleErr := d.settleTriggerDeliveryFailure(rec); settleErr != nil {
				err = errors.Join(err, settleErr)
			}
			remaining++
			errs = append(errs, err)
		}
	}
	return remaining, errors.Join(errs...)
}

// reconcileTriggerDeliveries is the startup hook: every pending delivery
// is either recognized as already published (marked delivered, no second
// firing) or retried. Failures leave the record and its unit in place for
// the next commit or restart.
func (d *daemon) reconcileTriggerDeliveries() {
	recs, err := d.allTriggerDeliveriesChecked()
	if err != nil {
		log.Printf("trigger reconciliation: %v", err)
		return
	}
	type triggerKey struct {
		pipeline string
		pos      int
	}
	groups := make(map[triggerKey][]triggerDelivery)
	order := make([]triggerKey, 0)
	firstID := make(map[triggerKey]string)
	for _, rec := range recs {
		k := triggerKey{pipeline: rec.Pipeline, pos: rec.Position}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
			firstID[k] = rec.ID
		}
		groups[k] = append(groups[k], rec)
	}
	for _, k := range order {
		group := groups[k]
		sortTriggerDeliveries(group)
		var in *client.Input
		if k.pipeline != "" {
			if p, err := d.loadPipeline(k.pipeline); err == nil && p.Pipeline.Input != nil {
				pos := 0
				walkInputs(p.Pipeline.Input, func(cur *client.Input) {
					if pos == k.pos {
						in = cur
					}
					pos++
				})
			}
		}
		if n, err := d.retryTriggerDeliveriesLoaded(group, in); err != nil {
			log.Printf("trigger %s input %d: pending delivery %s: %v", k.pipeline, k.pos, firstID[k], err)
			_ = n
		}
	}
}

// commitDelta is a commit's newly committed bytes: the sizes of files
// that are new or grew versus the parent's view. An unresolvable source
// revision is an error, not zero bytes: treating it as an empty delta
// would silently lose the revision's accumulation.
func (d *daemon) commitDelta(cm client.Commit) (int64, error) {
	view, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return 0, fmt.Errorf("%w: commit %q: %w", errTriggerSource, cm.ID, err)
	}
	var parent map[string]store.ViewEntry
	if cm.ParentID != "" {
		parent, _ = d.store.ResolveViewByID(cm.ParentID)
	}
	var delta int64
	for p, f := range view {
		pf, ok := parent[p]
		if !ok {
			delta += int64(f.Size())
		} else {
			fh, _ := f.Hash(d.store)
			ph, _ := pf.Hash(d.store)
			if fh != ph && f.Size() > pf.Size() {
				delta += int64(f.Size() - pf.Size())
			}
		}
	}
	return delta, nil
}

// accumulateTriggers applies every size trigger watching the commit's
// branch: the commit's newly committed bytes accumulate in the durable
// ledger, and each completed threshold unit fires by committing the
// watched branch's accumulated view to the trigger's accumulation branch
// — whose finish triggers the pipeline normally.
func (d *daemon) accumulateTriggers(cm client.Commit) {
	// only pipelines that subscribe to the commit's repo/branch can hold a
	// size trigger watching it; the subscriber index keeps this walk off
	// the whole pipeline fleet. The watched branch is indexed as a second
	// subscription of the trigger node, so a commit on it resolves here
	// even though the input consumes its derived accumulation branch.
	subs := d.ensurePipelineSubscribers().Lookup(makeSubscriberKey(cm.Repo, cm.Branch))
	names := make([]string, 0, len(subs))
	for name := range subs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rec, err := d.loadPipeline(name)
		if err != nil || rec.Pipeline.Input == nil || rec.Stopped {
			continue
		}
		wanted := make(map[int]struct{}, len(subs[name]))
		for _, pos := range subs[name] {
			wanted[pos] = struct{}{}
		}
		pos := 0
		// union members carry no size triggers (rejected at creation);
		// walkInputs keeps the position counter in lock step with
		// deriveTriggerBranches, whose numbering the trigger ledgers and
		// accumulation branches depend on
		walkInputs(rec.Pipeline.Input, func(in *client.Input) {
			if _, ok := wanted[pos]; ok && in.Trigger != nil && in.Trigger.SizeBytes > 0 &&
				in.Repo == cm.Repo && in.Trigger.Branch == cm.Branch {
				if err := d.fireTrigger(rec.Pipeline.Name, pos, *in, cm); err != nil {
					// No caller can retry a background trigger, so the
					// failure is logged with its subject: the ledger keeps
					// the undelivered threshold unit and the next commit
					// retries it (the commit-id replay guard prevents a
					// redelivery of this same commit from double-counting).
					log.Printf("trigger %s input %d: commit %s on %s@%s: %v",
						rec.Pipeline.Name, pos, cm.ID, cm.Repo, cm.Branch, err)
				}
			}
			pos++
		})
	}
}

// triggerLedgerMu (runtimeState) serializes each size-trigger's
// accumulate-fire-save cycle: commit finishes and job outputs arrive from
// concurrent goroutines, and an unserialized read-modify-write on the
// ledger file double-fires (or drops) threshold units. The fire commits
// themselves run outside the lock — fireOnce re-enters triggerForCommit
// (and thus accumulateTriggers) for its own commit, so holding the lock
// across it would deadlock; the ledger arithmetic is what must be atomic.
//
// triggerDeliveries keeps at most one goroutine delivering a given pending
// record. Two commit finishes can race into retryTriggerDeliveries for the
// same pending unit; without the claim both could pass the "already
// published?" check before either commits and then publish the same
// delivery twice. A failed claim is not an error: the owner is delivering
// it, so the unit is neither restored nor re-journaled.

// claimTriggerDelivery records the caller as the delivery owner, reporting
// false when another goroutine already holds the claim.
func (d *daemon) claimTriggerDelivery(id string) bool {
	return d.runtime().triggerDeliveries.Claim(id)
}

// releaseTriggerDelivery drops the caller's delivery claim.
func (d *daemon) releaseTriggerDelivery(id string) {
	d.runtime().triggerDeliveries.Release(id)
}

// attemptTriggerDelivery claims and publishes one delivery. A claim lost
// to a concurrent deliverer returns nil: the other goroutine owns the
// record and will mark it delivered.
func (d *daemon) attemptTriggerDelivery(rec triggerDelivery) error {
	if !d.claimTriggerDelivery(rec.ID) {
		return nil
	}
	defer d.releaseTriggerDelivery(rec.ID)
	return d.deliverTrigger(rec)
}

// settleTriggerDeliveryFailure handles a failed delivery: if the commit
// nevertheless became published (a racing attempt or a crash window),
// mark it delivered; otherwise return its unit to the ledger and keep the
// pending record for retry.
func (d *daemon) settleTriggerDeliveryFailure(rec triggerDelivery) error {
	if d.triggerDeliveryPublished(rec) {
		return d.completeTriggerDelivery(rec)
	}
	return d.restoreTriggerDelivery(rec)
}

// fireTrigger accumulates the commit's newly committed bytes in the
// durable ledger and fires the trigger once per completed threshold
// unit: each firing commits the watched branch's full accumulated view
// to the accumulation branch (the pipeline runs on it) and deducts one
// threshold from the ledger, so accumulation resets after firing. A
// single oversized commit fires once per threshold unit, sub-threshold
// commits never run the pipeline, and the ledger survives control-plane
// restarts without losing or double-counting bytes.
//
// Each completed unit is journaled as a pending delivery before the
// ledger is debited, and the pending record is removed only after its
// trigger commit is finished. A crash between the two therefore neither
// loses the firing nor repeats a published one: startup reconciliation
// finds published commits by their deterministic description and retries
// the rest.
//
// A failed firing is not a delivery: its debited threshold unit returns to
// the ledger and its pending record stays for a later retry. The commit-id
// replay guard keeps a redelivery of the same source commit from adding
// its delta a second time — without it the restored unit plus the re-added
// delta would fire the trigger twice.
func (d *daemon) fireTrigger(pipeline string, pos int, in client.Input, cm client.Commit) error {
	key := triggerBranch(pipeline, pos)
	// Drain earlier outstanding deliveries first: their units are either
	// already debited or restored to the ledger, and leaving them for a
	// new commit to re-journal would double-fire them.
	pendingUnits, retryErr := d.retryTriggerDeliveries(pipeline, pos, &in)
	if errors.Is(retryErr, errTriggerPendingJournal) {
		return retryErr
	}

	rt := d.runtime()
	rt.triggerLedgerMu.Lock()
	st, err := d.loadTriggerLedgerChecked(pipeline, pos)
	if err != nil {
		rt.triggerLedgerMu.Unlock()
		return errors.Join(retryErr, fmt.Errorf("trigger ledger: %w", err))
	}
	if !st.processedHas(cm.Repo, cm.Branch, cm.ID) {
		delta, err := d.commitDelta(cm)
		if err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, err)
		}
		st.Accum += delta
		triggerProcessedAdd(&st, cm.Repo, cm.Branch, cm.ID)
		// The delta and its replay acknowledgement commit in one atomic
		// ledger transition: a crash cannot leave the bytes counted
		// without the guard, or the guard set without the bytes.
		d.compactTriggerLedger(&st, pipeline, pos)
		if err := d.saveTriggerLedger(pipeline, pos, st); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("trigger ledger: %w", err))
		}
		if err := d.triggerFault(triggerStepAfterAccumLedger); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, err)
		}
	}
	// Units whose delivery is already pending stay in the accumulator
	// until they are delivered or retried; only the remainder is new work.
	units := st.Accum / in.Trigger.SizeBytes
	fires := units - int64(pendingUnits)
	if fires < 0 {
		fires = 0
	}
	deliveries := make([]triggerDelivery, 0, fires)
	// Journal every pending delivery BEFORE debiting its unit. A crash
	// after any journal write leaves the bytes in Accum and the records
	// recoverable through ensureTriggerDebit on restart/replay.
	for i := int64(0); i < fires; i++ {
		rec := triggerDelivery{
			ID:             newTriggerDeliveryID(),
			Pipeline:       pipeline,
			Position:       pos,
			InputKey:       key,
			Repo:           in.Repo,
			Branch:         key,
			Source:         cm.ID,
			SourceBranch:   in.Trigger.Branch,
			SourceDelivery: triggerSourceDeliveryKey(cm.Repo, cm.Branch, cm.ID),
			Threshold:      in.Trigger.SizeBytes,
			Ordinal:        int(i),
		}
		if err := d.saveTriggerDelivery(rec); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("persist trigger delivery: %w", err))
		}
		deliveries = append(deliveries, rec)
		if err := d.triggerFault(triggerStepAfterPendingRecord); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, err)
		}
	}
	if len(deliveries) > 0 {
		st.Accum -= int64(len(deliveries)) * in.Trigger.SizeBytes
		for _, rec := range deliveries {
			st.Debits = append(st.Debits, rec.ID)
		}
		d.compactTriggerLedger(&st, pipeline, pos)
		if err := d.saveTriggerLedger(pipeline, pos, st); err != nil {
			// The pending journal records remain on disk: recovery's
			// ensureTriggerDebit debits these units from Accum and retries
			// them, whereas removing the records could orphan a debit if
			// the rename actually committed before the error surfaced.
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, fmt.Errorf("trigger ledger: %w", err))
		}
		if err := d.triggerFault(triggerStepAfterDebitLedger); err != nil {
			rt.triggerLedgerMu.Unlock()
			return errors.Join(retryErr, err)
		}
	}
	rt.triggerLedgerMu.Unlock()

	var errs []error
	if retryErr != nil {
		errs = append(errs, retryErr)
	}
	for _, rec := range deliveries {
		if err := d.attemptTriggerDelivery(rec); err != nil {
			// Nothing was delivered: put the debited unit back and keep the
			// pending record so the next commit or restart retries it.
			if settleErr := d.settleTriggerDeliveryFailure(rec); settleErr != nil {
				err = errors.Join(err, settleErr)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// fireOnce creates one trigger commit: the watched branch's current view
// (all accumulated data, not just the newest delta) on the accumulation
// branch. The snapshot replaces the branch's previous view — PublishView
// publishes the source's existing blob parts by reference and tombstones
// paths that vanished from the source, so a deleted file is never left
// readable from the prior firing and unchanged content is not rewritten.
// Any publish failure abandons the commit (no partial snapshot is
// published), and the error names which half failed: resolving the source
// view (errTriggerSource) or publishing the trigger revision
// (errTriggerCommit), including the store's own publish error.
func (d *daemon) fireOnce(pipeline, branch string, in client.Input, cm client.Commit) error {
	snapshot, err := d.store.ResolveViewByID(cm.ID)
	if err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q: %w", errTriggerSource, pipeline, cm.ID, err)
	}
	if err := d.publishTriggerSnapshot(in.Repo, branch, "", snapshot); err != nil {
		return fmt.Errorf("%w: pipeline %q: commit %q onto %s@%s: %w",
			errTriggerCommit, pipeline, cm.ID, in.Repo, branch, err)
	}
	return nil
}

// triggerSeenPath is the legacy replay-guard sidecar location: the old
// bounded window of source commits the ledger had counted. New ledgers
// embed processed source deliveries in the atomic ledger state; this path
// survives only so an upgrade can migrate and clean it up.
func (d *daemon) triggerSeenPath(pipeline string, pos int) string {
	return filepath.Join(d.state, "triggers", triggerBranch(pipeline, pos)+".seen.json")
}

// loadTriggerSeen exposes the processed source commit ids for tests and
// diagnostics, reading both the merged ledger and an unmigrated legacy
// sidecar without mutating state.
func (d *daemon) loadTriggerSeen(pipeline string, pos int) []string {
	st, _, _, err := d.readTriggerLedger(pipeline, pos)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range st.Processed {
		if p.CommitID != "" {
			out = append(out, p.CommitID)
		} else if p.Delivery != "" {
			out = append(out, p.Delivery)
		}
	}
	return out
}

// clearTriggerLedgers removes a pipeline's trigger accounting state
// (used by deletion and reset). A ledger's name is
// <pipeline>-<pos>.json, its legacy <pipeline>-<pos>.seen.json replay
// guard, or a <pipeline>-<pos>.pending.<delivery>.json journal entry,
// with an integer pos, so a name belongs to this pipeline only when the
// suffix after <pipeline>- parses as an integer — a plain prefix match
// would also remove another pipeline's ledgers ("foo" must not clear
// "foo-bar"'s).
func (d *daemon) clearTriggerLedgers(pipeline string) {
	prefix := pipeline + "-"
	entries, err := os.ReadDir(filepath.Join(d.state, "triggers"))
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(name, prefix)
		rest = strings.TrimSuffix(rest, ".tmp") // a crash-leftover tmp+rename
		rest = strings.TrimSuffix(rest, ".json")
		if i := strings.Index(rest, triggerPendingMarker); i >= 0 {
			rest = rest[:i] // a pending-delivery journal entry
		} else {
			rest = strings.TrimSuffix(rest, ".seen") // the replay guard sidecar
		}
		if _, err := strconv.Atoi(rest); err != nil {
			continue // a different pipeline's ledger (foo-bar-0 under foo-)
		}
		os.Remove(filepath.Join(d.state, "triggers", name))
	}
}
