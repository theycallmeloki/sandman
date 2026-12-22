package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
	"sandman/internal/quality"
)

func workspaceIntegrationDefinition(name string) client.Workspace {
	return client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               name,
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {
				Kind:      "development",
				Repos:     []string{"raw-data"},
				Pipelines: []string{"extract"},
				Policies: &client.WorkspacePolicies{
					Promotion: &client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowOverride: true},
				},
				Quotas: &client.WorkspaceQuotas{
					DefaultAdmission: "refuse",
					Limits:           &client.WorkspaceQuotaLimits{Concurrency: 1},
				},
				Retention: &client.WorkspaceRetention{Logs: "24h", Events: &client.WorkspaceEventRetention{DeliveryRetention: "24h"}},
				Health: &client.WorkspaceHealth{
					Owner:                    "docs-oncall",
					Runbook:                  "docs/operations/runbook-alerts.md#environment",
					QueueAgeWarningSeconds:   1,
					QueueAgeCriticalSeconds:  2,
					PipelineFailureThreshold: 1,
				},
			},
			"prod": {
				Kind:      "production",
				Repos:     []string{"search-index"},
				Pipelines: []string{"search-api"},
				Policies: &client.WorkspacePolicies{
					Promotion: &client.WorkspacePromotionPolicy{ValidationPolicy: "require", AllowOverride: false},
				},
				Health: &client.WorkspaceHealth{Owner: "prod-oncall", CheckDiskPressure: new(false)},
			},
		},
	}
}

