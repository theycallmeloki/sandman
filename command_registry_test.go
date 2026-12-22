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
