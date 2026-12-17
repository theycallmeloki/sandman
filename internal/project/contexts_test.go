package project

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeContextsTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func hasContextDiag(rep *ContextsReport, code, path string) bool {
	if rep == nil {
		return false
	}
	for _, d := range rep.Diagnostics {
		if d.Code == code && (path == "" || d.Path == path) && d.Message != "" {
			return true
		}
	}
	return false
}

func TestContextsParseValidAndResolve(t *testing.T) {
	dir := t.TempDir()
	contextsPath := writeContextsTestFile(t, filepath.Join(dir, ".sandman", "contexts.yaml"), `apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: demo
  prod:
    address: 10.0.0.5:4242
    project: demo
    authUser: sandman
    authPasswordEnv: SANDMAN_PROD_PASSWORD
  staging:
    address: 10.0.0.6:4242
    project: demo
    authUser: sandman
    authPasswordFile: staging.pw
`)
	writeContextsTestFile(t, filepath.Join(dir, ".sandman", "staging.pw"), "file-sentinel\r\n")
	t.Setenv("SANDMAN_PROD_PASSWORD", "env-sentinel")

	doc, rep := ParseContexts(contextsPath, mustReadFile(t, contextsPath))
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("valid contexts file diagnostics: %+v", rep.Diagnostics)
	}
	if doc.APIVersion != ContextsAPIVersion || doc.Kind != ContextsKind {
		t.Fatalf("header = %q/%q", doc.APIVersion, doc.Kind)
	}
	if len(doc.Contexts) != 3 {
		t.Fatalf("contexts = %+v", doc.Contexts)
	}
	if names := doc.ContextNames(); strings.Join(names, ",") != "dev,prod,staging" {
		t.Fatalf("names = %v", names)
	}

	dev, err := ResolveContext(contextsPath, "dev", "demo")
	if err != nil {
		t.Fatalf("resolve dev: %v", err)
	}
	if dev.Address != "127.0.0.1:14242" || dev.Project != "demo" ||
		dev.AuthConfigured || dev.AuthSource != AuthSourceNone || dev.AuthPassword != "" {
		t.Fatalf("dev resolution = %+v", dev)
	}

	prod, err := ResolveContext(contextsPath, "prod", "demo")
	if err != nil {
		t.Fatalf("resolve prod: %v", err)
	}
	if prod.Address != "10.0.0.5:4242" || prod.AuthUser != "sandman" ||
		prod.AuthPassword != "env-sentinel" || prod.AuthSource != AuthSourceEnv || !prod.AuthConfigured {
		t.Fatalf("prod resolution = %+v", prod)
	}

	// Env auth is read at use time, not at parse time.
	t.Setenv("SANDMAN_PROD_PASSWORD", "second-env-sentinel")
	prodAgain, err := ResolveContext(contextsPath, "prod", "demo")
	if err != nil {
		t.Fatalf("resolve prod again: %v", err)
	}
	if prodAgain.AuthPassword != "second-env-sentinel" {
		t.Fatalf("env password not re-read at use time: %q", prodAgain.AuthPassword)
	}

	// Relative authPasswordFile resolves against the contexts file directory.
	staging, err := ResolveContext(contextsPath, "staging", "demo")
	if err != nil {
		t.Fatalf("resolve staging: %v", err)
	}
	if staging.Address != "10.0.0.6:4242" || staging.AuthPassword != "file-sentinel" ||
		staging.AuthSource != AuthSourceFile || !staging.AuthConfigured {
		t.Fatalf("staging resolution = %+v", staging)
	}

	// The JSON summary carries only the five safe fields and no credentials.
	raw, err := json.Marshal(prod.Summary())
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"address", "authConfigured", "authSource", "name", "project"}
	if len(obj) != len(wantKeys) {
		t.Fatalf("context summary keys = %v", obj)
	}
	for _, k := range wantKeys {
		if _, ok := obj[k]; !ok {
			t.Fatalf("context summary missing %q: %s", k, raw)
		}
	}
	if strings.Contains(string(raw), "env-sentinel") || strings.Contains(string(raw), "sandman") ||
		strings.Contains(string(raw), "SANDMAN_PROD_PASSWORD") {
		t.Fatalf("context summary leaked credentials: %s", raw)
	}
	if obj["authSource"] != "env" || obj["authConfigured"] != true || obj["name"] != "prod" {
		t.Fatalf("context summary values = %s", raw)
	}

	if got := DefaultContextsPath(filepath.Join(dir, "sandman.yaml")); got != filepath.Join(dir, ".sandman", "contexts.yaml") {
		t.Fatalf("DefaultContextsPath = %q", got)
	}
	if got := DefaultContextsPath("sandman.yaml"); got != ".sandman/contexts.yaml" {
		t.Fatalf("DefaultContextsPath relative = %q", got)
	}
}

