package scheduler

import (
	"reflect"
	"sync"
	"testing"

	"sandman/client"
)

func TestExactInputKeyCanonical(t *testing.T) {
	base := NewExactInputKey("p", []string{"b", "a", "a", ""})
	for _, inputs := range [][]string{
		{"a", "b"},
		{"b", "a"},
		{"a", "", "b", "a"},
		nil,
	} {
		if inputs == nil {
			continue
		}
		if got := NewExactInputKey("p", inputs); got != base {
			t.Fatalf("NewExactInputKey(%v) = %q, want %q", inputs, got, base)
		}
	}
	if got := NewExactInputKey("p", []string{"a", "b", "b", ""}); got != base {
		t.Fatalf("order/duplicate-insensitive key = %q, want %q", got, base)
	}
	if got := NewExactInputKey("p", []string{"", "a", "b"}); got != base {
		t.Fatalf("empty id changed the key: %q", got)
	}
	if got := NewExactInputKey("q", []string{"a", "b"}); got == base {
		t.Fatalf("different pipelines share key %q", base)
	}
	if got := NewExactInputKey("p", []string{"a"}); got == base {
		t.Fatalf("different input sets share key %q", got)
	}
	if got := NewExactInputKey("p", nil); got != ExactInputKey("p\x00") {
		t.Fatalf("no-input key = %q", got)
	}
}

func TestOutputIndexLifecycle(t *testing.T) {
	var idx OutputIndex
	if _, ok := idx.Smallest(""); ok {
		t.Fatal("an empty index resolved a commit")
	}

	idx.Observe("job-b", "out-1")
	idx.Observe("job-a", "out-1")
	idx.Observe("job-z", "out-3")
	idx.Observe("job-m", "out-3")
	idx.Observe("job-run", "") // tracked but occupies no output key
	if got, ok := idx.Smallest("out-1"); !ok || got != "job-a" {
		t.Fatalf("Smallest(out-1) = %q, %t; want the smallest duplicate job-a", got, ok)
	}
	if got, ok := idx.Smallest("out-3"); !ok || got != "job-m" {
		t.Fatalf("Smallest(out-3) = %q, %t; want job-m regardless of save order", got, ok)
	}
	if _, ok := idx.Smallest(""); ok {
		t.Fatal("an empty commit id resolved")
	}

	// Correcting a record's output commit releases its old key.
	idx.Observe("job-a", "out-2")
	if got, ok := idx.Smallest("out-1"); !ok || got != "job-b" {
		t.Fatalf("after correction Smallest(out-1) = %q, %t; want job-b", got, ok)
	}
	if got, ok := idx.Smallest("out-2"); !ok || got != "job-a" {
		t.Fatalf("after correction Smallest(out-2) = %q, %t; want job-a", got, ok)
	}
	// A re-observation of the same link is a no-op.
	idx.Observe("job-a", "out-2")
	if got, ok := idx.Smallest("out-2"); !ok || got != "job-a" {
		t.Fatalf("re-observation changed the index: %q, %t", got, ok)
	}

	// Removing a job releases its only key; removing an absent id is safe.
	idx.Remove("job-b")
	if _, ok := idx.Smallest("out-1"); ok {
		t.Fatal("a removed job still resolves as a producer")
	}
	idx.Remove("never-observed")
	// A job that never had an output can later gain one.
	idx.Observe("job-run", "out-9")
	if got, ok := idx.Smallest("out-9"); !ok || got != "job-run" {
		t.Fatalf("late output link not observed: %q, %t", got, ok)
	}

	idx.Clear()
	if _, ok := idx.Smallest("out-3"); ok {
		t.Fatal("Clear left an entry behind")
	}

	// Rebuild replaces the index with durable records' links.
	idx.Rebuild([]client.Job{
		{ID: "j1", State: "success", OutputCommit: "out-x"},
		{ID: "j2", State: "failure", OutputCommit: ""},
		{ID: "", State: "success", OutputCommit: "out-x"},
		{ID: "j3", State: "success", OutputCommit: "out-x"},
	})
	if got, ok := idx.Smallest("out-x"); !ok || got != "j1" {
		t.Fatalf("rebuilt Smallest(out-x) = %q, %t; want j1", got, ok)
	}
	idx.Rebuild(nil)
	if _, ok := idx.Smallest("out-x"); ok {
		t.Fatal("rebuild with no records kept an entry")
	}
}

