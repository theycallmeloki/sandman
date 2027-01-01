package main

// Operational health model: one daemon-side computation behind
// GET /api/v1/health, `sandman check`, `sandman doctor`, and the web
// dashboard. Every indicator comes from durable metadata, in-memory
// counters, or small read-only scans of the delivery/transaction/repo
// metadata — never from the job history listing.
//
// The tracker covers the two indicators that have no durable record of
// their own: the last successful backup timestamp and failed metadata
// writes. Both are kept in memory and mirrored atomically to
// <state>/health/state.json so they survive a daemon restart. A failed
// mirror write is logged, never allowed to hide the failure it records.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"sandman/client"
)

const (
	healthDirName = "health"

	// A commit left open longer than this is stale work needing attention.
	staleOpenCommitAge = 24 * time.Hour
	// A successful backup older than this raises a warning issue.
	backupStaleAge = 7 * 24 * time.Hour
	// Reclaimable object bytes above this raise a warning issue.
	reclaimableWarningBytes = 64 << 20
	// Filesystem usage thresholds for storage pressure.
	storageWarningPercent  = 85.0
	storageCriticalPercent = 95.0

	// healthScanBudget bounds the read-only repository/object scans behind
	// the health report. A large state must produce an explicit partial
	// (unknown) result within this budget, never an unbounded request.
	healthScanBudget = 2 * time.Second
)

// healthScanWindow tracks one health report's remaining scan time. When a
// scan stops at the deadline the caller marks the report incomplete and
// surfaces an explicit issue instead of claiming complete indicators.
type healthScanWindow struct {
	deadline   time.Time
	incomplete bool
}

func newHealthScanWindow(deadline time.Time) *healthScanWindow {
	return &healthScanWindow{deadline: deadline}
}

func (b *healthScanWindow) expired() bool {
	if b == nil || b.deadline.IsZero() {
		return false
	}
	if time.Now().Before(b.deadline) {
		return false
	}
	b.incomplete = true
	return true
}

// healthState is the daemon-scoped durability tracker for health counters.
// It is guarded by daemon.healthMu.
type healthState struct {
	loaded               bool
	lastBackupAt         string
	failedMetadataWrites int
	lastMetadataFailure  string
}

type durableHealthState struct {
	LastSuccessfulBackup     string `json:"lastSuccessfulBackup,omitempty"`
	FailedMetadataWrites     int    `json:"failedMetadataWrites,omitempty"`
	LastMetadataWriteFailure string `json:"lastMetadataWriteFailure,omitempty"`
}

func (d *daemon) healthStatePath() string {
	return filepath.Join(d.state, healthDirName, "state.json")
}

// loadHealthStateLocked lazily loads the durable health tracker. A corrupt
// file is logged and ignored: the tracker is an observation aid, not the
// authoritative control-plane state.
func (d *daemon) loadHealthStateLocked() {
	if d.health.loaded {
		return
	}
	d.health.loaded = true
	b, err := os.ReadFile(d.healthStatePath())
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("health state: read: %v", err)
		}
		return
	}
	var st durableHealthState
	if err := json.Unmarshal(b, &st); err != nil {
		log.Printf("health state: decode: %v", err)
		return
	}
	d.health.lastBackupAt = st.LastSuccessfulBackup
	d.health.failedMetadataWrites = st.FailedMetadataWrites
	d.health.lastMetadataFailure = st.LastMetadataWriteFailure
}

// persistHealthStateLocked mirrors the tracker to disk atomically. Failure
// is logged because the tracker must never make the health query fail; the
// in-memory values remain accurate for this process.
func (d *daemon) persistHealthStateLocked() {
	if d.state == "" {
		return
	}
	b, err := json.MarshalIndent(durableHealthState{
		LastSuccessfulBackup:     d.health.lastBackupAt,
		FailedMetadataWrites:     d.health.failedMetadataWrites,
		LastMetadataWriteFailure: d.health.lastMetadataFailure,
	}, "", "  ")
	if err != nil {
		log.Printf("health state: encode: %v", err)
		return
	}
	dir := filepath.Join(d.state, healthDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("health state: dir: %v", err)
		return
	}
	p := d.healthStatePath()
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		log.Printf("health state: write: %v", err)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		log.Printf("health state: publish: %v", err)
	}
}

