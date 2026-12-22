package main

// CI guard for operator-facing state ownership documentation.
//
// The generated inventory doc must exist and list every declared state root,
// and the key operator runbooks must link to it so every state location is
// discoverable from backup, restore, retention, upgrade, and recovery docs.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/stateinventory"
)

func TestStateOwnershipOperatorDocLinks(t *testing.T) {
	const inventoryPath = "docs/operations/state-ownership.md"
	body, err := os.ReadFile(filepath.FromSlash(inventoryPath))
	if err != nil {
		t.Fatalf("read %s: %v (run UPDATE_STATE_OWNERSHIP_DOC=1 go test ./internal/stateinventory -run '^TestStateOwnershipDocInSync$')", inventoryPath, err)
	}
	doc := string(body)
	for _, entry := range stateinventory.All() {
		if !strings.Contains(doc, "| `"+entry.Name+"` |") {
			t.Errorf("%s does not list declared daemon state root %q", inventoryPath, entry.Name)
		}
	}
	worker := stateinventory.WorkerCache()
	if !strings.Contains(doc, "| `"+worker.Name+"` |") {
		t.Errorf("%s does not list declared worker-local state root %q", inventoryPath, worker.Name)
	}
	for _, link := range []string{
		"](../architecture/correctness-invariants.md)",
		"](../architecture/lifecycle-models.md)",
	} {
		if !strings.Contains(doc, link) {
			t.Errorf("%s does not link product guarantee document %q", inventoryPath, link)
		}
	}

	productGuaranteeDocs := []string{
		"docs/architecture/correctness-invariants.md",
		"docs/architecture/lifecycle-models.md",
	}
	for _, name := range productGuaranteeDocs {
		b, err := os.ReadFile(filepath.FromSlash(name))
		if err != nil {
			t.Errorf("read %s: %v", name, err)
			continue
		}
		if !strings.Contains(string(b), "](../operations/state-ownership.md)") {
			t.Errorf("%s must link to %s so durable state guarantees remain discoverable", name, inventoryPath)
		}
	}

	operatorDocs := []string{
		"docs/operations/upgrade-recovery.md",
		"docs/operations/migrations.md",
		"docs/operations/backup.md",
		"docs/operations/runbook-operations.md",
		"docs/operations/storage-retention.md",
	}
	for _, name := range operatorDocs {
		b, err := os.ReadFile(filepath.FromSlash(name))
		if err != nil {
			t.Errorf("read %s: %v", name, err)
			continue
		}
		if !strings.Contains(string(b), "](state-ownership.md") {
			t.Errorf("%s must link to %s so state locations remain discoverable", name, inventoryPath)
		}
	}
}