func TestContextResolutionErrors(t *testing.T) {
	dir := t.TempDir()
	contextsPath := writeContextsTestFile(t, filepath.Join(dir, ".sandman", "contexts.yaml"), `apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: demo
  prod:
    address: 10.0.0.5:4242
    project: demo
    authUser: sandman
    authPasswordEnv: SANDMAN_MISSING_PASSWORD
  missingfile:
    address: 10.0.0.7:4242
    project: demo
    authUser: sandman
    authPasswordFile: absent.pw
`)
	t.Setenv("SANDMAN_MISSING_PASSWORD", "")

	if _, err := ResolveContext(filepath.Join(dir, "absent.yaml"), "dev", "demo"); !errors.Is(err, ErrContextsFileNotFound) {
		t.Fatalf("missing contexts file error = %v, want ErrContextsFileNotFound", err)
	}

	_, err := ResolveContext(contextsPath, "nope", "demo")
	if !errors.Is(err, ErrContextNotFound) {
		t.Fatalf("unknown context error = %v, want ErrContextNotFound", err)
	}
	for _, want := range []string{`context "nope" not found`, contextsPath, "available: dev, missingfile, prod"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("unknown context error missing %q: %v", want, err)
		}
	}

	if _, err := ResolveContext(contextsPath, "dev", "other-project"); err == nil || !errors.Is(err, ErrContextsInvalid) {
		t.Fatalf("project mismatch error = %v, want ErrContextsInvalid", err)
	} else {
		for _, want := range []string{`expects project "demo"`, `declares "other-project"`} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("project mismatch error missing %q: %v", want, err)
			}
		}
	}

	if _, err := ResolveContext(contextsPath, "prod", "demo"); err == nil || !errors.Is(err, ErrContextsInvalid) {
		t.Fatalf("missing auth env error = %v, want ErrContextsInvalid", err)
	} else if !strings.Contains(err.Error(), "SANDMAN_MISSING_PASSWORD") {
		t.Fatalf("missing auth env error should name variable: %v", err)
	}

	if _, err := ResolveContext(contextsPath, "missingfile", "demo"); err == nil || !errors.Is(err, ErrContextsInvalid) {
		t.Fatalf("missing auth file error = %v, want ErrContextsInvalid", err)
	} else if !strings.Contains(err.Error(), "authPasswordFile") {
		t.Fatalf("missing auth file error should name authPasswordFile: %v", err)
	}

	// A password file that is empty or a directory is invalid.
	writeContextsTestFile(t, filepath.Join(dir, ".sandman", "empty.pw"), "\n")
	writeContextsTestFile(t, filepath.Join(dir, ".sandman", "dir.pw", "keep"), "x")
	contextsPath = writeContextsTestFile(t, contextsPath, `apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  empty:
    address: 127.0.0.1:14242
    authUser: u
    authPasswordFile: empty.pw
  directory:
    address: 127.0.0.1:14242
    authUser: u
    authPasswordFile: dir.pw
`)
	for _, name := range []string{"empty", "directory"} {
		if _, err := ResolveContext(contextsPath, name, "demo"); err == nil || !errors.Is(err, ErrContextsInvalid) {
			t.Fatalf("context %s auth file error = %v, want ErrContextsInvalid", name, err)
		}
	}
}

