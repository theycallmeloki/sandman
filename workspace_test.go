package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/migrations"
	"sandman/internal/store"
	"sandman/internal/workspace"
)

func newWorkspaceTestDaemon(t *testing.T) (*daemon, string, *client.Client) {
	t.Helper()
	state := t.TempDir()
	d := &daemon{
		state:   state,
		name:    "workspace-test",
		store:   store.New(state),
		hosts:   newHostRegistry(time.Minute),
		running: map[string]*runningJob{},
	}
	d.runtime()
	srv := httptest.NewServer(d.apiHandler())
	t.Cleanup(srv.Close)
	return d, state, client.New(strings.TrimPrefix(srv.URL, "http://"))
}

func writeWorkspaceTestPipeline(t *testing.T, state, name string) {
	t.Helper()
	dir := filepath.Join(state, "pipelines")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec := map[string]any{
		"pipeline": map[string]any{
			"name":      name,
			"project":   "docs",
			"transform": map[string]any{"image": "alpine"},
			"input":     map[string]any{"name": name, "repo": "raw-data", "glob": "/*", "branch": "master"},
		},
		"state":   "running",
		"version": 1,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func sampleWorkspace(name string) client.Workspace {
	return client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               name,
		DisplayName:        "ML Platform",
		Description:        "dev/staging/prod ownership",
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {
				Kind:      "development",
				Repos:     []string{"raw-data"},
				Pipelines: []string{"extract"},
				Deployments: []client.WorkspaceDeployment{
					{Name: name + "-dev", Project: "docs-extract"},
				},
				Config: &client.WorkspaceConfig{
					DefaultOutputBranch: "master",
					PlacementLabels:     []string{"cpu"},
					Variables:           map[string]string{"LOG_LEVEL": "debug"},
				},
				Policies: &client.WorkspacePolicies{
					Promotion: &client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowOverride: true},
					Contracts: &client.WorkspaceContractPolicy{Enforcement: "advisory"},
					Branches:  &client.WorkspaceBranchPolicy{ProtectedBranches: []string{"master"}},
				},
				Quotas: &client.WorkspaceQuotas{
					DefaultAdmission: "queue",
					Limits:           &client.WorkspaceQuotaLimits{CPUMillis: 8000, MemoryBytes: 16 << 30, Concurrency: 8},
				},
				Retention:   &client.WorkspaceRetention{Logs: "24h", Events: &client.WorkspaceEventRetention{MaxAge: "72h"}},
				Attribution: &client.WorkspaceAttribution{Owner: "data-platform", Team: "docs", Labels: map[string]string{"env": "dev"}},
				Health:      &client.WorkspaceHealth{Owner: "docs-oncall", QueueAgeWarningSeconds: 300, QueueAgeCriticalSeconds: 600},
			},
			"prod": {
				Kind:      "production",
				Repos:     []string{"search-index"},
				Pipelines: []string{"search-api"},
				Policies:  &client.WorkspacePolicies{Promotion: &client.WorkspacePromotionPolicy{ValidationPolicy: "require", RequireContracts: true}},
			},
		},
	}
}

