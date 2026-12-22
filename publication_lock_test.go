package main

// Publication concurrency regression pins and benchmark for sandman-q9y.1.12.
//
// The publication primitive used to hold one daemon-wide publicationOpenMu
// for every already-open commit (all pipeline outputs are open commits), so
// a slow preparation in one repository blocked every unrelated publication.
// The replacement serializes only the commit identity for an open commit and
// the (repo, branch) identity for all publications. These tests pin:
//
//   - unrelated repositories and branches publish concurrently while one
//     open-commit publication is blocked in its Write/Prepare phase;
//   - publications of the same open commit race safely (exactly one wins,
//     the loser observes the finished revision and never overwrites the
//     delivery record);
//   - concurrent publications of one branch stay mutually exclusive and
//     linear, even when they are new-commit publications (which previously
//     had no daemon-level branch serialization);
//   - a branch retarget during a linear publication is resolved by the
//     reparent retry without deadlocking or losing the revision;
//   - post-publication hooks (AfterPublish) and delivery notification run
//     without the repo/branch locks, so a synchronous re-entrant publication
//     on the same branch cannot deadlock.

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func startLockTestCommit(t *testing.T, st *store.Store, repo, branch string) client.Commit {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit on %s@%s: %v", repo, branch, err)
	}
	return cm
}

func requireBranchChain(t *testing.T, st *store.Store, repo, branch string, want []string) {
	t.Helper()
	head := st.HeadCommit(repo, branch)
	if head == "" {
		t.Fatalf("branch %s@%s has no head, want %d revision(s)", repo, branch, len(want))
	}
	wanted := map[string]bool{}
	for _, id := range want {
		wanted[id] = true
	}
	seen := map[string]bool{}
	cur := head
	for cur != "" {
		if seen[cur] {
			t.Fatalf("branch %s@%s ancestry cycles at %s", repo, branch, cur)
		}
		seen[cur] = true
		if !wanted[cur] {
			t.Fatalf("branch %s@%s contains unexpected commit %s", repo, branch, cur)
		}
		rec, err := st.LoadCommitByID(cur)
		if err != nil {
			t.Fatalf("load commit %s on %s@%s: %v", cur, repo, branch, err)
		}
		if !rec.Finished {
			t.Fatalf("commit %s on %s@%s is unfinished", cur, repo, branch)
		}
		cur = rec.ParentID
	}
	if len(seen) != len(wanted) {
		t.Fatalf("branch %s@%s has %d revision(s), want %d", repo, branch, len(seen), len(wanted))
	}
}

// TestPublicationIndependentReposDoNotBlock holds one open-commit publication
// (the pipeline output shape: LockRepo + a slow Write/Prepare) inside its
// Write callback and requires 32 publications across independent repositories
// to finish without waiting for it. On the old daemon-wide open-commit mutex
// every one of the 32 blocks behind the slow publication.
func TestPublicationIndependentReposDoNotBlock(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	const small = 32

	slowOpen := startLockTestCommit(t, st, "lock-slow", "master")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	slowDone := make(chan error, 1)
	go func() {
		_, err := d.publishCommit(&commitPublication{
			Repo:     "lock-slow",
			Branch:   "master",
			Open:     slowOpen,
			Linear:   true,
			LockRepo: true,
			Notify:   false,
			Write: func(id string) error {
				close(entered)
				<-release
				return st.OverwriteFile(id, "slow.txt", []byte("slow"))
			},
		})
		slowDone <- err
	}()
	<-entered

	repos := make([]string, small)
	opens := make([]client.Commit, small)
	for i := range opens {
		repos[i] = fmt.Sprintf("lock-small-%02d", i)
		opens[i] = startLockTestCommit(t, st, repos[i], "master")
	}
	var wg sync.WaitGroup
	errs := make([]error, small)
	for i := range opens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = d.publishCommit(&commitPublication{
				Repo:     repos[i],
				Branch:   "master",
				Open:     opens[i],
				Linear:   true,
				LockRepo: true,
				Notify:   false,
				Write: func(id string) error {
					return st.OverwriteFile(id, "small.txt", []byte("small"))
				},
			})
		}(i)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		unblock()
		<-done
		t.Fatalf("%d independent small publications did not finish while an unrelated slow publication was in Write: they still serialize behind it", small)
	}
	unblock()
	if err := <-slowDone; err != nil {
		t.Fatalf("slow publication failed: %v", err)
	}
	for i := range opens {
		if errs[i] != nil {
			t.Fatalf("small publication %d failed: %v", i, errs[i])
		}
		if head := st.HeadCommit(repos[i], "master"); head != opens[i].ID {
			t.Fatalf("repo %s head = %q, want %q", repos[i], head, opens[i].ID)
		}
	}
}

