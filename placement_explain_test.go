package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func placementExplainSaveDecision(t *testing.T, d *daemon, id string, dec PlacementDecision) {
	t.Helper()
	explainTestSaveJob(t, d, &jobRec{
		ID:                id,
		Pipeline:          dec.Pipeline,
		State:             stateRunning,
		Started:           now(),
		Worker:            "control-plane",
		WorkerKind:        "daemon",
		PlacementDecision: &dec,
	})
}

func placementExplainDecisionExamples(t *testing.T) (PlacementDecision, PlacementDecision) {
	t.Helper()
	at, hosts, req := placementExample1(t)
	policy := PlacementPolicyForTTL(30 * time.Second)
	dec := EvaluatePlacement(hosts, req, at, policy)

	// Example 2: alpha stale, beta eligible, gamma pinned.
	pinReq := req
	pinReq.JobID = "job-pin"
	pinReq.HostPin = "gamma"
	staleHosts := append([]PlacementHost(nil), hosts...)
	for i := range staleHosts {
		if staleHosts[i].Name == "alpha" {
			staleHosts[i].Seen = at.Add(-31 * time.Second)
		}
	}
	pinned := EvaluatePlacement(staleHosts, pinReq, at, policy)
	return dec, pinned
}

func TestExplainPlacementUsesStoredDispatchDecision(t *testing.T) {
	d := newExplainTestDaemon(t)
	dec, pinned := placementExplainDecisionExamples(t)
	placementExplainSaveDecision(t, d, "job-alpha", dec)
	placementExplainSaveDecision(t, d, "job-pin", pinned)

	// The fleet changes after dispatch; explain must still render the stored
	// snapshot instead of re-scoring against the new host state.
	d.hosts.register("alpha", "10.9.9.9:9999", []string{"batch"}, nil)

	got, err := d.explainPlacement("job-alpha")
	if err != nil {
		t.Fatalf("explainPlacement: %v", err)
	}
	if got.SchemaVersion != PlacementSchemaVersionV1 || got.JobID != "job-alpha" || got.Pipeline != "pipe" {
		t.Fatalf("result identity = %+v", got)
	}
	if got.PlacementDecision == nil || got.PlacementDecision.Mode != "worker" ||
		got.PlacementDecision.Chosen == nil || got.PlacementDecision.Chosen.Name != "alpha" ||
		got.PlacementDecision.Chosen.DecidedBy != placementDecidedByScore {
		t.Fatalf("chosen decision = %+v", got.PlacementDecision)
	}
	if *got.PlacementDecision.Chosen.TotalScore != 850 {
		t.Fatalf("chosen total = %d, want 850", *got.PlacementDecision.Chosen.TotalScore)
	}
	before, _ := json.Marshal(dec)
	after, _ := json.Marshal(got.PlacementDecision)
	if string(before) != string(after) {
		t.Fatalf("explain changed the stored decision:\nstored: %s\nserved: %s", before, after)
	}
	if len(got.PlacementDecision.Candidates) != 3 ||
		got.PlacementDecision.Candidates[0].Name != "alpha" ||
		got.PlacementDecision.Candidates[1].Name != "beta" ||
		got.PlacementDecision.Candidates[2].Name != "gamma" {
		t.Fatalf("candidate order = %+v", got.PlacementDecision.Candidates)
	}

	// Rejected host + explicit override: stale alpha is rejected with its
	// observed/requested evidence; beta stays eligible but overridden.
	pinGot, err := d.explainPlacement("job-pin")
	if err != nil {
		t.Fatalf("explain pinned job: %v", err)
	}
	pd := pinGot.PlacementDecision
	if pd.Mode != "worker" || pd.Chosen == nil || pd.Chosen.Name != "gamma" ||
		pd.Chosen.DecidedBy != placementDecidedByOverride {
		t.Fatalf("pinned chosen = %+v", pd.Chosen)
	}
	if len(pd.Overrides) == 0 || pd.Overrides[0].Type != "host" || pd.Overrides[0].Value != "gamma" || !pd.Overrides[0].Applied {
		t.Fatalf("pinned overrides = %+v", pd.Overrides)
	}
	if len(pd.RejectedCandidates) != 1 || pd.RejectedCandidates[0].Name != "alpha" ||
		pd.RejectedCandidates[0].FailedConstraint != "stale_heartbeat" {
		t.Fatalf("rejected candidates = %+v", pd.RejectedCandidates)
	}
	var beta *PlacementCandidate
	for i := range pd.Candidates {
		if pd.Candidates[i].Name == "beta" {
			beta = &pd.Candidates[i]
		}
	}
	if beta == nil || !beta.Eligible || beta.Selected ||
		beta.OverriddenBy != "explicit_host_override:host=gamma" {
		t.Fatalf("beta candidate = %+v", beta)
	}
	if beta.Factors == nil || beta.Factors.Cache.CacheStatus != "partial" ||
		beta.Factors.Cache.CachedBytes == 0 ||
		beta.Factors.Transfer.UncachedBytes <= 0 {
		t.Fatalf("beta cache/transfer evidence = %+v", beta)
	}
}

