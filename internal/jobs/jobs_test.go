package jobs

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

type memRecord struct {
	id           string
	pipeline     string
	state        string
	reason       string
	finished     string
	outputCommit string
	statsCommit  string
	manual       bool
	inputCommits []string
}

func (m *memRecord) JobID() string            { return m.id }
func (m *memRecord) JobPipeline() string      { return m.pipeline }
func (m *memRecord) State() string            { return m.state }
func (m *memRecord) SetState(s string)        { m.state = s }
func (m *memRecord) Reason() string           { return m.reason }
func (m *memRecord) SetReason(s string)       { m.reason = s }
func (m *memRecord) Finished() string         { return m.finished }
func (m *memRecord) SetFinished(s string)     { m.finished = s }
func (m *memRecord) OutputCommit() string     { return m.outputCommit }
func (m *memRecord) SetOutputCommit(s string) { m.outputCommit = s }
func (m *memRecord) StatsCommit() string      { return m.statsCommit }
func (m *memRecord) SetStatsCommit(s string)  { m.statsCommit = s }
func (m *memRecord) Manual() bool             { return m.manual }
func (m *memRecord) InputCommits() []string   { return m.inputCommits }

type fakeStore struct {
	startCommit client.Commit
	startErr    error
	starts      []string
	added       []string
	addErr      error
	tombstoned  []string
	tombErr     error
}

func (f *fakeStore) StartCommit(repo, branch, description string) (client.Commit, error) {
	f.starts = append(f.starts, repo+"/"+branch)
	if f.startErr != nil {
		return client.Commit{}, f.startErr
	}
	if f.startCommit.ID == "" {
		return client.Commit{ID: "out-1", Repo: repo, Branch: branch}, nil
	}
	return f.startCommit, nil
}

func (f *fakeStore) AddFilesFromDir(commitID, dir string) error {
	f.added = append(f.added, commitID+":"+dir)
	return f.addErr
}

func (f *fakeStore) TombstoneRemoved(commitID, dir string) error {
	f.tombstoned = append(f.tombstoned, commitID+":"+dir)
	return f.tombErr
}

type fakePublisher struct {
	pub       Publication
	calls     int
	retErr    error
	notified  bool
	onPublish func()
}

func (p *fakePublisher) Publish(pub *Publication) (client.Commit, error) {
	p.calls++
	if pub.Prepare != nil {
		if err := pub.Prepare(pub.Open.ID); err != nil {
			return client.Commit{}, err
		}
	}
	p.pub = *pub
	if p.retErr != nil {
		if pub.AfterPublish != nil {
			pub.AfterPublish(pub.Open, p.retErr)
		}
		return client.Commit{}, p.retErr
	}
	if pub.AfterPublish != nil {
		pub.AfterPublish(pub.Open, nil)
	}
	p.notified = pub.Notify
	if p.onPublish != nil {
		p.onPublish()
	}
	return pub.Open, nil
}

type persistLog struct {
	stages []string
	err    error
}

func (p *persistLog) persist(stage string) error {
	p.stages = append(p.stages, stage)
	return p.err
}

func newTestSettlement(rec *memRecord, plog *persistLog, store *fakeStore, pub *fakePublisher, hooks SettlementHooks) (*Settlement, *Recorder) {
	recorder := &Recorder{Rec: rec, Now: func() string { return "now" }, Persist: plog.persist}
	completer := &Completer{Store: store, Publisher: pub, Logf: func(string, ...any) {}}
	return NewSettlement(rec, recorder, completer, "out-repo", "master", "/tmp/out", hooks), recorder
}