func TestActiveIndexLifecycle(t *testing.T) {
	var idx ActiveIndex
	if idx.Contains("p", []string{"a", "b"}) {
		t.Fatal("an empty index reported an active job")
	}

	idx.Observe("job-1", "p", []string{"b", "a"}, true)
	if !idx.Contains("p", []string{"a", "b", ""}) {
		t.Fatal("exact-input lookup is not order/duplicate-insensitive")
	}
	if idx.Contains("q", []string{"a", "b"}) {
		t.Fatal("another pipeline matched the key")
	}
	if idx.Contains("p", []string{"a"}) {
		t.Fatal("a different input set matched the key")
	}

	// A terminal transition releases the key.
	idx.Observe("job-1", "p", []string{"a", "b"}, false)
	if idx.Contains("p", []string{"a", "b"}) {
		t.Fatal("a terminal job still holds its key")
	}

	// An input-set correction moves the job in one step.
	idx.Observe("job-2", "p", []string{"a"}, true)
	idx.Observe("job-2", "p", []string{"a", "b"}, true)
	if idx.Contains("p", []string{"a"}) {
		t.Fatal("the job's previous key leaked after a correction")
	}
	if !idx.Contains("p", []string{"a", "b"}) {
		t.Fatal("the corrected key is not held")
	}

	// Two background jobs with no input revisions may coexist.
	idx.Observe("job-bg-1", "spout", nil, true)
	idx.Observe("job-bg-2", "spout", nil, true)
	idx.Observe("job-bg-1", "spout", nil, false)
	if !idx.Contains("spout", nil) {
		t.Fatal("releasing one background job released the shared key")
	}

	idx.Remove("job-2")
	if idx.Contains("p", []string{"a", "b"}) {
		t.Fatal("a removed job still holds its key")
	}

	idx.Clear()
	if idx.Contains("spout", nil) {
		t.Fatal("Clear left an entry behind")
	}

	// Rebuild restores only queued/running jobs.
	idx.Rebuild([]client.Job{
		{ID: "q1", Pipeline: "p", State: "queued", InputCommits: []string{"a"}},
		{ID: "r1", Pipeline: "p", State: "running", InputCommits: []string{"a", "b"}},
		{ID: "s1", Pipeline: "p", State: "success", InputCommits: []string{"z"}},
	})
	if !idx.Contains("p", []string{"a"}) || !idx.Contains("p", []string{"a", "b"}) {
		t.Fatal("rebuild did not restore queued/running jobs")
	}
	if idx.Contains("p", []string{"z"}) {
		t.Fatal("rebuild restored a terminal job")
	}
	idx.Rebuild(nil)
	if idx.Contains("p", []string{"a"}) {
		t.Fatal("rebuild with no records kept an entry")
	}
}

func TestSubscriptionsNestedPositions(t *testing.T) {
	in := &client.Input{Cross: []client.Input{
		{Union: []client.Input{
			{Name: "alpha", Repo: "alpha", Branch: "master", Glob: "/*"},
			{Name: "beta", Repo: "beta", Branch: "dev", Glob: "/*"},
		}},
		{Name: "gamma", Repo: "gamma", Branch: "main", Glob: "/*"},
	}}
	subs := Subscriptions(in)
	want := map[SubscriberKey][]int{
		NewSubscriberKey("alpha", "master"): {0},
		NewSubscriberKey("beta", "dev"):     {1},
		NewSubscriberKey("gamma", "main"):   {3},
	}
	if !reflect.DeepEqual(subs, want) {
		t.Fatalf("nested subscriptions = %v, want %v", subs, want)
	}
	if got := Subscriptions(nil); len(got) != 0 {
		t.Fatalf("nil input subscribed to %v", got)
	}
}

func TestSubscriptionsCombinersAndTrigger(t *testing.T) {
	in := &client.Input{Cross: []client.Input{
		{Join: []client.Input{
			{Name: "a", Repo: "ra", Branch: "master", Glob: "/*"},
			{Name: "b", Repo: "rb", Glob: "/*"},
		}},
		{Group: []client.Input{
			{Name: "c", Repo: "rc", Branch: "gc", Glob: "/*"},
		}},
		{
			Name:    "sized",
			Repo:    "rs",
			Branch:  "dev",
			Glob:    "/*",
			Trigger: &client.Trigger{SizeBytes: 10},
		},
		{
			Name:    "watched",
			Repo:    "rw",
			Branch:  "dev",
			Glob:    "/*",
			Trigger: &client.Trigger{SizeBytes: 10, Branch: "watch"},
		},
	}}
	subs := Subscriptions(in)
	// Positions follow the single depth-first walk: the join's members are
	// 0 and 1 (the join node itself is 2), the group's member is 3 (the node
	// is 4), then the two plain trigger inputs.
	want := map[SubscriberKey][]int{
		NewSubscriberKey("ra", "master"): {0},
		NewSubscriberKey("rb", "master"): {1},
		NewSubscriberKey("rc", "gc"):     {3},
		NewSubscriberKey("rs", "dev"):    {5},
		NewSubscriberKey("rw", "dev"):    {6},
		NewSubscriberKey("rw", "watch"):  {6},
	}
	if !reflect.DeepEqual(subs, want) {
		t.Fatalf("combiner/trigger subscriptions = %v, want %v", subs, want)
	}
}

func TestSubscriberKeyDefaultBranch(t *testing.T) {
	if NewSubscriberKey("repo", "") != NewSubscriberKey("repo", "master") {
		t.Fatal("an empty branch is not the default branch")
	}
	if NewSubscriberKey("repo", "master") == NewSubscriberKey("other", "master") {
		t.Fatal("different repos share a key")
	}
}