// recordBackupSuccess records a completed backup stream as the latest
// successful backup. Called only after the archive and gzip trailer were
// written successfully.
func (d *daemon) recordBackupSuccess(at string) {
	if d.state == "" {
		return
	}
	d.healthMu.Lock()
	defer d.healthMu.Unlock()
	d.loadHealthStateLocked()
	d.health.lastBackupAt = at
	d.persistHealthStateLocked()
}

// recordMetadataWriteFailure increments the durable failed-metadata-write
// counter and stamps the failure time. It records no free-form error text,
// so no secret material can reach the health surface.
func (d *daemon) recordMetadataWriteFailure() {
	if d.state == "" {
		return
	}
	d.healthMu.Lock()
	defer d.healthMu.Unlock()
	d.loadHealthStateLocked()
	d.health.failedMetadataWrites++
	d.health.lastMetadataFailure = now()
	d.persistHealthStateLocked()
}

func (d *daemon) healthTrackerSnapshot() (lastBackup, lastFailure string, failedWrites int) {
	d.healthMu.Lock()
	defer d.healthMu.Unlock()
	d.loadHealthStateLocked()
	return d.health.lastBackupAt, d.health.lastMetadataFailure, d.health.failedMetadataWrites
}

// healthH serves GET /api/v1/health.
func (d *daemon) healthH(w http.ResponseWriter, r *http.Request) error {
	if err := d.requirePermission(r, permInstanceRead, client.AccessScope{}); err != nil {
		return err
	}
	rep, err := d.healthReport(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

// healthReport computes the complete operational health snapshot within the
// default scan budget.
func (d *daemon) healthReport(now time.Time) (client.HealthReport, error) {
	return d.healthReportWithin(now, time.Now().Add(healthScanBudget))
}

// healthReportWithin is healthReport with an explicit scan deadline (zero
// means unbounded). Scans that exceed the deadline stop early, mark the
// affected indicators unknown, and record an explicit incomplete-scan issue.
func (d *daemon) healthReportWithin(now time.Time, deadline time.Time) (client.HealthReport, error) {
	budget := newHealthScanWindow(deadline)
	now = now.UTC()
	rep := client.HealthReport{
		SchemaVersion:             client.HealthSchemaVersion,
		GeneratedAt:               now.Format(time.RFC3339Nano),
		Daemon:                    client.DaemonHealth{Name: d.name, Version: Version},
		InterruptedTransactionIDs: []string{},
		Pipelines:                 client.PipelinesHealth{Failing: []string{}, QualityFailing: []string{}},
		Queue:                     client.QueueHealth{Known: true},
		ProducerDispositions: client.ProducerDispositionDiagnostics{
			Known:        true,
			Samples:      []client.DispositionDiagnosticSample{},
			Remediations: []client.DispositionRemediation{},
		},
		Alerts: []client.HealthAlert{},
		Issues: []client.HealthIssue{},
	}
	if err := d.collectPendingDeliveryHealth(now, &rep, budget); err != nil {
		return rep, err
	}
	if err := d.collectInterruptedTransactionHealth(&rep, budget); err != nil {
		return rep, err
	}
	if err := d.collectOrphanHealth(&rep); err != nil {
		return rep, err
	}
	referenced, complete, err := d.collectOpenCommitHealth(now, &rep, budget)
	if err != nil {
		return rep, err
	}
	if complete {
		rep.ProducerDispositions = d.dispositionDiagnosticsWithin(budget)
		if d.store != nil {
			managed, managedComplete := d.store.ManagedCommitSummaryWithin(budget.deadline)
			rep.ManagedCommits = managed.Total
			rep.OpenManagedCommits = managed.Open
			rep.AbandonedCommits = managed.Abandoned
			rep.RetainedCommits = managed.Retained
			rep.DiscardedCommits = managed.Discarded
			if !managedComplete {
				budget.incomplete = true
			}
		}
		rep.ReclaimableStorage = d.reclaimableStorage(referenced, budget)
	} else {
		rep.ProducerDispositions = client.ProducerDispositionDiagnostics{
			Known:        false,
			Samples:      []client.DispositionDiagnosticSample{},
			Remediations: dispositionUnavailableRemediations(),
		}
		rep.ReclaimableStorage = client.ReclaimableStorage{Known: false}
	}
	d.collectHostHealth(now, &rep)
	if err := d.collectPipelineHealth(&rep); err != nil {
		return rep, err
	}
	lastBackup, lastFailure, failedWrites := d.healthTrackerSnapshot()
	rep.FailedMetadataWrites = failedWrites
	if lastFailure != "" {
		v := lastFailure
		rep.LastMetadataWriteFailureAt = &v
	}
	if lastBackup != "" {
		v := lastBackup
		rep.LastSuccessfulBackup = &v
		if t, ok := parseHealthTime(lastBackup); ok {
			age := int64(0)
			if now.After(t) {
				age = int64(now.Sub(t) / time.Second)
			}
			rep.LastSuccessfulBackupAgeSeconds = &age
		}
	}
	rep.Storage = d.storageHealth()
	if dp, derr := d.diskPressureStatusNow(); derr == nil {
		rep.DiskPressureState = dp.State
		rep.AdmissionsPaused = dp.PausedAdmissions
	}
	if qst, qerr := d.quotaStatus(); qerr == nil {
		rep.QuotaEnabled = qst.Enabled
		rep.QuotaActiveJobs = len(qst.ActiveJobs)
		rep.QuotaWaitingJobs = len(qst.WaitingJobs)
	}
	if nst, nerr := d.notificationStatus(); nerr == nil {
		rep.NotificationsEnabled = nst.Enabled
		rep.NotificationPending = nst.Pending
		rep.NotificationDelivered = nst.Delivered
		rep.NotificationDead = nst.Dead
	}
	if bst, berr := d.backupScheduleStatus(now); berr == nil {
		rep.BackupScheduleEnabled = bst.Config.Enabled
		rep.BackupScheduleFailures = bst.ConsecutiveFailures
		rep.BackupScheduleArtifacts = len(bst.Artifacts)
	}
	rep.ShutdownState = d.shutdownStatus().State
	if ch := d.capacityHealthDiagnostics(now); ch.Status != "unknown" || ch.Enabled || ch.LastSampleAt != "" {
		rep.CapacityHistoryEnabled = ch.Enabled
		rep.CapacityHistoryStatus = ch.Status
		if ch.LastSampleAt != "" {
			v := ch.LastSampleAt
			rep.CapacityHistoryLastSampleAt = &v
		}
		rep.CapacityHistoryAgeSeconds = ch.AgeSeconds
		rep.CapacityHistorySamplesTotal = ch.SamplesTotal
		rep.CapacityHistoryDroppedTotal = ch.DroppedTotal
		rep.CapacityHistoryTruncated = ch.Truncated
		rep.CapacityHistoryLastErrorCode = ch.LastErrorCode
	}
	d.collectQueueHealth(now, &rep, budget)
	classifyHealth(&rep, now)
	if budget.incomplete {
		rep.Issues = append(rep.Issues, client.HealthIssue{
			Severity: "warning",
			Code:     "health_scan_incomplete",
			Message:  "health metadata scan exceeded its time budget; repository-history and storage indicators may be incomplete",
		})
		if rep.Status == client.HealthStatusHealthy {
			rep.Status = client.HealthStatusDegraded
		}
	}
	return rep, nil
}

func parseHealthTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func ageSeconds(now, t time.Time) int64 {
	if t.IsZero() || now.Before(t) {
		return 0
	}
	return int64(now.Sub(t) / time.Second)
}

type undeliveredCandidate struct {
	rev client.UndeliveredRevision
	at  time.Time
}

// collectPendingDeliveryHealth counts pending/delivering commit deliveries
// and pending trigger deliveries from their durable journals, and finds the
// oldest undelivered revision.
func (d *daemon) collectPendingDeliveryHealth(now time.Time, rep *client.HealthReport, budget *healthScanWindow) error {
	var best *undeliveredCandidate
	consider := func(cand undeliveredCandidate) {
		if best == nil {
			best = &cand
			return
		}
		// Prefer a real timestamp; an older timestamp wins.
		if !cand.at.IsZero() && (best.at.IsZero() || cand.at.Before(best.at)) {
			best = &cand
		} else if best.at.IsZero() && cand.at.IsZero() && cand.rev.CreatedAt < best.rev.CreatedAt {
			best = &cand
		}
	}
	for i, rec := range d.unresolvedCommitDeliveries() {
		if i%128 == 0 && budget.expired() {
			return nil
		}
		if rec.State != deliveryPending && rec.State != deliveryDelivering {
			continue
		}
		rep.PendingCommitDeliveries++
		created := rec.CreatedAt
		if created == "" {
			if info, err := os.Stat(d.deliveryPath(rec.Key)); err == nil {
				created = info.ModTime().UTC().Format(time.RFC3339Nano)
			}
		}
		t, _ := parseHealthTime(created)
		consider(undeliveredCandidate{
			rev: client.UndeliveredRevision{
				Kind:       "commit",
				Repo:       rec.Repo,
				Branch:     rec.Branch,
				CommitID:   rec.CommitID,
				DeliveryID: rec.Key,
				CreatedAt:  created,
			},
			at: t,
		})
	}
	triggerRecs, err := d.allTriggerDeliveriesChecked()
	if err != nil {
		return fmt.Errorf("health: trigger pending deliveries: %w", err)
	}
	for i, rec := range triggerRecs {
		if i%128 == 0 && budget.expired() {
			return nil
		}
		rep.PendingTriggerDeliveries++
		created := ""
		if info, err := os.Stat(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID)); err == nil {
			created = info.ModTime().UTC().Format(time.RFC3339Nano)
		}
		t, _ := parseHealthTime(created)
		consider(undeliveredCandidate{
			rev: client.UndeliveredRevision{
				Kind:       "trigger",
				Repo:       rec.Repo,
				Branch:     rec.SourceBranch,
				CommitID:   rec.Source,
				DeliveryID: rec.ID,
				CreatedAt:  created,
			},
			at: t,
		})
	}
	rep.PendingDeliveries = rep.PendingCommitDeliveries + rep.PendingTriggerDeliveries
	if best != nil {
		rev := best.rev
		rev.AgeSeconds = ageSeconds(now, best.at)
		rep.OldestUndeliveredRevision = &rev
	}
	return nil
}

// collectInterruptedTransactionHealth finds transaction directories with a
// finish journal left behind (a failed/crashed finish that rollback has not
// yet cleared) and applied transaction resume records whose coordinator has
// not finished.
func (d *daemon) collectInterruptedTransactionHealth(rep *client.HealthReport, budget *healthScanWindow) error {
	ids := map[string]string{}
	dir := filepath.Join(d.state, "transactions")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("health: transactions: %w", err)
	}
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(dir, e.Name(), txJournalName)
			info, statErr := os.Stat(p)
			if statErr != nil || info.IsDir() {
				continue
			}
			ids[e.Name()] = info.ModTime().UTC().Format(time.RFC3339Nano)
		}
	}
	for i, rec := range d.allOperationJournals() {
		if i%256 == 0 && budget.expired() {
			return nil
		}
		if rec.Kind != opKindTransaction || rec.State != opStateApplied {
			continue
		}
		if _, ok := ids[rec.ID]; ok {
			continue
		}
		if _, statErr := os.Stat(d.txDir(rec.ID)); statErr == nil {
			continue
		}
		ts := rec.UpdatedAt
		if ts == "" {
			ts = rec.CreatedAt
		}
		ids[rec.ID] = ts
	}
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	var oldest string
	var oldestTT time.Time
	for id, ts := range ids {
		out = append(out, id)
		if t, ok := parseHealthTime(ts); ok {
			if oldest == "" || t.Before(oldestTT) {
				oldest = ts
				oldestTT = t
			}
		} else if oldest == "" && ts != "" {
			oldest = ts
		}
	}
	sort.Strings(out)
	rep.InterruptedTransactions = len(out)
	rep.InterruptedTransactionIDs = out
	if oldest != "" {
		v := oldest
		rep.OldestInterruptedTransactionAt = &v
	}
	return nil
}

