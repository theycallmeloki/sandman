package worker

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"sandman/internal/execution"
)

func TestServicesStopAllIsLocalToWorker(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	var first, second Services
	ctx := context.Background()
	for name, services := range map[string]*Services{"first": &first, "second": &second} {
		if _, err := services.Start(ctx, execution.ServiceStartRequest{Name: name}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(services.StopAll)
	}
	dir := first.active["first"].dir
	first.StopAll()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("stopped service directory still present: %v", err)
	}
	req := execution.ServiceRefreshRequest{Name: "second", Files: []execution.ShipFile{{Path: "index.html", Data: []byte("updated")}}}
	if err := first.Refresh(ctx, req); err == nil {
		t.Fatal("first worker can refresh another worker's service")
	}
	if err := second.Refresh(ctx, req); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(second.active["second"].dir, "index.html"))
	if err != nil || string(b) != "updated" {
		t.Fatalf("second service content = %q, err = %v", b, err)
	}
}