func TestSubscriberIndexLifecycle(t *testing.T) {
	var idx SubscriberIndex
	if idx.Ready() {
		t.Fatal("a fresh index is ready")
	}
	if got := idx.Lookup(NewSubscriberKey("repo", "master")); len(got) != 0 {
		t.Fatalf("a fresh index returned %v", got)
	}

	nested := &client.Input{Cross: []client.Input{
		{Union: []client.Input{
			{Name: "alpha", Repo: "alpha", Branch: "dev", Glob: "/*"},
			{Name: "beta", Repo: "beta", Branch: "dev", Glob: "/*"},
		}},
		{Name: "gamma", Repo: "gamma", Branch: "main", Glob: "/*"},
	}}
	idx.Observe("pipe", Subscriptions(nested))
	if got := idx.Lookup(NewSubscriberKey("beta", "dev"))["pipe"]; !reflect.DeepEqual(got, []int{1}) {
		t.Fatalf("beta@dev positions = %v, want [1]", got)
	}

	// Lookup returns copies: mutating the result cannot corrupt the index.
	got := idx.Lookup(NewSubscriberKey("gamma", "main"))
	got["pipe"][0] = 99
	if again := idx.Lookup(NewSubscriberKey("gamma", "main"))["pipe"]; !reflect.DeepEqual(again, []int{3}) {
		t.Fatalf("Lookup result aliases the index: %v", again)
	}

	// Re-observing replaces exactly the pipeline's previous subscriptions.
	idx.Observe("pipe", Subscriptions(&client.Input{Repo: "alpha", Branch: "release", Glob: "/*"}))
	if got := idx.Lookup(NewSubscriberKey("beta", "dev")); len(got) != 0 {
		t.Fatalf("replaced subscriptions leaked: %v", got)
	}
	if got := idx.Lookup(NewSubscriberKey("alpha", "release"))["pipe"]; !reflect.DeepEqual(got, []int{0}) {
		t.Fatalf("new subscription = %v, want [0]", got)
	}

	// Two pipelines may subscribe to the same key.
	idx.Observe("other", Subscriptions(&client.Input{Repo: "alpha", Branch: "release", Glob: "/*"}))
	if got := idx.Lookup(NewSubscriberKey("alpha", "release")); len(got) != 2 {
		t.Fatalf("shared key holds %v, want two pipelines", got)
	}

	// Removing one pipeline leaves the other; removing an absent one is safe.
	idx.Remove("pipe")
	if got := idx.Lookup(NewSubscriberKey("alpha", "release")); !reflect.DeepEqual(got, map[string][]int{"other": {0}}) {
		t.Fatalf("after removal = %v", got)
	}
	idx.Remove("never-observed")

	// Rebuild replaces the whole index and marks it ready.
	idx.Rebuild([]PipelineSubscriber{
		{Name: "live", Input: &client.Input{Repo: "r", Branch: "master", Glob: "/*"}},
		{Name: "stopped", Input: &client.Input{Repo: "r", Branch: "master", Glob: "/*"}, Stopped: true},
		{Name: "nil-input"},
		{Name: ""},
	})
	if !idx.Ready() {
		t.Fatal("Rebuild did not mark the index ready")
	}
	if got := idx.Lookup(NewSubscriberKey("r", "master")); !reflect.DeepEqual(got, map[string][]int{"live": {0}}) {
		t.Fatalf("rebuilt lookup = %v, want only live", got)
	}
	if _, ok := idx.Lookup(NewSubscriberKey("alpha", "release"))["other"]; ok {
		t.Fatal("Rebuild kept an old entry")
	}

	idx.Clear()
	if idx.Ready() {
		t.Fatal("Clear left the index ready")
	}
	if got := idx.Lookup(NewSubscriberKey("r", "master")); len(got) != 0 {
		t.Fatalf("Clear left %v", got)
	}
}

func TestIndexesConcurrentUse(t *testing.T) {
	var (
		out  OutputIndex
		act  ActiveIndex
		subs SubscriberIndex
	)
	inputs := []client.Input{
		{Repo: "a", Branch: "master", Glob: "/*"},
		{Repo: "b", Branch: "dev", Glob: "/*"},
	}
	subs.Rebuild([]PipelineSubscriber{{Name: "p", Input: &client.Input{Cross: inputs}}})

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := string(rune('a' + i%8))
			for range 50 {
				out.Observe(id, "out-"+string(rune('a'+i%4)))
				out.Smallest("out-a")
				act.Observe(id, "p", []string{"x", id}, true)
				act.Contains("p", []string{id, "x"})
				act.Observe(id, "p", nil, false)
				subs.Observe("p"+id, Subscriptions(&client.Input{Repo: "a", Branch: "master", Glob: "/*"}))
				subs.Lookup(NewSubscriberKey("a", "master"))
				subs.Ready()
				subs.Remove("p" + id)
				out.Remove(id)
				act.Remove(id)
			}
		}(i)
	}
	wg.Wait()
}