func TestRecorderTerminalStatesAndDuplicateSettlement(t *testing.T) {
	rec := &memRecord{id: "j1", pipeline: "p", state: "running", reason: "kept"}
	plog := &persistLog{}
	r := &Recorder{Rec: rec, Now: func() string { return "t1" }, Persist: plog.persist}

	if err := r.Fail("boom", "terminal failure"); err != nil {
		t.Fatalf("Fail: %v", err)
	}
	if rec.State() != StateFailure || rec.Reason() != "boom" || rec.Finished() != "t1" {
		t.Fatalf("failed record = %+v", rec)
	}
	if !reflect.DeepEqual(plog.stages, []string{"terminal failure"}) {
		t.Fatalf("persist stages = %v", plog.stages)
	}
	// Duplicate settlement must not overwrite or persist again.
	if err := r.Fail("different", "terminal failure"); !errors.Is(err, ErrAlreadyTerminal) {
		t.Fatalf("duplicate Fail err = %v, want ErrAlreadyTerminal", err)
	}
	if rec.Reason() != "boom" || len(plog.stages) != 1 {
		t.Fatalf("duplicate Fail mutated record/persist: %+v stages=%v", rec, plog.stages)
	}
	if err := r.Succeed("terminal success"); !errors.Is(err, ErrAlreadyTerminal) {
		t.Fatalf("Succeed after failure err = %v, want ErrAlreadyTerminal", err)
	}

	// Success preserves an existing reason (success does not invent one).
	rec2 := &memRecord{id: "j2", pipeline: "p", state: "running", reason: "prior"}
	plog2 := &persistLog{}
	r2 := &Recorder{Rec: rec2, Now: func() string { return "t2" }, Persist: plog2.persist}
	if err := r2.Succeed("terminal success"); err != nil {
		t.Fatalf("Succeed: %v", err)
	}
	if rec2.State() != StateSuccess || rec2.Reason() != "prior" || rec2.Finished() != "t2" {
		t.Fatalf("success record = %+v", rec2)
	}
	if err := r2.Succeed("terminal success"); !errors.Is(err, ErrAlreadyTerminal) {
		t.Fatalf("duplicate Succeed err = %v, want ErrAlreadyTerminal", err)
	}
	if len(plog2.stages) != 1 {
		t.Fatalf("duplicate Succeed persisted again: %v", plog2.stages)
	}

	rec3 := &memRecord{id: "j3", pipeline: "p", state: "running"}
	plog3 := &persistLog{}
	r3 := &Recorder{Rec: rec3, Now: func() string { return "t3" }, Persist: plog3.persist}
	if err := r3.Kill("cancelled"); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if rec3.State() != StateKilled || rec3.Reason() != ReasonCancelled || rec3.Finished() != "t3" {
		t.Fatalf("killed record = %+v", rec3)
	}
}

func TestSettlementSuccessOrderingAndHooks(t *testing.T) {
	rec := &memRecord{id: "job-ok", pipeline: "p", state: "running", manual: false, inputCommits: []string{"in1"}}
	plog := &persistLog{}
	store := &fakeStore{}
	pub := &fakePublisher{}
	var dedupStages []string
	var notified []string
	hooks := SettlementHooks{
		Provenance: func(inputs []string) []string { return append([]string{"prov"}, inputs...) },
		WriteStats: func() string { return "stats-1" },
		SaveDedup:  func(stage string) { dedupStages = append(dedupStages, stage) },
		InspectCommit: func(id string) (client.Commit, error) {
			return client.Commit{ID: id}, nil
		},
		NotifyCommit: func(cm client.Commit) { notified = append(notified, cm.ID) },
	}
	settle, _ := newTestSettlement(rec, plog, store, pub, hooks)
	settle.EnableStats = true
	// The terminal success recording runs after the revision is durable and
	// before downstream notification: capture the state the notify hook
	// observes.
	stateAtPublish := ""
	pub.onPublish = func() { stateAtPublish = rec.state }
	pubOpen := client.Commit{ID: "out-1", Repo: "out-repo", Branch: "master"}
	settle.SuccessOutput(pubOpen, false)
	if pub.calls != 1 {
		t.Fatalf("publish calls = %d, want 1", pub.calls)
	}
	if stateAtPublish != StateSuccess {
		t.Fatalf("state at downstream notification = %q, want success (recorded in AfterPublish)", stateAtPublish)
	}
	if !pub.pub.Linear || !pub.pub.LockRepo || !pub.pub.Notify || pub.pub.Empty {
		t.Fatalf("publication flags = %+v", pub.pub)
	}
	if !reflect.DeepEqual(pub.pub.Provenance, []string{"prov", "in1"}) {
		t.Fatalf("provenance = %v", pub.pub.Provenance)
	}
	if !reflect.DeepEqual(store.added, []string{"out-1:/tmp/out"}) || !reflect.DeepEqual(store.tombstoned, []string{"out-1:/tmp/out"}) {
		t.Fatalf("output upload/tombstone = %v / %v", store.added, store.tombstoned)
	}
	if rec.State() != StateSuccess || rec.Finished() != "now" || rec.StatsCommit() != "stats-1" {
		t.Fatalf("settled record = %+v", rec)
	}
	if !reflect.DeepEqual(plog.stages, []string{"terminal success"}) {
		t.Fatalf("persist stages = %v", plog.stages)
	}
	if !reflect.DeepEqual(dedupStages, []string{"success"}) {
		t.Fatalf("dedup stages = %v", dedupStages)
	}
	if len(notified) != 0 {
		t.Fatalf("stats notified before NotifyStats: %v", notified)
	}
	settle.NotifyStats()
	if !reflect.DeepEqual(notified, []string{"stats-1"}) {
		t.Fatalf("stats notification = %v", notified)
	}
	// Duplicate settlement is a no-op: no second publish or persistence.
	settle.SuccessOutput(pubOpen, false)
	if pub.calls != 1 || len(plog.stages) != 1 || len(dedupStages) != 1 {
		t.Fatalf("duplicate success settled again: publish=%d persist=%v dedup=%v", pub.calls, plog.stages, dedupStages)
	}
}