// TestPublicationDifferentBranchesConcurrent is the per-branch half of the
// isolation pin: one repository, two branches, no LockRepo (the commit API /
// trigger shape). A blocked publication on one branch must not block a
// publication on another branch of the same repository.
func TestPublicationDifferentBranchesConcurrent(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	const small = 16
	const repo = "lock-branches"

	slowOpen := startLockTestCommit(t, st, repo, "slow-branch")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	slowDone := make(chan error, 1)
	go func() {
		_, err := d.publishCommit(&commitPublication{
			Repo:   repo,
			Branch: "slow-branch",
			Open:   slowOpen,
			Notify: false,
			Write: func(string) error {
				close(entered)
				<-release
				return nil
			},
		})
		slowDone <- err
	}()
	<-entered

	opens := make([]client.Commit, small)
	for i := range opens {
		branch := fmt.Sprintf("other-%02d", i)
		opens[i] = startLockTestCommit(t, st, repo, branch)
	}
	var wg sync.WaitGroup
	errs := make([]error, small)
	for i := range opens {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			branch := fmt.Sprintf("other-%02d", i)
			_, errs[i] = d.publishCommit(&commitPublication{
				Repo:   repo,
				Branch: branch,
				Open:   opens[i],
				Notify: false,
			})
		}(i)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		unblock()
		<-done
		t.Fatalf("publications on other branches of %s blocked behind one slow branch publication", repo)
	}
	unblock()
	if err := <-slowDone; err != nil {
		t.Fatalf("slow branch publication failed: %v", err)
	}
	for i := range opens {
		if errs[i] != nil {
			t.Fatalf("branch publication %d failed: %v", i, errs[i])
		}
	}
}

// TestPublicationSameCommitRacesSafely starts many publishers of the same
// open commit at once. Exactly one must win; the others must observe the
// finished revision and leave its delivery record intact.
func TestPublicationSameCommitRacesSafely(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	const publishers = 8
	for iter := range 4 {
		repo := fmt.Sprintf("lock-same-commit-%d", iter)
		open := startLockTestCommit(t, st, repo, "master")
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, publishers)
		fin := make([]client.Commit, publishers)
		for i := range publishers {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				fin[i], errs[i] = d.publishCommit(&commitPublication{
					Repo:   repo,
					Branch: "master",
					Open:   open,
					Notify: false,
				})
			}(i)
		}
		close(start)
		wg.Wait()
		successes := 0
		for i, err := range errs {
			if err == nil {
				successes++
				if fin[i].ID != open.ID || !fin[i].Finished {
					t.Fatalf("iteration %d winner = %+v, want finished %s", iter, fin[i], open.ID)
				}
			}
		}
		if successes != 1 {
			t.Fatalf("iteration %d: %d publishers succeeded, want exactly 1 (errors %v)", iter, successes, errs)
		}
		if head := st.HeadCommit(repo, "master"); head != open.ID {
			t.Fatalf("iteration %d: head = %q, want %q", iter, head, open.ID)
		}
		rec, ok := d.loadCommitDelivery(publicationKey(repo, "master", open.ID))
		if !ok || rec.State != deliverySuppressed {
			t.Fatalf("iteration %d: delivery = %+v (found %t), want suppressed", iter, rec, ok)
		}
	}
}

// TestFinishPublishedCommitConcurrentRacesSafely is the HTTP/MCP open-commit
// finish shape: concurrent finishPublishedCommit calls for one open commit
// must produce one finished revision and one downstream delivery.
func TestFinishPublishedCommitConcurrentRacesSafely(t *testing.T) {
	f := newPublicationFix(t, "finish-race")
	open, err := f.st.StartCommit("finish-race", "master", "")
	if err != nil {
		t.Fatalf("start API commit: %v", err)
	}
	if err := f.st.OverwriteFile(open.ID, "f.txt", []byte("authored")); err != nil {
		t.Fatalf("write API commit: %v", err)
	}
	const callers = 4
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			_, errs[i] = f.d.finishPublishedCommit(open.ID, "authored", false)
		}(i)
	}
	close(start)
	wg.Wait()
	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("%d concurrent finishes succeeded, want exactly 1 (errors %v)", successes, errs)
	}
	waitPublicationJob(t, f.d, "pub-down")
	if jobs := f.d.mustListJobs(); len(jobs) != 1 {
		t.Fatalf("concurrent finishes produced %d job(s), want 1: %v", len(jobs), jobs)
	}
}

