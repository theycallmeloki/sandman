package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"sandman/client"
)

func runCLICommand(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	var out, errB bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errB)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestStorageAndRetentionCLI(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	var confirmSeen atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/storage":
			_ = json.NewEncoder(w).Encode(client.StorageReport{
				GeneratedAt:  "2026-01-01T00:00:00Z",
				Repositories: client.StorageRepositories{Repos: 1, LogicalBytes: 20, UniqueBlobBytes: 10, DedupSavingsBytes: 10},
			})
		case "/api/v1/retention/plan":
			_ = json.NewEncoder(w).Encode(client.RetentionPlan{
				GeneratedAt: "2026-01-01T00:00:00Z",
				Categories:  []client.RetentionCategory{{Name: "logs", Remove: 2, RemoveBytes: 4}},
				TotalRemove: 2, TotalRemoveBytes: 4,
			})
		case "/api/v1/retention/apply":
			var body struct {
				Confirm bool `json:"confirm"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			confirmSeen.Store(body.Confirm)
			_ = json.NewEncoder(w).Encode(client.RetentionApplyResult{Applied: true, TotalRemoved: 2, ReclaimedBytes: 4})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr = strings.TrimPrefix(srv.URL, "http://")

	out, err := runCLICommand(t, newStorageCmd(), "--json")
	if err != nil || !strings.Contains(out, `"repositories"`) {
		t.Fatalf("storage --json: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newStorageCmd())
	if err != nil || !strings.Contains(out, "storage report") {
		t.Fatalf("storage human: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newRetentionPlanCmd(), "--json")
	if err != nil || !strings.Contains(out, `"categories"`) {
		t.Fatalf("retention plan --json: %v out=%s", err, out)
	}
	out, err = runCLICommand(t, newRetentionPlanCmd())
	if err != nil || !strings.Contains(out, "retention plan") || !strings.Contains(out, "logs") {
		t.Fatalf("retention plan human: %v out=%s", err, out)
	}
	if _, err := runCLICommand(t, newRetentionApplyCmd()); err == nil {
		t.Fatal("retention apply without --yes returned nil")
	}
	out, err = runCLICommand(t, newRetentionApplyCmd(), "--yes", "--json")
	if err != nil || !strings.Contains(out, `"applied": true`) {
		t.Fatalf("retention apply --yes: %v out=%s", err, out)
	}
	if !confirmSeen.Load() {
		t.Fatal("retention apply did not send confirm=true")
	}
}
