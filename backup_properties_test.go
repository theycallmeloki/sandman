package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/backup"
	"sandman/internal/promotion"
	"sandman/internal/publication"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

// ---- shared property/fault test helpers ----

func propDaemon(t *testing.T, state, name string) *daemon {
	t.Helper()
	d := &daemon{
		state:   state,
		name:    name,
		store:   store.New(state),
		runner:  &processRunner{},
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	return d
}

// propDrainCleanup waits for live publications/jobs before the test's temp
// directory is removed. Tests that intentionally leave an unresolved
// delivery or journal for backup/fault inspection must not register it.
func propDrainCleanup(t *testing.T, d *daemon) {
	t.Helper()
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
}

func propStartRestoredDaemon(t *testing.T, dir, name string) *daemon {
	t.Helper()
	d := propDaemon(t, dir, name)
	if err := d.ensureDerivedRepo("spec"); err != nil {
		t.Fatalf("restored startup spec repo: %v", err)
	}
	d.markStaleJobsFailed()
	d.runStartupRecovery()
	propDrainCleanup(t, d)
	return d
}

func propCommitErr(st *store.Store, repo, branch string, files map[string]string, provenance []string) (client.Commit, error) {
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		return client.Commit{}, err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := st.OverwriteFile(cm.ID, p, []byte(files[p])); err != nil {
			return client.Commit{}, err
		}
	}
	if len(provenance) > 0 {
		return st.FinishCommitWithProvenance(cm.ID, "", false, provenance)
	}
	return st.FinishCommit(cm.ID, "", false)
}

func propCommit(t *testing.T, st *store.Store, repo, branch string, files map[string]string, provenance []string) client.Commit {
	t.Helper()
	cm, err := propCommitErr(st, repo, branch, files, provenance)
	if err != nil {
		t.Fatalf("commit %s@%s: %v", repo, branch, err)
	}
	return cm
}

func propSavePipeline(t *testing.T, d *daemon, name, repo, branch string) {
	t.Helper()
	rec := &pipelineRec{
		Pipeline: client.Pipeline{
			Name:      name,
			Transform: &client.Transform{Image: "alpine"},
			Input:     &client.Input{Name: "in", Repo: repo, Branch: branch, Glob: "/*"},
			Requires:  &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State:   stateRunning,
		Version: 1,
	}
	if err := d.savePipeline(rec); err != nil {
		t.Fatalf("save pipeline %s: %v", name, err)
	}
}

func propSaveTerminalJob(t *testing.T, d *daemon, id, pipeline string, inputs []string, output string) {
	t.Helper()
	rec := &jobRec{
		ID:           id,
		Pipeline:     pipeline,
		State:        stateSuccess,
		InputCommits: append([]string(nil), inputs...),
		OutputCommit: output,
		Started:      now(),
		Finished:     now(),
	}
	if err := d.saveJob(rec); err != nil {
		t.Fatalf("save job %s: %v", id, err)
	}
}

func propBackupRaw(t *testing.T, d *daemon) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := d.writeBackupArchive(&buf); err != nil {
		t.Fatalf("write backup archive: %v", err)
	}
	return buf.Bytes()
}

func propBackupVerified(t *testing.T, d *daemon) []byte {
	t.Helper()
	body := propBackupRaw(t, d)
	if _, err := backup.Verify(bytes.NewReader(body)); err != nil {
		t.Fatalf("verify backup archive: %v", err)
	}
	return body
}

func propRestoreArchive(t *testing.T, archive []byte) string {
	t.Helper()
	archivePath := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
		t.Fatalf("write archive: %v", err)
	}
	target := t.TempDir()
	res, err := backup.RunDrill(backup.DrillOptions{ArchivePath: archivePath, TargetDir: target})
	if err != nil {
		t.Fatalf("restore drill: %v", err)
	}
	if res.Status != "success" || !res.SemanticChecked || !res.StateInventoryOK || res.RestoredFiles != res.FileCount {
		t.Fatalf("restore drill result = %+v", res)
	}
	return target
}

