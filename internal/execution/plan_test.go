package execution

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

const testPlanDigest = "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

func testPlanPipeline() client.Pipeline {
	return client.Pipeline{
		Name:         "orders",
		OutputBranch: "main",
		Parallelism:  &client.Parallelism{Constant: 2},
		ChunkSpec:    &client.ChunkSpec{SizeBytes: 1024},
		MaxQueueSize: 4,
		Autoscaling:  true,
		Placement:    "gpu-pool",
		Transform: &client.Transform{
			Image: "registry.example/orders:1.0",
			Cmd:   []string{"sh", "-c", "process-orders"},
			Env: map[string]string{
				"API_TOKEN": "super-secret-token-value",
				"MODE":      "production",
			},
			Secrets: []client.SecretMount{{
				Name:      "db-password",
				Key:       "secret-key-material",
				MountPath: "/sandman/secrets/private",
				EnvVar:    "DB_PASSWORD",
			}},
			Workdir:          "/work",
			User:             "1000",
			AcceptReturnCode: 2,
			DatumTries:       3,
			DatumTimeout:     "30s",
			JobTimeout:       "10m",
			ResourceRequests: &client.ResourceRequests{Memory: "256M", CPU: 0.5, Disk: "1G", GPU: 1},
			ResourceLimits:   &client.ResourceLimits{Memory: "512M", CPU: 1},
		},
		Input: &client.Input{Cross: []client.Input{
			{Name: "orders", Repo: "orders", Branch: "main", Glob: "/*.json"},
			{Name: "rates", Repo: "rates", Branch: "main", Glob: "/*.json"},
		}},
	}
}

func testPlanBindings() []Binding {
	return []Binding{
		{Path: []int{0}, Key: "orders", Name: "orders", Repo: "orders", Branch: "main", Commit: "c-orders-1"},
		{Path: []int{1}, Key: "rates", Name: "rates", Repo: "rates", Branch: "main", Commit: "c-rates-1"},
	}
}

func testBuildInput(mode PlanMode) BuildInput {
	p := testPlanPipeline()
	in := BuildInput{
		Pipeline:        p,
		PipelineVersion: 3,
		SpecCommit:      "spec-commit-abc123",
		Bindings:        testPlanBindings(),
	}
	switch mode {
	case ModeReplay:
		in.ImageDigest = planStringPtr(testPlanDigest)
		in.ReplayOf = "job-orig-1"
	case ModeFailedOnly:
		in.ImageDigest = planStringPtr(testPlanDigest)
		in.ReplayOf = "job-orig-1"
		in.ReplayOnlyDatums = []string{"d-b", "d-a"}
	case ModeBackfill:
		in.ImageDigest = planStringPtr(testPlanDigest)
		in.OutputBranch = "backfill-dest"
		in.BackfillID = "bf-42"
	case ModeSpout:
		in.Pipeline.Input = nil
		in.Pipeline.OutputBranch = "spout-out"
		in.Bindings = nil
	case ModeService:
		// Service jobs are created without a head binding; the builder
		// freezes complete explicitly-empty leaf bindings.
		in.Bindings = nil
	}
	return in
}

func planStringPtr(s string) *string { return &s }

func TestPlanRoundTripIdentityAndDeterminism(t *testing.T) {
	for _, mode := range SupportedModes() {
		t.Run(string(mode), func(t *testing.T) {
			in := testBuildInput(mode)
			p, err := BuildPlan(mode, in)
			if err != nil {
				t.Fatalf("BuildPlan: %v", err)
			}
			if err := p.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			b1, err := json.Marshal(p)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			b2, err := json.Marshal(p)
			if err != nil {
				t.Fatalf("Marshal second: %v", err)
			}
			if string(b1) != string(b2) {
				t.Fatalf("serialization not deterministic:\n%s\n%s", b1, b2)
			}
			got, err := ParsePlan(b1)
			if err != nil {
				t.Fatalf("ParsePlan: %v", err)
			}
			if !reflect.DeepEqual(got, p) {
				t.Fatalf("round trip changed plan:\n got %#v\nwant %#v", got, p)
			}
			again, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("Marshal parsed: %v", err)
			}
			if string(again) != string(b1) {
				t.Fatalf("parsed plan re-serialized differently:\n%s\n%s", again, b1)
			}
			if got.IdentityHash() != p.IdentityHash() || len(p.IdentityHash()) != 64 {
				t.Fatalf("identity hash mismatch or bad length: %q vs %q", got.IdentityHash(), p.IdentityHash())
			}
			// Rebuilding the same intent yields the same content identity.
			p2, err := BuildPlan(mode, testBuildInput(mode))
			if err != nil {
				t.Fatalf("BuildPlan second: %v", err)
			}
			if p2.IdentityHash() != p.IdentityHash() {
				t.Fatalf("identical builds produced different hashes: %s vs %s", p2.IdentityHash(), p.IdentityHash())
			}
		})
	}
}