func TestWorkspaceEnvironmentHealthView(t *testing.T) {
	d := newHealthTestDaemon(t)
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "extract", Project: "docs", Transform: &client.Transform{Image: "alpine"}},
		State:    stateRunning, Version: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.savePipeline(&pipelineRec{
		Pipeline: client.Pipeline{Name: "search-api", Project: "docs", Transform: &client.Transform{Image: "alpine"}},
		State:    stateFailure, Reason: "boom", Version: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.putWorkspace(workspaceIntegrationDefinition("ml-platform")); err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	now := time.Now().UTC()

	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	apiDevHealth, err := c.GetWorkspaceEnvironmentHealth("ml-platform", "dev")
	if err != nil {
		t.Fatalf("health endpoint: %v", err)
	}
	if apiDevHealth.Workspace != "ml-platform" || apiDevHealth.Environment != "dev" ||
		!reflect.DeepEqual(apiDevHealth.Scope.Pipelines, []string{"extract"}) {
		t.Fatalf("health endpoint response = %+v", apiDevHealth)
	}

	devHealth, err := d.workspaceEnvironmentHealth("ml-platform", "dev", now)
	if err != nil {
		t.Fatalf("dev health: %v", err)
	}
	if devHealth.Workspace != "ml-platform" || devHealth.Environment != "dev" || devHealth.Owner != "docs-oncall" {
		t.Fatalf("dev health header = %+v", devHealth)
	}
	if !reflect.DeepEqual(devHealth.Scope.Pipelines, []string{"extract"}) {
		t.Fatalf("dev scope pipelines = %v", devHealth.Scope.Pipelines)
	}
	if devHealth.Pipelines.Total != 1 || devHealth.Pipelines.Running != 1 || len(devHealth.Pipelines.Failing) != 0 {
		t.Fatalf("dev pipelines = %+v", devHealth.Pipelines)
	}
	if devHealth.Status != client.HealthStatusHealthy {
		t.Fatalf("dev status = %q alerts=%+v", devHealth.Status, devHealth.Alerts)
	}
	for _, a := range devHealth.Alerts {
		if !strings.HasPrefix(a.Code, "dev/") {
			t.Fatalf("dev alert not environment-scoped: %+v", a)
		}
		if a.Owner != "docs-oncall" || a.Runbook != "docs/operations/runbook-alerts.md#environment" {
			t.Fatalf("dev alert owner/runbook = %+v", a)
		}
	}

	prodHealth, err := d.workspaceEnvironmentHealth("ml-platform", "prod", now)
	if err != nil {
		t.Fatalf("prod health: %v", err)
	}
	if !reflect.DeepEqual(prodHealth.Scope.Pipelines, []string{"search-api"}) {
		t.Fatalf("prod scope pipelines = %v", prodHealth.Scope.Pipelines)
	}
	if prodHealth.Pipelines.Total != 1 || prodHealth.Pipelines.Failed != 1 ||
		!reflect.DeepEqual(prodHealth.Pipelines.Failing, []string{"search-api"}) {
		t.Fatalf("prod pipelines = %+v", prodHealth.Pipelines)
	}
	foundFailed := false
	for _, a := range prodHealth.Alerts {
		if strings.Contains(a.Reason, "extract") {
			t.Fatalf("prod alert leaked dev pipeline: %+v", a)
		}
		if a.Code == "prod/failed_chain" && a.Status != client.AlertStatusHealthy {
			foundFailed = true
		}
		if (a.Code == "prod/storage_pressure" || a.Code == "prod/inode_pressure") && a.Status != client.AlertStatusHealthy {
			t.Fatalf("checkDiskPressure=false did not disable disk alert: %+v", a)
		}
	}
	if !foundFailed {
		t.Fatalf("prod alerts missing failed_chain: %+v", prodHealth.Alerts)
	}
	if prodHealth.Status == client.HealthStatusHealthy {
		t.Fatalf("prod status = healthy with failed pipeline: %+v", prodHealth)
	}

	// Unknown capacity stays unknown, never zero.
	d.runtime().storageHealthFn = func() client.StorageHealth { return client.StorageHealth{Known: false} }
	prodUnknown, err := d.workspaceEnvironmentHealth("ml-platform", "prod", now)
	if err != nil {
		t.Fatalf("prod unknown health: %v", err)
	}
	if prodUnknown.Storage.Known {
		t.Fatalf("unknown storage reported known: %+v", prodUnknown.Storage)
	}

	// Disabled health returns counts/scope with no alerts.
	disabled := workspaceIntegrationDefinition("ml-platform")
	prodEnv := disabled.Environments["prod"]
	enabled := false
	prodEnv.Health.Enabled = &enabled
	disabled.Environments["prod"] = prodEnv
	if _, err := d.putWorkspace(disabled); err != nil {
		t.Fatalf("update workspace: %v", err)
	}
	disabledHealth, err := d.workspaceEnvironmentHealth("ml-platform", "prod", now)
	if err != nil {
		t.Fatal(err)
	}
	if disabledHealth.Enabled || len(disabledHealth.Alerts) != 0 || disabledHealth.Pipelines.Total != 1 {
		t.Fatalf("disabled health = %+v", disabledHealth)
	}

	_, err = d.workspaceEnvironmentHealth("missing", "dev", now)
	var apiErr *apiStatusError
	if !errors.As(err, &apiErr) || apiErr.status != http.StatusNotFound || apiErr.code != "workspace_not_found" {
		t.Fatalf("missing workspace health error = %v", err)
	}
	_, err = d.workspaceEnvironmentHealth("ml-platform", "missing", now)
	if !errors.As(err, &apiErr) || apiErr.status != http.StatusNotFound || apiErr.code != "environment_not_found" {
		t.Fatalf("missing environment health error = %v", err)
	}
}

func TestWorkspaceEnvironmentQuotasAdmissionAndStatus(t *testing.T) {
	d, _, _ := newWorkspaceTestDaemon(t)
	if _, err := d.putWorkspace(workspaceIntegrationDefinition("ml-platform")); err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	if _, err := d.setQuotaConfig(client.QuotaConfig{
		Enabled:          true,
		DefaultAdmission: quotaAdmissionRefuse,
		Workspaces:       map[string]client.QuotaLimits{"ml-platform": {CPUMillis: 0}},
		Environments:     map[string]client.QuotaLimits{"ml-platform/dev": {MemoryBytes: 0}},
		Overrides: []client.QuotaOverride{{
			Scope: "workspace", Name: "ml-platform", Priority: 10,
			Limits: client.QuotaLimits{Concurrency: 0},
		}},
	}); err != nil {
		t.Fatalf("set quota config: %v", err)
	}

	pl := quotaTestPipeline("extract", "docs")
	rec1, rj1 := quotaTestRec("extract", "env-job-1")
	rec2, rj2 := quotaTestRec("extract", "env-job-2")
	writeQuotaTestJobRecord(t, d.state, "env-job-1", stateRunning)
	writeQuotaTestJobRecord(t, d.state, "env-job-2", stateRunning)

	rel1, dec1, err := d.acquireQuota(pl, rec1, rj1)
	if err != nil || dec1.Status != "admitted" {
		t.Fatalf("acquire 1 = %+v %v", dec1, err)
	}
	if dec1.Workspace != "ml-platform" || dec1.Environment != "dev" {
		t.Fatalf("decision scope = %+v", dec1)
	}
	_, dec2, err := d.acquireQuota(pl, rec2, rj2)
	if err == nil || !strings.Contains(err.Error(), "quota_exceeded") {
		t.Fatalf("acquire 2 err = %v decision=%+v", err, dec2)
	}
	if dec2 == nil || dec2.Status != "refused" || dec2.Workspace != "ml-platform" || dec2.Environment != "dev" {
		t.Fatalf("refusal decision = %+v", dec2)
	}
	foundDiag := false
	for _, diag := range dec2.Diagnostics {
		if diag.Scope == "environment" && diag.Name == "ml-platform/dev" && diag.Dimension == "concurrency" {
			foundDiag = true
		}
	}
	if !foundDiag {
		t.Fatalf("refusal diagnostics = %+v", dec2.Diagnostics)
	}

	st, err := d.quotaStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.EnvironmentUsage["ml-platform/dev"].Concurrency != 1 || st.WorkspaceUsage["ml-platform"].Concurrency != 1 {
		t.Fatalf("scoped usage = env %+v workspace %+v", st.EnvironmentUsage, st.WorkspaceUsage)
	}
	if len(st.ActiveJobs) != 1 || st.ActiveJobs[0].Workspace != "ml-platform" || st.ActiveJobs[0].Environment != "dev" {
		t.Fatalf("active jobs = %+v", st.ActiveJobs)
	}
	if st.EnvironmentLimits["ml-platform/dev"].Concurrency != 1 {
		t.Fatalf("effective environment limits = %+v", st.EnvironmentLimits)
	}
	if st.Enabled && len(st.Diagnostics) == 0 {
		// Empty limits (zero = unlimited) should not emit diagnostics.
		for _, diag := range st.Diagnostics {
			if diag.Scope == "environment" || diag.Scope == "workspace" {
				t.Fatalf("unexpected scoped diagnostic: %+v", diag)
			}
		}
	}
	rel1()
}

func TestWorkspaceEnvironmentQuotaDisabledAndConfigValidation(t *testing.T) {
	d, _, _ := newWorkspaceTestDaemon(t)
	def := workspaceIntegrationDefinition("ml-platform")
	disabled := false
	dev := def.Environments["dev"]
	dev.Quotas.Enabled = &disabled
	def.Environments["dev"] = dev
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatal(err)
	}
	if _, err := d.setQuotaConfig(client.QuotaConfig{Enabled: true, DefaultAdmission: quotaAdmissionRefuse}); err != nil {
		t.Fatal(err)
	}
	pl := quotaTestPipeline("extract", "docs")
	rec1, rj1 := quotaTestRec("extract", "disabled-1")
	rec2, rj2 := quotaTestRec("extract", "disabled-2")
	writeQuotaTestJobRecord(t, d.state, "disabled-1", stateRunning)
	writeQuotaTestJobRecord(t, d.state, "disabled-2", stateRunning)
	rel1, _, err := d.acquireQuota(pl, rec1, rj1)
	if err != nil {
		t.Fatal(err)
	}
	rel2, _, err := d.acquireQuota(pl, rec2, rj2)
	if err != nil {
		t.Fatalf("disabled environment quota still enforced: %v", err)
	}
	rel1()
	rel2()

	for _, bad := range []client.QuotaConfig{
		{Enabled: true, Environments: map[string]client.QuotaLimits{"bad": {}}},
		{Enabled: true, Workspaces: map[string]client.QuotaLimits{"bad/name": {}}},
		{Enabled: true, Overrides: []client.QuotaOverride{{Scope: "environment", Name: "bad"}}},
	} {
		if _, err := d.setQuotaConfig(bad); err == nil {
			t.Fatalf("invalid workspace quota config accepted: %+v", bad)
		}
	}
}