func propWriteTarGz(t *testing.T, files map[string][]byte, manifestBytes []byte) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		if name == backupManifestName {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if manifestBytes == nil {
		manifestBytes = files[backupManifestName]
	}
	if err := tw.WriteHeader(&tar.Header{Name: backupManifestName, Mode: 0o644, Size: int64(len(manifestBytes)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatalf("tar manifest header: %v", err)
	}
	if _, err := tw.Write(manifestBytes); err != nil {
		t.Fatalf("tar manifest write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return raw.Bytes()
}

func propRebuildArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var manifest backupManifest
	if err := json.Unmarshal(files[backupManifestName], &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if name == backupManifestName {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]backupEntry, 0, len(names))
	for _, name := range names {
		sum := sha256.Sum256(files[name])
		entries = append(entries, backupEntry{
			Path:   name,
			Size:   int64(len(files[name])),
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	manifest.Entries = entries
	mb, err := json.MarshalIndent(&manifest, "", "  ")
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	return propWriteTarGz(t, files, mb)
}

func propLockedSaveBackfill(d *daemon, rec *client.BackfillRecord) error {
	backfillStateMu.Lock()
	defer backfillStateMu.Unlock()
	return d.saveBackfill(rec)
}

func propWaitBackfillTerminal(t *testing.T, d *daemon, id string, pred func(*client.BackfillRecord) bool) *client.BackfillRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last *client.BackfillRecord
	for time.Now().Before(deadline) {
		rec, err := d.inspectBackfill(id)
		if err == nil {
			cp := rec
			last = &cp
			if pred == nil && (rec.State == client.BackfillStateSucceeded || rec.State == client.BackfillStateFailed || rec.State == client.BackfillStateCancelled) {
				return last
			}
			if pred != nil && pred(&cp) {
				return last
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("backfill %s did not reach expected terminal state: %+v", id, last)
	return nil
}

func propWaitBackfillCoordinatorIdle(t *testing.T, d *daemon, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		backfillStateMu.Lock()
		running := backfillRunningIDs[backfillCoordKey(d, id)]
		backfillStateMu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("backfill coordinator %s did not settle", id)
}

// propRetainedWorld is the baseline state shared by the concurrent property
// test: retained commit/output/job, a terminal delivery, a completed
// backfill, a promotion, and a subscribed pipeline.
type propRetainedWorld struct {
	d           *daemon
	st          *store.Store
	state       string
	srcBase     client.Commit
	outCommit   client.Commit
	promoBase   client.Commit
	promoNext   client.Commit
	retainedJob string
	deliveryKey string
	backfillID  string
	promoDeliv  string
	promoID     string
}

func propSeedRetainedWorld(t *testing.T, state, name string) propRetainedWorld {
	t.Helper()
	d := propDaemon(t, state, name)
	propDrainCleanup(t, d)
	st := d.store
	for _, repo := range []string{"prop-src", "prop-out", "prop-promo"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	srcBase := propCommit(t, st, "prop-src", "master", map[string]string{"retained.txt": "retained-v1"}, nil)
	outCommit := propCommit(t, st, "prop-out", "master", map[string]string{"out.txt": "retained-output"}, []string{srcBase.ID})
	promoBase := propCommit(t, st, "prop-promo", "master", map[string]string{"promo-base.txt": "base"}, nil)
	if _, err := st.RetargetBranch("prop-promo", "production", promoBase.ID); err != nil {
		t.Fatalf("retarget promo production: %v", err)
	}
	promoNext := propCommit(t, st, "prop-promo", "production", map[string]string{"promo-next.txt": "next"}, nil)
	propSavePipeline(t, d, "prop-down", "prop-src", "master")
	propSavePipeline(t, d, "prop-prod-down", "prop-promo", "production")

	retainedJob := newJobID("prop")
	propSaveTerminalJob(t, d, retainedJob, "prop-out", []string{srcBase.ID}, outCommit.ID)

	deliveryKey := publicationKey("prop-src", "master", srcBase.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: deliveryKey, CommitID: srcBase.ID, Repo: "prop-src", Branch: "master",
		Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
		Subscribers: map[string]publication.SubscriberOutcome{
			"prop-down": {State: subscriberDelivered, JobID: retainedJob},
		},
	}); err != nil {
		t.Fatalf("save retained delivery: %v", err)
	}
	promoDeliv := publicationKey("prop-promo", "production", promoNext.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: promoDeliv, CommitID: promoNext.ID, Repo: "prop-promo", Branch: "production",
		Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
	}); err != nil {
		t.Fatalf("save promo delivery: %v", err)
	}
	promoID := promotion.PromotionID("prop-retained-promo")
	if err := d.savePromotionRecord(propCompletedPromotionForRepo(promoID, "prop-promo", promoBase.ID, promoNext.ID, promoDeliv)); err != nil {
		t.Fatalf("save retained promotion: %v", err)
	}
	backfillID := "prop-bf-retained"
	if err := d.saveBackfill(&client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: backfillID,
		State: client.BackfillStateSucceeded, Repo: "prop-src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "prop-bf-dest", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "prop-down", Revision: srcBase.ID, Branch: "master",
			DestinationBranch: "prop-bf-dest", State: client.BackfillItemSuccess,
			JobID: retainedJob, OutputCommit: outCommit.ID,
			Provenance: []string{srcBase.ID, outCommit.ID}, Finished: now(),
		}},
		Warnings: []string{},
	}); err != nil {
		t.Fatalf("save retained backfill: %v", err)
	}
	if err := st.PutTag("prop-tag", []byte("retained-tag")); err != nil {
		t.Fatalf("put tag: %v", err)
	}
	return propRetainedWorld{
		d: d, st: st, state: state,
		srcBase: srcBase, outCommit: outCommit, promoBase: promoBase, promoNext: promoNext,
		retainedJob: retainedJob, deliveryKey: deliveryKey, backfillID: backfillID,
		promoDeliv: promoDeliv, promoID: promoID,
	}
}

func propCompletedPromotion(id, base, next, deliveryKey string) *client.PromotionRecord {
	return &client.PromotionRecord{
		SchemaVersion: promotion.SchemaVersion,
		ID:            id,
		Action:        promotion.ActionPromote,
		Status:        promotion.StatusCompleted,
		Source: client.PromotionRevision{
			Ref: "cap-promo@production", Repo: "cap-promo", Branch: "production",
			Commit: next, Parent: base, OriginBranch: "production", Finished: true,
		},
		Destination: client.PromotionRecordDestination{
			Ref: "cap-promo@production", Repo: "cap-promo", Branch: "production",
			PriorHead: base, ResultingHead: next,
		},
		ExpectedDestinationHead: base,
		ResultRevision:          next,
		Provenance: client.PromotionProvenance{
			SourceCommit:       next,
			RecordedProvenance: []string{base, next},
		},
		Result: client.PromotionRecordResult{
			Applied: true, BranchMoved: true, FromHead: base, ToHead: next,
			DownstreamTriggered: true, DeliveryKey: deliveryKey,
		},
		Delivery:  client.PromotionDelivery{Key: deliveryKey, Action: "create", Notify: true},
		CreatedAt: now(), AppliedAt: now(), CompletedAt: now(),
	}
}

func propCompletedPromotionForRepo(id, repo, base, next, deliveryKey string) *client.PromotionRecord {
	rec := propCompletedPromotion(id, base, next, deliveryKey)
	rec.Source.Ref = repo + "@production"
	rec.Source.Repo = repo
	rec.Destination.Ref = repo + "@production"
	rec.Destination.Repo = repo
	return rec
}

type propPathLog struct {
	mu       sync.Mutex
	paths    []string
	prefixes []string
	jobIDs   map[string]bool
}

func (l *propPathLog) add(paths ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.paths = append(l.paths, paths...)
}

func (l *propPathLog) addPrefix(prefix string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prefixes = append(l.prefixes, prefix)
}

func (l *propPathLog) addJob(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.jobIDs == nil {
		l.jobIDs = map[string]bool{}
	}
	l.jobIDs[id] = true
}

func (l *propPathLog) snapshot() ([]string, []string, []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	jobs := make([]string, 0, len(l.jobIDs))
	for id := range l.jobIDs {
		jobs = append(jobs, id)
	}
	sort.Strings(jobs)
	return append([]string(nil), l.paths...), append([]string(nil), l.prefixes...), jobs
}

// TestBackupConcurrentWritesRestoreProperty runs randomized concurrent
// writers (commits, jobs, journal records, deliveries, promotions, pipelines,
// and backfill generations) while repeatedly capturing and verifying backups.
// Every capture must be semantically consistent; the final archive must
// retain every completed write and restore into a clean directory with the
// retained outputs, jobs, delivery ledger, and backfill intact and no
// duplicate reconciliation work.
func TestBackupConcurrentWritesRestoreProperty(t *testing.T) {
	seeds := []uint64{1, 2}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			state := t.TempDir()
			world := propSeedRetainedWorld(t, state, "prop-concurrent")
			d, st := world.d, world.st
			const writers = 2
			log := &propPathLog{}
			kinds := []string{"publish", "job", "journal", "delivery", "promotion", "pipeline", "backfill"}

			errCh := make(chan error, writers)
			var wg sync.WaitGroup
			for w := range writers {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					rng := rand.New(rand.NewPCG(seed, uint64(w+1)))
					backfillID := fmt.Sprintf("prop-bf-%d-%d", seed, w)
					seq := 0
					for round := range 2 {
						for _, idx := range rng.Perm(len(kinds)) {
							seq++
							kind := kinds[idx]
							if err := func() error {
								switch kind {
								case "publish":
									branch := fmt.Sprintf("topic-%d", w)
									fin, err := d.publishCommit(&commitPublication{
										Repo: "prop-src", Branch: branch, Notify: false,
										Write: func(id string) error {
											return st.OverwriteFile(id, fmt.Sprintf("w%d-%d.txt", w, seq), []byte(fmt.Sprintf("p%d-%d", w, seq)))
										},
									})
									if err != nil {
										return err
									}
									key := publicationKey("prop-src", branch, fin.ID)
									log.add(
										"repos/prop-src/commits/"+fin.ID+".json",
										"repos/prop-src/refs/"+branch,
										"deliveries/"+key+".json",
									)
								case "job":
									branch := fmt.Sprintf("writer-out-%d", w)
									cm, err := propCommitErr(st, "prop-out", branch, map[string]string{
										fmt.Sprintf("w%d-%d.txt", w, seq): fmt.Sprintf("o%d-%d", w, seq),
									}, nil)
									if err != nil {
										return err
									}
									jobID := newJobID("prop")
									if err := d.saveJob(&jobRec{
										ID: jobID, Pipeline: "prop-out", State: stateSuccess,
										InputCommits: []string{world.srcBase.ID}, OutputCommit: cm.ID,
										Started: now(), Finished: now(),
									}); err != nil {
										return err
									}
									key := publicationKey("prop-out", branch, cm.ID)
									if err := d.saveCommitDelivery(commitDelivery{
										Key: key, CommitID: cm.ID, Repo: "prop-out", Branch: branch,
										Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
									}); err != nil {
										return err
									}
									log.add("repos/prop-out/commits/"+cm.ID+".json", "repos/prop-out/refs/"+branch,
										"jobs/"+jobID+"/job.json", "deliveries/"+key+".json")
									log.addJob(jobID)
								case "journal":
									id := newJobID("prop")
									if err := d.saveOperationJournal(&operationRecord{
										ID: id, Kind: opKindPublication, State: opStateOpen,
										Steps: []string{opStepOpened}, CommitID: world.srcBase.ID,
										Repo: "prop-src", Branch: "master", Notify: true, CreatedAt: now(),
									}); err != nil {
										return err
									}
									log.add("journal/publication-" + id + ".json")
								case "delivery":
									branch := fmt.Sprintf("writer-delivery-%d", w)
									cm, err := propCommitErr(st, "prop-src", branch, map[string]string{
										fmt.Sprintf("d%d-%d.txt", w, seq): fmt.Sprintf("d%d-%d", w, seq),
									}, nil)
									if err != nil {
										return err
									}
									key := publicationKey("prop-src", branch, cm.ID)
									if err := d.saveCommitDelivery(commitDelivery{
										Key: key, CommitID: cm.ID, Repo: "prop-src", Branch: branch,
										Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
									}); err != nil {
										return err
									}
									log.add("repos/prop-src/commits/"+cm.ID+".json", "repos/prop-src/refs/"+branch,
										"deliveries/"+key+".json")
								case "promotion":
									id := promotion.PromotionID(fmt.Sprintf("prop-%d-%d-%d-%d", seed, w, round, seq))
									if err := d.savePromotionRecord(propCompletedPromotionForRepo(
										id, "prop-promo", world.promoBase.ID, world.promoNext.ID, world.promoDeliv,
									)); err != nil {
										return err
									}
									log.add("promotions/" + id + ".json")
								case "pipeline":
									name := fmt.Sprintf("prop-pipe-%d-%d-%d-%d", seed, w, round, seq)
									if err := d.savePipeline(&pipelineRec{
										Pipeline: client.Pipeline{
											Name: name, Transform: &client.Transform{Image: "alpine"},
											Input: &client.Input{Name: "in", Repo: "prop-src", Branch: "master", Glob: "/*"},
										},
										State: stateRunning, Version: 1,
									}); err != nil {
										return err
									}
									log.add("pipelines/" + name + ".json")
								case "backfill":
									rec := &client.BackfillRecord{
										SchemaVersion: client.BackfillSchemaVersion, ID: backfillID,
										State: client.BackfillStateSucceeded, Repo: "prop-src", Branches: []string{"master"},
										MaxConcurrency: 1, DestinationBranch: "prop-bf-dest", FailurePolicy: "continue",
										CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
										Items: []client.BackfillItem{{
											Pipeline: "prop-down", Revision: world.srcBase.ID, Branch: "master",
											DestinationBranch: "prop-bf-dest", State: client.BackfillItemSuccess,
											JobID: world.retainedJob, OutputCommit: world.outCommit.ID,
											Provenance: []string{world.srcBase.ID, world.outCommit.ID}, Finished: now(),
										}},
										Warnings: []string{fmt.Sprintf("round-%d-seq-%d", round, seq)},
									}
									if err := propLockedSaveBackfill(d, rec); err != nil {
										return err
									}
									log.add("backfills/" + backfillID + ".json")
									log.addPrefix("backfills/" + backfillID + "/gen-")
								}
								return nil
							}(); err != nil {
								errCh <- fmt.Errorf("writer %d %s: %w", w, kind, err)
								return
							}
							time.Sleep(150 * time.Microsecond)
						}
					}
				}(w)
			}

			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			archives := 0
			var firstMid []byte
			for {
				select {
				case <-done:
					goto finalize
				default:
				}
				body := propBackupRaw(t, d)
				if _, err := backup.Verify(bytes.NewReader(body)); err != nil {
					t.Fatalf("seed %d: concurrent archive verify: %v", seed, err)
				}
				if archives == 0 {
					firstMid = append([]byte(nil), body...)
				}
				archives++
				time.Sleep(200 * time.Microsecond)
			}
		finalize:
			close(errCh)
			for err := range errCh {
				if err != nil {
					t.Fatalf("seed %d writer error: %v", seed, err)
				}
			}
			finalArchive := propBackupRaw(t, d)
			if _, err := backup.Verify(bytes.NewReader(finalArchive)); err != nil {
				t.Fatalf("seed %d: final archive verify: %v", seed, err)
			}
			if archives == 0 {
				t.Fatal("no concurrent (mid-write) archive was captured")
			}
			if firstMid != nil {
				if _, err := backup.Verify(bytes.NewReader(firstMid)); err != nil {
					t.Fatalf("seed %d: mid-write archive verify: %v", seed, err)
				}
				propRestoreArchive(t, firstMid)
			}

			files := backupFilesForTest(t, finalArchive)
			paths, prefixes, jobIDs := log.snapshot()
			for _, p := range paths {
				if _, ok := files[p]; !ok {
					t.Errorf("seed %d final backup missing completed write %q", seed, p)
				}
			}
			for _, prefix := range prefixes {
				found := false
				for name := range files {
					if strings.HasPrefix(name, prefix) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("seed %d final backup missing files under %q", seed, prefix)
				}
			}

			restoreDir := propRestoreArchive(t, finalArchive)
			restored := propStartRestoredDaemon(t, restoreDir, "prop-restored")
			if got, err := restored.store.GetFile(world.srcBase.ID, "retained.txt"); err != nil || string(got) != "retained-v1" {
				t.Fatalf("restored retained file = %q (err %v), want retained-v1", got, err)
			}
			if got, err := restored.store.GetFile(world.outCommit.ID, "out.txt"); err != nil || string(got) != "retained-output" {
				t.Fatalf("restored output file = %q (err %v), want retained-output", got, err)
			}
			if rec, err := restored.loadJobRec(world.retainedJob); err != nil || rec.State != stateSuccess {
				t.Fatalf("restored retained job = %+v (err %v)", rec, err)
			}
			if rec, ok := restored.loadCommitDelivery(world.deliveryKey); !ok || rec.State != deliveryDelivered {
				t.Fatalf("restored retained delivery = %+v (found %t)", rec, ok)
			}
			if bf, err := restored.inspectBackfill(world.backfillID); err != nil || bf.State != client.BackfillStateSucceeded {
				t.Fatalf("restored retained backfill = %+v (err %v)", bf, err)
			}
			expectedJobs := len(jobIDs) + 1 // writer jobs + retained job
			jobs := restored.mustListJobs()
			if len(jobs) != expectedJobs {
				t.Fatalf("restored job count = %d, want %d (jobs=%v)", len(jobs), expectedJobs, jobs)
			}
			gotJobs := map[string]bool{}
			for _, j := range jobs {
				gotJobs[j.ID] = true
			}
			if !gotJobs[world.retainedJob] {
				t.Fatalf("restored jobs missing retained job %s", world.retainedJob)
			}
			for _, id := range jobIDs {
				if !gotJobs[id] {
					t.Errorf("restored jobs missing writer job %s", id)
				}
			}
			// Repeated startup reconciliation is idempotent: no duplicate jobs
			// are created from completed backfills or terminal deliveries.
			restored.runStartupRecovery()
			if jobs2 := restored.mustListJobs(); len(jobs2) != expectedJobs {
				t.Fatalf("second startup recovery changed job count: %d -> %d", expectedJobs, len(jobs2))
			}

			// Injecting a dangling reference into the captured archive must be
			// detected by the verifier (the property test detects corruption).
			mutated := cloneBackupFilesForTest(files)
			delete(mutated, "repos/prop-out/commits/"+world.outCommit.ID+".json")
			err := verifyBackupArchive(bytes.NewReader(propRebuildArchive(t, mutated)))
			if err == nil {
				t.Fatal("seeded mutation: verifier accepted archive with missing output commit")
			}
			var semErr *backup.SemanticError
			found := false
			if errors.As(err, &semErr) {
				for _, issue := range semErr.Issues {
					if issue.Code == "missing_output_commit" {
						found = true
						break
					}
				}
			}
			if !found {
				t.Fatalf("seeded mutation verify error = %v, want missing_output_commit", err)
			}
		})
	}
}