func TestWorkspaceCRUDPersistenceAndIdempotency(t *testing.T) {
	d, state, c := newWorkspaceTestDaemon(t)
	if err := d.store.CreateRepo("raw-data"); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestPipeline(t, state, "extract")

	list, err := c.ListWorkspaces()
	if err != nil {
		t.Fatalf("initial list: %v", err)
	}
	if len(list.Workspaces) != 1 || list.Workspaces[0].Name != client.DefaultWorkspaceName {
		t.Fatalf("initial workspaces = %+v", list.Workspaces)
	}
	if list.Workspaces[0].DefaultEnvironment != client.DefaultEnvironmentName {
		t.Fatalf("default workspace = %+v", list.Workspaces[0])
	}
	defaultEnv, err := c.GetWorkspaceEnvironment(client.DefaultWorkspaceName, client.DefaultEnvironmentName)
	if err != nil {
		t.Fatalf("default environment: %v", err)
	}
	if !containsString(defaultEnv.Repos, "raw-data") || !containsString(defaultEnv.Pipelines, "extract") {
		t.Fatalf("default environment missing implicit legacy resources: %+v", defaultEnv)
	}

	def := sampleWorkspace("ml-platform")
	detail, err := c.PutWorkspace(def)
	if err != nil {
		t.Fatalf("put workspace: %v", err)
	}
	if !detail.Changed || detail.Version != 1 || detail.ContentHash == "" {
		t.Fatalf("created workspace detail = %+v", detail)
	}
	if got := detail.Ownership.Repos["raw-data"]; got.Workspace != "ml-platform" || got.Environment != "dev" {
		t.Fatalf("repo ownership = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(state, "workspaces", "ml-platform.json")); err != nil {
		t.Fatalf("workspace file not persisted: %v", err)
	}
	ownRaw, err := os.ReadFile(filepath.Join(state, "workspaces", "ownership.json"))
	if err != nil {
		t.Fatalf("ownership file not persisted: %v", err)
	}
	var ownFile client.WorkspaceOwnership
	if err := json.Unmarshal(ownRaw, &ownFile); err != nil {
		t.Fatalf("decode ownership file: %v", err)
	}
	if ownFile.Repos["raw-data"].Workspace != "ml-platform" || ownFile.Pipelines["extract"].Environment != "dev" ||
		ownFile.Deployments["ml-platform-dev"].Workspace != "ml-platform" {
		t.Fatalf("persisted ownership = %+v", ownFile)
	}

	// Roundtrip all environment policy/config/ownership fields.
	got, err := c.GetWorkspace("ml-platform")
	if err != nil {
		t.Fatalf("get workspace: %v", err)
	}
	dev := got.Environments["dev"]
	if dev.Policies == nil || dev.Policies.Promotion.ValidationPolicy != "advisory" ||
		dev.Config == nil || dev.Config.Variables["LOG_LEVEL"] != "debug" ||
		dev.Quotas == nil || dev.Quotas.Limits.CPUMillis != 8000 ||
		dev.Retention == nil || dev.Retention.Logs != "24h" ||
		dev.Attribution == nil || dev.Attribution.Owner != "data-platform" ||
		dev.Health == nil || dev.Health.Owner != "docs-oncall" {
		t.Fatalf("roundtrip dev environment = %+v", dev)
	}
	if got.Environments["prod"].Policies.Promotion.RequireContracts != true {
		t.Fatalf("roundtrip prod policies = %+v", got.Environments["prod"].Policies)
	}
	envDetail, err := c.GetWorkspaceEnvironment("ml-platform", "dev")
	if err != nil {
		t.Fatalf("environment detail: %v", err)
	}
	if !containsString(envDetail.Repos, "raw-data") || !containsString(envDetail.Pipelines, "extract") ||
		envDetail.Policies == nil || envDetail.Policies.Promotion.ValidationPolicy != "advisory" {
		t.Fatalf("environment detail = %+v", envDetail)
	}

	// Identical content (even with reordered slices) is idempotent.
	same := sampleWorkspace("ml-platform")
	devSame := same.Environments["dev"]
	devSame.Config.PlacementLabels = []string{"cpu"}
	same.Environments["dev"] = devSame
	sameDetail, err := c.PutWorkspace(same)
	if err != nil {
		t.Fatalf("idempotent put: %v", err)
	}
	if !sameDetail.Idempotent || sameDetail.Changed || sameDetail.Version != 1 {
		t.Fatalf("idempotent put detail = %+v", sameDetail)
	}

	// Changed content advances the version.
	changed := sampleWorkspace("ml-platform")
	changed.Description = "changed"
	changedDetail, err := c.PutWorkspace(changed)
	if err != nil {
		t.Fatalf("update workspace: %v", err)
	}
	if !changedDetail.Changed || changedDetail.Idempotent || changedDetail.Version != 2 {
		t.Fatalf("updated workspace detail = %+v", changedDetail)
	}

	// Persistence across a fresh daemon over the same state directory.
	d2 := &daemon{state: state, name: "workspace-test-2", store: store.New(state), hosts: newHostRegistry(time.Minute), running: map[string]*runningJob{}}
	d2.runtime()
	srv2 := httptest.NewServer(d2.apiHandler())
	defer srv2.Close()
	c2 := client.New(strings.TrimPrefix(srv2.URL, "http://"))
	reloaded, err := c2.GetWorkspace("ml-platform")
	if err != nil {
		t.Fatalf("reload workspace: %v", err)
	}
	if reloaded.Version != 2 || reloaded.Description != "changed" || reloaded.Ownership.Repos["raw-data"].Environment != "dev" {
		t.Fatalf("reloaded workspace = %+v", reloaded)
	}

	// Delete protections and explicit detach.
	if _, err := c.PutWorkspace(workspace.DefaultDefinition()); err != nil {
		t.Fatalf("default workspace put: %v", err)
	}
	if err := c.DeleteWorkspace(client.DefaultWorkspaceName, false); err == nil {
		t.Fatal("deleting default workspace succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "default_workspace_protected" {
			t.Fatalf("delete default error = %v", err)
		}
	}
	if err := c.DeleteWorkspace("ml-platform", false); err == nil {
		t.Fatal("deleting non-empty workspace succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "workspace_not_empty" {
			t.Fatalf("delete non-empty error = %v", err)
		}
	}
	if err := c.DeleteWorkspace("ml-platform", true); err != nil {
		t.Fatalf("delete detach: %v", err)
	}
	if _, err := c.GetWorkspace("ml-platform"); err == nil {
		t.Fatal("deleted workspace still readable")
	} else if !client.IsNotFound(err) {
		t.Fatalf("get deleted workspace error = %v", err)
	}
	owner, err := c.GetWorkspaceResourceOwner("repo", "raw-data")
	if err != nil {
		t.Fatalf("owner after detach: %v", err)
	}
	if owner.Owner.Workspace != client.DefaultWorkspaceName || owner.Owner.Environment != client.DefaultEnvironmentName || !owner.Implicit {
		t.Fatalf("owner after detach = %+v", owner)
	}
	if _, err := c.GetWorkspaceResourceOwner("pipeline", "extract"); err != nil {
		t.Fatalf("pipeline owner after detach: %v", err)
	}
}

func TestWorkspaceOwnershipConflictsAndAdoption(t *testing.T) {
	d, state, c := newWorkspaceTestDaemon(t)
	if err := d.store.CreateRepo("raw-data"); err != nil {
		t.Fatal(err)
	}
	if err := d.store.CreateRepo("other-data"); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestPipeline(t, state, "extract")

	a := sampleWorkspace("workspace-a")
	if _, err := c.PutWorkspace(a); err != nil {
		t.Fatalf("put workspace a: %v", err)
	}
	owner, err := c.GetWorkspaceResourceOwner("repository", "raw-data")
	if err != nil {
		t.Fatalf("resolve repo owner: %v", err)
	}
	if owner.Owner.Workspace != "workspace-a" || owner.Owner.Environment != "dev" || owner.Implicit {
		t.Fatalf("repo owner = %+v", owner)
	}

	// Exclusive conflict across workspaces for repos and deployments.
	b := client.Workspace{
		APIVersion: client.WorkspaceAPIVersion, Kind: client.WorkspaceKind, Name: "workspace-b",
		Environments: map[string]client.WorkspaceEnvironment{
			"prod": {
				Kind:        "production",
				Repos:       []string{"raw-data"},
				Deployments: []client.WorkspaceDeployment{{Name: "workspace-a-dev", Project: "docs-b"}},
			},
		},
	}
	if _, err := c.PutWorkspace(b); err == nil {
		t.Fatal("conflicting workspace put succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "resource_owned_by_other_environment" {
			t.Fatalf("conflict error = %v", err)
		}
	}
	b.Environments["prod"] = client.WorkspaceEnvironment{Kind: "production", Repos: []string{"other-data"}}
	if _, err := c.PutWorkspace(b); err != nil {
		t.Fatalf("non-conflicting workspace b: %v", err)
	}

	// Adoption without preconditions rejects stealing another workspace's resource.
	cc := client.Workspace{
		APIVersion: client.WorkspaceAPIVersion, Kind: client.WorkspaceKind, Name: "workspace-c",
		Environments: map[string]client.WorkspaceEnvironment{"dev": {Kind: "development"}},
	}
	if _, err := c.PutWorkspace(cc); err != nil {
		t.Fatalf("put workspace c: %v", err)
	}
	if _, err := c.AdoptWorkspaceResources("workspace-c", client.WorkspaceAdoptRequest{Environment: "dev", Repos: []string{"raw-data"}}); err == nil {
		t.Fatal("unconditional adoption from another workspace succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "resource_owned_by_other_environment" {
			t.Fatalf("adopt conflict error = %v", err)
		}
	}
	if _, err := c.AdoptWorkspaceResources("workspace-c", client.WorkspaceAdoptRequest{
		Environment:   "dev",
		Repos:         []string{"raw-data"},
		ExpectedOwner: &client.WorkspaceOwner{Workspace: "workspace-b", Environment: "prod"},
	}); err == nil {
		t.Fatal("adoption with wrong expected owner succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Code != "ownership_precondition_failed" {
			t.Fatalf("adopt precondition error = %v", err)
		}
	}
	res, err := c.AdoptWorkspaceResources("workspace-c", client.WorkspaceAdoptRequest{
		Environment:   "dev",
		Repos:         []string{"raw-data"},
		ExpectedOwner: &client.WorkspaceOwner{Workspace: "workspace-a", Environment: "dev"},
	})
	if err != nil {
		t.Fatalf("adopt from expected owner: %v", err)
	}
	if !res.Changed || res.Idempotent || res.Workspace.Version != 2 {
		t.Fatalf("adopt result = %+v", res)
	}
	owner, err = c.GetWorkspaceResourceOwner("repo", "raw-data")
	if err != nil || owner.Owner.Workspace != "workspace-c" || owner.Owner.Environment != "dev" {
		t.Fatalf("owner after adopt = %+v err=%v", owner, err)
	}
	aAfter, err := c.GetWorkspace("workspace-a")
	if err != nil {
		t.Fatalf("workspace a after adopt: %v", err)
	}
	if containsString(aAfter.Environments["dev"].Repos, "raw-data") {
		t.Fatalf("source workspace still lists adopted repo: %+v", aAfter.Environments["dev"].Repos)
	}
	if aAfter.Version != 2 {
		t.Fatalf("source workspace version = %d, want 2", aAfter.Version)
	}
	// Idempotent repeat adoption.
	again, err := c.AdoptWorkspaceResources("workspace-c", client.WorkspaceAdoptRequest{Environment: "dev", Repos: []string{"raw-data"}})
	if err != nil {
		t.Fatalf("idempotent adopt: %v", err)
	}
	if again.Changed || !again.Idempotent {
		t.Fatalf("idempotent adopt result = %+v", again)
	}

	// Adopt legacy implicit-default resource with explicit prior owner precondition.
	if err := d.store.CreateRepo("legacy-data"); err != nil {
		t.Fatal(err)
	}
	dd := client.Workspace{
		APIVersion: client.WorkspaceAPIVersion, Kind: client.WorkspaceKind, Name: "workspace-d",
		Environments: map[string]client.WorkspaceEnvironment{"dev": {Kind: "development"}},
	}
	if _, err := c.PutWorkspace(dd); err != nil {
		t.Fatalf("put workspace d: %v", err)
	}
	legacy, err := c.AdoptWorkspaceResources("workspace-d", client.WorkspaceAdoptRequest{
		Environment:   "dev",
		Repos:         []string{"legacy-data"},
		ExpectedOwner: &client.WorkspaceOwner{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName},
	})
	if err != nil {
		t.Fatalf("adopt legacy default resource: %v", err)
	}
	if !legacy.Changed {
		t.Fatalf("legacy adopt did not report change: %+v", legacy)
	}
	owner, err = c.GetWorkspaceResourceOwner("repo", "legacy-data")
	if err != nil || owner.Owner.Workspace != "workspace-d" || owner.Implicit {
		t.Fatalf("legacy owner after adopt = %+v err=%v", owner, err)
	}
	if _, err := c.AdoptWorkspaceResources("workspace-d", client.WorkspaceAdoptRequest{Environment: "dev", Repos: []string{"missing-repo"}}); err == nil {
		t.Fatal("adopting missing repo succeeded")
	} else {
		var apiErr *client.Error
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Code != "resource_not_found" {
			t.Fatalf("missing repo adopt error = %v", err)
		}
	}
}

func TestWorkspaceValidationErrorsAndStrictJSON(t *testing.T) {
	d, state, c := newWorkspaceTestDaemon(t)
	handler := d.apiHandler()
	rawPut := func(name, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "/api/v1/workspaces/"+name, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	unknown := rawPut("docs", `{"apiVersion":"sandman.workspaces/v1","kind":"Workspace","name":"docs","environments":{"dev":{"kind":"custom"}},"extra":1}`)
	if unknown.Code != http.StatusBadRequest || !strings.Contains(unknown.Body.String(), "invalid_workspace") {
		t.Fatalf("unknown field response = %d %s", unknown.Code, unknown.Body.String())
	}
	trailing := rawPut("docs", `{"apiVersion":"sandman.workspaces/v1","kind":"Workspace","name":"docs","environments":{"dev":{"kind":"custom"}}} trailing`)
	if trailing.Code != http.StatusBadRequest {
		t.Fatalf("trailing body response = %d %s", trailing.Code, trailing.Body.String())
	}
	mismatch := rawPut("other", `{"apiVersion":"sandman.workspaces/v1","kind":"Workspace","name":"docs","environments":{"dev":{"kind":"custom"}}}`)
	if mismatch.Code != http.StatusBadRequest {
		t.Fatalf("name mismatch response = %d %s", mismatch.Code, mismatch.Body.String())
	}

	invalid := []client.Workspace{
		func() client.Workspace {
			w := sampleWorkspace("bad")
			w.Environments["dev"] = client.WorkspaceEnvironment{Kind: "development", Repos: []string{"raw-data"}}
			w.Environments["prod"] = client.WorkspaceEnvironment{Kind: "production", Repos: []string{"raw-data"}}
			return w
		}(),
		func() client.Workspace {
			w := sampleWorkspace("bad")
			env := w.Environments["dev"]
			env.Config.Variables["API_TOKEN"] = "literal"
			w.Environments["dev"] = env
			return w
		}(),
		func() client.Workspace {
			w := sampleWorkspace("bad")
			env := w.Environments["dev"]
			env.Retention.Logs = "soon"
			w.Environments["dev"] = env
			return w
		}(),
	}
	for i, def := range invalid {
		if _, err := c.PutWorkspace(def); err == nil {
			t.Fatalf("invalid workspace %d accepted", i)
		} else {
			var apiErr *client.Error
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Code != "invalid_workspace" {
				t.Fatalf("invalid workspace %d error = %v", i, err)
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(state, "workspaces")); err == nil {
		for _, entry := range entries {
			if entry.Name() == "bad.json" {
				t.Fatal("invalid workspace was persisted")
			}
		}
	}
}

func TestWorkspacesMigrationCreatesDefaultAndLegacyOwnership(t *testing.T) {
	state := t.TempDir()
	s := store.New(state)
	if err := s.CreateRepo("legacy-repo"); err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestPipeline(t, state, "legacy-pipe")

	res, err := migrations.Apply(state, migrations.Options{})
	if err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if res.NoOp {
		t.Fatal("initial migration was a no-op")
	}
	for _, rel := range []string{"workspaces/default.json", "workspaces/ownership.json"} {
		if _, err := os.Stat(filepath.Join(state, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("migration missing %s: %v", rel, err)
		}
	}
	rawOwn, err := os.ReadFile(filepath.Join(state, "workspaces", "ownership.json"))
	if err != nil {
		t.Fatal(err)
	}
	var own client.WorkspaceOwnership
	if err := json.Unmarshal(rawOwn, &own); err != nil {
		t.Fatalf("decode migrated ownership: %v", err)
	}
	if own.Repos["legacy-repo"].Workspace != client.DefaultWorkspaceName || own.Pipelines["legacy-pipe"].Environment != client.DefaultEnvironmentName {
		t.Fatalf("migrated ownership = %+v", own)
	}
	// Idempotent replay.
	again, err := migrations.Apply(state, migrations.Options{})
	if err != nil || !again.NoOp {
		t.Fatalf("second apply = %+v err=%v, want no-op", again, err)
	}

	d := &daemon{state: state, name: "migrated", store: s, hosts: newHostRegistry(time.Minute), running: map[string]*runningJob{}}
	d.runtime()
	srv := httptest.NewServer(d.apiHandler())
	defer srv.Close()
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	list, err := c.ListWorkspaces()
	if err != nil || len(list.Workspaces) != 1 || list.Workspaces[0].Name != client.DefaultWorkspaceName {
		t.Fatalf("migrated workspaces = %+v err=%v", list, err)
	}
	env, err := c.GetWorkspaceEnvironment(client.DefaultWorkspaceName, client.DefaultEnvironmentName)
	if err != nil {
		t.Fatalf("migrated default environment: %v", err)
	}
	if !containsString(env.Repos, "legacy-repo") || !containsString(env.Pipelines, "legacy-pipe") {
		t.Fatalf("default environment after migration = %+v", env)
	}
	owner, err := c.GetWorkspaceResourceOwner("repo", "legacy-repo")
	if err != nil || owner.Owner.Workspace != client.DefaultWorkspaceName || owner.Owner.Environment != client.DefaultEnvironmentName {
		t.Fatalf("legacy repo owner = %+v err=%v", owner, err)
	}
}

func TestWorkspaceRoutesRejectMalformedAdoptAndUnknown(t *testing.T) {
	d, _, _ := newWorkspaceTestDaemon(t)
	h := d.apiHandler()
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do(http.MethodPost, "/api/v1/workspaces/docs/adopt", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty adopt = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/v1/ownership/bogus/x", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad owner kind = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/v1/ownership/repo/missing", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing owner = %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodGet, "/api/v1/workspaces/nope/environments/dev", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("missing workspace env = %d %s", rec.Code, rec.Body.String())
	}
}
