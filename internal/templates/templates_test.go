package templates

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/project"
)

type emptyLiveClient struct{}

func (emptyLiveClient) ListRepos() ([]client.Repo, error)             { return nil, nil }
func (emptyLiveClient) ListPipelines() ([]client.PipelineInfo, error) { return nil, nil }
func (emptyLiveClient) ListSecrets() ([]client.SecretInfo, error)     { return nil, nil }

func TestAllTemplatesValidatePlanAndManifest(t *testing.T) {
	primary := map[string]string{
		"python-etl":          "transform",
		"document-ocr":        "ocr",
		"embeddings":          "embed",
		"model-evaluation":    "evaluate",
		"image-processing":    "process",
		"repository-analysis": "analyze",
	}
	samples := map[string]string{
		"python-etl":          "data/orders.csv",
		"document-ocr":        "data/receipt.pgm",
		"embeddings":          "data/corpus.jsonl",
		"model-evaluation":    "data/evaluation.csv",
		"image-processing":    "data/sample.ppm",
		"repository-analysis": "data/repository.json",
	}
	for _, tmpl := range Names() {
		t.Run(tmpl, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), tmpl)
			report, err := Init(InitOptions{Template: tmpl, Directory: dir, Name: tmpl + "-demo"})
			if err != nil {
				t.Fatalf("init: %v", err)
			}
			if len(report.Conflicts) != 0 {
				t.Fatalf("unexpected conflicts: %+v", report.Conflicts)
			}
			if report.SchemaVersion != 1 || report.Template != tmpl || report.Project != tmpl+"-demo" {
				t.Fatalf("report header = %+v", report)
			}
			// Every generated path is reported in sorted order, including the manifest.
			paths := make([]string, len(report.Files))
			for i, f := range report.Files {
				paths[i] = f.Path
				if f.Action != ActionCreated {
					t.Fatalf("first init action %s = %s, want created", f.Path, f.Action)
				}
			}
			if !isSorted(paths) {
				t.Fatalf("report files not sorted: %v", paths)
			}
			wantPaths := []string{".gitignore", ".sandman/contexts.yaml", ".sandman/template.json", ".sandman/workspace.yaml", "README.md", samples[tmpl], "sandman.yaml"}
			if strings.Join(paths, ",") != strings.Join(wantPaths, ",") {
				t.Fatalf("paths = %v, want %v", paths, wantPaths)
			}
			if len(report.SampleData) != 1 {
				t.Fatalf("sampleData = %+v", report.SampleData)
			}
			sampleRel := strings.TrimPrefix(samples[tmpl], "data/")
			if report.SampleData[0].Repo != "raw" || report.SampleData[0].Branch != "master" || report.SampleData[0].Path != sampleRel {
				t.Fatalf("sampleData = %+v, want raw@master:%s", report.SampleData, sampleRel)
			}

			// Manifest schema, checksums, and roles.
			manifestBytes, err := os.ReadFile(filepath.Join(dir, ".sandman", "template.json"))
			if err != nil {
				t.Fatalf("read manifest: %v", err)
			}
			m, err := ParseManifest(manifestBytes)
			if err != nil {
				t.Fatalf("parse manifest: %v", err)
			}
			if m.Template != tmpl || m.TemplateVersion != 1 || m.Project != tmpl+"-demo" || m.PrimaryPipeline != primary[tmpl] {
				t.Fatalf("manifest header = %+v", m)
			}
			if len(m.SampleData) != 1 || m.SampleData[0].Repo != "raw" || m.SampleData[0].Branch != "master" || m.SampleData[0].Dir != "data" {
				t.Fatalf("manifest sampleData = %+v", m.SampleData)
			}
			if _, hasSelf := m.Files[".sandman/template.json"]; hasSelf {
				t.Fatal("manifest must not checksum itself")
			}
			if len(m.Files) != 6 {
				t.Fatalf("manifest files = %d, want 6", len(m.Files))
			}
			bindings, err := project.LoadWorkspaceBindingsFile(filepath.Join(dir, ".sandman", "workspace.yaml"))
			if err != nil {
				t.Fatalf("load workspace bindings: %v", err)
			}
			if bindings.Workspace != tmpl+"-demo" || len(bindings.Environments) != 1 || bindings.Environments["dev"].Context != "dev" {
				t.Fatalf("workspace bindings = %+v", bindings)
			}
			for rel, f := range m.Files {
				data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatalf("read %s: %v", rel, err)
				}
				if got := SHA256Hex(data); got != f.SHA256 {
					t.Fatalf("%s checksum = %s, manifest %s", rel, got, f.SHA256)
				}
				if bytes.ContainsRune(data, '\r') {
					t.Fatalf("%s contains CR; generated files must be LF-only", rel)
				}
				switch rel {
				case "sandman.yaml", "README.md", ".gitignore":
					if f.Role != RoleManaged {
						t.Fatalf("%s role = %s, want managed", rel, f.Role)
					}
				default:
					if f.Role != RoleSeeded {
						t.Fatalf("%s role = %s, want seeded", rel, f.Role)
					}
				}
			}
			// Fixed sample bytes: re-rendering yields identical content.
			sc1, err := Build(tmpl, tmpl+"-demo")
			if err != nil {
				t.Fatalf("build1: %v", err)
			}
			sc2, err := Build(tmpl, tmpl+"-demo")
			if err != nil {
				t.Fatalf("build2: %v", err)
			}
			if !bytes.Equal(sc1.Files[samples[tmpl]], sc2.Files[samples[tmpl]]) {
				t.Fatal("sample bytes are not deterministic")
			}
			// The generated project validates and plans as creates offline.
			p, rep := project.ParseFile(filepath.Join(dir, "sandman.yaml"))
			if !rep.Valid {
				t.Fatalf("validate failed: %+v", rep.Diagnostics)
			}
			if p.Name != tmpl+"-demo" || len(p.Pipelines) != 1 || p.Pipelines[0].Name != primary[tmpl] {
				t.Fatalf("project shape = %+v", p)
			}
			if p.Pipelines[0].Placement != "cpu" || p.Pipelines[0].JobTimeout == "" || p.Images[0].Ref != "python:3.12-slim" {
				t.Fatalf("pipeline contract mismatch: %+v images=%+v", p.Pipelines[0], p.Images)
			}
			plan, err := project.PlanLive(emptyLiveClient{}, p, "sandman.yaml")
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			if plan.NoChanges || len(plan.MissingSecrets) != 0 {
				t.Fatalf("plan = %+v", plan)
			}
			if strings.Join(plan.NewRepos, ",") != "raw" {
				t.Fatalf("plan newRepos = %v, want raw", plan.NewRepos)
			}
			if len(plan.Pipelines) != 1 || plan.Pipelines[0].Name != primary[tmpl] || plan.Pipelines[0].Action != project.ActionCreate {
				t.Fatalf("plan pipelines = %+v", plan.Pipelines)
			}
		})
	}
}