func TestContextsParseValidationErrors(t *testing.T) {
	base := func(contextBody string) string {
		return "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n" + contextBody
	}
	goodAddr := "    address: 127.0.0.1:14242\n"

	cases := []struct {
		name     string
		content  string
		code     string
		path     string
		contains []string
	}{
		{
			name:     "unknown root field",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: 127.0.0.1:1\nextra: value\n",
			code:     "unknown_field",
			path:     "extra",
			contains: []string{"unknown field \"extra\"", "allowed fields: apiVersion, contexts, kind"},
		},
		{
			name:     "unknown context field",
			content:  base(goodAddr + "    unexpected: x\n"),
			code:     "unknown_field",
			path:     "contexts.dev.unexpected",
			contains: []string{"unknown field \"unexpected\"", "allowed fields: address, authPasswordEnv, authPasswordFile, authUser, project"},
		},
		{
			name:     "duplicate root field",
			content:  "apiVersion: sandman.contexts/v1\napiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: 127.0.0.1:1\n",
			code:     "duplicate_field",
			path:     "apiVersion",
			contains: []string{"declared more than once"},
		},
		{
			name:     "duplicate context name",
			content:  base(goodAddr) + "  dev:\n    address: 127.0.0.1:2\n",
			code:     "duplicate_field",
			path:     "contexts.dev",
			contains: []string{`context "dev"`, "declared more than once"},
		},
		{
			name:     "duplicate context field",
			content:  base(goodAddr + "    project: demo\n    project: demo\n"),
			code:     "duplicate_field",
			path:     "contexts.dev.project",
			contains: []string{"declared more than once"},
		},
		{
			name:     "wrong address type",
			content:  base("    address: 14242\n"),
			code:     "invalid_type",
			path:     "contexts.dev.address",
			contains: []string{"expected a string", "an integer"},
		},
		{
			name:     "wrong contexts type",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts: []\n",
			code:     "invalid_type",
			path:     "contexts",
			contains: []string{"expected a mapping", "a list"},
		},
		{
			name:     "wrong context entry type",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev: true\n",
			code:     "invalid_type",
			path:     "contexts.dev",
			contains: []string{"expected a mapping", "a boolean"},
		},
		{
			name:     "unknown apiVersion",
			content:  "apiVersion: sandman.contexts/v2\nkind: Contexts\ncontexts: {}\n",
			code:     "invalid_value",
			path:     "apiVersion",
			contains: []string{"unsupported apiVersion", "sandman.contexts/v1"},
		},
		{
			name:     "unknown kind",
			content:  "apiVersion: sandman.contexts/v1\nkind: Other\ncontexts: {}\n",
			code:     "invalid_value",
			path:     "kind",
			contains: []string{"unsupported kind", "Contexts"},
		},
		{
			name:     "missing apiVersion",
			content:  "kind: Contexts\ncontexts: {}\n",
			code:     "missing_required",
			path:     "apiVersion",
			contains: []string{"apiVersion is required"},
		},
		{
			name:     "missing kind",
			content:  "apiVersion: sandman.contexts/v1\ncontexts: {}\n",
			code:     "missing_required",
			path:     "kind",
			contains: []string{"kind is required"},
		},
		{
			name:     "missing contexts",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\n",
			code:     "missing_required",
			path:     "contexts",
			contains: []string{"contexts mapping is required"},
		},
		{
			name:     "missing address",
			content:  base("    project: demo\n"),
			code:     "missing_required",
			path:     "contexts.dev.address",
			contains: []string{"address is required", "host:port"},
		},
		{
			name:     "empty context name",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  \"\":\n    address: 127.0.0.1:1\n",
			code:     "invalid_value",
			path:     "contexts.",
			contains: []string{"invalid context name"},
		},
		{
			name:     "whitespace context name",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  \"bad name\":\n    address: 127.0.0.1:1\n",
			code:     "invalid_value",
			path:     "contexts.bad name",
			contains: []string{"invalid context name"},
		},
		{
			name:     "invalid project name",
			content:  base(goodAddr + "    project: .bad\n"),
			code:     "invalid_value",
			path:     "contexts.dev.project",
			contains: []string{"invalid project name", "safe name"},
		},
		{
			name:     "authUser without source",
			content:  base(goodAddr + "    authUser: sandman\n"),
			code:     "invalid_auth",
			path:     "contexts.dev.authUser",
			contains: []string{"authPasswordEnv", "authPasswordFile"},
		},
		{
			name:     "both auth sources",
			content:  base(goodAddr + "    authUser: sandman\n    authPasswordEnv: SANDMAN_PW\n    authPasswordFile: /run/pw\n"),
			code:     "invalid_auth",
			path:     "contexts.dev",
			contains: []string{"both authPasswordEnv and authPasswordFile", "exactly one"},
		},
		{
			name:     "env source without authUser",
			content:  base(goodAddr + "    authPasswordEnv: SANDMAN_PW\n"),
			code:     "invalid_auth",
			path:     "contexts.dev.authPasswordEnv",
			contains: []string{"without authUser"},
		},
		{
			name:     "file source without authUser",
			content:  base(goodAddr + "    authPasswordFile: /run/pw\n"),
			code:     "invalid_auth",
			path:     "contexts.dev.authPasswordFile",
			contains: []string{"without authUser"},
		},
		{
			name:     "invalid env identifier",
			content:  base(goodAddr + "    authUser: sandman\n    authPasswordEnv: 1BAD-NAME\n"),
			code:     "invalid_value",
			path:     "contexts.dev.authPasswordEnv",
			contains: []string{"invalid environment variable name", "shell identifier"},
		},
		{
			name:     "empty authUser",
			content:  base(goodAddr + "    authUser: \"\"\n    authPasswordEnv: SANDMAN_PW\n"),
			code:     "invalid_value",
			path:     "contexts.dev.authUser",
			contains: []string{"authUser must not be empty"},
		},
		{
			name:     "empty password file path",
			content:  base(goodAddr + "    authUser: sandman\n    authPasswordFile: \"\"\n"),
			code:     "invalid_value",
			path:     "contexts.dev.authPasswordFile",
			contains: []string{"authPasswordFile must not be empty"},
		},
		{
			name:     "malformed yaml",
			content:  "apiVersion: sandman.contexts/v1\ncontexts: [\n",
			code:     "syntax",
			contains: []string{"invalid YAML"},
		},
		{
			name:     "empty file",
			content:  "  \n",
			code:     "syntax",
			contains: []string{"contexts file is empty"},
		},
		{
			name:     "multiple documents",
			content:  "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts: {}\n---\nkind: Contexts\n",
			code:     "syntax",
			contains: []string{"multiple YAML documents"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := ValidateContextsBytes("contexts.yaml", []byte(tc.content))
			if rep.Valid || len(rep.Diagnostics) == 0 {
				t.Fatalf("expected invalid report, got %+v", rep)
			}
			if !hasContextDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diagnostic code=%s path=%s in %+v", tc.code, tc.path, rep.Diagnostics)
			}
			var all strings.Builder
			for _, d := range rep.Diagnostics {
				all.WriteString(d.Message)
				all.WriteByte('\n')
			}
			for _, want := range tc.contains {
				if !strings.Contains(all.String(), want) {
					t.Fatalf("diagnostics missing %q:\n%s", want, all.String())
				}
			}
		})
	}
}