func TestSettlementFailureRecordsBeforePartialOutput(t *testing.T) {
	rec := &memRecord{id: "job-fail", pipeline: "p", state: "running"}
	plog := &persistLog{}
	store := &fakeStore{}
	pub := &fakePublisher{}
	var dedupStages []string
	var notified []string
	hooks := SettlementHooks{
		Provenance: func(inputs []string) []string { return inputs },
		WriteStats: func() string { return "stats-f" },
		SaveDedup:  func(stage string) { dedupStages = append(dedupStages, stage) },
		InspectCommit: func(id string) (client.Commit, error) {
			return client.Commit{ID: id}, nil
		},
		NotifyCommit: func(cm client.Commit) { notified = append(notified, cm.ID) },
	}
	settle, _ := newTestSettlement(rec, plog, store, pub, hooks)
	settle.EnableStats = true
	stateAtPublish := ""
	pub.onPublish = func() { stateAtPublish = rec.state }
	pubOpen := client.Commit{ID: "out-f"}
	merged := false
	settle.ExecutionFailure(pubOpen, false, "datum failed", func() bool {
		merged = true
		return true // partial output available
	})
	if !merged {
		t.Fatal("partial merge was not attempted for a failed non-killed job")
	}
	if stateAtPublish != StateFailure {
		t.Fatalf("state at publication = %q, want failure (durable before output)", stateAtPublish)
	}
	if rec.State() != StateFailure || rec.Reason() != "datum failed" || rec.Finished() != "now" {
		t.Fatalf("failed record = %+v", rec)
	}
	if pub.calls != 1 || pub.pub.Empty || !pub.pub.Notify || len(store.added) != 1 || store.added[0] != "out-f:/tmp/out" {
		t.Fatalf("failed publication = %+v (calls %d)", pub.pub, pub.calls)
	}
	if !reflect.DeepEqual(plog.stages, []string{"terminal failure"}) {
		t.Fatalf("persist stages = %v", plog.stages)
	}
	if rec.StatsCommit() != "stats-f" || !reflect.DeepEqual(dedupStages, []string{"failed job"}) {
		t.Fatalf("failed stats/dedup = %q / %v", rec.StatsCommit(), dedupStages)
	}
	if !reflect.DeepEqual(notified, []string{"stats-f"}) {
		t.Fatalf("failed stats notification = %v", notified)
	}
	// Duplicate failure settlement must not publish or notify again.
	settle.ExecutionFailure(pubOpen, false, "other", nil)
	if pub.calls != 1 || len(plog.stages) != 1 || len(dedupStages) != 1 || len(notified) != 1 {
		t.Fatalf("duplicate failure settled again: pub=%d persist=%v dedup=%v notify=%v",
			pub.calls, plog.stages, dedupStages, notified)
	}
}

