package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	wsmodel "sandman/internal/workspace"
)

func TestWorkspaceCLIValidateApplyShowListAdoptOwnerDelete(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()

	var (
		mu         sync.Mutex
		workspaces = map[string]client.WorkspaceDetail{}
		putCalls   int
		adoptReq   client.WorkspaceAdoptRequest
		delDetach  bool
	)
	detailFor := func(def client.Workspace) client.WorkspaceDetail {
		return client.WorkspaceDetail{
			SchemaVersion: client.WorkspaceSchemaVersion,
			Workspace:     def,
			Version:       1,
			ContentHash:   wsmodel.CanonicalHash(def),
			Ownership: client.WorkspaceOwnership{
				SchemaVersion: client.WorkspaceSchemaVersion,
				Repos: map[string]client.WorkspaceOwner{
					"raw-data": {Workspace: def.Name, Environment: firstEnvName(def)},
				},
			},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/workspaces":
			list := client.WorkspaceList{SchemaVersion: client.WorkspaceSchemaVersion}
			for _, ws := range workspaces {
				list.Workspaces = append(list.Workspaces, ws)
			}
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/workspaces/"):
			var def client.Workspace
			if err := json.NewDecoder(r.Body).Decode(&def); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad workspace"})
				return
			}
			putCalls++
			ws := detailFor(def)
			ws.Changed = true
			workspaces[def.Name] = ws
			_ = json.NewEncoder(w).Encode(ws)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/ownership/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/ownership/"), "/")
			if len(parts) != 2 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(client.WorkspaceOwnershipRecord{
				SchemaVersion: client.WorkspaceSchemaVersion,
				Kind:          parts[0],
				Name:          parts[1],
				Owner:         client.WorkspaceOwner{Workspace: "ml-platform", Environment: "dev"},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/adopt"):
			if err := json.NewDecoder(r.Body).Decode(&adoptReq); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad adopt"})
				return
			}
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/"), "/adopt")
			ws := workspaces[name]
			_ = json.NewEncoder(w).Encode(client.WorkspaceAdoptResult{
				SchemaVersion: client.WorkspaceSchemaVersion,
				Workspace:     ws,
				Environment:   adoptReq.Environment,
				Repos:         adoptReq.Repos,
				Changed:       true,
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/workspaces/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/")
			ws, ok := workspaces[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "workspace not found", "code": "workspace_not_found"})
				return
			}
			_ = json.NewEncoder(w).Encode(ws)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/workspaces/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/v1/workspaces/")
			delDetach = r.URL.Query().Get("detach") == "1"
			delete(workspaces, name)
			_ = json.NewEncoder(w).Encode(map[string]string{"deleted": name})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	file := filepath.Join(t.TempDir(), "workspace.yaml")
	if err := os.WriteFile(file, []byte(`apiVersion: sandman.workspaces/v1
kind: Workspace
name: ml-platform
environments:
  dev:
    kind: development
    repos: [raw-data]
    pipelines: [extract]
    policies:
      promotion:
        validationPolicy: advisory
`), 0o600); err != nil {
		t.Fatal(err)
	}

	out, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "validate", file, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace validate --json error=%v stderr=%s", err, errOut)
	}
	var validateReport struct {
		SchemaVersion int              `json:"schemaVersion"`
		Valid         bool             `json:"valid"`
		Workspace     client.Workspace `json:"workspace"`
	}
	if err := json.Unmarshal([]byte(out), &validateReport); err != nil || !validateReport.Valid ||
		validateReport.SchemaVersion != WorkspaceSchemaVersion || validateReport.Workspace.Name != "ml-platform" {
		t.Fatalf("workspace validate JSON = %s err=%v", out, err)
	}
	badFile := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badFile, []byte("apiVersion: sandman.workspaces/v1\nkind: Workspace\nname: bad\nenvironments:\n  dev:\n    kind: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "validate", badFile, "--json"); err == nil || errOut == "" {
		t.Fatalf("invalid workspace validate err=%v stderr=%q", err, errOut)
	}

	// plan create (no daemon state yet)
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "plan", file, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace plan error=%v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, `"action": "create"`) {
		t.Fatalf("workspace plan JSON = %s", out)
	}

	// apply
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "apply", file, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace apply error=%v stderr=%s", err, errOut)
	}
	if putCalls != 1 || !strings.Contains(out, `"name": "ml-platform"`) || !strings.Contains(out, `"validationPolicy": "advisory"`) {
		t.Fatalf("workspace apply calls=%d out=%s", putCalls, out)
	}
	human, err := runCLICommand(t, newWorkspaceCmd(), "apply", file)
	if err != nil || !strings.Contains(human, "applied workspace ml-platform") || !strings.Contains(human, "policies: promotion=advisory") {
		t.Fatalf("workspace apply human = %q err=%v", human, err)
	}
	if putCalls != 2 {
		t.Fatalf("apply human calls = %d", putCalls)
	}

	// plan unchanged against existing workspace
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "plan", file, "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace plan existing error=%v stderr=%s", err, errOut)
	}
	if !strings.Contains(out, `"action": "unchanged"`) {
		t.Fatalf("workspace plan existing JSON = %s", out)
	}

	// show and list
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "show", "ml-platform", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"schemaVersion": 1`) || !strings.Contains(out, `"raw-data"`) {
		t.Fatalf("workspace show error=%v stderr=%s out=%s", err, errOut, out)
	}
	human, err = runCLICommand(t, newWorkspaceCmd(), "list")
	if err != nil || !strings.Contains(human, "ml-platform") || !strings.Contains(human, "PIPELINES") {
		t.Fatalf("workspace list human = %q err=%v", human, err)
	}
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "list", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"workspaces"`) {
		t.Fatalf("workspace list JSON error=%v stderr=%s out=%s", err, errOut, out)
	}
	human, err = runCLICommand(t, newWorkspaceCmd(), "status")
	if err != nil || !strings.Contains(human, "workspaces: 1") {
		t.Fatalf("workspace status human = %q err=%v", human, err)
	}

	// adopt
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "adopt", "ml-platform",
		"--environment", "dev", "--repo", "raw-data", "--from-workspace", "default", "--from-environment", "default", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace adopt error=%v stderr=%s", err, errOut)
	}
	if adoptReq.Environment != "dev" || len(adoptReq.Repos) != 1 || adoptReq.Repos[0] != "raw-data" ||
		adoptReq.ExpectedOwner == nil || adoptReq.ExpectedOwner.Workspace != "default" ||
		!strings.Contains(out, `"changed": true`) {
		t.Fatalf("workspace adopt req=%+v out=%s", adoptReq, out)
	}
	human, err = runCLICommand(t, newWorkspaceCmd(), "adopt", "ml-platform", "--environment", "dev", "--pipeline", "extract")
	if err != nil || !strings.Contains(human, "adopted resources into ml-platform/dev") {
		t.Fatalf("workspace adopt human = %q err=%v", human, err)
	}

	// owner
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "owner", "repo", "raw-data", "--json")
	if err != nil || errOut != "" || !strings.Contains(out, `"workspace": "ml-platform"`) {
		t.Fatalf("workspace owner error=%v stderr=%s out=%s", err, errOut, out)
	}
	human, err = runCLICommand(t, newWorkspaceCmd(), "owner", "repo", "raw-data")
	if err != nil || !strings.Contains(human, "repo raw-data: ml-platform/dev") {
		t.Fatalf("workspace owner human = %q err=%v", human, err)
	}

	// delete with detach
	out, errOut, err = runJSONContractCommand(t, newWorkspaceCmd(), "delete", "ml-platform", "--detach", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("workspace delete error=%v stderr=%s", err, errOut)
	}
	if !delDetach || !strings.Contains(out, `"detached": true`) {
		t.Fatalf("workspace delete detach=%v out=%s", delDetach, out)
	}
	if _, errOut, err := runJSONContractCommand(t, newWorkspaceCmd(), "show", "ml-platform", "--json"); err == nil || errOut == "" {
		t.Fatalf("show deleted workspace err=%v stderr=%q", err, errOut)
	}
}

func firstEnvName(def client.Workspace) string {
	for name := range def.Environments {
		return name
	}
	return ""
}
