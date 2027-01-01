package workspace

import (
	"testing"

	"sandman/client"
)

func ownershipTestIndex() client.WorkspaceOwnership {
	own := EmptyOwnership()
	own.Repos["docs-raw"] = client.WorkspaceOwner{Workspace: "docs", Environment: "dev"}
	own.Repos["search-raw"] = client.WorkspaceOwner{Workspace: "docs", Environment: "prod"}
	own.Repos["other-raw"] = client.WorkspaceOwner{Workspace: "other", Environment: "dev"}
	own.Pipelines["docs-extract"] = client.WorkspaceOwner{Workspace: "docs", Environment: "dev"}
	own.Pipelines["search-api"] = client.WorkspaceOwner{Workspace: "other", Environment: "prod"}
	own.Deployments["docs-dev"] = client.WorkspaceOwner{Workspace: "docs", Environment: "dev"}
	own.Deployments["other-prod"] = client.WorkspaceOwner{Workspace: "other", Environment: "prod"}
	return own
}

func TestCloneOwnershipIsIsolated(t *testing.T) {
	original := ownershipTestIndex()
	cloned := CloneOwnership(original)

	cloned.Repos["docs-raw"] = client.WorkspaceOwner{Workspace: "mutated", Environment: "dev"}
	delete(cloned.Repos, "other-raw")
	cloned.Repos["new-repo"] = client.WorkspaceOwner{Workspace: "docs", Environment: "prod"}
	cloned.Pipelines["docs-extract"] = client.WorkspaceOwner{Workspace: "mutated", Environment: "dev"}
	delete(cloned.Deployments, "docs-dev")

	if got := original.Repos["docs-raw"]; got.Workspace != "docs" || got.Environment != "dev" {
		t.Fatalf("clone mutation changed original repo: %+v", got)
	}
	if _, ok := original.Repos["other-raw"]; !ok {
		t.Fatal("clone deletion removed original repo")
	}
	if _, ok := original.Repos["new-repo"]; ok {
		t.Fatal("clone insertion leaked into original repos")
	}
	if got := original.Pipelines["docs-extract"]; got.Workspace != "docs" {
		t.Fatalf("clone mutation changed original pipeline: %+v", got)
	}
	if _, ok := original.Deployments["docs-dev"]; !ok {
		t.Fatal("clone deletion removed original deployment")
	}

	original.Repos["other-raw"] = client.WorkspaceOwner{Workspace: "changed", Environment: "dev"}
	if _, ok := cloned.Repos["other-raw"]; ok {
		t.Fatal("original insertion leaked into clone")
	}

	empty := CloneOwnership(client.WorkspaceOwnership{})
	if empty.SchemaVersion != client.WorkspaceSchemaVersion {
		t.Fatalf("clone schema version = %d", empty.SchemaVersion)
	}
	if empty.Repos == nil || empty.Pipelines == nil || empty.Deployments == nil {
		t.Fatalf("clone returned nil maps: %+v", empty)
	}
}

func TestOwnershipFilterScopesWorkspaceAndEnvironment(t *testing.T) {
	own := ownershipTestIndex()

	dev := OwnershipFilter(own, "docs", "dev")
	if len(dev.Repos) != 1 || len(dev.Pipelines) != 1 || len(dev.Deployments) != 1 {
		t.Fatalf("dev filter = %+v", dev)
	}
	if _, ok := dev.Repos["docs-raw"]; !ok {
		t.Fatalf("dev repos = %+v", dev.Repos)
	}
	if _, ok := dev.Pipelines["docs-extract"]; !ok {
		t.Fatalf("dev pipelines = %+v", dev.Pipelines)
	}
	if _, ok := dev.Deployments["docs-dev"]; !ok {
		t.Fatalf("dev deployments = %+v", dev.Deployments)
	}
	if dev.SchemaVersion != client.WorkspaceSchemaVersion {
		t.Fatalf("filter schema version = %d", dev.SchemaVersion)
	}

	allDocs := OwnershipFilter(own, "docs", "")
	if len(allDocs.Repos) != 2 || len(allDocs.Pipelines) != 1 || len(allDocs.Deployments) != 1 {
		t.Fatalf("workspace filter = %+v", allDocs)
	}
	if _, ok := allDocs.Repos["search-raw"]; !ok {
		t.Fatalf("workspace filter missed prod repo: %+v", allDocs.Repos)
	}
	if _, ok := allDocs.Repos["other-raw"]; ok {
		t.Fatalf("workspace filter leaked other workspace: %+v", allDocs.Repos)
	}

	none := OwnershipFilter(own, "missing", "dev")
	if len(none.Repos) != 0 || len(none.Pipelines) != 0 || len(none.Deployments) != 0 {
		t.Fatalf("missing workspace filter = %+v", none)
	}
	if none.Repos == nil || none.Pipelines == nil || none.Deployments == nil {
		t.Fatalf("filter returned nil maps: %+v", none)
	}
	if len(own.Repos) != 3 || len(own.Pipelines) != 2 || len(own.Deployments) != 2 {
		t.Fatalf("filter mutated input: %+v", own)
	}
}

