package cli

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestCommandRegistryCoversRegisteredCommands(t *testing.T) {
	if err := ValidateCommandRegistry(Commands()); err != nil {
		t.Fatal(err)
	}
}

func TestCommandRegistryDescriptionsNonEmpty(t *testing.T) {
	for _, m := range DefaultCommandRegistry.Commands() {
		if strings.TrimSpace(m.Short) == "" {
			t.Errorf("command metadata %q has empty Short description", m.Path)
		}
		if strings.TrimSpace(m.Synopsis()) == "" {
			t.Errorf("command metadata %q has empty synopsis", m.Path)
		}
	}
}

func TestCommandRegistryValidationRejectsBlankDescription(t *testing.T) {
	registry := newCommandRegistry(commandGroupInfo, []CommandMetadata{
		{Path: "sandman", Short: "root"},
		{Path: "repo", Group: GroupWorkingWithData, Short: "manage repositories"},
		{Path: "repo list"},
	})
	err := validateRegistry(registry)
	if err == nil {
		t.Fatal("registry validation accepted command metadata with blank Short description")
	}
	if !strings.Contains(err.Error(), `"repo list" has empty Short description`) {
		t.Fatalf("validation error %q missing blank description problem", err.Error())
	}
}

func TestCommandRegistryGroups(t *testing.T) {
	groups := CommandGroups()
	wantIDs := []CommandGroup{
		GroupGettingStarted,
		GroupDevelopingPipelines,
		GroupWorkingWithData,
		GroupReleasingData,
		GroupOperatingSandman,
	}
	if len(groups) != len(wantIDs) {
		t.Fatalf("command groups = %d, want %d", len(groups), len(wantIDs))
	}
	for i, id := range wantIDs {
		if groups[i].ID != id {
			t.Errorf("group[%d] = %q, want %q", i, groups[i].ID, id)
		}
		if strings.TrimSpace(groups[i].Title) == "" || strings.TrimSpace(groups[i].Summary) == "" {
			t.Errorf("group %q missing title/summary: %+v", id, groups[i])
		}
		if strings.TrimSpace(groups[i].Example) == "" {
			t.Errorf("group %q missing example: %+v", id, groups[i])
		}
		if len(DefaultCommandRegistry.TopLevelCommands(id)) == 0 {
			t.Errorf("group %q has no top-level commands", id)
		}
	}
	// Every top-level CLI command belongs to exactly one group.
	for _, m := range DefaultCommandRegistry.Commands() {
		if m.Path == "sandman" || strings.Contains(m.Path, " ") {
			continue
		}
		if m.Group == "" {
			t.Errorf("top-level command %q has no group", m.Path)
		}
		if _, ok := DefaultCommandRegistry.Group(m.Group); !ok && !IsCobraGeneratedCommand(m.Path) {
			t.Errorf("top-level command %q has unknown group %q", m.Path, m.Group)
		}
	}
}

func TestCommandRegistryMetadataExamples(t *testing.T) {
	cases := []struct {
		path  string
		group CommandGroup
	}{
		{"init", GroupGettingStarted},
		{"pipeline", GroupDevelopingPipelines},
		{"repo list", GroupWorkingWithData},
		{"promote", GroupReleasingData},
		{"daemon", GroupOperatingSandman},
		{"completion", GroupOperatingSandman},
	}
	for _, tc := range cases {
		_, ok := CommandMetadataFor(tc.path)
		if !ok {
			t.Fatalf("missing metadata for %q", tc.path)
		}
		got, ok := DefaultCommandRegistry.GroupForPath(tc.path)
		if !ok || got != tc.group {
			t.Errorf("GroupForPath(%q) = %q, %v; want %q", tc.path, got, ok, tc.group)
		}
	}
	// Aliases and availability are registry metadata.
	artifacts := MustCommandMetadata("artifacts")
	if len(artifacts.Aliases) != 1 || artifacts.Aliases[0] != "artifact" {
		t.Errorf("artifacts aliases = %v, want [artifact]", artifacts.Aliases)
	}
	if got := MustCommandMetadata("contract apply").Aliases; len(got) != 1 || got[0] != "create" {
		t.Errorf("contract apply aliases = %v, want [create]", got)
	}
	if got := MustCommandMetadata("federation").Availability; got != AvailabilityExperimental {
		t.Errorf("federation availability = %q, want %q", got, AvailabilityExperimental)
	}
	if got := MustCommandMetadata("init").Availability; got != AvailabilityGA {
		t.Errorf("init availability = %q, want %q", got, AvailabilityGA)
	}
}

func TestCommandRegistryValidationRequiresMetadata(t *testing.T) {
	undocumented := &cobra.Command{Use: "newverb", Short: "not in registry"}
	undocumented.AddCommand(&cobra.Command{Use: "child", Short: "also missing"})
	err := ValidateCommandRegistry(append(Commands(), undocumented))
	if err == nil {
		t.Fatal("ValidateCommandRegistry accepted command without metadata")
	}
	for _, want := range []string{
		`registered command "newverb" has no registry metadata`,
		`registered command "newverb child" has no registry metadata`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("validation error %q missing %q", err.Error(), want)
		}
	}
}

func TestApplyCommandMetadataIsAuthoritative(t *testing.T) {
	cmd := &cobra.Command{
		Use:     "artifacts",
		Short:   "stale short",
		Long:    "stale long",
		Aliases: []string{"stale"},
	}
	ApplyCommandMetadata(cmd)
	if cmd.Short != MustCommandMetadata("artifacts").Short {
		t.Errorf("Short = %q, want registry value", cmd.Short)
	}
	if len(cmd.Aliases) != 1 || cmd.Aliases[0] != "artifact" {
		t.Errorf("Aliases = %v, want [artifact]", cmd.Aliases)
	}
	if cmd.Long != MustCommandMetadata("artifacts").Long {
		t.Errorf("Long was not reset to registry value")
	}
}