func isSorted(xs []string) bool {
	for i := 1; i < len(xs); i++ {
		if xs[i-1] > xs[i] {
			return false
		}
	}
	return true
}

func TestDeriveProjectName(t *testing.T) {
	cases := []struct{ dir, tmpl, want string }{
		{"/tmp/My Project", "python-etl", "my-project"},
		{"/tmp/.Hidden Name", "document-ocr", "hidden-name"},
		{"/tmp/---", "embeddings", "embeddings-demo"},
		{"/tmp/...", "embeddings", "embeddings-demo"},
		{"/tmp/UPPER_case-1", "image-processing", "upper_case-1"},
		{"/tmp/a/b/Weird!Name", "repository-analysis", "weird-name"},
	}
	for _, tc := range cases {
		if got := DeriveProjectName(tc.dir, tc.tmpl); got != tc.want {
			t.Fatalf("DeriveProjectName(%q, %q) = %q, want %q", tc.dir, tc.tmpl, got, tc.want)
		}
	}
	for _, bad := range []string{"", ".", "..", ".hidden", "a/b", `a\b`} {
		if ValidateProjectName(bad) {
			t.Fatalf("ValidateProjectName(%q) = true, want false", bad)
		}
	}
}

func TestInitIdempotentAndConflicts(t *testing.T) {
	dir := t.TempDir()
	opts := InitOptions{Template: "python-etl", Directory: dir, Name: "demo"}
	rep1, err := Init(opts)
	if err != nil || len(rep1.Conflicts) != 0 {
		t.Fatalf("first init: %v conflicts=%+v", err, rep1)
	}
	type snapshot struct {
		data  []byte
		mtime int64
	}
	before := map[string]snapshot{}
	for _, f := range rep1.Files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", f.Path, err)
		}
		info, _ := os.Stat(p)
		before[f.Path] = snapshot{data: data, mtime: info.ModTime().UnixNano()}
	}
	/* second init is byte-identical and writes nothing */
	rep2, err := Init(opts)
	if err != nil || len(rep2.Conflicts) != 0 {
		t.Fatalf("second init: %v conflicts=%+v", err, rep2)
	}
	for _, f := range rep2.Files {
		if f.Action == ActionCreated || f.Action == ActionReplaced {
			t.Fatalf("second init action %s = %s, want unchanged/kept", f.Path, f.Action)
		}
		// Seeded unmodified files may report unchanged; managed report unchanged.
		if f.Path == "sandman.yaml" || f.Path == "README.md" || f.Path == ".gitignore" || f.Path == ".sandman/template.json" {
			if f.Action != ActionUnchanged {
				t.Fatalf("second init action %s = %s, want unchanged", f.Path, f.Action)
			}
		}
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		data, _ := os.ReadFile(p)
		info, _ := os.Stat(p)
		if !bytes.Equal(data, before[f.Path].data) || info.ModTime().UnixNano() != before[f.Path].mtime {
			t.Fatalf("second init modified %s", f.Path)
		}
	}

	/* modified managed file conflicts and writes nothing (even missing managed file not restored) */
	readme := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readme, []byte("user edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitignore := filepath.Join(dir, ".gitignore")
	if err := os.Remove(gitignore); err != nil {
		t.Fatal(err)
	}
	manifestBefore, _ := os.ReadFile(filepath.Join(dir, ".sandman", "template.json"))
	rep3, err := Init(opts)
	if err != nil {
		t.Fatalf("conflict init error: %v", err)
	}
	if len(rep3.Conflicts) == 0 {
		t.Fatal("expected conflict for modified managed file")
	}
	if got, _ := os.ReadFile(readme); string(got) != "user edit\n" {
		t.Fatalf("conflict overwrote README: %q", got)
	}
	if _, err := os.Stat(gitignore); !os.IsNotExist(err) {
		t.Fatalf("conflict wrote missing .gitignore: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, ".sandman", "template.json")); !bytes.Equal(got, manifestBefore) {
		t.Fatal("conflict modified manifest")
	}

	/* --force replaces modified managed files, restores missing managed, keeps modified seeded */
	seeded := filepath.Join(dir, "data", "orders.csv")
	if err := os.WriteFile(seeded, []byte("custom,data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep4, err := Init(InitOptions{Template: "python-etl", Directory: dir, Name: "demo", Force: true})
	if err != nil {
		t.Fatalf("force init: %v", err)
	}
	if len(rep4.Conflicts) != 0 {
		t.Fatalf("force conflicts = %+v", rep4.Conflicts)
	}
	actions := map[string]string{}
	for _, f := range rep4.Files {
		actions[f.Path] = f.Action
	}
	if actions["README.md"] != ActionReplaced || actions[".gitignore"] != ActionCreated || actions["data/orders.csv"] != ActionKept {
		t.Fatalf("force actions = %+v", actions)
	}
	if got, _ := os.ReadFile(readme); string(got) == "user edit\n" {
		t.Fatal("force did not replace modified managed README")
	}
	if got, _ := os.ReadFile(seeded); string(got) != "custom,data\n" {
		t.Fatalf("force modified seeded file: %q", got)
	}
}

func TestInitUnmanagedCollisionAndTemplateMismatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("user readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Init(InitOptions{Template: "python-etl", Directory: dir, Name: "demo", Force: true})
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if len(rep.Conflicts) != 1 || rep.Conflicts[0].Path != "README.md" || !strings.Contains(rep.Conflicts[0].Reason, "unmanaged") {
		t.Fatalf("conflicts = %+v", rep.Conflicts)
	}
	if _, err := os.Stat(filepath.Join(dir, "sandman.yaml")); !os.IsNotExist(err) {
		t.Fatalf("unmanaged collision wrote sandman.yaml: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "README.md")); string(got) != "user readme\n" {
		t.Fatalf("unmanaged README overwritten: %q", got)
	}

	dir2 := t.TempDir()
	if _, err := Init(InitOptions{Template: "python-etl", Directory: dir2, Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	rep2, err := Init(InitOptions{Template: "document-ocr", Directory: dir2, Name: "demo", Force: true})
	if err != nil {
		t.Fatalf("mismatch init: %v", err)
	}
	if len(rep2.Conflicts) == 0 {
		t.Fatal("expected template mismatch conflict")
	}
	found := false
	for _, c := range rep2.Conflicts {
		if c.Path == ".sandman/template.json" && strings.Contains(c.Reason, "template_mismatch") {
			found = true
		}
	}
	if !found {
		t.Fatalf("conflicts = %+v", rep2.Conflicts)
	}
	m, err := ReadManifestFile(filepath.Join(dir2, ".sandman", "template.json"))
	if err != nil || m.Template != "python-etl" {
		t.Fatalf("template mismatch changed manifest: %+v err=%v", m, err)
	}
}