func TestSettlementCancellationSuppressesWaveAndPartialOutput(t *testing.T) {
	rec := &memRecord{id: "job-cancel", pipeline: "p", state: "running"}
	plog := &persistLog{}
	store := &fakeStore{}
	pub := &fakePublisher{}
	settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{
		Provenance: func(inputs []string) []string { return inputs },
	})
	mergeCalled := false
	settle.ExecutionFailure(client.Commit{ID: "out-c"}, true, "ignored failure", func() bool {
		mergeCalled = true
		return true
	})
	if mergeCalled {
		t.Fatal("killed job merged partial output; killed output must stay all-or-nothing empty")
	}
	if rec.State() != StateKilled || rec.Reason() != ReasonCancelled || rec.Finished() != "now" {
		t.Fatalf("killed record = %+v", rec)
	}
	if pub.calls != 1 || !pub.pub.Empty || pub.pub.Notify {
		t.Fatalf("killed publication = %+v", pub.pub)
	}
	if len(store.added) != 0 {
		t.Fatalf("killed job uploaded output: %v", store.added)
	}
	// A duplicate killed settlement is a no-op.
	settle.ExecutionFailure(client.Commit{ID: "out-c"}, true, "again", nil)
	if pub.calls != 1 || len(plog.stages) != 1 {
		t.Fatalf("duplicate cancellation settled again: pub=%d persist=%v", pub.calls, plog.stages)
	}

	// Manual output suppresses downstream notification.
	recM := &memRecord{id: "job-manual", pipeline: "p", state: "running", manual: true}
	pubM := &fakePublisher{}
	storeM := &fakeStore{}
	settleM, _ := newTestSettlement(recM, &persistLog{}, storeM, pubM, SettlementHooks{})
	settleM.SuccessOutput(client.Commit{ID: "out-m"}, false)
	if pubM.calls != 1 || pubM.pub.Notify {
		t.Fatalf("manual publication = %+v", pubM.pub)
	}
}

func TestSettlementPropagatedFailureAndPersistenceError(t *testing.T) {
	rec := &memRecord{id: "job-prop", pipeline: "p", state: "running"}
	plog := &persistLog{}
	store := &fakeStore{startCommit: client.Commit{ID: "out-prop", Repo: "out-repo", Branch: "master"}}
	pub := &fakePublisher{}
	settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{
		Provenance: func(inputs []string) []string { return []string{"prov"} },
	})
	settle.PropagatedFailure("upstream job x failed", false)
	if rec.State() != StateFailure || rec.Reason() != "upstream job x failed" || rec.OutputCommit() != "out-prop" {
		t.Fatalf("propagated record = %+v", rec)
	}
	if !reflect.DeepEqual(plog.stages, []string{"propagated terminal failure", "propagated output commit"}) {
		t.Fatalf("propagated persist stages = %v", plog.stages)
	}
	if pub.calls != 1 || !pub.pub.Empty || !pub.pub.Notify {
		t.Fatalf("propagated publication = %+v", pub.pub)
	}
	// Duplicate propagation is a no-op: no second start/publish.
	settle.PropagatedFailure("again", false)
	if pub.calls != 1 || len(store.starts) != 1 || len(plog.stages) != 2 {
		t.Fatalf("duplicate propagation ran again: pub=%d starts=%v persist=%v", pub.calls, store.starts, plog.stages)
	}

	// A1: if the terminal failure cannot be persisted, nothing is published
	// and the failure is returned to the caller.
	recErr := &memRecord{id: "job-err", pipeline: "p", state: "running"}
	plogErr := &persistLog{err: errors.New("disk full")}
	storeErr := &fakeStore{}
	pubErr := &fakePublisher{}
	settleErr, recorderErr := newTestSettlement(recErr, plogErr, storeErr, pubErr, SettlementHooks{})
	if err := recorderErr.Fail("boom", "terminal failure"); err == nil {
		t.Fatal("Fail swallowed persistence error")
	}
	settleErr.FailAndPublishEmpty(client.Commit{ID: "out-e"}, "boom", "terminal failure", "")
	if pubErr.calls != 0 || len(storeErr.added) != 0 || len(storeErr.starts) != 0 {
		t.Fatalf("unpersisted failure still published: pub=%d added=%v starts=%v", pubErr.calls, storeErr.added, storeErr.starts)
	}
}