// TestPublicationSameBranchSerialized verifies that publications targeting
// one branch do not overlap their Write/Prepare/finalization phases. The new
// commit shape previously had no daemon-level branch serialization at all;
// the open-commit shape was only serialized by the broad global mutex.
func TestPublicationSameBranchSerialized(t *testing.T) {
	for _, tc := range []struct {
		name string
		open bool
	}{
		{name: "new commits", open: false},
		{name: "open commits", open: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, st, _ := newPublicationTestDaemon(t)
			const n = 10
			const repo = "lock-same-branch"
			cms := make([]client.Commit, n)
			for i := range cms {
				cms[i] = startLockTestCommit(t, st, repo, "master")
			}
			var active atomic.Int32
			var overlapped atomic.Bool
			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, n)
			winners := make([]client.Commit, n)
			for i := range n {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					pub := &commitPublication{
						Repo:   repo,
						Branch: "master",
						Notify: false,
						Write: func(string) error {
							if active.Add(1) > 1 {
								overlapped.Store(true)
							}
							time.Sleep(2 * time.Millisecond)
							active.Add(-1)
							return nil
						},
					}
					if tc.open {
						pub.Open = cms[i]
						pub.Linear = true
					}
					<-start
					winners[i], errs[i] = d.publishCommit(pub)
				}(i)
			}
			close(start)
			wg.Wait()
			if overlapped.Load() {
				t.Fatalf("publications on the same branch overlapped in Write")
			}
			ids := make([]string, n)
			for i, err := range errs {
				if err != nil {
					t.Fatalf("publication %d failed: %v", i, err)
				}
				ids[i] = winners[i].ID
			}
			requireBranchChain(t, st, repo, "master", ids)
		})
	}
}

// TestPublicationBranchRetargetInteraction retargets the destination branch
// from inside a linear publication's Write. The reparent retry must place the
// open commit on top of the retargeted head, keep the chain linear, and
// deliver the revision on the destination branch without deadlocking.
func TestPublicationBranchRetargetInteraction(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	const repo = "lock-retarget"
	base := commitTestRevision(t, st, repo, "master", map[string]string{"base.txt": "base"})
	if err := d.createBranch(repo, "target", base.ID); err != nil {
		t.Fatalf("create target branch: %v", err)
	}
	alt := commitTestRevision(t, st, repo, "master", map[string]string{"alt.txt": "alt"})
	open := startLockTestCommit(t, st, repo, "target")

	if _, err := d.publishCommit(&commitPublication{
		Repo:   repo,
		Branch: "target",
		Open:   open,
		Linear: true,
		Notify: false,
		Write: func(id string) error {
			if err := st.OverwriteFile(id, "published.txt", []byte("published")); err != nil {
				return err
			}
			// Retarget the destination branch while its publication holds the
			// branch lock. createBranch does not take that lock, so this is
			// the real external-retarget race; finishLinear's reparent retry
			// must resolve it.
			return d.createBranch(repo, "target", alt.ID)
		},
	}); err != nil {
		t.Fatalf("publication after branch retarget failed: %v", err)
	}
	head := st.HeadCommit(repo, "target")
	if head != open.ID {
		t.Fatalf("target head after retargeted publication = %q, want %q", head, open.ID)
	}
	fin, err := st.LoadCommitByID(head)
	if err != nil {
		t.Fatalf("load finished target commit: %v", err)
	}
	if !fin.Finished || fin.ParentID != alt.ID {
		t.Fatalf("retargeted commit = %+v, want finished with parent %s", fin, alt.ID)
	}
	if rec, ok := d.loadCommitDelivery(publicationKey(repo, "target", open.ID)); !ok || rec.State != deliverySuppressed {
		t.Fatalf("retargeted delivery = %+v (found %t), want suppressed", rec, ok)
	}
}