func TestWorkspaceEnvironmentPromotionPolicies(t *testing.T) {
	d, h, _, _ := promotionApplyFixture(t, quality.StatusFailed, false)
	def := workspaceIntegrationDefinition("promo-ws")
	// Owning environment policy for the repository: require with overrides
	// forbidden. The fixture repository is "data".
	prodEnv := def.Environments["prod"]
	prodEnv.Repos = []string{"data"}
	prodEnv.Pipelines = nil
	def.Environments["prod"] = prodEnv
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("put workspace: %v", err)
	}

	// Request advisory cannot weaken environment require; override is refused.
	code, raw := promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production", ValidationPolicy: promotion.PolicyAdvisory,
		MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	})
	if code != http.StatusOK {
		t.Fatalf("plan status = %d body=%s", code, raw)
	}
	plan := promotionTestDecodePlan(t, raw)
	if plan.ValidationPolicy != promotion.PolicyRequire {
		t.Fatalf("effective validation policy = %q, want require", plan.ValidationPolicy)
	}
	if plan.Applyable {
		t.Fatalf("require environment policy unexpectedly applyable: %+v", plan)
	}

	overrideBody, _ := json.Marshal(map[string]any{
		"source": "data@staging", "destination": "data@production",
		"override": map[string]any{"actor": "ops", "reason": "emergency"},
	})
	code, raw = promotionTestPostPlanRaw(t, h, string(overrideBody))
	if code != http.StatusForbidden || !strings.Contains(string(raw), "promotion_override_not_allowed") {
		t.Fatalf("override plan = %d %s", code, raw)
	}

	// Environment advisory becomes the request default; override remains
	// gated off but advisory validation needs no override.
	prodEnv = def.Environments["prod"]
	prodEnv.Policies = &client.WorkspacePolicies{
		Promotion: &client.WorkspacePromotionPolicy{
			ValidationPolicy: "advisory", AllowOverride: false, AllowEmpty: true,
		},
	}
	def.Environments["prod"] = prodEnv
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("update workspace: %v", err)
	}
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@staging", Destination: "data@production", MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	})
	if code != http.StatusOK {
		t.Fatalf("advisory plan = %d %s", code, raw)
	}
	advisoryPlan := promotionTestDecodePlan(t, raw)
	if advisoryPlan.ValidationPolicy != promotion.PolicyAdvisory || !advisoryPlan.Applyable {
		t.Fatalf("advisory environment plan = %+v", advisoryPlan)
	}

	// Empty source inherits environment allowEmpty.
	empty := promotionTestCommit(t, d, "data", "empty", promotionCommitOpts{Empty: true})
	promotionTestBranch(t, d, "data", "empty", empty.ID)
	code, raw = promotionTestPostPlan(t, h, client.PromotionPlanRequest{
		Source: "data@empty", Destination: "data@production", MaxDiffFiles: promotion.DefaultMaxDiffFiles,
	})
	if code != http.StatusOK {
		t.Fatalf("empty plan = %d %s", code, raw)
	}
	emptyPlan := promotionTestDecodePlan(t, raw)
	if !emptyPlan.AllowEmpty || !emptyPlan.Applyable {
		t.Fatalf("empty environment allowEmpty plan = %+v", emptyPlan)
	}

	// Protected branch rejects direct retarget while guarded promotion still
	// uses its own CAS path.
	prodEnv = def.Environments["prod"]
	prodEnv.Policies.Branches = &client.WorkspaceBranchPolicy{ProtectedBranches: []string{"production"}}
	def.Environments["prod"] = prodEnv
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("update protected branch policy: %v", err)
	}
	head, err := d.store.BranchHead("data", "production")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.createBranch("data", "production", head); err == nil {
		t.Fatal("direct retarget of protected branch succeeded")
	} else {
		var apiErr *apiStatusError
		if !errors.As(err, &apiErr) || apiErr.code != "protected_branch" {
			t.Fatalf("protected branch error = %v", err)
		}
	}
}

