package main

import (
	"testing"

	"sandman/internal/cli"
)

func TestRootCommandRegistryComplete(t *testing.T) {
	root := newRootCmd()
	if err := cli.ValidateRootCommandRegistry(root); err != nil {
		t.Fatal(err)
	}
	for _, g := range cli.CommandGroups() {
		if !root.ContainsGroup(string(g.ID)) {
			t.Errorf("root command missing registry group %q", g.ID)
		}
	}
	for _, cmd := range root.Commands() {
		m, ok := cli.CommandMetadataFor(cmd.Name())
		if !ok {
			t.Errorf("root subcommand %q has no registry metadata", cmd.Name())
			continue
		}
		if cmd.GroupID != string(m.Group) {
			t.Errorf("command %q GroupID = %q, want registry group %q", cmd.Name(), cmd.GroupID, m.Group)
		}
		if cmd.Short != m.Short {
			t.Errorf("command %q Short = %q, want registry %q", cmd.Name(), cmd.Short, m.Short)
		}
	}
}

func TestRootCommandRegistryLegacyMetadata(t *testing.T) {
	root := newRootCmd()
	for _, name := range []string{"daemon", "worker", "run", "nodes", "stats", "dashboard", "attach", "detach", "update"} {
		m, ok := cli.CommandMetadataFor(name)
		if !ok {
			t.Fatalf("missing legacy metadata for %q", name)
		}
		if !m.DisableFlagParsing {
			t.Errorf("legacy command %q metadata does not mark DisableFlagParsing", name)
		}
		cmd, _, err := root.Find([]string{name})
		if err != nil {
			t.Fatalf("find %q: %v", name, err)
		}
		if cmd.Name() != name || !cmd.DisableFlagParsing {
			t.Errorf("legacy command %q not registered from registry metadata: name=%q disableFlagParsing=%v", name, cmd.Name(), cmd.DisableFlagParsing)
		}
	}
}
