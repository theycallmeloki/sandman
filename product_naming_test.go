package main

// Check published names across the CLI, console, packages and stored formats.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/backup"
	"sandman/internal/migrations"
	"sandman/internal/peer"
)

func readNamingFile(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.FromSlash(rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func TestProductNamingConsistencyAcrossSurfaces(t *testing.T) {
	const (
		consoleName = "Sandman Console"
		cliName     = "sandman"
		staleBrand  = "sandmand"
	)

	// Dashboard title, header, footer, and web manifest.
	index := readNamingFile(t, "web/index.html")
	if !strings.Contains(index, "<title>"+consoleName+"</title>") {
		t.Errorf("dashboard title is not %q", consoleName)
	}
	app := readNamingFile(t, "web/app.js")
	for _, want := range []string{
		`<h1><a href="#/investigate">` + consoleName + `</a></h1>`,
		"<span>" + consoleName + "</span>",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("dashboard header/footer missing %q", want)
		}
	}
	var manifest struct {
		Name      string `json:"name"`
		ShortName string `json:"short_name"`
	}
	if err := json.Unmarshal([]byte(readNamingFile(t, "web/site.webmanifest")), &manifest); err != nil {
		t.Fatalf("parse site.webmanifest: %v", err)
	}
	if manifest.Name != consoleName || manifest.ShortName != consoleName {
		t.Errorf("site.webmanifest name/short_name = %q/%q, want %q", manifest.Name, manifest.ShortName, consoleName)
	}
	for name, body := range map[string]string{
		"web/index.html":       index,
		"web/app.js":           app,
		"web/site.webmanifest": readNamingFile(t, "web/site.webmanifest"),
	} {
		if strings.Contains(body, staleBrand) || strings.Contains(body, "Sandman console") {
			t.Errorf("%s uses inconsistent product naming", name)
		}
	}

	// CLI command and help.
	isolateHelpEnv(t)
	root := newRootCmd()
	if root.Name() != cliName {
		t.Errorf("root command name = %q, want %q", root.Name(), cliName)
	}
	if strings.TrimSpace(root.Short) == "" {
		t.Error("root command has no description")
	}
	helpStdout, helpStderr, err := executeRootArgs(t, "--help")
	if err != nil || helpStderr != "" {
		t.Fatalf("root --help: err=%v stderr=%q", err, helpStderr)
	}
	for _, want := range []string{
		root.Short,
		"Usage:\n  sandman [command]",
	} {
		if !strings.Contains(helpStdout, want) {
			t.Errorf("CLI help missing %q:\n%s", want, helpStdout)
		}
	}
	if strings.Contains(helpStdout, staleBrand) || strings.Contains(helpStdout, rootHelpStaleBrand) {
		t.Errorf("CLI help contains retired or inconsistent branding")
	}

	// Package identifiers.
	if mod := readNamingFile(t, "go.mod"); !strings.HasPrefix(mod, "module sandman\n") {
		t.Errorf("go.mod module path no longer sandman")
	}
	pyproject := readNamingFile(t, "sdk/python/pyproject.toml")
	for _, want := range []string{
		`name = "sandman-pipelines"`,
		`packages = ["src/sandman"]`,
		"Sandman Python SDK",
	} {
		if !strings.Contains(pyproject, want) {
			t.Errorf("sdk/python/pyproject.toml missing %q", want)
		}
	}

	// Compatibility identifiers remain unchanged even though the display name
	// is Sandman: protocol version, backup format, metadata/migration formats.
	if peer.ProtoVersion != "sandman/0.1" {
		t.Errorf("ProtoVersion = %q, want sandman/0.1", peer.ProtoVersion)
	}
	if backup.ManifestFormat != "sandman-backup" {
		t.Errorf("backup.ManifestFormat = %q, want sandman-backup", backup.ManifestFormat)
	}
	if migrations.FormatName != "sandman-metadata" || migrations.JournalFormatName != "sandman-migration" {
		t.Errorf("migration formats = %q/%q, want sandman-metadata/sandman-migration",
			migrations.FormatName, migrations.JournalFormatName)
	}
}