func TestWorkspaceEnvironmentRetentionDefaults(t *testing.T) {
	t.Setenv("SANDMAN_DELIVERY_RETENTION", "168h")
	t.Setenv("SANDMAN_LOG_RETENTION", "168h")
	state := t.TempDir()
	d := &daemon{state: state, running: map[string]*runningJob{}, jobRetention: 48 * time.Hour, jobViewRetention: 48 * time.Hour}
	d.runtime()
	def := client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "ret-ws",
		DefaultEnvironment: "fast",
		Environments: map[string]client.WorkspaceEnvironment{
			"fast": {
				Kind:      "development",
				Repos:     []string{"repo-fast"},
				Pipelines: []string{"pipe-fast"},
				Retention: &client.WorkspaceRetention{
					JobScratch: "24h", Logs: "24h", TerminalDeliveries: "24h",
				},
			},
			"slow": {
				Kind:      "custom",
				Repos:     []string{"repo-slow"},
				Pipelines: []string{"pipe-slow"},
			},
		},
	}
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	now := time.Now().UTC()
	oldFinished := now.Add(-40 * time.Hour).Format(time.RFC3339Nano)
	writeDirectJob(t, d, jobRec{ID: "job-fast", Pipeline: "pipe-fast", State: stateSuccess, Finished: oldFinished})
	writeDirectJob(t, d, jobRec{ID: "job-slow", Pipeline: "pipe-slow", State: stateSuccess, Finished: oldFinished})
	for _, sub := range []string{"in", "out", "view", "datum", "tmp"} {
		for _, id := range []string{"job-fast", "job-slow"} {
			if err := os.MkdirAll(filepath.Join(d.jobDir(id), sub), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d.jobDir(id), sub, "x"), []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, id := range []string{"job-fast", "job-slow"} {
		p := filepath.Join(state, "logs", id+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		old := now.Add(-40 * time.Hour)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	oldDelivery := now.Add(-40 * time.Hour).Format(time.RFC3339Nano)
	for _, rec := range []commitDelivery{
		{Key: "deliv-fast", Repo: "repo-fast", Branch: "master", CommitID: "c-fast", State: publication.StateDelivered, FinishedAt: oldDelivery},
		{Key: "deliv-slow", Repo: "repo-slow", Branch: "master", CommitID: "c-slow", State: publication.StateDelivered, FinishedAt: oldDelivery},
	} {
		if err := d.saveCommitDelivery(rec); err != nil {
			t.Fatalf("save delivery %s: %v", rec.Key, err)
		}
	}

	plan, err := d.retentionPlan(now)
	if err != nil {
		t.Fatalf("retention plan: %v", err)
	}
	catByName := map[string]client.RetentionCategory{}
	for _, c := range plan.Categories {
		catByName[c.Name] = c
	}
	scratch := catByName["terminal_jobs_scratch"]
	logs := catByName["logs"]
	deliveries := catByName["terminal_deliveries"]
	if scratch.Remove != 1 || scratch.Retained != 1 {
		t.Fatalf("job scratch plan = %+v, want remove 1 retained 1", scratch)
	}
	if logs.Remove != 1 || logs.Retained != 1 {
		t.Fatalf("logs plan = %+v, want remove 1 retained 1", logs)
	}
	if deliveries.Remove != 1 || deliveries.Retained != 1 {
		t.Fatalf("deliveries plan = %+v, want remove 1 retained 1", deliveries)
	}

	if _, err := d.applyRetention(true, now); err != nil {
		t.Fatalf("retention apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "logs", "job-fast.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("fast environment log survived tightened retention (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(state, "logs", "job-slow.jsonl")); err != nil {
		t.Fatalf("slow environment log removed: %v", err)
	}
	if _, err := os.Stat(d.jobDir("job-fast") + "/out"); !os.IsNotExist(err) {
		t.Fatalf("fast environment scratch survived tightened retention (err=%v)", err)
	}
	if _, err := os.Stat(d.jobDir("job-slow") + "/out"); err != nil {
		t.Fatalf("slow environment scratch removed: %v", err)
	}
	if _, err := os.Stat(d.deliveryPath("deliv-fast")); !os.IsNotExist(err) {
		t.Fatalf("fast environment delivery survived tightened retention (err=%v)", err)
	}
	if _, err := os.Stat(d.deliveryPath("deliv-slow")); err != nil {
		t.Fatalf("slow environment delivery removed: %v", err)
	}
}

func TestDeploymentWorkspaceBindingAndOwnershipAssignment(t *testing.T) {
	d, _, c := newWorkspaceTestDaemon(t)
	def := workspaceIntegrationDefinition("deploy-ws")
	devEnv := def.Environments["dev"]
	devEnv.Repos = nil
	devEnv.Pipelines = nil
	devEnv.Deployments = []client.WorkspaceDeployment{
		{Name: "docs-dev", Project: "docs"},
	}
	def.Environments["dev"] = devEnv
	if _, err := d.putWorkspace(def); err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	// Wrong project for the declared deployment binding is refused.
	_, err := c.StartDeployment(client.DeploymentRequest{
		IdempotencyKey: "bad-project-key", RequestHash: "hash-bad", Project: "other",
		Repos: []string{"deploy-repo-bad"}, Workspace: "deploy-ws", Environment: "dev",
	})
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "workspace_project_binding_mismatch" {
		t.Fatalf("mismatched deployment project error = %v", err)
	}

	start, err := c.StartDeployment(client.DeploymentRequest{
		IdempotencyKey: "deploy-key-1", RequestHash: "hash-1", Project: "docs",
		Repos: []string{"deploy-repo"}, Workspace: "deploy-ws", Environment: "dev",
	})
	if err != nil {
		t.Fatalf("start deployment: %v", err)
	}
	out, err := c.FinishDeployment(start.OpID())
	if err != nil {
		t.Fatalf("finish deployment: %v", err)
	}
	if out.Workspace != "deploy-ws" || out.Environment != "dev" {
		t.Fatalf("outcome scope = %+v", out)
	}
	owner, err := c.GetWorkspaceResourceOwner("repo", "deploy-repo")
	if err != nil {
		t.Fatalf("resource owner: %v", err)
	}
	if owner.Owner.Workspace != "deploy-ws" || owner.Owner.Environment != "dev" || owner.Implicit {
		t.Fatalf("deployment repo owner = %+v", owner)
	}
	envDetail, err := c.GetWorkspaceEnvironment("deploy-ws", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(envDetail.Repos, "deploy-repo") {
		t.Fatalf("workspace environment not updated with deployment repo: %+v", envDetail)
	}
}