func TestExplainPlacementEquivalentCachedUncachedAndTieBreak(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)
	digest := placementTestDigest("equivalent-input")
	req := PlacementRequest{
		JobID:          "job-cache",
		Pipeline:       "pipe",
		RequiredLabels: []string{"zone"},
		InputFiles:     []PlacementInputFile{{Digest: digest, SizeBytes: placementTestMiB}},
	}
	cached := placementTestHost(at, PlacementHost{
		Name: "cached", Labels: []string{"zone"}, CacheEnabled: true,
		CacheDigests: []string{digest}, Health: "healthy",
	})
	plain := placementTestHost(at, PlacementHost{
		Name: "plain", Labels: []string{"zone"}, CacheEnabled: false, Health: "healthy",
	})
	cacheDec := EvaluatePlacement([]PlacementHost{plain, cached}, req, at, policy)

	d := newExplainTestDaemon(t)
	placementExplainSaveDecision(t, d, "job-cache", cacheDec)
	got, err := d.explainPlacement("job-cache")
	if err != nil {
		t.Fatal(err)
	}
	if got.PlacementDecision.Chosen == nil || got.PlacementDecision.Chosen.Name != "cached" {
		t.Fatalf("cached chosen = %+v", got.PlacementDecision.Chosen)
	}
	var cachedC, plainC *PlacementCandidate
	for i := range got.PlacementDecision.Candidates {
		switch got.PlacementDecision.Candidates[i].Name {
		case "cached":
			cachedC = &got.PlacementDecision.Candidates[i]
		case "plain":
			plainC = &got.PlacementDecision.Candidates[i]
		}
	}
	if cachedC == nil || plainC == nil || cachedC.Factors == nil || plainC.Factors == nil {
		t.Fatalf("candidates = %+v", got.PlacementDecision.Candidates)
	}
	if cachedC.Factors.Cache.CacheStatus != "hit" || cachedC.Factors.Cache.CachedBytes != placementTestMiB ||
		plainC.Factors.Cache.CacheStatus != "disabled" || plainC.Factors.Cache.CachedBytes != 0 {
		t.Fatalf("cache factors cached=%+v plain=%+v", cachedC.Factors.Cache, plainC.Factors.Cache)
	}
	if cachedC.Factors.Transfer.UncachedBytes != 0 || plainC.Factors.Transfer.UncachedBytes != placementTestMiB {
		t.Fatalf("transfer factors cached=%+v plain=%+v", cachedC.Factors.Transfer, plainC.Factors.Transfer)
	}

	// Deterministic host-name tie-break is persisted and surfaced.
	tieReq := PlacementRequest{JobID: "job-tie", Pipeline: "pipe", RequiredLabels: []string{"zone"}}
	mk := func(name string) PlacementHost {
		return placementTestHost(at, PlacementHost{Name: name, Labels: []string{"zone"}, Health: "healthy"})
	}
	tieDec := EvaluatePlacement([]PlacementHost{mk("worker-b"), mk("worker-a")}, tieReq, at, policy)
	placementExplainSaveDecision(t, d, "job-tie", tieDec)
	tieGot, err := d.explainPlacement("job-tie")
	if err != nil {
		t.Fatal(err)
	}
	tb := tieGot.PlacementDecision.TieBreak
	if !tb.Applied || tb.Step != placementDecidedByHostName || tb.Winner != "worker-a" || tb.RunnerUp != "worker-b" {
		t.Fatalf("tieBreak = %+v", tb)
	}
	if tb.WinnerValues == nil || tb.RunnerValues == nil || tb.WinnerValues.Host != "worker-a" || tb.RunnerValues.Host != "worker-b" {
		t.Fatalf("tieBreak values = %+v / %+v", tb.WinnerValues, tb.RunnerValues)
	}
}

