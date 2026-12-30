package quota

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"sandman/client"
)

func openManager(t *testing.T, dir string) *Manager {
	t.Helper()
	m, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOverridePrecedenceAndConfigIsolation(t *testing.T) {
	dir := t.TempDir()
	m := openManager(t, dir)
	cfg := client.QuotaConfig{
		Enabled:   true,
		Pipelines: map[string]client.QuotaLimits{"pipe": {Concurrency: 1}},
		Overrides: []client.QuotaOverride{
			{Scope: "pipeline", Name: "pipe", Priority: 1, Limits: client.QuotaLimits{Concurrency: 1, Admission: Refuse}},
			{Scope: "pipeline", Name: "pipe", Priority: 7, Limits: client.QuotaLimits{Concurrency: 2, Admission: Queue}},
		},
	}
	if err := m.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Pipelines["pipe"] = client.QuotaLimits{Concurrency: 100}
	cfg.Overrides[1].Limits.Concurrency = 100
	status := m.Status(nil)
	if status.Config.Pipelines["pipe"].Concurrency != 1 {
		t.Fatal("caller mutated installed configuration")
	}
	status.Config.Overrides[1].Limits.Concurrency = 100
	if !reflect.DeepEqual(m.Status(nil).Config, openManager(t, dir).Status(nil).Config) {
		t.Fatal("installed configuration diverged from disk")
	}
	env := ResolveEnvironment("ws", "dev", &client.WorkspaceQuotas{Overrides: []client.WorkspaceQuotaOverride{
		{Scope: "pipeline", Name: "pipe", Priority: 7, Limits: client.WorkspaceQuotaLimits{Concurrency: 3}},
		{Scope: "environment", Name: "dev", Limits: client.WorkspaceQuotaLimits{GPUs: 1}},
	}})
	m.mu.Lock()
	defer m.mu.Unlock()
	if got, ok := m.effectiveLimitsLocked("pipeline", "pipe", nil); !ok || got.Concurrency != 2 || got.Admission != Queue {
		t.Fatalf("pipeline priority: %+v", got)
	}
	if got, ok := m.effectiveLimitsLocked("pipeline", "pipe", &env); !ok || got.Concurrency != 3 {
		t.Fatalf("environment tie: %+v", got)
	}
	if got, ok := m.effectiveLimitsLocked("environment", "ws/dev", &env); !ok || got.GPUs != 1 {
		t.Fatalf("qualified environment: %+v", got)
	}
}

func TestAdmissionUsesMatchingReservationsAndRefusalWins(t *testing.T) {
	m := openManager(t, t.TempDir())
	cfg := client.QuotaConfig{
		Enabled: true, DefaultAdmission: Queue,
		Fleet:      client.QuotaLimits{Concurrency: 2},
		Projects:   map[string]client.QuotaLimits{"proj": {Concurrency: 1}},
		Pipelines:  map[string]client.QuotaLimits{"pipe": {Concurrency: 1, Admission: Refuse}},
		Workspaces: map[string]client.QuotaLimits{"ws": {Concurrency: 2}},
	}
	if err := m.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	env := ResolveEnvironment("ws", "dev", &client.WorkspaceQuotas{Limits: &client.WorkspaceQuotaLimits{Concurrency: 1}})
	req := Request{JobID: "a", Project: "proj", Pipeline: "pipe", Scope: env, GPUs: 1}
	first, _, err := m.Acquire(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	other, _, err := m.Acquire(Request{JobID: "b", Project: "other", Pipeline: "other", Scope: ResolveEnvironment("ws", "prod", nil), GPUs: 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer other()
	req.JobID = "c"
	cancel := make(chan struct{})
	close(cancel)
	_, decision, err := m.Acquire(req, cancel)
	var refusal *ExceededError
	if !errors.As(err, &refusal) || decision.Status != "refused" {
		t.Fatalf("decision=%+v err=%v", decision, err)
	}
	if len(decision.Diagnostics) != 5 {
		t.Fatalf("diagnostics: %+v", decision.Diagnostics)
	}
	for i, want := range []struct {
		scope string
		usage int64
	}{{"fleet", 2}, {"workspace", 2}, {"environment", 1}, {"project", 1}, {"pipeline", 1}} {
		got := decision.Diagnostics[i]
		if got.Scope != want.scope || got.Usage != want.usage {
			t.Errorf("diagnostic %d: %+v", i, got)
		}
	}
	st := m.Status([]Environment{env})
	if st.FleetUsage.GPUs != 3 || st.EnvironmentUsage["ws/dev"].GPUs != 1 || st.WorkspaceUsage["ws"].Concurrency != 2 {
		t.Fatalf("usage: %+v", st)
	}
}

func TestFailedStateWriteDoesNotReserveCapacity(t *testing.T) {
	dir := t.TempDir()
	m := openManager(t, dir)
	if err := m.SetConfig(client.QuotaConfig{Enabled: true, Fleet: client.QuotaLimits{Concurrency: 1}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateFileName)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	req := Request{JobID: "a", Pipeline: "pipe"}
	if _, _, err := m.Acquire(req, nil); err == nil {
		t.Fatal("expected state write failure")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	release, _, err := m.Acquire(req, nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	if st := openManager(t, dir).Status(nil); len(st.ActiveJobs) != 0 {
		t.Fatalf("leaked reservations: %+v", st.ActiveJobs)
	}
}