func TestPlanBuildersFreezeCallerStateAndCloneIsDeep(t *testing.T) {
	in := testBuildInput(ModeNormal)
	p, err := BuildNormalPlan(in)
	if err != nil {
		t.Fatalf("BuildNormalPlan: %v", err)
	}
	beforeHash := p.IdentityHash()

	// Mutating every caller-owned container after the build must not change
	// the plan or its identity.
	in.Pipeline.Input.Cross[0].Repo = "mutated"
	in.Pipeline.Transform.Env["API_TOKEN"] = "mutated"
	in.Pipeline.Transform.Cmd[0] = "mutated"
	in.Bindings[0].Commit = "mutated"
	in.Bindings[0].Path[0] = 99
	in.Pipeline.Parallelism.Constant = 99
	if in.ImageDigest != nil {
		t.Fatal("fixture unexpectedly mutated shared digest pointer")
	}
	if p.IdentityHash() != beforeHash {
		t.Fatalf("plan changed after caller mutation: %s vs %s", p.IdentityHash(), beforeHash)
	}
	if p.Input.Cross[0].Repo != "orders" || p.Bindings[0].Commit != "c-orders-1" || p.Transform.Cmd[0] != "sh" {
		t.Fatalf("plan captured mutable caller state: %#v %#v %#v", p.Input.Cross[0], p.Bindings[0], p.Transform.Cmd)
	}

	// A Clone is independent in both directions.
	cp := p.Clone()
	if !reflect.DeepEqual(cp, p) {
		t.Fatalf("clone differs from plan")
	}
	cp.Input.Cross[0].Repo = "changed-in-clone"
	cp.Bindings[0].Commit = "changed-in-clone"
	cp.Bindings[0].Path[0] = 7
	cp.Resources.Parallelism.Constant = 7
	cp.Transform.EnvNames[0] = "CHANGED"
	cp.Transform.Cmd[0] = "changed"
	if p.IdentityHash() != beforeHash {
		t.Fatalf("mutating clone changed original hash: %s vs %s", p.IdentityHash(), beforeHash)
	}
	if p.Input.Cross[0].Repo != "orders" {
		t.Fatalf("mutating clone changed original input")
	}
}

func TestPlanRejectsUnknownFieldsTrailingDataAndBadSchema(t *testing.T) {
	p, err := BuildNormalPlan(testBuildInput(ModeNormal))
	if err != nil {
		t.Fatalf("BuildNormalPlan: %v", err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	t.Run("unknown field", func(t *testing.T) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["unexpectedField"] = true
		b, _ := json.Marshal(m)
		_, err := ParsePlan(b)
		if err == nil || !strings.Contains(err.Error(), `unknown field "unexpectedField"`) {
			t.Fatalf("err = %v, want unknown-field error", err)
		}
	})
	t.Run("trailing data", func(t *testing.T) {
		_, err := ParsePlan(append(append([]byte{}, raw...), []byte(` {"mode":"normal"}`)...))
		if err == nil || !strings.Contains(err.Error(), "trailing") {
			t.Fatalf("err = %v, want trailing-data error", err)
		}
	})
	t.Run("unsupported schema version", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["schemaVersion"] = PlanSchemaVersion + 1
		b, _ := json.Marshal(m)
		_, err := ParsePlan(b)
		if err == nil || !strings.Contains(err.Error(), "schemaVersion 2 is unsupported") {
			t.Fatalf("err = %v, want unsupported schema error", err)
		}
	})
	t.Run("empty document", func(t *testing.T) {
		if _, err := ParsePlan(nil); err == nil {
			t.Fatal("ParsePlan(nil) succeeded")
		}
	})
	t.Run("unknown mode", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["mode"] = "mystery"
		b, _ := json.Marshal(m)
		_, err := ParsePlan(b)
		if err == nil || !strings.Contains(err.Error(), `mode "mystery" is unsupported`) {
			t.Fatalf("err = %v, want unknown-mode error", err)
		}
	})
	t.Run("null bindings", func(t *testing.T) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		m["bindings"] = nil
		b, _ := json.Marshal(m)
		_, err := ParsePlan(b)
		if err == nil || !strings.Contains(err.Error(), "bindings must be a non-null array") {
			t.Fatalf("err = %v, want null-bindings error", err)
		}
	})
}