func TestExplainPlacementModesAndStaleMetrics(t *testing.T) {
	at := placementTestClock()
	policy := PlacementPolicyForTTL(30 * time.Second)
	d := newExplainTestDaemon(t)

	// local_default
	localDec := EvaluatePlacement(nil, PlacementRequest{JobID: "job-local", Pipeline: "pipe"}, at, policy)
	placementExplainSaveDecision(t, d, "job-local", localDec)
	localGot, err := d.explainPlacement("job-local")
	if err != nil {
		t.Fatal(err)
	}
	if localGot.PlacementDecision.Mode != "local_default" || localGot.PlacementDecision.Chosen != nil ||
		len(localGot.PlacementDecision.Candidates) != 0 {
		t.Fatalf("local decision = %+v", localGot.PlacementDecision)
	}

	// unplaceable with no fabricated scores for rejected hosts
	host := placementTestHost(at, PlacementHost{Name: "stale", Labels: []string{"zone"}, Seen: at.Add(-90 * time.Second)})
	unplaceDec := EvaluatePlacement([]PlacementHost{host}, PlacementRequest{JobID: "job-none", Pipeline: "pipe", RequiredLabels: []string{"zone"}}, at, policy)
	placementExplainSaveDecision(t, d, "job-none", unplaceDec)
	noneGot, err := d.explainPlacement("job-none")
	if err != nil {
		t.Fatal(err)
	}
	if noneGot.PlacementDecision.Mode != "unplaceable" || noneGot.PlacementDecision.Chosen != nil ||
		noneGot.PlacementDecision.WaitingReason == "" {
		t.Fatalf("unplaceable decision = %+v", noneGot.PlacementDecision)
	}
	if len(noneGot.PlacementDecision.RejectedCandidates) != 1 ||
		noneGot.PlacementDecision.RejectedCandidates[0].FailedConstraint != "stale_heartbeat" {
		t.Fatalf("unplaceable rejected = %+v", noneGot.PlacementDecision.RejectedCandidates)
	}
	for _, c := range noneGot.PlacementDecision.Candidates {
		if c.Eligible || c.TotalScore != nil || c.Factors != nil {
			t.Fatalf("rejected candidate fabricated a score: %+v", c)
		}
	}

	// stale/missing metrics: freshness exposes stale/unknown and never claims
	// measured values for the fallbacks.
	staleLink := placementTestHost(at, PlacementHost{
		Name: "stale-metrics", Labels: []string{"zone"},
		LinkBytesPerSec: 500 * placementTestMiB, MetricsReportedAt: at.Add(-120 * time.Second),
		CPUCapacityMillis: 8000, Health: "healthy", HealthReportedAt: at.Add(-120 * time.Second),
	})
	req := PlacementRequest{
		JobID: "job-stale", Pipeline: "pipe", RequiredLabels: []string{"zone"},
		InputFiles: []PlacementInputFile{{Digest: placementTestDigest("stale"), SizeBytes: placementTestMiB}},
	}
	staleDec := EvaluatePlacement([]PlacementHost{staleLink}, req, at, policy)
	placementExplainSaveDecision(t, d, "job-stale", staleDec)
	staleGot, err := d.explainPlacement("job-stale")
	if err != nil {
		t.Fatal(err)
	}
	ch := staleGot.PlacementDecision.Chosen
	if ch == nil || ch.Factors == nil {
		t.Fatalf("stale chosen = %+v", ch)
	}
	if ch.Factors.Transfer.RateSource != "default" || ch.Factors.Transfer.EstimateSource != "default" || !ch.Factors.Transfer.Stale {
		t.Fatalf("stale transfer = %+v", ch.Factors.Transfer)
	}
	if ch.Factors.Load.UnknownMetrics == nil || !containsTestString(ch.Factors.Load.UnknownMetrics, "cpu") {
		t.Fatalf("stale capacity unknown metrics = %+v", ch.Factors.Load)
	}
	if ch.Factors.Health.State != "unknown" || !ch.Factors.Health.Stale {
		t.Fatalf("stale health = %+v", ch.Factors.Health)
	}
	if ch.MetricsFreshness.CapacityStatus != "stale" || ch.MetricsFreshness.LinkStatus != "stale" ||
		ch.MetricsFreshness.CacheStatus != "disabled" {
		t.Fatalf("freshness = %+v", ch.MetricsFreshness)
	}
	if got := staleGot.PlacementDecision.MetricsFreshness; got == nil || got.LinkStatus != "stale" {
		t.Fatalf("decision freshness = %+v", got)
	}
}

func TestExplainPlacementAPIAndStructuredErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	dec, pinned := placementExplainDecisionExamples(t)
	placementExplainSaveDecision(t, d, "job-alpha", dec)
	placementExplainSaveDecision(t, d, "job-pin", pinned)

	// Legacy records have no placementDecision; queued jobs have not been
	// evaluated; malformed decisions are unknown.
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-legacy", Pipeline: "pipe", State: stateRunning,
		Worker: "worker-a", WorkerKind: "worker",
	})
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-queued", Pipeline: "pipe", State: stateQueued,
	})
	bad := dec
	bad.Mode = "mystery"
	placementExplainSaveDecision(t, d, "job-unknown", bad)

	// Register the worker with an address and a digest-bearing input; neither
	// may leak through the placement explain document.
	d.hosts.register("alpha", "10.9.9.9:9999", []string{"batch"}, nil)
	digest := placementTestDigest("alpha-file")

	mux := http.NewServeMux()
	d.registerExplainRoutes(mux)
	d.registerExplainPlacementRoutes(mux)
	get := func(path string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		var body map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s: invalid JSON %q: %v", path, rr.Body.String(), err)
		}
		return rr.Code, body
	}

	code, body := get("/api/v1/explain/placement/job-alpha")
	if code != http.StatusOK {
		t.Fatalf("placement GET status = %d body=%v", code, body)
	}
	for _, key := range []string{"schemaVersion", "jobId", "pipeline", "jobState", "placementDecision"} {
		if _, ok := body[key]; !ok {
			t.Fatalf("placement JSON missing %q: %v", key, body)
		}
	}
	pd, ok := body["placementDecision"].(map[string]any)
	if !ok {
		t.Fatalf("placementDecision type = %T", body["placementDecision"])
	}
	for _, key := range []string{
		"schemaVersion", "scoringPolicyVersion", "evaluatedAt", "mode", "constraints",
		"overrides", "weights", "chosen", "candidates", "rejectedCandidates", "tieBreak",
	} {
		if _, ok := pd[key]; !ok {
			t.Fatalf("placementDecision JSON missing %q: %v", key, pd)
		}
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "10.9.9.9") {
		t.Fatalf("placement explain leaked worker address: %s", raw)
	}
	if strings.Contains(string(raw), digest) {
		t.Fatalf("placement explain leaked input digest: %s", raw)
	}
	// Repeat request is byte-stable (stored decision, sorted candidates).
	req1 := httptest.NewRequest("GET", "/api/v1/explain/placement/job-alpha", nil)
	rr1 := httptest.NewRecorder()
	mux.ServeHTTP(rr1, req1)
	req2 := httptest.NewRequest("GET", "/api/v1/explain/placement/job-alpha", nil)
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, req2)
	if rr1.Body.String() != rr2.Body.String() {
		t.Fatalf("placement explain output is nondeterministic:\n%s\n%s", rr1.Body.String(), rr2.Body.String())
	}

	// Pinned decision exposes rejected host reason via API.
	code, body = get("/api/v1/explain/placement/job-pin")
	if code != http.StatusOK {
		t.Fatalf("pinned GET status = %d", code)
	}
	pd = body["placementDecision"].(map[string]any)
	rejected := pd["rejectedCandidates"].([]any)
	if len(rejected) != 1 || rejected[0].(map[string]any)["failedConstraint"] != "stale_heartbeat" {
		t.Fatalf("pinned rejectedCandidates = %v", rejected)
	}

	cases := []struct {
		path   string
		status int
		code   string
	}{
		{"/api/v1/explain/placement/ghost", http.StatusNotFound, client.PlacementExplainCodeJobNotFound},
		{"/api/v1/explain/placement/job-legacy", http.StatusConflict, client.PlacementExplainCodeLegacyJob},
		{"/api/v1/explain/placement/job-queued", http.StatusConflict, client.PlacementExplainCodeNoDecision},
		{"/api/v1/explain/placement/job-unknown", http.StatusInternalServerError, client.PlacementExplainCodeUnknown},
	}
	for _, tc := range cases {
		code, body := get(tc.path)
		if code != tc.status || body["code"] != tc.code || body["error"] == "" {
			t.Fatalf("GET %s = status %d body %v, want status %d code %s", tc.path, code, body, tc.status, tc.code)
		}
	}
}

