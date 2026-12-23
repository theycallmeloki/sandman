package main

// Cross-surface product naming consistency guard.
//
// Product and operator surfaces use one canonical vocabulary (documented in
// docs/concepts/product-positioning.md):
//
//   - Product: Sandman
//   - CLI binary/command: sandman
//   - Browser app: Sandman Console
//   - Python package: Sandman Python SDK (sandman-pipelines distribution,
//     sandman import package)
//
// Wire protocol, backup archive, metadata, and project-file identifiers are
// compatibility contracts and intentionally keep their existing names; this
// guard asserts both that the human-facing surfaces agree and that those
// identifiers were not renamed along with the branding.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/internal/backup"
	"sandman/internal/migrations"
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
		productName = "Sandman"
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

	// CLI help renders the canonical binary name and product tagline.
	isolateHelpEnv(t)
	root := newRootCmd()
	if root.Name() != cliName {
		t.Errorf("root command name = %q, want %q", root.Name(), cliName)
	}
	const tagline = "versioned data pipelines on machines you own"
	if !strings.Contains(root.Short, tagline) || !strings.Contains(root.Short, cliName) {
		t.Errorf("root help short = %q, want %q with %q", root.Short, cliName, tagline)
	}
	helpStdout, helpStderr, err := executeRootArgs(t, "--help")
	if err != nil || helpStderr != "" {
		t.Fatalf("root --help: err=%v stderr=%q", err, helpStderr)
	}
	for _, want := range []string{
		root.Short,
		"Usage:\n  sandman [command]",
		"Operating Sandman",
	} {
		if !strings.Contains(helpStdout, want) {
			t.Errorf("CLI help missing %q:\n%s", want, helpStdout)
		}
	}
	if strings.Contains(helpStdout, staleBrand) || strings.Contains(helpStdout, rootHelpStaleBrand) {
		t.Errorf("CLI help contains retired or inconsistent branding")
	}

	// Package and documentation surfaces.
	if first := strings.SplitN(readNamingFile(t, "README.md"), "\n", 2)[0]; first != "# "+productName {
		t.Errorf("README heading = %q, want %q", first, "# "+productName)
	}
	if first := strings.SplitN(readNamingFile(t, "docs/README.md"), "\n", 2)[0]; first != "# "+productName+" documentation" {
		t.Errorf("docs/README.md heading = %q", first)
	}
	if first := strings.SplitN(readNamingFile(t, "sdk/python/README.md"), "\n", 2)[0]; first != "# "+productName+" Python SDK" {
		t.Errorf("SDK README heading = %q", first)
	}
	positioning := readNamingFile(t, "docs/concepts/product-positioning.md")
	for _, canonical := range []string{
		"| **" + productName + "** |",
		"| **`" + cliName + "`** |",
		"| **" + productName + " daemon** |",
		"| **" + productName + " worker** |",
		"| **" + consoleName + "** |",
		"| **" + productName + " Python SDK** |",
	} {
		if !strings.Contains(positioning, canonical) {
			t.Errorf("product positioning names table missing %q", canonical)
		}
	}
	if !strings.Contains(readNamingFile(t, "docs/guides/observing.md"), consoleName) {
		t.Errorf("observing guide does not name the %s", consoleName)
	}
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
	if ProtoVersion != "sandman/0.1" {
		t.Errorf("ProtoVersion = %q, want sandman/0.1", ProtoVersion)
	}
	if backup.ManifestFormat != "sandman-backup" {
		t.Errorf("backup.ManifestFormat = %q, want sandman-backup", backup.ManifestFormat)
	}
	if migrations.FormatName != "sandman-metadata" || migrations.JournalFormatName != "sandman-migration" {
		t.Errorf("migration formats = %q/%q, want sandman-metadata/sandman-migration",
			migrations.FormatName, migrations.JournalFormatName)
	}
	if readme := readNamingFile(t, "README.md"); !strings.Contains(readme, "sandman.yaml") {
		t.Errorf("README no longer documents the sandman.yaml project file identifier")
	}
}