func TestSettlementUploadAndEgressFailurePolicy(t *testing.T) {
	t.Run("upload failure closes empty and fails before notify", func(t *testing.T) {
		rec := &memRecord{id: "job-up", pipeline: "p", state: "running", inputCommits: []string{"in1"}}
		plog := &persistLog{}
		store := &fakeStore{addErr: errors.New("upload boom")}
		pub := &fakePublisher{}
		stateAtNotify := ""
		hook := SettlementHooks{
			Provenance: func(inputs []string) []string { return inputs },
			SaveDedup:  func(string) {},
		}
		settle, _ := newTestSettlement(rec, plog, store, pub, hook)
		pub.onPublish = func() { stateAtNotify = rec.state } // runs after AfterPublish, before simulated notify
		settle.SuccessOutput(client.Commit{ID: "out-u"}, false)
		if !pub.pub.Empty {
			t.Fatal("failed upload did not close the revision empty")
		}
		if stateAtNotify != StateFailure {
			t.Fatalf("state after after-publish/upload failure = %q, want failure before downstream notification", stateAtNotify)
		}
		if rec.State() != StateFailure || !strings.Contains(rec.Reason(), "upload output: upload boom") {
			t.Fatalf("record = %+v", rec)
		}
		// The upload error is recorded once: the later publish-failure path
		// sees the same reason and does not overwrite or duplicate it.
		if !reflect.DeepEqual(plog.stages, []string{"terminal failure"}) {
			t.Fatalf("persist stages = %v", plog.stages)
		}
	})
	t.Run("egress failure fails job before notify", func(t *testing.T) {
		rec := &memRecord{id: "job-eg", pipeline: "p", state: "running"}
		plog := &persistLog{}
		store := &fakeStore{}
		pub := &fakePublisher{}
		var dedupStages []string
		stateAtNotify := ""
		settle, _ := newTestSettlement(rec, plog, store, pub, SettlementHooks{
			Egress:    func(client.Commit) error { return errors.New("egress down") },
			SaveDedup: func(stage string) { dedupStages = append(dedupStages, stage) },
		})
		settle.HasEgress = true
		pub.onPublish = func() { stateAtNotify = rec.state }
		settle.SuccessOutput(client.Commit{ID: "out-g"}, false)
		if stateAtNotify != StateFailure {
			t.Fatalf("state at notify = %q, want failure (egress failed before downstream observe)", stateAtNotify)
		}
		if rec.State() != StateFailure || !strings.Contains(rec.Reason(), "egress: egress down") {
			t.Fatalf("record = %+v", rec)
		}
		if !reflect.DeepEqual(plog.stages, []string{"egress failure"}) {
			t.Fatalf("persist stages = %v", plog.stages)
		}
		if !reflect.DeepEqual(dedupStages, []string{"egress failure"}) {
			t.Fatalf("dedup stages = %v", dedupStages)
		}
	})
}

func TestPublishFailurePolicy(t *testing.T) {
	rec := &memRecord{id: "j-pub", pipeline: "p", state: "running"}
	plog := &persistLog{}
	r := &Recorder{Rec: rec, Now: func() string { return "t" }, Persist: plog.persist}
	if err := r.PublishFailure(errors.New("finish failed"), "terminal publish failure"); err != nil {
		t.Fatalf("PublishFailure: %v", err)
	}
	if rec.State() != StateFailure || rec.Reason() != "publish: finish failed" || rec.Finished() != "t" {
		t.Fatalf("publish failure record = %+v", rec)
	}
	// Repeating the same failure is idempotent.
	if err := r.PublishFailure(errors.New("finish failed"), "terminal publish failure"); err != nil {
		t.Fatalf("duplicate PublishFailure: %v", err)
	}
	if len(plog.stages) != 1 {
		t.Fatalf("duplicate publish failure persisted again: %v", plog.stages)
	}
	// A killed job stays killed.
	recK := &memRecord{id: "j-pub-k", pipeline: "p", state: StateKilled, reason: ReasonCancelled, finished: "t0"}
	plogK := &persistLog{}
	rk := &Recorder{Rec: recK, Now: func() string { return "t1" }, Persist: plogK.persist}
	if err := rk.PublishFailure(errors.New("late error"), "terminal publish failure"); err != nil {
		t.Fatalf("killed PublishFailure: %v", err)
	}
	if recK.State() != StateKilled || !strings.Contains(recK.Reason(), "publish: late error") {
		t.Fatalf("killed publish failure record = %+v", recK)
	}
	// A terminal success is immutable: a late publish failure must not
	// downgrade it or rewrite its reason/finished timestamp.
	recS := &memRecord{id: "j-pub-s", pipeline: "p", state: StateSuccess, reason: "terminal success", finished: "t0"}
	plogS := &persistLog{}
	rs := &Recorder{Rec: recS, Now: func() string { return "t1" }, Persist: plogS.persist}
	if err := rs.PublishFailure(errors.New("late error"), "terminal publish failure"); !errors.Is(err, ErrAlreadyTerminal) {
		t.Fatalf("terminal success PublishFailure err = %v, want ErrAlreadyTerminal", err)
	}
	if recS.State() != StateSuccess || recS.Reason() != "terminal success" || recS.Finished() != "t0" || len(plogS.stages) != 0 {
		t.Fatalf("terminal success was mutated by publish failure: %+v stages=%v", recS, plogS.stages)
	}
}