func TestOwnershipRemoveWorkspaceKeepsOtherOwners(t *testing.T) {
	own := ownershipTestIndex()
	if count := OwnershipCountWorkspace(own, "docs"); count != 4 {
		t.Fatalf("docs ownership count = %d, want 4", count)
	}

	OwnershipRemoveWorkspace(&own, "docs")
	if count := OwnershipCountWorkspace(own, "docs"); count != 0 {
		t.Fatalf("docs ownership count after removal = %d", count)
	}
	if len(own.Repos) != 1 || len(own.Pipelines) != 1 || len(own.Deployments) != 1 {
		t.Fatalf("removal changed unrelated ownership: %+v", own)
	}
	if got := own.Repos["other-raw"]; got.Workspace != "other" || got.Environment != "dev" {
		t.Fatalf("other repo after removal = %+v", got)
	}
	if got := own.Pipelines["search-api"]; got.Workspace != "other" || got.Environment != "prod" {
		t.Fatalf("other pipeline after removal = %+v", got)
	}
	if got := own.Deployments["other-prod"]; got.Workspace != "other" || got.Environment != "prod" {
		t.Fatalf("other deployment after removal = %+v", got)
	}

	OwnershipRemoveWorkspace(&own, "missing")
	if len(own.Repos) != 1 || len(own.Pipelines) != 1 || len(own.Deployments) != 1 {
		t.Fatalf("removing absent workspace changed index: %+v", own)
	}
}

func TestDeriveOwnershipAndKindNormalization(t *testing.T) {
	def := validDefinition()
	own := DeriveOwnership(def)
	lines := []struct {
		kind string
		name string
		env  string
	}{
		{OwnershipKindRepo, "raw-data", "dev"},
		{OwnershipKindRepo, "extract", "dev"},
		{OwnershipKindPipeline, "extract", "dev"},
		{OwnershipKindDeployment, "docs-extract-dev", "dev"},
		{OwnershipKindRepo, "search-index", "prod"},
		{OwnershipKindPipeline, "search-index", "prod"},
	}
	for _, tc := range lines {
		owner, ok := OwnershipLookup(own, tc.kind, tc.name)
		if !ok || owner.Workspace != def.Name || owner.Environment != tc.env {
			t.Fatalf("%s %q owner = %+v ok=%v", tc.kind, tc.name, owner, ok)
		}
	}

	cases := map[string]string{
		"repo":         OwnershipKindRepo,
		" Repository ": OwnershipKindRepo,
		"REPOSITORIES": OwnershipKindRepo,
		"pipeline":     OwnershipKindPipeline,
		"deployments":  OwnershipKindDeployment,
	}
	for input, want := range cases {
		got, ok := NormalizeOwnershipKind(input)
		if !ok || got != want {
			t.Fatalf("normalize %q = %q ok=%v, want %q", input, got, ok, want)
		}
	}
	if _, ok := NormalizeOwnershipKind("unknown"); ok {
		t.Fatal("unknown ownership kind accepted")
	}
	if got := OwnershipKindLabel(OwnershipKindRepo); got != "repository" {
		t.Fatalf("repo label = %q", got)
	}
	if got := OwnershipKindLabel("custom"); got != "custom" {
		t.Fatalf("unknown label = %q", got)
	}
}