func TestPlanValidationRules(t *testing.T) {
	base, err := BuildNormalPlan(testBuildInput(ModeNormal))
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
	replayBase, err := BuildReplayPlan(testBuildInput(ModeReplay))
	if err != nil {
		t.Fatalf("replay fixture: %v", err)
	}
	failedBase, err := BuildFailedOnlyPlan(testBuildInput(ModeFailedOnly))
	if err != nil {
		t.Fatalf("failed-only fixture: %v", err)
	}
	backfillBase, err := BuildBackfillPlan(testBuildInput(ModeBackfill))
	if err != nil {
		t.Fatalf("backfill fixture: %v", err)
	}
	serviceBase, err := BuildServicePlan(testBuildInput(ModeService))
	if err != nil {
		t.Fatalf("service fixture: %v", err)
	}
	spoutBase, err := BuildSpoutPlan(testBuildInput(ModeSpout))
	if err != nil {
		t.Fatalf("spout fixture: %v", err)
	}

	cases := []struct {
		name string
		plan Plan
		want string
	}{
		{"missing pipeline", func() Plan { p := base; p.Pipeline = " "; return p }(), "pipeline is required"},
		{"missing version", func() Plan { p := base; p.PipelineVersion = 0; return p }(), "pipelineVersion 0 must be positive"},
		{"missing spec commit", func() Plan { p := base; p.SpecCommit = ""; return p }(), "specCommit is required"},
		{"missing output branch", func() Plan { p := base; p.OutputBranch = " "; return p }(), "outputBranch is required"},
		{"bad digest shape", func() Plan { p := base; p.ImageDigest = planStringPtr("not-a-digest"); return p }(), "imageDigest must be a valid"},
		{"empty digest string", func() Plan { p := base; p.ImageDigest = planStringPtr(""); return p }(), "imageDigest must be a valid"},
		{"bindings out of order", func() Plan {
			p := base
			p.Bindings = []Binding{base.Bindings[1], base.Bindings[0]}
			return p
		}(), "input declaration order"},
		{"bindings wrong watched branch", func() Plan {
			p := base
			p.Bindings = cloneBindings(base.Bindings)
			p.Bindings[0].Branch = "other"
			return p
		}(), "watches orders/other, input declares orders/main"},
		{"normal missing input", func() Plan { p := base; p.Input = nil; return p }(), "normal plan requires an input declaration"},
		{"historical egress enabled", func() Plan {
			p := replayBase
			p.SideEffects.Egress = true
			return p
		}(), "must disable egress, downstream, liveDedup, stats, and health side effects"},
		{"historical cache live", func() Plan {
			p := replayBase
			p.CachePolicy.Mode = CachePolicyLive
			return p
		}(), `cachePolicy.mode "live" must be "isolated-historical"`},
		{"historical namespace wrong", func() Plan {
			p := backfillBase
			p.CachePolicy.Namespace = "wrong-ns"
			return p
		}(), `cachePolicy.namespace "wrong-ns" must be "backfill-bf-42"`},
		{"replay missing replayOf", func() Plan { p := replayBase; p.ReplayOf = ""; return p }(), "replay plan requires replayOf"},
		{"replay wrong branch", func() Plan { p := replayBase; p.OutputBranch = "main"; return p }(), "must be the linked replay branch"},
		{"replay missing digest", func() Plan { p := replayBase; p.ImageDigest = nil; return p }(), "replay plan requires a pinned imageDigest"},
		{"replay has only datums", func() Plan { p := replayBase; p.ReplayOnlyDatums = []string{"d1"}; return p }(), "replay plan must not set replayOnlyDatums"},
		{"failed-only empty selection", func() Plan { p := failedBase; p.ReplayOnlyDatums = []string{}; return p }(), "failed-only plan requires a non-empty replayOnlyDatums selection"},
		{"failed-only duplicate selection", func() Plan {
			p := failedBase
			p.ReplayOnlyDatums = []string{"d-a", "d-a"}
			return p
		}(), "replayOnlyDatums contains duplicate value"},
		{"failed-only unsorted selection", func() Plan {
			p := failedBase
			p.ReplayOnlyDatums = []string{"d-b", "d-a"}
			return p
		}(), "replayOnlyDatums must be sorted"},
		{"failed-only missing digest", func() Plan { p := failedBase; p.ImageDigest = nil; return p }(), "failed-only plan requires a pinned imageDigest"},
		{"backfill missing id", func() Plan { p := backfillBase; p.BackfillID = ""; return p }(), "backfill plan requires backfillId"},
		{"backfill empty binding commit", func() Plan {
			p := backfillBase
			p.Bindings = cloneBindings(p.Bindings)
			p.Bindings[0].Commit = ""
			return p
		}(), "backfill plan binding orders has no commit"},
		{"backfill set replayOf", func() Plan { p := backfillBase; p.ReplayOf = "x"; return p }(), "backfill plan must not set replayOf"},
		{"manual downstream enabled", func() Plan {
			p, _ := BuildManualPlan(testBuildInput(ModeManual))
			p.SideEffects.Downstream = true
			return p
		}(), "sideEffects"},
		{"live no live dedup", func() Plan { p := base; p.SideEffects.LiveDedup = false; return p }(), "requires liveDedup=true"},
		{"live cache namespace", func() Plan { p := base; p.CachePolicy.Namespace = "x"; return p }(), "must not set cachePolicy.namespace"},
		{"service cache live", func() Plan { p := serviceBase; p.CachePolicy.Mode = CachePolicyLive; return p }(), `cachePolicy.mode "live" must be "none"`},
		{"spout declares input", func() Plan { p := spoutBase; p.Input = cloneInput(testPlanPipeline().Input); return p }(), "spout plan must not declare an input"},
		{"spout extra bindings", func() Plan { p := spoutBase; p.Bindings = []Binding{{Key: "x"}}; return p }(), "spout plan must have no input bindings"},
		{"service input extra bindings", func() Plan {
			p := serviceBase
			p.Input = nil
			p.Bindings = []Binding{{Key: "x"}}
			return p
		}(), "service plan with no input must have no bindings"},
		{"negative parallelism", func() Plan {
			p := base
			p.Resources.Parallelism = &client.Parallelism{Constant: -1}
			return p
		}(), "parallelism.constant -1 must not be negative"},
		{"parallelism both set", func() Plan {
			p := base
			p.Resources.Parallelism = &client.Parallelism{Constant: 1, Coefficient: 0.5}
			return p
		}(), "must not set both constant and coefficient"},
		{"negative queue", func() Plan { p := base; p.Resources.MaxQueueSize = -1; return p }(), "maxQueueSize -1 must not be negative"},
		{"negative gpu", func() Plan {
			p := base
			p.Resources.Requests = &client.ResourceRequests{GPU: -1}
			return p
		}(), "requests.gpu -1 must not be negative"},
		{"negative transform tries", func() Plan { p := base; p.Transform.DatumTries = -1; return p }(), "transform.datumTries -1 must not be negative"},
		{"unsorted env names", func() Plan { p := base; p.Transform.EnvNames = []string{"MODE", "API_TOKEN"}; return p }(), "transform.envNames must be sorted"},
		{"duplicate secret names", func() Plan {
			p := base
			p.Transform.SecretNames = []string{"db-password", "db-password"}
			return p
		}(), "transform.secretNames contains duplicate value"},
		{"missing transform hash", func() Plan { p := base; p.Transform.Hash = ""; return p }(), "transform.hash is required"},
		{"unsupported schema version", func() Plan { p := base; p.SchemaVersion = 0; return p }(), "schemaVersion 0 is unsupported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.plan.Validate()
			if err == nil {
				t.Fatalf("Validate succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.want)
			}
			if _, merr := json.Marshal(tc.plan); merr == nil {
				t.Fatal("marshaling an invalid plan succeeded")
			}
		})
	}
}