func (d *daemon) collectOrphanHealth(rep *client.HealthReport) error {
	report, err := d.loadOrphanReport()
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("health: orphan report: %w", err)
	}
	rep.OrphanedCommits = len(report.Orphans)
	if report.GeneratedAt != "" {
		v := report.GeneratedAt
		rep.OrphanedCommitReportAt = &v
	}
	return nil
}

// repoCommitHealth is the minimal commit-record view needed for stale open
// commit detection and the reclaimable-object referenced set. It parses
// only the fields health needs, never the full job history.
type repoCommitHealth struct {
	ID        string `json:"id"`
	Repo      string `json:"repo"`
	Branch    string `json:"branch"`
	CreatedAt string `json:"createdAt"`
	Finished  bool   `json:"finished"`
	Ops       []struct {
		SHA string `json:"sha"`
	} `json:"ops"`
	Files []struct {
		SHA string `json:"sha"`
	} `json:"files"`
}

// collectOpenCommitHealth scans the durable repository commit records once
// to count stale open commits, build the referenced-blob set used by the
// reclaimable storage estimate, and summarize managed commit lifecycles.
// Repository metadata only: no job record is read. The scan is bounded by
// the report budget; complete is false when the deadline cut it short, in
// which case the caller must treat dependent indicators as unknown.
func (d *daemon) collectOpenCommitHealth(now time.Time, rep *client.HealthReport, budget *healthScanWindow) (map[string]bool, bool, error) {
	referenced := map[string]bool{}
	reposDir := filepath.Join(d.state, "repos")
	repos, err := os.ReadDir(reposDir)
	if err != nil {
		if os.IsNotExist(err) {
			return referenced, true, nil
		}
		return nil, false, fmt.Errorf("health: repo metadata: %w", err)
	}
	var oldest *client.OpenCommit
	var oldestTT time.Time
	for _, repoEntry := range repos {
		if budget.expired() {
			return nil, false, nil
		}
		if !repoEntry.IsDir() || strings.HasPrefix(repoEntry.Name(), ".") {
			continue
		}
		commitsDir := filepath.Join(reposDir, repoEntry.Name(), "commits")
		commits, err := os.ReadDir(commitsDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, false, fmt.Errorf("health: commits for %s: %w", repoEntry.Name(), err)
		}
		for _, ce := range commits {
			if budget.expired() {
				return nil, false, nil
			}
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			p := filepath.Join(commitsDir, ce.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				return nil, false, fmt.Errorf("health: commit record %s/%s: %w", repoEntry.Name(), ce.Name(), err)
			}
			var rec repoCommitHealth
			if err := json.Unmarshal(b, &rec); err != nil {
				return nil, false, fmt.Errorf("health: commit record %s/%s: %w", repoEntry.Name(), ce.Name(), err)
			}
			for _, op := range rec.Ops {
				if op.SHA != "" {
					referenced[op.SHA] = true
				}
			}
			for _, f := range rec.Files {
				if f.SHA != "" {
					referenced[f.SHA] = true
				}
			}
			if rec.Finished {
				continue
			}
			id := rec.ID
			if id == "" {
				id = strings.TrimSuffix(ce.Name(), ".json")
			}
			repo := rec.Repo
			if repo == "" {
				repo = repoEntry.Name()
			}
			created := rec.CreatedAt
			if created == "" {
				if info, err := ce.Info(); err == nil {
					created = info.ModTime().UTC().Format(time.RFC3339Nano)
				}
			}
			t, ok := parseHealthTime(created)
			if !ok || now.Sub(t) <= staleOpenCommitAge {
				continue
			}
			rep.StaleOpenCommits++
			c := client.OpenCommit{
				Repo:       repo,
				Branch:     rec.Branch,
				CommitID:   id,
				CreatedAt:  created,
				AgeSeconds: ageSeconds(now, t),
			}
			if oldest == nil || t.Before(oldestTT) {
				v := c
				oldest = &v
				oldestTT = t
			}
		}
	}
	rep.OldestOpenCommit = oldest
	// Tags reference blob content too; an object held by a tag is not
	// reclaimable.
	if entries, err := os.ReadDir(filepath.Join(d.state, "tags")); err == nil {
		for _, e := range entries {
			if budget.expired() {
				return nil, false, nil
			}
			if e.IsDir() {
				continue
			}
			if b, err := os.ReadFile(filepath.Join(d.state, "tags", e.Name())); err == nil {
				if sha := strings.TrimSpace(string(b)); sha != "" {
					referenced[sha] = true
				}
			}
		}
	}
	return referenced, true, nil
}