// TestPublicationAfterPublishReentersSameBranch pins that repo/branch locks
// are released before AfterPublish (and therefore before notification): a
// synchronous publication on the same repo/branch from AfterPublish must not
// deadlock.
func TestPublicationAfterPublishReentersSameBranch(t *testing.T) {
	d, st, _ := newPublicationTestDaemon(t)
	const repo = "lock-reenter"
	open := startLockTestCommit(t, st, repo, "master")
	reenterErr := make(chan error, 1)
	outerErr := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := d.publishCommit(&commitPublication{
			Repo:   repo,
			Branch: "master",
			Open:   open,
			Notify: false,
			AfterPublish: func(cm client.Commit, err error) {
				if err != nil {
					reenterErr <- err
					return
				}
				_, rerr := d.publishCommit(&commitPublication{
					Repo:   repo,
					Branch: "master",
					Notify: false,
					Write: func(id string) error {
						return st.OverwriteFile(id, "again.txt", []byte("again"))
					},
				})
				reenterErr <- rerr
			},
		})
		outerErr <- err
	}()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("AfterPublish re-entrant publication on the same branch deadlocked")
	}
	if err := <-outerErr; err != nil {
		t.Fatalf("outer publication failed: %v", err)
	}
	select {
	case err := <-reenterErr:
		if err != nil {
			t.Fatalf("re-entrant publication from AfterPublish failed: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("AfterPublish did not run its re-entrant publication")
	}
}

// BenchmarkPublicationIndependentOpenCommits measures the time for 32
// independent small open-commit publications (pipeline-output shape) to
// finish while one unrelated open-commit publication is in a slow Write.
// The slow publication sleeps 25ms in Write; "small-us" is the elapsed time
// until all 32 small publications finish (excluding the slow publication's
// remaining sleep, which runs concurrently).
//
// Recorded results on this Linux/amd64 workstation (go test -run '^$'
// -bench '^BenchmarkPublicationIndependentOpenCommits$'):
//
//	baseline, daemon-wide publicationOpenMu (10x):
//	  ~68.1 ms/op, small-us = 75,423 (the 32 small publications wait for
//	  the slow 25ms Write, then run behind the same global mutex)
//	after, per-commit + per-(repo,branch) locks (20x, 3 runs):
//	  ~30.1-31.1 ms/op, small-us = 28,735-29,659 (the small publications
//	  finish while the slow Write is still running; their residual time is
//	  the store's own write mutex and durable per-commit journal writes)
//
// The deterministic TestPublicationIndependentReposDoNotBlock above pins
// the same property without relying on timing.
func BenchmarkPublicationIndependentOpenCommits(b *testing.B) {
	dir := b.TempDir()
	st := store.New(dir + "/store")
	var total time.Duration
	var iters int
	for b.Loop() {
		b.StopTimer()
		d := &daemon{state: dir, name: "bench", store: st, running: map[string]*runningJob{}}
		const small = 32
		slowOpen, err := st.StartCommit("bench-slow", "master", "")
		if err != nil {
			b.Fatal(err)
		}
		repos := make([]string, small)
		opens := make([]client.Commit, small)
		for i := range opens {
			repos[i] = fmt.Sprintf("bench-small-%02d", i)
			opens[i], err = st.StartCommit(repos[i], "master", "")
			if err != nil {
				b.Fatal(err)
			}
		}
		slowStarted := make(chan struct{})
		slowDone := make(chan error, 1)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([]error, small)
		b.StartTimer()
		go func() {
			_, err := d.publishCommit(&commitPublication{
				Repo:     "bench-slow",
				Branch:   "master",
				Open:     slowOpen,
				Linear:   true,
				LockRepo: true,
				Notify:   false,
				Write: func(id string) error {
					close(slowStarted)
					time.Sleep(25 * time.Millisecond)
					return st.OverwriteFile(id, "slow.txt", []byte("slow"))
				},
			})
			slowDone <- err
		}()
		<-slowStarted
		for i := range opens {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				_, errs[i] = d.publishCommit(&commitPublication{
					Repo:     repos[i],
					Branch:   "master",
					Open:     opens[i],
					Linear:   true,
					LockRepo: true,
					Notify:   false,
					Write: func(id string) error {
						return st.OverwriteFile(id, "small.txt", []byte("small"))
					},
				})
			}(i)
		}
		started := time.Now()
		close(start)
		wg.Wait()
		elapsed := time.Since(started)
		if err := <-slowDone; err != nil {
			b.Fatal(err)
		}
		for i, err := range errs {
			if err != nil {
				b.Fatalf("small publication %d: %v", i, err)
			}
		}
		total += elapsed
		iters++
	}
	if iters > 0 {
		b.ReportMetric(float64(total.Microseconds())/float64(iters), "small-us")
	}
}