func TestExplainPlacementErrorsDirect(t *testing.T) {
	d := newExplainTestDaemon(t)
	explainTestSaveJob(t, d, &jobRec{ID: "legacy", Pipeline: "p", State: stateRunning, Worker: "w", WorkerKind: "worker"})
	explainTestSaveJob(t, d, &jobRec{ID: "queued", Pipeline: "p", State: stateQueued})
	explainTestSaveJob(t, d, &jobRec{ID: "bad", Pipeline: "p", State: stateRunning, PlacementDecision: &PlacementDecision{SchemaVersion: 99, Mode: "worker"}})

	check := func(id string, status int, code string) {
		t.Helper()
		_, err := d.explainPlacement(id)
		if err == nil {
			t.Fatalf("explainPlacement(%q) succeeded, want %s", id, code)
		}
		var pe *placementExplainErr
		if !errors.As(err, &pe) || pe.status != status || pe.code != code {
			t.Fatalf("explainPlacement(%q) error = %+v, want status=%d code=%s", id, err, status, code)
		}
	}
	check("missing", http.StatusNotFound, client.PlacementExplainCodeJobNotFound)
	check("legacy", http.StatusConflict, client.PlacementExplainCodeLegacyJob)
	check("queued", http.StatusConflict, client.PlacementExplainCodeNoDecision)
	check("bad", http.StatusInternalServerError, client.PlacementExplainCodeUnknown)
}