// reclaimableStorage estimates the blobs GC would remove, without deleting
// anything. An unreadable object directory (or an object scan cut short by
// the health budget) is reported as unknown, never as zero.
func (d *daemon) reclaimableStorage(referenced map[string]bool, budget *healthScanWindow) client.ReclaimableStorage {
	out := client.ReclaimableStorage{Known: true}
	objects := filepath.Join(d.state, "repos", ".objects")
	entries, err := os.ReadDir(objects)
	if err != nil {
		if os.IsNotExist(err) {
			return out
		}
		out.Known = false
		return out
	}
	scanned := 0
	for _, e := range entries {
		if budget.expired() {
			out.Known = false
			return out
		}
		if !e.IsDir() || len(e.Name()) != 2 {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(objects, e.Name()))
		if err != nil {
			out.Known = false
			continue
		}
		for _, b := range sub {
			scanned++
			if scanned%128 == 0 && budget.expired() {
				out.Known = false
				return out
			}
			if b.IsDir() {
				continue
			}
			sha := e.Name() + b.Name()
			if referenced[sha] {
				continue
			}
			info, err := b.Info()
			if err != nil {
				out.Known = false
				continue
			}
			out.Objects++
			out.Bytes += info.Size()
		}
	}
	return out
}

func (d *daemon) collectHostHealth(now time.Time, rep *client.HealthReport) {
	if d.hosts == nil {
		return
	}
	ttl := d.hosts.ttl
	hosts := d.hosts.list()
	rep.Hosts.Registered = len(hosts)
	for _, h := range hosts {
		rep.Hosts.GPUs += len(h.Gpus)
		live := true
		if ttl > 0 {
			seen, ok := parseHealthTime(h.Seen)
			live = ok && now.Sub(seen) < ttl
		}
		if live {
			rep.Hosts.Live++
		} else {
			rep.Hosts.Unavailable++
			rep.UnavailableWorkers++
		}
		if h.Drained {
			rep.DrainedHosts++
		}
	}
}

