package execution

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

// TestPlanGoldenShapes locks the schema-version-1 JSON shape and defaults for
// every execution mode. The golden files are the contract consumed by later
// wiring and by the ADR; a field addition, rename, type change, default
// change, or ordering change fails here.
func TestPlanGoldenShapes(t *testing.T) {
	for _, mode := range SupportedModes() {
		t.Run(string(mode), func(t *testing.T) {
			plan, err := BuildPlan(mode, testBuildInput(mode))
			if err != nil {
				t.Fatalf("BuildPlan: %v", err)
			}
			got, err := json.MarshalIndent(plan, "", "  ")
			if err != nil {
				t.Fatalf("MarshalIndent: %v", err)
			}
			got = append(got, '\n')

			path := filepath.Join("testdata", "plan-"+string(mode)+".json")
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v\nactual output:\n%s", path, err, got)
			}
			if string(got) != string(want) {
				t.Fatalf("golden mismatch for %s:\n--- got ---\n%s\n--- want ---\n%s", mode, got, want)
			}

			parsed, err := ParsePlan(want)
			if err != nil {
				t.Fatalf("ParsePlan(golden): %v", err)
			}
			if !reflect.DeepEqual(parsed, plan) {
				t.Fatalf("golden round trip changed plan for %s", mode)
			}
			if parsed.IdentityHash() != plan.IdentityHash() {
				t.Fatalf("golden identity hash mismatch for %s: %s vs %s", mode, parsed.IdentityHash(), plan.IdentityHash())
			}
		})
	}
}