func TestPlanBuilderErrorsAndNoSecretLeak(t *testing.T) {
	t.Run("unknown mode", func(t *testing.T) {
		_, err := BuildPlan("mystery", testBuildInput(ModeNormal))
		if err == nil || !strings.Contains(err.Error(), `unsupported mode "mystery"`) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing transform", func(t *testing.T) {
		in := testBuildInput(ModeNormal)
		in.Pipeline.Transform = nil
		_, err := BuildNormalPlan(in)
		if err == nil || !strings.Contains(err.Error(), "pipeline transform is required") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing bindings", func(t *testing.T) {
		in := testBuildInput(ModeNormal)
		in.Bindings = nil
		_, err := BuildNormalPlan(in)
		if err == nil || !strings.Contains(err.Error(), "input bindings have 0 entries, want 2 input sides") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("backfill destination conflicts normal", func(t *testing.T) {
		in := testBuildInput(ModeBackfill)
		in.OutputBranch = "main"
		_, err := BuildBackfillPlan(in)
		if err == nil || !strings.Contains(err.Error(), `destination branch "main" conflicts with pipeline normal output branch "main"`) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("backfill missing destination", func(t *testing.T) {
		in := testBuildInput(ModeBackfill)
		in.OutputBranch = ""
		_, err := BuildBackfillPlan(in)
		if err == nil || !strings.Contains(err.Error(), "outputBranch is required") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("replay missing digest", func(t *testing.T) {
		in := testBuildInput(ModeReplay)
		in.ImageDigest = nil
		_, err := BuildReplayPlan(in)
		if err == nil || !strings.Contains(err.Error(), "replay plan requires a pinned imageDigest") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("failed-only missing selection", func(t *testing.T) {
		in := testBuildInput(ModeFailedOnly)
		in.ReplayOnlyDatums = nil
		_, err := BuildFailedOnlyPlan(in)
		if err == nil || !strings.Contains(err.Error(), "failed-only plan requires a non-empty replayOnlyDatums selection") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("spout declares input", func(t *testing.T) {
		in := testBuildInput(ModeSpout)
		in.Pipeline.Input = testPlanPipeline().Input
		_, err := BuildSpoutPlan(in)
		if err == nil || !strings.Contains(err.Error(), "spout plan must not declare an input") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("errors never contain transform secrets", func(t *testing.T) {
		in := testBuildInput(ModeNormal)
		in.Pipeline.Transform.Env["API_TOKEN"] = "super-secret-token-value"
		in.Pipeline.Transform.Secrets[0].Key = "secret-key-material"
		in.SpecCommit = ""
		_, err := BuildNormalPlan(in)
		if err == nil {
			t.Fatal("expected validation error")
		}
		for _, secret := range []string{"super-secret-token-value", "secret-key-material", "/sandman/secrets/private"} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret material %q: %v", secret, err)
			}
		}
	})
}

func TestPlanExecutionRequestAndSideEffectConversion(t *testing.T) {
	p, err := BuildNormalPlan(testBuildInput(ModeNormal))
	if err != nil {
		t.Fatalf("BuildNormalPlan: %v", err)
	}
	req := p.ExecutionRequest()
	if req.BindingVersion != BindingsVersion || len(req.Bindings) != 2 || len(req.InputCommits) != 2 {
		t.Fatalf("request = %+v", req)
	}
	if req.InputCommits[0] != "c-orders-1" || req.InputCommits[1] != "c-rates-1" {
		t.Fatalf("input commits = %v", req.InputCommits)
	}
	if _, err := (Request{Input: req.Input, BindingVersion: req.BindingVersion, Bindings: req.Bindings}).ResolveBindings(nil); err != nil {
		// ResolveBindings returns a copy; this only ensures the projection is
		// a valid execution request without consulting any commit source.
		t.Fatalf("projected request rejected: %v", err)
	}
	// Mutating the returned request cannot affect the plan.
	req.Bindings[0].Commit = "changed"
	if p.Bindings[0].Commit != "c-orders-1" {
		t.Fatalf("request projection exposed plan bindings")
	}

	live, err := BuildNormalPlan(testBuildInput(ModeNormal))
	if err != nil {
		t.Fatal(err)
	}
	lp := live.ClientSideEffectPolicy()
	if err := lp.Validate(); err != nil {
		t.Fatalf("live policy invalid: %v", err)
	}
	if lp.Historical || !lp.EgressEnabled || !lp.DownstreamEnabled || !lp.StatsEnabled || !lp.PipelineStateMutationsEnabled || lp.DedupMode != client.DedupModeLive {
		t.Fatalf("live policy = %+v", lp)
	}
	replay, err := BuildReplayPlan(testBuildInput(ModeReplay))
	if err != nil {
		t.Fatal(err)
	}
	rp := replay.ClientSideEffectPolicy()
	if err := rp.Validate(); err != nil {
		t.Fatalf("historical policy invalid: %v", err)
	}
	if !rp.Historical || !rp.OutputBranchIsolated || rp.OutputBranch != "replay-job-orig-1" || rp.EgressEnabled || rp.StatsEnabled || rp.DownstreamEnabled || rp.PipelineStateMutationsEnabled || rp.DedupMode != client.DedupModeIsolated {
		t.Fatalf("historical policy = %+v", rp)
	}
	if p.Resources.MaxQueueSize != 4 || !p.Resources.Autoscaling || p.Resources.Placement != "gpu-pool" || p.Resources.Parallelism == nil || p.Resources.Parallelism.Constant != 2 || p.Resources.ChunkSpec == nil || p.Resources.ChunkSpec.SizeBytes != 1024 {
		t.Fatalf("resources = %+v", p.Resources)
	}
	if p.Resources.Requests == nil || p.Resources.Requests.GPU != 1 || p.Resources.Limits == nil || p.Resources.Limits.CPU != 1 {
		t.Fatalf("resource requests/limits = %+v %+v", p.Resources.Requests, p.Resources.Limits)
	}
}