func (d *daemon) collectPipelineHealth(rep *client.HealthReport) error {
	dir := filepath.Join(d.state, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("health: pipelines: %w", err)
	}
	failing := []string{}
	qualityFailing := []string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		var rec pipelineRec
		if err != nil || json.Unmarshal(b, &rec) != nil {
			rep.Pipelines.Total++
			rep.Pipelines.Other++
			failing = append(failing, name)
			continue
		}
		if rec.Pipeline.Name != "" {
			name = rec.Pipeline.Name
		}
		rep.Pipelines.Total++
		if q := rec.LastQuality; q != nil {
			switch q.State {
			case client.QualityStateQuarantined:
				rep.Pipelines.Quarantined++
			case client.QualityStateFailed, client.QualityStateQuarantineFailed, client.QualityStateUnavailable:
				rep.Pipelines.QualityFailed++
				qualityFailing = append(qualityFailing, name)
			}
		}
		if rec.Stopped {
			rep.Pipelines.Stopped++
			continue
		}
		switch rec.State {
		case stateRunning:
			rep.Pipelines.Running++
		case stateFailure:
			rep.Pipelines.Failed++
			failing = append(failing, name)
		case stateCrashed:
			rep.Pipelines.Crashed++
			failing = append(failing, name)
		case stateStandby:
			rep.Pipelines.Standby++
		case statePaused:
			rep.Pipelines.Paused++
		default:
			rep.Pipelines.Other++
		}
	}
	sort.Strings(failing)
	rep.Pipelines.Failing = failing
	sort.Strings(qualityFailing)
	rep.Pipelines.QualityFailing = qualityFailing
	return nil
}

