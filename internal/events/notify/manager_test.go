package notify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func hookConfig(ref string) client.NotificationConfig {
	return client.NotificationConfig{Enabled: true, Integrations: []client.NotificationIntegration{
		{ID: "hook", Type: "webhook", Enabled: true, URL: "https://example.invalid/hook", SecretRef: ref, Events: []string{"*"}},
	}}
}

func TestEnqueueRetriesAfterFailedSave(t *testing.T) {
	dir := t.TempDir()
	opts := Options{Resolve: func(string) (string, error) { return "", nil }}
	m, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.SetConfig(hookConfig("")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, stateName)
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	ev := client.NotificationEvent{ID: "job-1", Type: "job.failed"}
	if added, err := m.Enqueue(ev); err == nil || added != 0 || m.Status().Pending != 0 {
		t.Fatalf("failed save left queued deliveries: added=%d err=%v pending=%d", added, err, m.Status().Pending)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if added, err := m.Enqueue(ev); err != nil || added != 1 {
		t.Fatalf("retry added=%d err=%v", added, err)
	}
	restored, err := Open(dir, opts)
	if err != nil {
		t.Fatal(err)
	}
	if added, err := restored.Enqueue(ev); err != nil || added != 0 || restored.Status().Pending != 1 {
		t.Fatalf("restart added=%d err=%v pending=%d", added, err, restored.Status().Pending)
	}
}

func TestEnqueueRedactsAcrossConfigChange(t *testing.T) {
	dir := t.TempDir()
	var m *Manager
	resolve := func(ref string) (string, error) {
		if ref == "old" {
			if _, err := m.SetConfig(hookConfig("new")); err != nil {
				t.Fatal(err)
			}
		}
		return ref + "-credential", nil
	}
	var err error
	m, err = Open(dir, Options{Resolve: resolve})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.SetConfig(hookConfig("old")); err != nil {
		t.Fatal(err)
	}
	ev := client.NotificationEvent{ID: "job-1", Type: "job.failed", Reason: "failure old-credential new-credential"}
	if added, err := m.Enqueue(ev); err != nil || added != 1 {
		t.Fatalf("added=%d err=%v", added, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, stateName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "credential") || !strings.Contains(string(data), "failure") {
		t.Fatal("expected persisted reason with both credentials redacted")
	}
}