func TestContextsAddressValidation(t *testing.T) {
	good := []string{"127.0.0.1:4242", "localhost:1", "example.com:65535", "my-host.internal:8080", "[::1]:14242"}
	for _, addr := range good {
		if err := validateContextAddress(addr); err != nil {
			t.Errorf("validateContextAddress(%q) = %v, want nil", addr, err)
		}
	}
	bad := []string{
		"", "127.0.0.1", "http://127.0.0.1:4242", "127.0.0.1:4242/path",
		"127.0.0.1:4242?x=1", "127.0.0.1:4242#frag", "user:pass@127.0.0.1:4242",
		"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:abc", "127.0.0.1:-1",
		"127.0.0.1:+80", ":4242", "bad host:4242", "-bad:4242", "bad-.host:4242",
		"bad_host:4242", "::1:4242",
	}
	for _, addr := range bad {
		if err := validateContextAddress(addr); err == nil {
			t.Errorf("validateContextAddress(%q) = nil, want error", addr)
		}
	}
}

func TestContextsRejectsLiteralCredentialsWithoutLeaking(t *testing.T) {
	fields := []string{"password", "authPassword", "token", "secret", "value", "credentials", "authToken", "secretValue"}
	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			const sentinel = "literal-secret-sentinel"
			content := "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: 127.0.0.1:14242\n    " + field + ": " + sentinel + "\n"
			rep := ValidateContextsBytes("/tmp/contexts.yaml", []byte(content))
			if rep.Valid {
				t.Fatalf("literal %s accepted", field)
			}
			if !hasContextDiag(rep, "secret_value", "contexts.dev."+field) {
				t.Fatalf("missing secret_value diagnostic: %+v", rep.Diagnostics)
			}
			for _, d := range rep.Diagnostics {
				if strings.Contains(d.Message, sentinel) {
					t.Fatalf("diagnostic leaked credential value: %+v", d)
				}
				if !strings.Contains(d.Message, "authPasswordEnv") || !strings.Contains(d.Message, "authPasswordFile") {
					t.Fatalf("secret diagnostic should point to authPasswordEnv/authPasswordFile: %+v", d)
				}
			}
		})
	}

	// A bad address carrying URL userinfo must not echo the credential.
	const addrSentinel = "address-userinfo-sentinel"
	content := "apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: http://user:" + addrSentinel + "@127.0.0.1:4242\n"
	rep := ValidateContextsBytes("/tmp/contexts.yaml", []byte(content))
	if rep.Valid || !hasContextDiag(rep, "invalid_value", "contexts.dev.address") {
		t.Fatalf("bad URL address report = %+v", rep)
	}
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), addrSentinel) {
		t.Fatalf("address diagnostic leaked userinfo: %s", raw)
	}
}

func TestLoadContextsFileErrorsAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadContextsFile(filepath.Join(dir, "missing.yaml")); !errors.Is(err, ErrContextsFileNotFound) {
		t.Fatalf("missing file error = %v, want ErrContextsFileNotFound", err)
	}
	if _, err := LoadContextsFile(dir); !errors.Is(err, ErrContextsInvalid) {
		t.Fatalf("directory error = %v, want ErrContextsInvalid", err)
	}
	path := writeContextsTestFile(t, filepath.Join(dir, "contexts.yaml"), `apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  prod:
    address: 127.0.0.1:14242
    bogus: x
`)
	_, err := LoadContextsFile(path)
	if err == nil || !errors.Is(err, ErrContextsInvalid) {
		t.Fatalf("invalid file error = %v, want ErrContextsInvalid", err)
	}
	var ce *ContextsError
	if !errors.As(err, &ce) {
		t.Fatalf("error type = %T, want *ContextsError", err)
	}
	for _, want := range []string{path + ":", ": contexts.prod.bogus: unknown field"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}
}

func TestContextsDiagnosticsBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString("apiVersion: sandman.contexts/v1\nkind: Contexts\ncontexts:\n  dev:\n    address: 127.0.0.1:14242\n")
	for i := 0; i < 80; i++ {
		b.WriteString("    extra")
		b.WriteString(strings.Repeat("x", i%3))
		b.WriteString(": value\n")
	}
	rep := ValidateContextsBytes("contexts.yaml", []byte(b.String()))
	if rep.Valid {
		t.Fatal("expected invalid report")
	}
	if len(rep.Diagnostics) > maxContextDiagnostics {
		t.Fatalf("diagnostics = %d, want <= %d", len(rep.Diagnostics), maxContextDiagnostics)
	}
	if rep.Diagnostics[len(rep.Diagnostics)-1].Code != "truncated" {
		t.Fatalf("last diagnostic = %+v, want truncated", rep.Diagnostics[len(rep.Diagnostics)-1])
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
