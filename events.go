package main

// Durable structured event emission at domain lifecycle boundaries
// (ADR 0012). Events are emitted synchronously after the authoritative state
// write completes, carry deterministic IDs derived from the transition
// identity, and pass through metadata redaction before persistence. Event
// emission is an observation surface: an append failure is logged and never
// rolls back or blocks the domain transition.

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/events"
	"sandman/internal/events/notify"
	"sandman/internal/events/payload"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
)

func (d *daemon) eventLog() (*events.Log, error) {
	if d == nil || d.state == "" {
		return nil, nil
	}
	rt := d.runtime()
	rt.eventInitMu.Lock()
	defer rt.eventInitMu.Unlock()
	if rt.eventLog != nil {
		return rt.eventLog, nil
	}
	l, err := events.Open(filepath.Join(d.state, stateinventory.RootEvents))
	if err != nil {
		return nil, err
	}
	rt.eventLog = l
	return l, nil
}

// eventSecretValues collects configured secret values plus the daemon state
// path so free-text event fields can never carry credentials or host paths.
func (d *daemon) eventSecretValues() []string {
	if d == nil || d.state == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(d.state)
	dir := filepath.Join(d.state, stateinventory.RootSecrets)
	entries, err := os.ReadDir(dir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			rec, lerr := d.loadSecret(strings.TrimSuffix(e.Name(), ".json"))
			if lerr != nil || rec == nil {
				continue
			}
			for _, v := range rec.Data {
				add(v)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func (d *daemon) appendDurableEvent(em events.Emission) (events.Envelope, error) {
	l, err := d.eventLog()
	if err != nil || l == nil {
		return events.Envelope{}, err
	}
	if em.OccurredAt.IsZero() {
		em.OccurredAt = time.Now().UTC()
	}
	return l.Append(em, d.eventSecretValues())
}

func (d *daemon) emitEventBestEffort(em events.Emission) {
	if _, err := d.appendDurableEvent(em); err != nil {
		log.Printf("events: emit %s: %v", em.Type, err)
	}
}

// Check identity before copying large inputs or loading secrets on repeated
// saves. The journal also deduplicates concurrent appends.
func (d *daemon) shouldEmit(em events.Emission) bool {
	if d == nil || d.state == "" || em.Type == "" {
		return false
	}
	l, err := d.eventLog()
	if err != nil {
		log.Printf("events: emit %s: %v", em.Type, err)
		return false
	}
	return !l.HasID(events.ComputeID(em.Type, em.TypeVersion, em.Subject, em.IdempotencyKey))
}

func (d *daemon) emitTransition(em events.Emission) {
	if !d.shouldEmit(em) {
		return
	}
	d.emitEventBestEffort(em)
}

func (d *daemon) emitCommitFinishedEvent(cm client.Commit) {
	d.emitTransition(payload.CommitFinished(cm))
}

func (d *daemon) emitJobLifecycleEvent(rec *jobRec) {
	em := payload.JobTransition(rec)
	if !d.shouldEmit(em) {
		return
	}
	em.Data = payload.JobData(rec)
	d.emitEventBestEffort(em)
}

func (d *daemon) emitQualityEvaluatedEvent(pl pipelineRec, rec *jobRec, report quality.Report) {
	d.emitTransition(payload.QualityEvaluated(pl.Pipeline.Name, pl.Version, rec, report))
}

func (d *daemon) emitPromotionEvent(rec *client.PromotionRecord) {
	d.emitTransition(payload.Promotion(rec))
}

func (d *daemon) emitBackfillCreatedEvent(rec *client.BackfillRecord) {
	for _, em := range payload.BackfillCreated(rec) {
		d.emitTransition(em)
	}
}

func (d *daemon) emitBackfillManifestEvent(m *backfill.Manifest) {
	d.emitTransition(payload.BackfillManifest(m))
}

func (d *daemon) emitBackupEvent(run client.BackupScheduleRun) {
	d.emitTransition(payload.Backup(run))
}

func (d *daemon) emitWorkerRegisteredEvent(h execHost) {
	d.emitTransition(payload.WorkerRegistered(payload.Registration{
		Name: h.Name, Seen: h.Seen, Labels: h.Labels, GPUCount: len(h.Gpus),
		Version: h.Version, Protocol: h.Protocol, StreamInputs: h.StreamInputs,
		Capabilities: h.Capabilities, Compatible: h.Compatible, LegacyProtocol: h.LegacyProtocol,
	}))
}

func (d *daemon) emitWorkerDeregisteredEvent(name string, occurred time.Time) {
	d.emitTransition(payload.WorkerDeregistered(name, occurred))
}

func (d *daemon) emitWorkerDrainedEvent(state *workerDrainState, host client.WorkerDrainHostStatus, occurred time.Time) {
	if state == nil {
		return
	}
	// Use the persisted transition for identity and the live snapshot for load.
	host.Name, host.DrainedAt = state.Host, state.DrainedAt
	host.CancelPolicy, host.Reason = state.CancelPolicy, state.Reason
	host.Timeout, host.Deadline = state.Timeout, state.Deadline
	d.emitTransition(payload.WorkerDrained(host, occurred))
}

func (d *daemon) emitWorkerUndrainedEvent(name string, prev *workerDrainState, host client.WorkerDrainHostStatus, occurred time.Time) {
	var drainedAt string
	if prev != nil {
		drainedAt = prev.DrainedAt
	}
	d.emitTransition(payload.WorkerUndrained(name, drainedAt, host.Schedulable, occurred))
}

func (d *daemon) notificationManager() (*notify.Manager, error) {
	if d.state == "" {
		return nil, nil
	}
	rt := d.runtime()
	rt.notifyInitMu.Lock()
	defer rt.notifyInitMu.Unlock()
	if rt.notifyMgr != nil {
		return rt.notifyMgr, nil
	}
	m, err := notify.Open(filepath.Join(d.state, stateinventory.RootNotifications), notify.Options{Resolve: d.deliverySecret})
	if err != nil {
		return nil, err
	}
	rt.notifyMgr = m
	return m, nil
}

func (d *daemon) emitNotificationEvent(ev client.NotificationEvent) (int, error) {
	m, err := d.notificationManager()
	if err != nil {
		return 0, err
	}
	if m == nil {
		return 0, nil
	}
	return m.Enqueue(ev)
}

// emitJobTerminalNotification best-effort enqueues one event per terminal
// job state; duplicates are deduplicated by deterministic event ID.
func (d *daemon) emitJobTerminalNotification(rec *jobRec) {
	if rec == nil || !terminalJobState(rec.State) || d.state == "" {
		return
	}

	_, _ = d.emitNotificationEvent(payload.JobNotification(rec))
}

func (d *daemon) deliverySecret(ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", nil
	}
	rec, err := d.loadSecret(ref)
	if err != nil {
		return "", fmt.Errorf("secret %q is unavailable", ref)
	}
	for _, key := range []string{"token", "password", "secret", "value"} {
		if v, ok := rec.Data[key]; ok && v != "" {
			return v, nil
		}
	}
	keys := make([]string, 0, len(rec.Data))
	for k := range rec.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := rec.Data[k]; v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("secret %q has no usable value", ref)
}

func (d *daemon) dispatchNotificationDue(now time.Time) int {
	m, err := d.notificationManager()
	if err != nil || m == nil {
		return 0
	}
	return m.ProcessDue(now)
}

func (d *daemon) startNotificationDispatcher() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.notifyInitMu.Lock()
	if rt.notifyStarted {
		rt.notifyInitMu.Unlock()
		return
	}
	rt.notifyStarted = true
	rt.notifyInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for now := range ticker.C {
			d.dispatchNotificationDue(now)
		}
	})
}