// TestPlanSecretRedaction locks the plan's no-secret-material contract across
// every mode: environment values, secret keys, mount paths, pod specs, and
// stdin data never appear in the serialized plan or in parse/build errors.
func TestPlanSecretRedaction(t *testing.T) {
	in := testBuildInput(ModeNormal)
	in.Pipeline.Transform.Env = map[string]string{
		"Z_LAST":    "env-value-z",
		"API_TOKEN": "super-secret-token-value",
		"A_FIRST":   "env-value-a",
		"EMPTY_VAL": "",
	}
	in.Pipeline.Transform.Stdin = []string{"stdin-secret-line"}
	in.Pipeline.Transform.ErrCmd = []string{"sh", "-c", "err-secret-cmd"}
	in.Pipeline.Transform.ErrStdin = []string{"err-stdin-secret"}
	in.Pipeline.Transform.PodSpec = `{"env":{"POD_SECRET_VALUE":"pod-secret-value"}}`
	in.Pipeline.Transform.PodPatch = `[{"op":"add","path":"/env","value":"patch-secret-value"}]`
	in.Pipeline.Transform.Secrets = []client.SecretMount{
		{Name: "db-password", Key: "secret-key-material", MountPath: "/sandman/secrets/private", EnvVar: "DB_PASSWORD"},
		{Name: "tls-cert", Key: "mount-secret-key", MountPath: "/sandman/mount-secret-path", EnvVar: "TLS_KEY"},
	}

	plan, err := BuildNormalPlan(in)
	if err != nil {
		t.Fatalf("BuildNormalPlan: %v", err)
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	text := string(raw)
	forbidden := []string{
		"super-secret-token-value",
		"env-value-z",
		"env-value-a",
		"stdin-secret-line",
		"err-secret-cmd",
		"err-stdin-secret",
		"pod-secret-value",
		"patch-secret-value",
		"secret-key-material",
		"/sandman/secrets/private",
		"mount-secret-path",
	}
	for _, secret := range forbidden {
		if strings.Contains(text, secret) {
			t.Fatalf("serialized plan leaked secret material %q:\n%s", secret, raw)
		}
	}
	if !reflect.DeepEqual(plan.Transform.EnvNames, []string{"API_TOKEN", "A_FIRST", "EMPTY_VAL", "Z_LAST"}) {
		t.Fatalf("envNames = %v, want sorted declared names only", plan.Transform.EnvNames)
	}
	if !reflect.DeepEqual(plan.Transform.SecretNames, []string{"db-password", "tls-cert"}) {
		t.Fatalf("secretNames = %v", plan.Transform.SecretNames)
	}
	if !reflect.DeepEqual(plan.Transform.SecretEnvNames, []string{"DB_PASSWORD", "TLS_KEY"}) {
		t.Fatalf("secretEnvNames = %v", plan.Transform.SecretEnvNames)
	}
	if plan.Transform.Hash == "" || len(plan.Transform.Hash) != 64 {
		t.Fatalf("transform hash = %q, want 64-hex digest", plan.Transform.Hash)
	}

	// The hash identifies the full transform (including env values) without
	// exposing them: changing a value changes the identity but never the text.
	baseHash := plan.IdentityHash()
	in.Pipeline.Transform.Env["API_TOKEN"] = "different-secret-value"
	changed, err := BuildNormalPlan(in)
	if err != nil {
		t.Fatalf("BuildNormalPlan changed: %v", err)
	}
	if changed.IdentityHash() == baseHash {
		t.Fatal("changing a transform env value did not change plan identity")
	}
	if changed.Transform.Hash == plan.Transform.Hash {
		t.Fatal("changing a transform env value did not change the transform hash")
	}
	gotT, wantT := changed.Transform, plan.Transform
	gotT.Hash, wantT.Hash = "", ""
	if !reflect.DeepEqual(gotT, wantT) {
		t.Fatalf("redacted transform fields changed with env value: %+v vs %+v", gotT, wantT)
	}

	// Parse and validation errors never echo secret material.
	bad := plan.Clone()
	bad.SpecCommit = ""
	if _, err := json.Marshal(bad); err == nil {
		t.Fatal("marshaling invalid plan succeeded")
	} else {
		for _, secret := range forbidden {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret %q: %v", secret, err)
			}
		}
	}
	corrupt := strings.Replace(text, `"pipeline":"orders"`, `"pipeline":"orders","unexpected":"super-secret-token-value"`, 1)
	if _, err := ParsePlan([]byte(corrupt)); err == nil {
		t.Fatal("ParsePlan accepted unknown field")
	} else if strings.Contains(err.Error(), "super-secret-token-value") {
		t.Fatalf("parse error echoed document content: %v", err)
	}
}

// TestPlanSummaryDerivesFromPlanData ensures the human view renders the same
// mode/branch/policy data as the JSON contract and never secret material.
func TestPlanSummaryDerivesFromPlan(t *testing.T) {
	plan, err := BuildReplayPlan(testBuildInput(ModeReplay))
	if err != nil {
		t.Fatalf("BuildReplayPlan: %v", err)
	}
	got := plan.Summary()
	want := "mode=replay pipeline=orders version=3 specCommit=spec-commit-abc123 imageDigest=" + testPlanDigest +
		" outputBranch=replay-job-orig-1 cachePolicy=isolated-historical bindings=2 egress=false downstream=false liveDedup=false stats=false health=false"
	if got != want {
		t.Fatalf("Summary() = %q, want %q", got, want)
	}
	for _, secret := range []string{"super-secret-token-value", "secret-key-material", "/sandman/secrets/private"} {
		if strings.Contains(got, secret) {
			t.Fatalf("Summary leaked secret material %q: %q", secret, got)
		}
	}
}