func (d *daemon) storageHealth() client.StorageHealth {
	if fn := d.runtime().storageHealthFn; fn != nil {
		return fn()
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(d.state, &st); err != nil {
		return client.StorageHealth{Known: false}
	}
	total := int64(st.Blocks) * int64(st.Bsize)
	free := int64(st.Bavail) * int64(st.Bsize)
	if total <= 0 {
		return client.StorageHealth{Known: false}
	}
	used := clampPercent(float64(total-free) / float64(total) * 100)
	out := client.StorageHealth{
		Known:       true,
		TotalBytes:  total,
		FreeBytes:   free,
		UsedPercent: used,
	}
	// Inode accounting (files vs free files). A filesystem with no inode
	// table (or an error) reports InodesKnown=false, never a fabricated zero.
	if st.Files > 0 {
		totalInodes := int64(st.Files)
		freeInodes := int64(st.Ffree)
		if freeInodes < 0 {
			freeInodes = 0
		}
		if freeInodes > totalInodes {
			freeInodes = totalInodes
		}
		out.InodesKnown = true
		out.TotalInodes = totalInodes
		out.FreeInodes = freeInodes
		out.UsedInodePercent = clampPercent(float64(totalInodes-freeInodes) / float64(totalInodes) * 100)
	}
	return out
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func classifyHealth(rep *client.HealthReport, now time.Time) {
	classifyAlerts(rep, now, true)
	issues := []client.HealthIssue{}
	critical, warning := false, false
	add := func(sev, code, msg string) {
		if sev == "critical" {
			critical = true
		} else {
			warning = true
		}
		issues = append(issues, client.HealthIssue{Severity: sev, Code: code, Message: msg})
	}
	if rep.PendingDeliveries > 0 {
		add("critical", "pending_deliveries",
			fmt.Sprintf("%d pending delivery record(s); oldest revision %s", rep.PendingDeliveries, oldestUndeliveredLabel(rep.OldestUndeliveredRevision)))
	}
	if rep.InterruptedTransactions > 0 {
		add("critical", "interrupted_transactions",
			fmt.Sprintf("%d interrupted transaction(s): %s", rep.InterruptedTransactions, strings.Join(rep.InterruptedTransactionIDs, ", ")))
	}
	if rep.OrphanedCommits > 0 {
		add("critical", "orphaned_commits",
			fmt.Sprintf("%d orphaned finished commit(s) surfaced in the recovery report", rep.OrphanedCommits))
	}
	if rep.StaleOpenCommits > 0 {
		add("critical", "stale_open_commits",
			fmt.Sprintf("%d open commit(s) older than %s", rep.StaleOpenCommits, staleOpenCommitAge))
	}
	if rep.AbandonedCommits > 0 {
		add("warning", "abandoned_commits",
			fmt.Sprintf("%d abandoned managed output commit(s) retained non-destructively; inspect with sandman check/doctor/gc", rep.AbandonedCommits))
	}
	for _, issue := range dispositionHealthIssues(rep.ProducerDispositions) {
		add(issue.Severity, issue.Code, issue.Message)
	}
	if status := workerLeaseStatus(rep); status == client.AlertStatusCritical {
		add("critical", "unavailable_workers",
			fmt.Sprintf("%d registered worker(s) missed their heartbeat", rep.UnavailableWorkers))
	} else if status == client.AlertStatusWarning {
		add("warning", "unavailable_workers",
			fmt.Sprintf("%d registered worker(s) missed their heartbeat", rep.UnavailableWorkers))
	}
	if status := failedChainStatus(rep); status == client.AlertStatusCritical {
		add("critical", "failed_chain",
			fmt.Sprintf("%d failed/crashed pipeline(s): %s",
				rep.Pipelines.Failed+rep.Pipelines.Crashed, alertNameList(rep.Pipelines.Failing)))
	} else if status == client.AlertStatusWarning {
		add("warning", "failed_chain",
			fmt.Sprintf("%d failed/crashed pipeline(s): %s",
				rep.Pipelines.Failed+rep.Pipelines.Crashed, alertNameList(rep.Pipelines.Failing)))
	}
	if rep.Pipelines.QualityFailed > 0 || rep.Pipelines.Quarantined > 0 {
		msg := fmt.Sprintf("%d pipeline(s) with failed quality gates, %d quarantined", rep.Pipelines.QualityFailed, rep.Pipelines.Quarantined)
		if len(rep.Pipelines.QualityFailing) > 0 {
			msg += ": " + alertNameList(rep.Pipelines.QualityFailing)
		}
		add("warning", "quality_failures", msg)
	}
	if status := queueAlertStatus(rep.Queue); status == client.AlertStatusCritical || status == client.AlertStatusWarning {
		sev := "warning"
		if status == client.AlertStatusCritical {
			sev = "critical"
		}
		age := int64(0)
		if rep.Queue.OldestAgeSeconds != nil {
			age = *rep.Queue.OldestAgeSeconds
		}
		add(sev, "queue_age",
			fmt.Sprintf("%d queued job(s); oldest waiting %s", rep.Queue.Queued, formattedDuration(age)))
	}
	if rep.FailedMetadataWrites > 0 {
		add("critical", "metadata_write_failures",
			fmt.Sprintf("%d failed metadata write(s)", rep.FailedMetadataWrites))
	}
	if status := backupAlertStatus(rep); status == client.AlertStatusCritical || status == client.AlertStatusWarning {
		sev := "warning"
		if status == client.AlertStatusCritical {
			sev = "critical"
		}
		add(sev, "stale_backup",
			fmt.Sprintf("last successful backup is %s old", time.Duration(*rep.LastSuccessfulBackupAgeSeconds)*time.Second))
	}
	if rep.ReclaimableStorage.Known && rep.ReclaimableStorage.Bytes > reclaimableWarningBytes {
		add("warning", "reclaimable_storage",
			fmt.Sprintf("%d reclaimable object bytes across %d object(s)", rep.ReclaimableStorage.Bytes, rep.ReclaimableStorage.Objects))
	}
	if status := storagePressureStatus(rep); status == client.AlertStatusCritical || status == client.AlertStatusWarning {
		sev := "warning"
		if status == client.AlertStatusCritical {
			sev = "critical"
		}
		add(sev, "storage_pressure",
			fmt.Sprintf("state filesystem is %.1f%% used", rep.Storage.UsedPercent))
	}
	if status := inodePressureStatus(rep); status == client.AlertStatusCritical || status == client.AlertStatusWarning {
		sev := "warning"
		if status == client.AlertStatusCritical {
			sev = "critical"
		}
		add(sev, "inode_pressure",
			fmt.Sprintf("state filesystem inodes are %.1f%% used", rep.Storage.UsedInodePercent))
	}
	rep.Issues = issues
	switch {
	case critical:
		rep.Status = client.HealthStatusCritical
	case warning:
		rep.Status = client.HealthStatusDegraded
	default:
		rep.Status = client.HealthStatusHealthy
	}
}

func oldestUndeliveredLabel(rev *client.UndeliveredRevision) string {
	if rev == nil {
		return "none"
	}
	if rev.Kind == "trigger" {
		return fmt.Sprintf("trigger delivery %s (commit %s, %s ago)", rev.DeliveryID, rev.CommitID, time.Duration(rev.AgeSeconds)*time.Second)
	}
	return fmt.Sprintf("%s@%s:%s (%s ago)", rev.Repo, rev.Branch, rev.CommitID, time.Duration(rev.AgeSeconds)*time.Second)
}