func TestDaemonJobPlacerPersistsPlacementDecision(t *testing.T) {
	at := placementTestClock()
	d := newExplainTestDaemon(t)
	d.hosts = newHostRegistry(30 * time.Second)
	d.hosts.now = func() time.Time { return at }
	d.hosts.register("worker-a", "10.0.0.1:9000", []string{"batch"}, nil)
	d.hosts.register("worker-b", "10.0.0.2:9000", []string{"batch"}, nil)

	pl := pipelineRec{Pipeline: client.Pipeline{
		Name:      "pipe",
		Transform: &client.Transform{Image: "alpine"},
		Placement: "batch",
	}}
	rec := &jobRec{ID: "job-placed", Pipeline: "pipe", State: stateRunning, Started: now()}
	rj := &runningJob{pipeline: "pipe", cancelCh: make(chan struct{})}
	place := daemonJobPlacer{d: d}.Place(pl, rj, rec)
	if place.Host == nil || place.Host.Name != "worker-a" {
		t.Fatalf("placement host = %+v", place.Host)
	}
	if place.Release != nil {
		place.Release()
	}
	if rec.PlacementDecision == nil || rec.PlacementDecision.Mode != "worker" ||
		rec.PlacementDecision.Chosen == nil || rec.PlacementDecision.Chosen.Name != "worker-a" ||
		len(rec.PlacementDecision.Candidates) != 2 {
		t.Fatalf("recorded placement decision = %+v", rec.PlacementDecision)
	}
	loaded, err := d.loadJobRec("job-placed")
	if err != nil {
		t.Fatalf("load persisted job: %v", err)
	}
	if loaded.PlacementDecision == nil || loaded.PlacementDecision.Chosen == nil ||
		loaded.PlacementDecision.Chosen.Name != "worker-a" {
		t.Fatalf("persisted placement decision = %+v", loaded.PlacementDecision)
	}
	explained, err := d.explainPlacement("job-placed")
	if err != nil {
		t.Fatalf("explain persisted placement: %v", err)
	}
	a, _ := json.Marshal(loaded.PlacementDecision)
	b, _ := json.Marshal(explained.PlacementDecision)
	if string(a) != string(b) {
		t.Fatalf("explain does not match persisted dispatch decision:\n%s\n%s", a, b)
	}

	// Unconstrained jobs record local_default on the same path.
	local := &jobRec{ID: "job-local", Pipeline: "pipe", State: stateRunning, Started: now()}
	localPl := pipelineRec{Pipeline: client.Pipeline{Name: "pipe", Transform: &client.Transform{Image: "alpine"}}}
	localPlace := daemonJobPlacer{d: d}.Place(localPl, rj, local)
	if localPlace.Host != nil {
		t.Fatalf("local job got a worker host: %+v", localPlace.Host)
	}
	if local.PlacementDecision == nil || local.PlacementDecision.Mode != "local_default" {
		t.Fatalf("local placement decision = %+v", local.PlacementDecision)
	}
	if localLoaded, err := d.loadJobRec("job-local"); err != nil || localLoaded.PlacementDecision == nil {
		t.Fatalf("local decision not persisted: rec=%+v err=%v", localLoaded, err)
	}

	// Unplaceable job records the deterministic waiting decision before cancel.
	unplacePl := pipelineRec{Pipeline: client.Pipeline{Name: "pipe", Transform: &client.Transform{Image: "alpine"}, Placement: "missing"}}
	unplace := &jobRec{ID: "job-unplace", Pipeline: "pipe", State: stateRunning, Started: now()}
	cancelled := &runningJob{pipeline: "pipe", cancelCh: make(chan struct{})}
	close(cancelled.cancelCh)
	unplacePlace := daemonJobPlacer{d: d}.Place(unplacePl, cancelled, unplace)
	if !unplacePlace.Cancelled {
		t.Fatalf("unplaceable job should cancel, got %+v", unplacePlace)
	}
	if unplace.PlacementDecision == nil || unplace.PlacementDecision.Mode != "unplaceable" ||
		unplace.PlacementDecision.WaitingReason == "" {
		t.Fatalf("unplaceable decision = %+v", unplace.PlacementDecision)
	}
	if _, err := d.explainPlacement("job-unplace"); err != nil {
		t.Fatalf("explain unplaceable persisted decision: %v", err)
	}
}