// TestPlanModeDefaults locks each mode's policy defaults independently of the
// golden files, so the defaults are asserted as behavior rather than only as
// bytes.
func TestPlanModeDefaults(t *testing.T) {
	want := map[PlanMode]struct {
		historical bool
		side       SideEffects
		cache      string
		namespace  string
		output     string
	}{
		ModeNormal:      {false, SideEffects{Egress: true, Downstream: true, LiveDedup: true, Stats: true, Health: true}, CachePolicyLive, "", "main"},
		ModeManual:      {false, SideEffects{Egress: true, Downstream: false, LiveDedup: true, Stats: true, Health: true}, CachePolicyLive, "", "main"},
		ModeTransaction: {false, SideEffects{Egress: true, Downstream: true, LiveDedup: true, Stats: true, Health: true}, CachePolicyLive, "", "main"},
		ModeReplay:      {true, SideEffects{}, CachePolicyIsolatedHistorical, "replay-job-orig-1", "replay-job-orig-1"},
		ModeFailedOnly:  {true, SideEffects{}, CachePolicyIsolatedHistorical, "replay-job-orig-1", "replay-job-orig-1"},
		ModeBackfill:    {true, SideEffects{}, CachePolicyIsolatedHistorical, "backfill-bf-42", "backfill-dest"},
		ModeService:     {false, SideEffects{Egress: false, Downstream: false, LiveDedup: true, Stats: false, Health: true}, CachePolicyNone, "", "main"},
		ModeSpout:       {false, SideEffects{Egress: false, Downstream: true, LiveDedup: true, Stats: false, Health: true}, CachePolicyNone, "", "spout-out"},
	}
	for _, mode := range SupportedModes() {
		t.Run(string(mode), func(t *testing.T) {
			w, ok := want[mode]
			if !ok {
				t.Fatalf("no default expectation for mode %s", mode)
			}
			plan, err := BuildPlan(mode, testBuildInput(mode))
			if err != nil {
				t.Fatalf("BuildPlan: %v", err)
			}
			if plan.Mode.Historical() != w.historical {
				t.Fatalf("Historical() = %t, want %t", plan.Mode.Historical(), w.historical)
			}
			if plan.CachePolicy.Mode != w.cache || plan.CachePolicy.Namespace != w.namespace {
				t.Fatalf("cachePolicy = %+v, want mode=%s namespace=%q", plan.CachePolicy, w.cache, w.namespace)
			}
			if plan.SideEffects != w.side {
				t.Fatalf("sideEffects = %+v, want %+v", plan.SideEffects, w.side)
			}
			if plan.OutputBranch != w.output {
				t.Fatalf("outputBranch = %q, want %q", plan.OutputBranch, w.output)
			}
			if w.historical && plan.ImageDigest == nil {
				t.Fatal("historical plan has no imageDigest")
			}
			if !w.historical && mode != ModeSpout && plan.ImageDigest != nil {
				t.Fatalf("live plan imageDigest = %v, want explicit unknown nil", *plan.ImageDigest)
			}
			if w.historical {
				if err := plan.ClientSideEffectPolicy().Validate(); err != nil {
					t.Fatalf("historical client policy invalid: %v", err)
				}
			} else if err := plan.ClientSideEffectPolicy().Validate(); err != nil {
				t.Fatalf("live client policy invalid: %v", err)
			}
		})
	}
}

// TestPlanFailedOnlySortsSelection ensures the builder canonicalizes the
// datum selection order deterministically before hashing/validation.
func TestPlanFailedOnlySortsSelection(t *testing.T) {
	in := testBuildInput(ModeFailedOnly)
	in.ReplayOnlyDatums = []string{"d-z", "d-a", "d-m"}
	plan, err := BuildFailedOnlyPlan(in)
	if err != nil {
		t.Fatalf("BuildFailedOnlyPlan: %v", err)
	}
	if !reflect.DeepEqual(plan.ReplayOnlyDatums, []string{"d-a", "d-m", "d-z"}) {
		t.Fatalf("replayOnlyDatums = %v", plan.ReplayOnlyDatums)
	}
	if !reflect.DeepEqual(in.ReplayOnlyDatums, []string{"d-z", "d-a", "d-m"}) {
		t.Fatalf("builder sorted caller-owned slice: %v", in.ReplayOnlyDatums)
	}
}