// ---- capture boundary fault injection (repo/job/journal/delivery/backfill/promotion) ----

type propCaptureWorld struct {
	d          *daemon
	st         *store.Store
	state      string
	srcBase    client.Commit
	outCommit  client.Commit
	promoBase  client.Commit
	promoNext  client.Commit
	specCommit client.Commit
	jobID      string
	delivery   string
	journalID  string
	backfillID string
	promoID    string
}

func propSeedCaptureWorld(t *testing.T, state, name string) propCaptureWorld {
	t.Helper()
	d := propDaemon(t, state, name)
	st := d.store
	for _, repo := range []string{"spec", "cap-src", "cap-out", "cap-promo"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	specCommit := propCommit(t, st, "spec", "master", map[string]string{"config.json": `{"name":"cap"}`}, nil)
	srcBase := propCommit(t, st, "cap-src", "master", map[string]string{"in.txt": "in"}, nil)
	outCommit := propCommit(t, st, "cap-out", "master", map[string]string{"out.txt": "out"}, []string{srcBase.ID})
	promoBase := propCommit(t, st, "cap-promo", "master", map[string]string{"base.txt": "base"}, nil)
	if _, err := st.RetargetBranch("cap-promo", "production", promoBase.ID); err != nil {
		t.Fatalf("retarget promo: %v", err)
	}
	promoNext := propCommit(t, st, "cap-promo", "production", map[string]string{"next.txt": "next"}, nil)

	pipeline := &pipelineRec{
		Pipeline: client.Pipeline{
			Name: "cap-pipe", Transform: &client.Transform{Image: "alpine"},
			Input:    &client.Input{Name: "in", Repo: "cap-src", Branch: "master", Glob: "/*"},
			Requires: &client.ContextRequires{Pack: "absent-pack@master", Subject: "subject"},
		},
		State: stateRunning, Version: 1, SpecCommit: specCommit.ID,
	}
	if err := d.savePipeline(pipeline); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}

	jobID := newJobID("prop")
	propSaveTerminalJob(t, d, jobID, "cap-out", []string{srcBase.ID}, outCommit.ID)

	deliveryKey := publicationKey("cap-src", "master", srcBase.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: deliveryKey, CommitID: srcBase.ID, Repo: "cap-src", Branch: "master",
		Notify: true, State: deliveryDelivering, CreatedAt: now(),
		Subscribers: map[string]publication.SubscriberOutcome{
			"cap-pipe": {State: subscriberPending, JobID: jobID},
		},
	}); err != nil {
		t.Fatalf("save delivery: %v", err)
	}

	journalID := newJobID("prop")
	if err := d.saveOperationJournal(&operationRecord{
		ID: journalID, Kind: opKindPublication, State: opStateOpen,
		Steps: []string{opStepOpened}, CommitID: srcBase.ID,
		Repo: "cap-src", Branch: "master", Notify: true, CreatedAt: now(),
	}); err != nil {
		t.Fatalf("save journal: %v", err)
	}

	backfillID := "cap-backfill"
	if err := d.saveBackfill(&client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: backfillID,
		State: client.BackfillStateRunning, Repo: "cap-src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "cap-bf-dest", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "cap-pipe", Revision: srcBase.ID, Branch: "master",
				DestinationBranch: "cap-bf-dest", State: client.BackfillItemSuccess,
				JobID: jobID, OutputCommit: outCommit.ID,
				Provenance: []string{srcBase.ID, outCommit.ID}, Finished: now(),
			},
			{
				Pipeline: "cap-pipe", Revision: srcBase.ID, Branch: "master",
				DestinationBranch: "cap-bf-dest", State: client.BackfillItemPending,
				Provenance: []string{srcBase.ID},
			},
		},
		Warnings: []string{},
	}); err != nil {
		t.Fatalf("save backfill: %v", err)
	}

	promoID := promotion.PromotionID("cap-promo-key")
	if err := d.savePromotionRecord(propCompletedPromotionForRepo(
		promoID, "cap-promo", promoBase.ID, promoNext.ID, deliveryKey,
	)); err != nil {
		t.Fatalf("save promotion: %v", err)
	}

	if err := st.PutTag("cap-tag", []byte("tagged")); err != nil {
		t.Fatalf("put tag: %v", err)
	}
	// Ensure every included root has at least one captured file so the
	// manifest/checksum fault matrix exercises all of them.
	for _, root := range backup.StateRoots() {
		switch root {
		case stateinventory.RootRepos:
			marker := filepath.Join(state, root, ".objects", "cap-capture-marker.txt")
			if err := os.MkdirAll(filepath.Dir(marker), 0o755); err == nil {
				_ = os.WriteFile(marker, []byte("marker-"+root), 0o644)
			}
		case stateinventory.RootTags:
			continue
		default:
			marker := filepath.Join(state, root, "cap-capture-marker.txt")
			if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
				t.Fatalf("mkdir root %s: %v", root, err)
			}
			if err := os.WriteFile(marker, []byte("marker-"+root), 0o644); err != nil {
				t.Fatalf("write marker %s: %v", root, err)
			}
		}
	}
	return propCaptureWorld{
		d: d, st: st, state: state,
		srcBase: srcBase, outCommit: outCommit, promoBase: promoBase, promoNext: promoNext,
		specCommit: specCommit, jobID: jobID, delivery: deliveryKey,
		journalID: journalID, backfillID: backfillID, promoID: promoID,
	}
}

