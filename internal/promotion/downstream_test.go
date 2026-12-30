package promotion

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"sandman/client"
)

func TestWatchDecisions(t *testing.T) {
	// Watch extraction, matching, dedup, and entry reasons.
	sizeInput := &client.Input{Repo: "data", Glob: "*", Branch: "accum", Trigger: &client.Trigger{SizeBytes: 10, Branch: "production"}}
	w := pipelineWatches(sizeInput)
	if len(w) != 2 || w[0] != (watch{key: "data", repo: "data", branch: "accum", sizeTrigger: false}) ||
		w[1] != (watch{key: "data", repo: "data", branch: "production", sizeTrigger: true}) {
		t.Fatalf("pipeline watches = %+v", w)
	}
	directSize := pipelineWatches(&client.Input{Repo: "data", Glob: "*", Branch: "production", Trigger: &client.Trigger{SizeBytes: 10, Branch: "production"}})
	if len(directSize) != 1 || !directSize[0].sizeTrigger || directSize[0].branch != "production" {
		t.Fatalf("direct size watch = %+v", directSize)
	}
	watches := []watch{
		{key: "b", repo: "data", branch: "production"},
		{key: "a", repo: "data", branch: "production"},
		{key: "a", repo: "data", branch: "production"},
		{key: "c", repo: "other", branch: "production"},
	}
	if got := matchWatches(watches, "data", "production"); len(got) != 3 {
		t.Fatalf("matched watches = %+v", got)
	}
	if got := uniqueKeys(watches); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("unique watch keys = %v", got)
	}
	if ok, reason := entryReason(client.PipelineInfo{Stopped: true}, watches); ok || reason != "pipeline is stopped" {
		t.Fatalf("stopped entry = %v %q", ok, reason)
	}
	if ok, reason := entryReason(client.PipelineInfo{State: "failure"}, watches); ok || reason != "pipeline is not running (state: failure)" {
		t.Fatalf("failed entry = %v %q", ok, reason)
	}
	if ok, reason := entryReason(client.PipelineInfo{Service: &client.Service{}}, watches); ok || reason != "service pipeline does not trigger per commit" {
		t.Fatalf("service entry = %v %q", ok, reason)
	}
	if ok, reason := entryReason(client.PipelineInfo{}, directSize); ok ||
		reason != "size-trigger input accumulates bytes and only creates a job when a threshold unit fires" {
		t.Fatalf("size entry = %v %q", ok, reason)
	}
	if ok, reason := entryReason(client.PipelineInfo{State: "running"}, watches); !ok || reason != "" {
		t.Fatalf("running entry = %v %q", ok, reason)
	}
}
func TestNormalization(t *testing.T) {
	// Deterministic normalization order and dedup.
	gaps := NormalizeGaps([]client.PromotionGap{
		{Item: "b", ID: "2", Reason: "r"},
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
	})
	if !reflect.DeepEqual(gaps, []client.PromotionGap{
		{Item: "a", ID: "1", Pipeline: "p", Reason: "r"},
		{Item: "b", ID: "2", Reason: "r"},
	}) {
		t.Fatalf("normalized gaps = %+v", gaps)
	}
	blocking := NormalizeBlocking([]client.PromotionBlocking{
		{Code: "z", Message: "m", CheckIDs: []string{"b", "a"}, Reasons: []string{"r2", "r1"}},
		{Code: "a", Message: "m2"},
	})
	if !reflect.DeepEqual(blocking, []client.PromotionBlocking{
		{Code: "a", Message: "m2"},
		{Code: "z", Message: "m", CheckIDs: []string{"a", "b"}, Reasons: []string{"r1", "r2"}},
	}) {
		t.Fatalf("normalized blocking = %+v", blocking)
	}
	if got := NormalizeStrings([]string{"b", "", "a", "b"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("normalized strings = %v", got)
	}
	if BoundReason("  ") != "" || BoundReason(" short ") != "short" {
		t.Fatal("bound reason trimming changed")
	}
	long := BoundReason(strings.Repeat("a", 255) + strings.Repeat("é", 200))
	if !strings.HasSuffix(long, "...") || !utf8.ValidString(long) || len(long) != 511+3 {
		t.Fatalf("bound reason bytes=%d valid=%t suffix=%q", len(long), utf8.ValidString(long), long[len(long)-3:])
	}
}

// The two shortest paths to join must contribute both watches. Only the
// second one triggers immediately. The back edge must not change a direct hit.
func TestDownstreamShortestPathsAndCycles(t *testing.T) {
	infos := []client.PipelineInfo{
		{Name: "join", Input: &client.Input{Cross: []client.Input{
			{Repo: "a", Glob: "*", Trigger: &client.Trigger{SizeBytes: 10}},
			{Repo: "b", Glob: "*"},
		}}},
		{Name: "b", Input: &client.Input{Repo: "data", Glob: "*"}},
		{Name: "a", Input: &client.Input{Cross: []client.Input{{Repo: "data", Glob: "*"}, {Repo: "join", Glob: "*"}}}},
	}
	got, summary := Downstream(infos, "data", "master", "")
	if len(got) != 3 || summary.Direct != 2 || summary.Downstream != 1 || summary.WillTrigger != 3 {
		t.Fatalf("impact = %+v, summary = %+v", got, summary)
	}
	if got[0].Pipeline != "a" || got[1].Pipeline != "b" || got[2].Pipeline != "join" || got[2].Repo != "a" || got[2].Hop != 1 {
		t.Fatalf("unexpected traversal order or parent: %+v", got)
	}
}