func TestCommandRegistryHighUseExamples(t *testing.T) {
	required := []string{
		"init", "validate", "dev", "plan", "apply", "status",
		"job", "job list", "job inspect", "job replay", "logs",
		"pipeline", "pipeline create", "pipeline run", "datum",
		"diff", "lineage", "impact", "trace",
		"repo", "commit", "get", "put", "ls", "cat",
		"connector", "connector validate", "connector create", "connector run", "connector runs",
		"contract", "workspace",
		"promote", "promote plan", "promote apply", "promote rollback",
		"daemon", "worker", "nodes", "backup", "backup verify", "backup restore-drill",
		"backup-schedule", "host", "storage", "retention", "gc", "doctor", "check", "explain",
	}
	for _, path := range required {
		m, ok := CommandMetadataFor(path)
		if !ok {
			t.Errorf("required high-use command %q has no metadata", path)
			continue
		}
		if strings.TrimSpace(m.Example) == "" {
			t.Errorf("high-use command %q has no example", path)
			continue
		}
		for _, line := range strings.Split(strings.TrimRight(m.Example, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !strings.HasPrefix(line, "  sandman ") {
				t.Errorf("command %q example line %q must start with two spaces and 'sandman '", path, line)
			}
			if strings.ContainsAny(line, "\t\r") || strings.TrimRight(line, " ") != line {
				t.Errorf("command %q example line %q has unsupported whitespace", path, line)
			}
		}
	}
	for _, g := range CommandGroups() {
		for _, line := range strings.Split(strings.TrimRight(g.Example, "\n"), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if strings.HasPrefix(line, "  # ") || strings.HasPrefix(line, "  cd ") {
				continue
			}
			if !strings.HasPrefix(line, "  sandman ") {
				t.Errorf("group %q example line %q must start with two spaces and 'sandman ', 'cd ', or '# '", g.ID, line)
			}
		}
	}
	for path := range commandExampleData {
		if _, ok := DefaultCommandRegistry.Lookup(path); !ok {
			t.Errorf("commandExampleData has stale path %q", path)
		}
	}
}

// TestGettingStartedGroupExampleSeparatesLocalAndDeployment pins the
// onboarding help sequence: local development runs init -> validate -> dev
// --once, while plan/apply target a running control plane through a named
// context instead of appearing as a local step.
func TestGettingStartedGroupExampleSeparatesLocalAndDeployment(t *testing.T) {
	g, ok := DefaultCommandRegistry.Group(GroupGettingStarted)
	if !ok {
		t.Fatalf("missing getting-started group")
	}
	blocks := strings.Split(strings.TrimSpace(g.Example), "\n\n")
	if len(blocks) != 2 {
		t.Fatalf("getting-started example should have local and deployment blocks:\n%s", g.Example)
	}
	local, deploy := blocks[0], blocks[1]
	if !strings.Contains(local, "Docker") {
		t.Errorf("local development example missing Docker prerequisite:\n%s", local)
	}
	if !strings.Contains(deploy, "prod") || !strings.Contains(deploy, ".sandman/contexts.yaml") {
		t.Errorf("deployment example missing prod context prerequisite:\n%s", deploy)
	}
	for _, want := range []string{
		"sandman init python-etl demo",
		"cd demo",
		"sandman validate sandman.yaml",
		"sandman dev --once",
	} {
		if !strings.Contains(local, want) {
			t.Errorf("local development example missing %q:\n%s", want, local)
		}
	}
	for _, unwanted := range []string{"sandman plan", "sandman apply"} {
		if strings.Contains(local, unwanted) {
			t.Errorf("local development example must not include %q:\n%s", unwanted, local)
		}
	}
	for _, want := range []string{
		"sandman plan sandman.yaml --context prod",
		"sandman apply sandman.yaml --context prod",
	} {
		if !strings.Contains(deploy, want) {
			t.Errorf("deployment example missing %q:\n%s", want, deploy)
		}
	}
}

func TestStaticUsageDrivenByRegistry(t *testing.T) {
	usageText := StaticUsage("registry-state-dir")
	if !strings.Contains(usageText, MustCommandMetadata("sandman").Short) {
		t.Error("static usage missing root Short from registry")
	}
	if !strings.Contains(usageText, "default registry-state-dir") {
		t.Error("static usage missing state dir")
	}
	for _, g := range CommandGroups() {
		if !strings.Contains(usageText, "\n"+g.Title+"\n") {
			t.Errorf("static usage missing group heading %q", g.Title)
		}
		if !strings.Contains(usageText, "  "+g.Summary+"\n") {
			t.Errorf("static usage missing group summary for %q: %q", g.ID, g.Summary)
		}
		if !strings.Contains(usageText, indentHelpLines(strings.TrimRight(g.Example, "\n"), "  ")) {
			t.Errorf("static usage missing group example for %q", g.ID)
		}
		for _, m := range DefaultCommandRegistry.TopLevelCommands(g.ID) {
			if m.Hidden {
				continue
			}
			if !strings.Contains(usageText, m.Name()) {
				t.Errorf("static usage missing top-level command %q", m.Path)
			}
			if !strings.Contains(usageText, m.DisplayShort()) {
				t.Errorf("static usage missing description for %q: %q", m.Path, m.DisplayShort())
			}
		}
	}
	for _, m := range DefaultCommandRegistry.Commands() {
		if m.Availability == AvailabilityExperimental && !strings.Contains(usageText, m.DisplayShort()) {
			t.Errorf("static usage missing experimental availability for %q", m.Path)
		}
	}
}