func TestBackupCaptureBarrierConcurrentWritesStayConsistent(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, w propCaptureWorld) (included, excluded string)
	}{
		{
			name: "repo",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				cm, err := propCommitErr(w.st, "cap-src", "master", map[string]string{"barrier.txt": "barrier"}, nil)
				if err != nil {
					t.Fatalf("barrier repo write: %v", err)
				}
				return "repos/cap-src/commits/" + cm.ID + ".json", ""
			},
		},
		{
			name: "job",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				jobID := newJobID("prop")
				propSaveTerminalJob(t, w.d, jobID, "cap-out", []string{w.srcBase.ID}, w.outCommit.ID)
				return "", "jobs/" + jobID + "/job.json"
			},
		},
		{
			name: "journal",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				id := newJobID("prop")
				if err := w.d.saveOperationJournal(&operationRecord{
					ID: id, Kind: opKindPublication, State: opStateOpen,
					Steps: []string{opStepOpened}, CommitID: w.srcBase.ID,
					Repo: "cap-src", Branch: "master", Notify: true, CreatedAt: now(),
				}); err != nil {
					t.Fatalf("barrier journal write: %v", err)
				}
				return "", "journal/publication-" + id + ".json"
			},
		},
		{
			name: "delivery",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				cm, err := propCommitErr(w.st, "cap-src", "barrier-delivery", map[string]string{"d.txt": "d"}, nil)
				if err != nil {
					t.Fatalf("barrier delivery commit: %v", err)
				}
				key := publicationKey("cap-src", "barrier-delivery", cm.ID)
				if err := w.d.saveCommitDelivery(commitDelivery{
					Key: key, CommitID: cm.ID, Repo: "cap-src", Branch: "barrier-delivery",
					Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
				}); err != nil {
					t.Fatalf("barrier delivery write: %v", err)
				}
				return "repos/cap-src/commits/" + cm.ID + ".json", "deliveries/" + key + ".json"
			},
		},
		{
			name: "backfill",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				id := "cap-bf-barrier"
				rec := &client.BackfillRecord{
					SchemaVersion: client.BackfillSchemaVersion, ID: id,
					State: client.BackfillStateSucceeded, Repo: "cap-src", Branches: []string{"master"},
					MaxConcurrency: 1, DestinationBranch: "cap-bf-dest", FailurePolicy: "continue",
					CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
					Items: []client.BackfillItem{{
						Pipeline: "cap-pipe", Revision: w.srcBase.ID, Branch: "master",
						DestinationBranch: "cap-bf-dest", State: client.BackfillItemSuccess,
						JobID: w.jobID, OutputCommit: w.outCommit.ID,
						Provenance: []string{w.srcBase.ID, w.outCommit.ID}, Finished: now(),
					}},
					Warnings: []string{},
				}
				if err := propLockedSaveBackfill(w.d, rec); err != nil {
					t.Fatalf("barrier backfill write: %v", err)
				}
				return "", "backfills/" + id + ".json"
			},
		},
		{
			name: "promotion",
			run: func(t *testing.T, w propCaptureWorld) (string, string) {
				id := promotion.PromotionID("cap-promo-barrier")
				if err := w.d.savePromotionRecord(propCompletedPromotionForRepo(
					id, "cap-promo", w.promoBase.ID, w.promoNext.ID, w.delivery,
				)); err != nil {
					t.Fatalf("barrier promotion write: %v", err)
				}
				return "", "promotions/" + id + ".json"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			w := propSeedCaptureWorld(t, state, "cap-"+tc.name)
			var included, excluded string
			invoked := false
			w.d.setBackupCaptureHooks(backupCaptureHooks{beforeStore: func() {
				invoked = true
				included, excluded = tc.run(t, w)
			}})
			t.Cleanup(func() { w.d.setBackupCaptureHooks(backupCaptureHooks{}) })
			archive := propBackupRaw(t, w.d)
			if !invoked {
				t.Fatal("beforeStore capture barrier hook was not invoked")
			}
			if _, err := backup.Verify(bytes.NewReader(archive)); err != nil {
				t.Fatalf("archive after %s capture-boundary write failed verify: %v", tc.name, err)
			}
			files := backupFilesForTest(t, archive)
			if included != "" {
				if _, ok := files[included]; !ok {
					t.Fatalf("expected post-barrier repo write %q in archive", included)
				}
			}
			if excluded != "" {
				if _, ok := files[excluded]; ok {
					t.Fatalf("post-metadata-barrier %s record %q leaked into archive", tc.name, excluded)
				}
			}
		})
	}
}

func TestBackupSemanticConsistencyCaptureReferenceSkewFaultsAreRefused(t *testing.T) {
	state := t.TempDir()
	w := propSeedCaptureWorld(t, state, "cap-skew")
	baseline := propBackupVerified(t, w.d)
	baseFiles := backupFilesForTest(t, baseline)

	mutateFiles := func(fn func(map[string][]byte)) []byte {
		files := cloneBackupFilesForTest(baseFiles)
		fn(files)
		return propRebuildArchive(t, files)
	}
	expectRefused := func(t *testing.T, name, code string, archive []byte) {
		t.Helper()
		_, err := backup.Verify(bytes.NewReader(archive))
		if err == nil {
			t.Fatalf("%s: verifier accepted inconsistent capture", name)
		}
		if code != "" {
			var semErr *backup.SemanticError
			if !errors.As(err, &semErr) {
				t.Fatalf("%s: verify error = %v, want semantic issue %q", name, err, code)
			}
			found := false
			for _, issue := range semErr.Issues {
				if issue.Code == code {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("%s: semantic issues = %+v, want %q", name, semErr.Issues, code)
			}
		}
	}

	t.Run("repo missing output commit", func(t *testing.T) {
		expectRefused(t, "repo", "missing_output_commit", mutateFiles(func(f map[string][]byte) {
			delete(f, "repos/cap-out/commits/"+w.outCommit.ID+".json")
		}))
	})
	t.Run("job missing delivery subscriber", func(t *testing.T) {
		expectRefused(t, "job", "missing_delivery_job", mutateFiles(func(f map[string][]byte) {
			delete(f, "jobs/"+w.jobID+"/job.json")
		}))
	})
	t.Run("job dangling output commit", func(t *testing.T) {
		expectRefused(t, "job-output", "missing_output_commit", mutateFiles(func(f map[string][]byte) {
			path := "jobs/" + w.jobID + "/job.json"
			var job map[string]any
			if err := json.Unmarshal(f[path], &job); err != nil {
				t.Fatal(err)
			}
			job["outputCommit"] = "ffffffffffffffff"
			b, err := json.Marshal(job)
			if err != nil {
				t.Fatal(err)
			}
			f[path] = b
		}))
	})
	t.Run("pipeline missing spec commit", func(t *testing.T) {
		expectRefused(t, "pipeline", "missing_spec_commit", mutateFiles(func(f map[string][]byte) {
			var rec map[string]any
			if err := json.Unmarshal(f["pipelines/cap-pipe.json"], &rec); err != nil {
				t.Fatal(err)
			}
			rec["specCommit"] = "ffffffffffffffff"
			b, _ := json.Marshal(rec)
			f["pipelines/cap-pipe.json"] = b
		}))
	})
	t.Run("journal missing commit", func(t *testing.T) {
		expectRefused(t, "journal", "missing_journal_commit", mutateFiles(func(f map[string][]byte) {
			path := "journal/publication-" + w.journalID + ".json"
			var rec map[string]any
			if err := json.Unmarshal(f[path], &rec); err != nil {
				t.Fatal(err)
			}
			rec["commitId"] = "ffffffffffffffff"
			b, _ := json.Marshal(rec)
			f[path] = b
		}))
	})
	t.Run("delivery missing commit", func(t *testing.T) {
		expectRefused(t, "delivery", "missing_delivery_commit", mutateFiles(func(f map[string][]byte) {
			path := "deliveries/" + w.delivery + ".json"
			var rec map[string]any
			if err := json.Unmarshal(f[path], &rec); err != nil {
				t.Fatal(err)
			}
			rec["commitId"] = "ffffffffffffffff"
			b, _ := json.Marshal(rec)
			f[path] = b
		}))
	})
	t.Run("backfill missing plan chunk", func(t *testing.T) {
		expectRefused(t, "backfill-plan", "missing_backfill_plan", mutateFiles(func(f map[string][]byte) {
			for name := range f {
				if strings.HasPrefix(name, "backfills/"+w.backfillID+"/") && strings.Contains(name, "/plan/chunk-") {
					delete(f, name)
				}
			}
		}))
	})
	t.Run("backfill progress missing output commit", func(t *testing.T) {
		expectRefused(t, "backfill-output", "missing_backfill_output_commit", mutateFiles(func(f map[string][]byte) {
			prefix := "backfills/" + w.backfillID + "/"
			for name := range f {
				if strings.HasPrefix(name, prefix) && strings.Contains(name, "/progress/") {
					var pc map[string]any
					if err := json.Unmarshal(f[name], &pc); err != nil {
						t.Fatal(err)
					}
					entries, _ := pc["entries"].([]any)
					for _, e := range entries {
						em, _ := e.(map[string]any)
						if em != nil {
							em["outputCommit"] = "ffffffffffffffff"
						}
					}
					b, _ := json.Marshal(pc)
					f[name] = b
				}
			}
		}))
	})
	t.Run("backfill progress missing job", func(t *testing.T) {
		expectRefused(t, "backfill-job", "missing_backfill_job", mutateFiles(func(f map[string][]byte) {
			prefix := "backfills/" + w.backfillID + "/"
			for name := range f {
				if strings.HasPrefix(name, prefix) && strings.Contains(name, "/progress/") {
					var pc map[string]any
					if err := json.Unmarshal(f[name], &pc); err != nil {
						t.Fatal(err)
					}
					entries, _ := pc["entries"].([]any)
					for _, e := range entries {
						em, _ := e.(map[string]any)
						if em != nil {
							em["jobId"] = "node-0123456789ab"
						}
					}
					b, _ := json.Marshal(pc)
					f[name] = b
				}
			}
		}))
	})
	t.Run("promotion missing commit", func(t *testing.T) {
		expectRefused(t, "promotion-commit", "missing_promotion_commit", mutateFiles(func(f map[string][]byte) {
			path := "promotions/" + w.promoID + ".json"
			var rec map[string]any
			if err := json.Unmarshal(f[path], &rec); err != nil {
				t.Fatal(err)
			}
			rec["resultRevision"] = "ffffffffffffffff"
			b, _ := json.Marshal(rec)
			f[path] = b
		}))
	})
	t.Run("promotion missing delivery record", func(t *testing.T) {
		expectRefused(t, "promotion-delivery", "missing_promotion_delivery", mutateFiles(func(f map[string][]byte) {
			delete(f, "deliveries/"+w.delivery+".json")
		}))
	})
	t.Run("truncated repo commit record", func(t *testing.T) {
		expectRefused(t, "repo-truncated", "invalid_commit_record", mutateFiles(func(f map[string][]byte) {
			path := "repos/cap-out/commits/" + w.outCommit.ID + ".json"
			f[path] = f[path][:len(f[path])/2]
		}))
	})
	t.Run("truncated pipeline record", func(t *testing.T) {
		expectRefused(t, "pipeline-truncated", "invalid_pipeline_record", mutateFiles(func(f map[string][]byte) {
			f["pipelines/cap-pipe.json"] = []byte("{truncated")
		}))
	})
	t.Run("truncated delivery record", func(t *testing.T) {
		expectRefused(t, "delivery-truncated", "invalid_delivery_record", mutateFiles(func(f map[string][]byte) {
			f["deliveries/"+w.delivery+".json"] = []byte("{truncated")
		}))
	})
	t.Run("truncated journal record", func(t *testing.T) {
		expectRefused(t, "journal-truncated", "invalid_journal_record", mutateFiles(func(f map[string][]byte) {
			f["journal/publication-"+w.journalID+".json"] = []byte("{truncated")
		}))
	})
	t.Run("truncated backfill manifest", func(t *testing.T) {
		expectRefused(t, "backfill-truncated", "invalid_backfill_record", mutateFiles(func(f map[string][]byte) {
			f["backfills/"+w.backfillID+".json"] = []byte("{truncated")
		}))
	})
	t.Run("truncated promotion record", func(t *testing.T) {
		expectRefused(t, "promotion-truncated", "invalid_promotion_record", mutateFiles(func(f map[string][]byte) {
			f["promotions/"+w.promoID+".json"] = []byte("{truncated")
		}))
	})
	t.Run("transaction missing rollback backup", func(t *testing.T) {
		expectRefused(t, "transaction", "missing_transaction_backup", mutateFiles(func(f map[string][]byte) {
			f["transactions/tx-cap/journal.json"] = []byte(`{"repos":[{"name":"cap"}],"ops":[{"kind":"create","name":"cap","prevRecord":"op-0-record.json"}]}`)
		}))
	})
	t.Run("torn job record refused by drill", func(t *testing.T) {
		archive := mutateFiles(func(f map[string][]byte) {
			f["jobs/torn-job/job.json"] = []byte("{truncated")
		})
		path := filepath.Join(t.TempDir(), "torn-job.tar.gz")
		if err := os.WriteFile(path, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := backup.RunDrill(backup.DrillOptions{ArchivePath: path})
		if err == nil || res.ErrorCode != "record_check_failed" {
			t.Fatalf("torn job archive drill = %+v (err %v), want record_check_failed", res, err)
		}
		found := false
		for _, p := range res.InvalidRecords {
			if p == "jobs/torn-job/job.json" {
				found = true
			}
		}
		if !found {
			t.Fatalf("invalid records = %v, want jobs/torn-job/job.json", res.InvalidRecords)
		}
	})
}

func TestBackupCaptureAllRootsDetectMissingOrCorruptEntries(t *testing.T) {
	state := t.TempDir()
	w := propSeedCaptureWorld(t, state, "cap-roots")
	archive := propBackupVerified(t, w.d)
	files := backupFilesForTest(t, archive)
	manifestBytes := append([]byte(nil), files[backupManifestName]...)
	for _, root := range backup.StateRoots() {
		var path string
		for name := range files {
			if name != backupManifestName && strings.HasPrefix(name, root+"/") {
				if path == "" || name < path {
					path = name
				}
			}
		}
		if path == "" {
			t.Errorf("root %s produced no captured file", root)
			continue
		}
		t.Run("missing-"+root, func(t *testing.T) {
			mutated := cloneBackupFilesForTest(files)
			delete(mutated, path)
			raw := propWriteTarGz(t, mutated, manifestBytes)
			err := verifyBackupArchive(bytes.NewReader(raw))
			if err == nil || !strings.Contains(err.Error(), "missing entry") || !strings.Contains(err.Error(), path) {
				t.Fatalf("dropped %s verify error = %v, want missing entry %q", path, err, path)
			}
		})
		t.Run("corrupt-"+root, func(t *testing.T) {
			mutated := cloneBackupFilesForTest(files)
			data := append([]byte(nil), mutated[path]...)
			if len(data) == 0 {
				data = []byte("x")
			} else {
				data[len(data)-1] ^= 0x01
			}
			mutated[path] = data
			raw := propWriteTarGz(t, mutated, manifestBytes)
			err := verifyBackupArchive(bytes.NewReader(raw))
			if err == nil || !strings.Contains(err.Error(), "corrupt entry") || !strings.Contains(err.Error(), path) {
				t.Fatalf("corrupted %s verify error = %v, want corrupt entry %q", path, err, path)
			}
		})
	}
}

// TestBackupBackfillCaptureLockAndStagingHygiene pins the backfill capture
// fix: the capture must wait for the backfill mutation lock, skip hidden
// staging generations, and capture complete generations/progress while a
// writer rewrites records concurrently.
func TestBackupBackfillCaptureLockAndStagingHygiene(t *testing.T) {
	state := t.TempDir()
	w := propSeedCaptureWorld(t, state, "cap-backfill-lock")
	// A stale hidden staging generation must never enter the archive.
	stagingDir := filepath.Join(state, "backfills", ".cap-backfill.staging-000099", "plan")
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "meta.json"), []byte(`{"staging":true}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Hold the writer lock, start a backup, and prove the capture blocks on
	// the backfills root until the in-flight mutation finishes.
	backfillStateMu.Lock()
	locked := true
	defer func() {
		if locked {
			backfillStateMu.Unlock()
		}
	}()
	reached := make(chan struct{})
	var once sync.Once
	w.d.setBackupCaptureHooks(backupCaptureHooks{beforeRoot: func(root string) {
		if root == stateinventory.RootBackfills {
			once.Do(func() { close(reached) })
		}
	}})
	t.Cleanup(func() { w.d.setBackupCaptureHooks(backupCaptureHooks{}) })
	type backupOut struct {
		body []byte
		err  error
	}
	doneCh := make(chan backupOut, 1)
	go func() {
		var buf bytes.Buffer
		err := w.d.writeBackupArchive(&buf)
		doneCh <- backupOut{body: buf.Bytes(), err: err}
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("backup did not reach the backfills capture root")
	}
	select {
	case out := <-doneCh:
		t.Fatalf("backup finished while backfillStateMu was held (err=%v)", out.err)
	case <-time.After(50 * time.Millisecond):
	}
	// Simulate the in-flight writer completing its atomic generation swap
	// before releasing the lock.
	updated := &client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: w.backfillID,
		State: client.BackfillStateSucceeded, Repo: "cap-src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "cap-bf-dest", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
		Items: []client.BackfillItem{{
			Pipeline: "cap-pipe", Revision: w.srcBase.ID, Branch: "master",
			DestinationBranch: "cap-bf-dest", State: client.BackfillItemSuccess,
			JobID: w.jobID, OutputCommit: w.outCommit.ID,
			Provenance: []string{w.srcBase.ID, w.outCommit.ID}, Finished: now(),
		}},
		Warnings: []string{"after-lock"},
	}
	if err := w.d.saveBackfill(updated); err != nil {
		t.Fatalf("in-lock backfill save: %v", err)
	}
	backfillStateMu.Unlock()
	locked = false
	out := <-doneCh
	if out.err != nil {
		t.Fatalf("backup after lock release: %v", out.err)
	}
	if _, err := backup.Verify(bytes.NewReader(out.body)); err != nil {
		t.Fatalf("backup after lock release verify: %v", err)
	}
	files := backupFilesForTest(t, out.body)
	for name := range files {
		if strings.Contains(name, ".staging-") {
			t.Errorf("backup captured hidden staging path %q", name)
		}
	}
	if _, ok := files["backfills/"+w.backfillID+".json"]; !ok {
		t.Fatal("backup missing backfill manifest after lock release")
	}
}

func TestBackupArchiveWalkToleratesVanishedEntries(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "c.txt"), []byte("c"), 0o644); err != nil {
		t.Fatal(err)
	}
	st := store.New(t.TempDir())
	var raw bytes.Buffer
	gz := gzip.NewWriter(&raw)
	tw := tar.NewWriter(gz)
	removed := false
	err := st.TarDirFilteredWithHashes(tw, root, "snap", nil, func(path string, _ int64, _ string) error {
		if path == "snap/a.txt" && !removed {
			removed = true
			// filepath.Walk already listed the root: remove a sibling file
			// and a subdirectory before it visits them, mimicking a
			// concurrent rename/retention removal.
			if err := os.Remove(filepath.Join(root, "b.txt")); err != nil {
				return err
			}
			return os.RemoveAll(filepath.Join(root, "sub"))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("capture with vanished entries: %v", err)
	}
	if !removed {
		t.Fatal("record callback did not remove sibling entries")
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	files := backupFilesForTest(t, raw.Bytes())
	if _, ok := files["snap/a.txt"]; !ok {
		t.Fatal("archive is missing a.txt")
	}
	if _, ok := files["snap/b.txt"]; ok {
		t.Fatal("archive contains b.txt removed before capture")
	}
	if _, ok := files["snap/sub/c.txt"]; ok {
		t.Fatal("archive contains file under a directory removed before capture")
	}
}

func TestBackupConcurrentBackfillRewriteStaysConsistent(t *testing.T) {
	state := t.TempDir()
	w := propSeedCaptureWorld(t, state, "cap-backfill-stress")
	stop := make(chan struct{})
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			rec := &client.BackfillRecord{
				SchemaVersion: client.BackfillSchemaVersion, ID: w.backfillID,
				State: client.BackfillStateSucceeded, Repo: "cap-src", Branches: []string{"master"},
				MaxConcurrency: 1, DestinationBranch: "cap-bf-dest", FailurePolicy: "continue",
				CreatedAt: now(), StartedAt: now(), FinishedAt: now(),
				Items: []client.BackfillItem{{
					Pipeline: "cap-pipe", Revision: w.srcBase.ID, Branch: "master",
					DestinationBranch: "cap-bf-dest", State: client.BackfillItemSuccess,
					JobID: w.jobID, OutputCommit: w.outCommit.ID,
					Provenance: []string{w.srcBase.ID, w.outCommit.ID}, Finished: now(),
				}},
				Warnings: []string{fmt.Sprintf("rewrite-%d", n)},
			}
			if err := propLockedSaveBackfill(w.d, rec); err != nil {
				errCh <- fmt.Errorf("rewrite %d: %w", n, err)
				return
			}
		}
	}()
	for i := range 25 {
		body := propBackupRaw(t, w.d)
		if _, err := backup.Verify(bytes.NewReader(body)); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("backup %d during backfill rewrites: %v", i, err)
		}
		time.Sleep(time.Millisecond)
	}
	close(stop)
	wg.Wait()
	select {
	case err := <-errCh:
		t.Fatalf("backfill writer: %v", err)
	default:
	}
}

// TestBackupReverseReferenceOrderPreventsJobDeliverySkew is the deterministic
// cross-root skew regression: a job and its active delivery are written at
// the deliveries capture boundary. Reverse-reference capture puts deliveries
// before jobs, so both land consistently (or the delivery stays absent); the
// old jobs-before-deliveries order captured the delivery without its job.
func TestBackupReverseReferenceOrderPreventsJobDeliverySkew(t *testing.T) {
	state := t.TempDir()
	d := propDaemon(t, state, "cap-skew-order")
	st := d.store
	for _, repo := range []string{"skew-src", "skew-out"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatal(err)
		}
	}
	base := propCommit(t, st, "skew-src", "master", map[string]string{"in.txt": "in"}, nil)
	out := propCommit(t, st, "skew-out", "master", map[string]string{"out.txt": "out"}, nil)
	var newJobIDValue string
	var deliveryKeyValue string
	var hookErr error
	done := false
	d.setBackupCaptureHooks(backupCaptureHooks{beforeRoot: func(root string) {
		if root != stateinventory.RootDeliveries || done {
			return
		}
		done = true
		newJobIDValue = newJobID("prop")
		hookErr = d.saveJob(&jobRec{
			ID: newJobIDValue, Pipeline: "skew-out", State: stateSuccess,
			InputCommits: []string{base.ID}, OutputCommit: out.ID,
			Started: now(), Finished: now(),
		})
		if hookErr != nil {
			return
		}
		deliveryKeyValue = publicationKey("skew-src", "master", base.ID)
		hookErr = d.saveCommitDelivery(commitDelivery{
			Key: deliveryKeyValue, CommitID: base.ID, Repo: "skew-src", Branch: "master",
			Notify: true, State: deliveryDelivering, CreatedAt: now(),
			Subscribers: map[string]publication.SubscriberOutcome{
				"skew-down": {State: subscriberPending, JobID: newJobIDValue},
			},
		})
	}})
	t.Cleanup(func() { d.setBackupCaptureHooks(backupCaptureHooks{}) })
	archive := propBackupVerified(t, d)
	if !done || hookErr != nil {
		t.Fatalf("capture skew hook done=%t err=%v", done, hookErr)
	}
	files := backupFilesForTest(t, archive)
	if _, ok := files["jobs/"+newJobIDValue+"/job.json"]; !ok {
		t.Fatalf("archive delivery references job %s but job record is absent", newJobIDValue)
	}
	if _, ok := files["deliveries/"+deliveryKeyValue+".json"]; !ok {
		t.Fatalf("archive missing delivery %s written before its capture root", deliveryKeyValue)
	}
	// Mutating the archive by removing that job must be refused: the
	// cross-root reference was verified inside the capture.
	mutated := cloneBackupFilesForTest(files)
	delete(mutated, "jobs/"+newJobIDValue+"/job.json")
	if err := verifyBackupArchive(bytes.NewReader(propRebuildArchive(t, mutated))); err == nil ||
		!strings.Contains(err.Error(), "missing_delivery_job") {
		t.Fatalf("missing job verify error = %v, want missing_delivery_job", err)
	}
}

// ---- restored daemon startup/reconciliation/serving/replay ----

func TestBackupRestoreDaemonStartupReconcileServeReplay(t *testing.T) {
	state := t.TempDir()
	d := propDaemon(t, state, "serve-origin")
	st := d.store
	for _, repo := range []string{"serve-src", "serve-out"} {
		if err := st.CreateRepo(repo); err != nil {
			t.Fatalf("create repo %s: %v", repo, err)
		}
	}
	base := propCommit(t, st, "serve-src", "master", map[string]string{
		"docs/hello.txt":    "hello-from-backup",
		"docs/retained.txt": "retained-v1",
	}, nil)
	if _, err := st.RetargetBranch("serve-src", "production", base.ID); err != nil {
		t.Fatalf("create production branch: %v", err)
	}
	if _, err := st.RetargetBranch("serve-src", "delivery-branch", base.ID); err != nil {
		t.Fatalf("create delivery branch: %v", err)
	}
	out := propCommit(t, st, "serve-out", "master", map[string]string{"result.txt": "retained-output"}, []string{base.ID})
	next := propCommit(t, st, "serve-src", "production", map[string]string{"promo.txt": "promoted"}, nil)
	src2 := propCommit(t, st, "serve-src", "master", map[string]string{"docs/second.txt": "second"}, nil)
	if _, err := st.RetargetBranch("serve-src", "bf-done", base.ID); err != nil {
		t.Fatalf("create bf-done branch: %v", err)
	}
	bfDone := propCommit(t, st, "serve-src", "bf-done", map[string]string{"bf.txt": "done"}, nil)

	propSavePipeline(t, d, "serve-down", "serve-src", "master")
	propSavePipeline(t, d, "serve-late-down", "serve-src", "delivery-branch")
	propSavePipeline(t, d, "serve-prod-down", "serve-src", "production")
	propSavePipeline(t, d, "serve-bf", "serve-src", "master")

	retainedJob := newJobID("prop")
	propSaveTerminalJob(t, d, retainedJob, "serve-out", []string{base.ID}, out.ID)

	keyBase := publicationKey("serve-src", "master", base.ID)
	if err := d.saveCommitDelivery(commitDelivery{
		Key: keyBase, CommitID: base.ID, Repo: "serve-src", Branch: "master",
		Notify: true, State: deliveryDelivered, CreatedAt: now(), FinishedAt: now(),
		Subscribers: map[string]publication.SubscriberOutcome{
			"serve-down": {State: subscriberDelivered, JobID: retainedJob},
		},
	}); err != nil {
		t.Fatalf("save retained delivery: %v", err)
	}

	// A finished revision left pending by a publication crash after the head
	// moved: startup must deliver it exactly once and clear the journal.
	lateCM, err := func() (client.Commit, error) {
		d.runtime().publicationFault = func(step string, cm client.Commit) error {
			if step == publicationAfterHead {
				return errCrashInjected
			}
			return nil
		}
		defer func() { d.runtime().publicationFault = nil }()
		return d.publishCommit(&commitPublication{
			Repo: "serve-src", Branch: "delivery-branch", Notify: true,
			Write: func(id string) error {
				return st.OverwriteFile(id, "late.txt", []byte("late"))
			},
		})
	}()
	if err == nil || lateCM.ID == "" {
		t.Fatalf("late publication = %+v, err=%v; want finished revision at crash boundary", lateCM, err)
	}
	keyLate := publicationKey("serve-src", "delivery-branch", lateCM.ID)
	if rec, ok := d.loadCommitDelivery(keyLate); !ok || rec.State != deliveryPending {
		t.Fatalf("late delivery before backup = %+v (found %t), want pending", rec, ok)
	}

	bfDoneJob := newJobID("prop")
	propSaveTerminalJob(t, d, bfDoneJob, "serve-bf", []string{base.ID}, bfDone.ID)
	backfillID := "serve-bf-restore"
	if err := d.saveBackfill(&client.BackfillRecord{
		SchemaVersion: client.BackfillSchemaVersion, ID: backfillID,
		State: client.BackfillStateRunning, Repo: "serve-src", Branches: []string{"master"},
		MaxConcurrency: 1, DestinationBranch: "serve-bf-dest", FailurePolicy: "continue",
		CreatedAt: now(), StartedAt: now(),
		Items: []client.BackfillItem{
			{
				Pipeline: "serve-bf", Revision: base.ID, Branch: "master",
				DestinationBranch: "serve-bf-dest", State: client.BackfillItemSuccess,
				JobID: bfDoneJob, OutputCommit: bfDone.ID,
				Provenance: []string{base.ID, bfDone.ID}, Finished: now(),
			},
			{
				Pipeline: "serve-bf", Revision: src2.ID, Branch: "master",
				DestinationBranch: "serve-bf-dest", State: client.BackfillItemPending,
				Provenance: []string{src2.ID},
			},
		},
		Warnings: []string{},
	}); err != nil {
		t.Fatalf("save running backfill: %v", err)
	}

	promoID := promotion.PromotionID("serve-open-promo")
	if err := d.savePromotionRecord(&client.PromotionRecord{
		SchemaVersion: promotion.SchemaVersion,
		ID:            promoID,
		Action:        promotion.ActionPromote,
		Status:        promotion.StatusOpen,
		Source: client.PromotionRevision{
			Ref: "serve-src@production", Repo: "serve-src", Branch: "production",
			Commit: next.ID, Parent: base.ID, OriginBranch: "production", Finished: true,
		},
		Destination: client.PromotionRecordDestination{
			Ref: "serve-src@production", Repo: "serve-src", Branch: "production",
			PriorHead: base.ID, ResultingHead: base.ID,
		},
		ExpectedDestinationHead: base.ID,
		ResultRevision:          next.ID,
		Result:                  client.PromotionRecordResult{FromHead: base.ID, ToHead: base.ID},
		CreatedAt:               now(),
	}); err != nil {
		t.Fatalf("save open promotion: %v", err)
	}

	archive := propBackupVerified(t, d)
	restoreDir := propRestoreArchive(t, archive)
	restored := propStartRestoredDaemon(t, restoreDir, "serve-restored")

	// Retained outputs must be served byte-for-byte through the restored API.
	handler := restored.apiHandler()
	for _, tc := range []struct {
		commit client.Commit
		path   string
		want   string
	}{
		{base, "docs/hello.txt", "hello-from-backup"},
		{out, "result.txt", "retained-output"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/commits/"+tc.commit.ID+"/files/"+tc.path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != tc.want {
			t.Fatalf("restored GET %s@%s/%s = %d %q, want 200 %q", tc.commit.Repo, tc.commit.ID, tc.path, rec.Code, rec.Body.String(), tc.want)
		}
	}
	if rec, err := restored.loadJobRec(retainedJob); err != nil || rec.State != stateSuccess || rec.OutputCommit != out.ID {
		t.Fatalf("restored retained job = %+v (err %v)", rec, err)
	}
	if rec, ok := restored.loadCommitDelivery(keyBase); !ok || rec.State != deliveryDelivered {
		t.Fatalf("restored retained delivery = %+v (found %t)", rec, ok)
	}

	// The interrupted publication journal is replayed once: one job for
	// serve-late-down, delivery delivered, journal removed, head retained.
	lateRec, ok := restored.loadCommitDelivery(keyLate)
	if !ok || lateRec.State != deliveryDelivered {
		t.Fatalf("restored late delivery = %+v (found %t), want delivered", lateRec, ok)
	}
	lateJobs := propJobsByPipeline(restored, "serve-late-down")
	if len(lateJobs) != 1 || lateJobs[0].Delivery != keyLate || !containsEntry(lateJobs[0].InputCommits, lateCM.ID) {
		t.Fatalf("restored late jobs = %+v, want exactly one for %s", lateJobs, lateCM.ID)
	}
	if _, err := os.Stat(restored.operationJournalPath(opKindPublication, lateCM.ID)); !os.IsNotExist(err) {
		t.Fatalf("restored publication journal survived reconciliation (err %v)", err)
	}
	if got := restored.store.HeadCommit("serve-src", "delivery-branch"); got != lateCM.ID {
		t.Fatalf("restored delivery-branch head = %q, want %q", got, lateCM.ID)
	}

	// The open promotion reconciles against the moved destination head,
	// creates exactly one delivery, and fires its downstream pipeline once.
	promo, ok, err := promotion.Load(restored.state, promoID)
	if err != nil || !ok {
		t.Fatalf("restored promotion = %+v ok=%t err=%v", promo, ok, err)
	}
	if promo.Status != promotion.StatusCompleted || !promo.Result.BranchMoved || promo.Result.DeliveryKey == "" {
		t.Fatalf("reconciled promotion = %+v, want completed with delivery", promo)
	}
	keyPromo := publicationKey("serve-src", "production", next.ID)
	if promo.Result.DeliveryKey != keyPromo {
		t.Fatalf("promotion delivery key = %q, want %q", promo.Result.DeliveryKey, keyPromo)
	}
	if rec, ok := restored.loadCommitDelivery(keyPromo); !ok || rec.State != deliveryDelivered {
		t.Fatalf("restored promotion delivery = %+v (found %t), want delivered", rec, ok)
	}
	promoJobs := propJobsByPipeline(restored, "serve-prod-down")
	if len(promoJobs) != 1 || promoJobs[0].Delivery != keyPromo || !containsEntry(promoJobs[0].InputCommits, next.ID) {
		t.Fatalf("restored promotion jobs = %+v, want exactly one for %s", promoJobs, next.ID)
	}

	// The running backfill resumes: the completed item keeps its job/output,
	// the pending item is dispatched once, and the record reaches a terminal
	// state without duplicating the completed item's work.
	finalBF := propWaitBackfillTerminal(t, restored, backfillID, nil)
	propWaitBackfillCoordinatorIdle(t, restored, backfillID)
	if finalBF.State != client.BackfillStateFailed {
		t.Fatalf("restored backfill state = %s, want failed after refused dispatch", finalBF.State)
	}
	if len(finalBF.Items) != 2 || finalBF.Items[0].State != client.BackfillItemSuccess ||
		finalBF.Items[0].JobID != bfDoneJob || finalBF.Items[0].OutputCommit != bfDone.ID {
		t.Fatalf("restored backfill completed item changed: %+v", finalBF.Items)
	}
	if finalBF.Items[1].State != client.BackfillItemFailure || finalBF.Items[1].JobID == "" ||
		finalBF.Items[1].JobID == bfDoneJob {
		t.Fatalf("restored backfill pending item = %+v", finalBF.Items[1])
	}
	bfJobs := propJobsByPipeline(restored, "serve-bf")
	if len(bfJobs) != 2 {
		t.Fatalf("restored serve-bf jobs = %d, want 2 (completed + one resumed): %+v", len(bfJobs), bfJobs)
	}

	// Repeated startup/reconciliation and explicit replay paths must not
	// duplicate delivery or backfill work.
	beforeJobs := restored.mustListJobs()
	restored.runStartupRecovery()
	restored.reconcileCommitDeliveries()
	restored.resumeBackfills()
	propWaitBackfillCoordinatorIdle(t, restored, backfillID)
	afterJobs := restored.mustListJobs()
	if len(afterJobs) != len(beforeJobs) {
		t.Fatalf("repeated reconciliation changed job count: %d -> %d", len(beforeJobs), len(afterJobs))
	}
	for _, delivery := range []string{keyBase, keyLate, keyPromo} {
		seen := map[string]bool{}
		for _, j := range restored.mustListJobs() {
			rec, err := restored.loadJobRec(j.ID)
			if err != nil || rec.Delivery != delivery {
				continue
			}
			if seen[rec.Pipeline] {
				t.Fatalf("delivery %s spawned pipeline %q more than once", delivery, rec.Pipeline)
			}
			seen[rec.Pipeline] = true
		}
	}
	if bf, err := restored.inspectBackfill(backfillID); err != nil || bf.Items[0].JobID != bfDoneJob || bf.Items[1].JobID != finalBF.Items[1].JobID {
		t.Fatalf("backfill after replay = %+v (err %v)", bf, err)
	}
}

func propJobsByPipeline(d *daemon, pipeline string) []*jobRec {
	var out []*jobRec
	for _, j := range d.mustListJobs() {
		if j.Pipeline != pipeline {
			continue
		}
		if rec, err := d.loadJobRec(j.ID); err == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
