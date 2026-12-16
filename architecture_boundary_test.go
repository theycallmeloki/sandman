package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// architectureBoundaryPackages are the dependency-light packages carved out
// of the daemon. They must not depend on the root daemon package or the CLI,
// and they must not own package-level mutable state.
var architectureBoundaryPackages = []string{
	"internal/execution",
	"internal/jobs",
	"internal/backfill",
	"internal/cache",
	"internal/transactions",
	"internal/recovery",
	"internal/retention",
	"internal/publication",
	"internal/project",
	"internal/watch",
}

// immutableSchemaVars are compile-time schema trees in internal/project.
// They are built once during package initialization and never mutated.
var immutableSchemaVars = map[string]bool{
	"internal/project/parse.go:gitSchema":           true,
	"internal/project/parse.go:triggerSchema":       true,
	"internal/project/parse.go:secretBindingSchema": true,
	"internal/project/parse.go:projectSchema":       true,
}

// TestArchitectureBoundaryPackages preserves the package boundaries of the
// extraction work: no root/CLI imports and no mutable package-level vars.
func TestArchitectureBoundaryPackages(t *testing.T) {
	for _, dir := range architectureBoundaryPackages {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			rel := filepath.ToSlash(filepath.Join(dir, name))
			src, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			for _, violation := range architectureViolations(rel, src, immutableSchemaVars) {
				t.Errorf("%s: %s", rel, violation)
			}
		}
	}
}

func TestArchitectureBoundaryRejectsForbiddenSources(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "root import",
			src:  "package x\nimport \"sandman\"\n",
			want: "forbidden import",
		},
		{
			name: "cli import",
			src:  "package x\nimport \"sandman/internal/cli\"\n",
			want: "forbidden import",
		},
		{
			name: "mutable package var",
			src:  "package x\nvar state = map[string]int{}\n",
			want: "package-level variable",
		},
		{
			name: "uninitialized package var",
			src:  "package x\nvar state int\n",
			want: "package-level variable",
		},
		{
			name: "sentinel error allowed",
			src:  "package x\nimport \"errors\"\nvar ErrX = errors.New(\"x\")\n",
			want: "",
		},
		{
			name: "compiled regexp allowed",
			src:  "package x\nimport \"regexp\"\nvar re = regexp.MustCompile(`x`)\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			violations := architectureViolations("x.go", []byte(tc.src), nil)
			if tc.want == "" {
				if len(violations) != 0 {
					t.Fatalf("unexpected violations: %v", violations)
				}
				return
			}
			if len(violations) == 0 {
				t.Fatalf("expected violation containing %q", tc.want)
			}
			found := false
			for _, violation := range violations {
				if strings.Contains(violation, tc.want) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("violations %v do not contain %q", violations, tc.want)
			}
		})
	}
}

func architectureViolations(rel string, src []byte, allowImmutable map[string]bool) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ImportsOnly|parser.ParseComments)
	if err == nil {
		// Re-parse fully for declarations; the first parse gives a clear error
		// without comments when the file is intentionally malformed in tests.
		file, err = parser.ParseFile(fset, rel, src, 0)
	}
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	var violations []string
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if path == "sandman" || strings.HasPrefix(path, "sandman/cmd/") || path == "sandman/internal/cli" {
			violations = append(violations, "forbidden import "+strconv.Quote(path))
		}
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range vs.Names {
				if allowImmutable[rel+":"+name.Name] {
					continue
				}
				if len(vs.Values) > 0 && allImmutableVarValues(vs.Values) {
					continue
				}
				violations = append(violations, "mutable package-level variable "+name.Name)
			}
		}
	}
	return violations
}

func allImmutableVarValues(values []ast.Expr) bool {
	for _, value := range values {
		if !isImmutableVarValue(value) {
			return false
		}
	}
	return true
}

func isImmutableVarValue(value ast.Expr) bool {
	call, ok := value.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return false
	}
	switch pkg.Name + "." + sel.Sel.Name {
	case "errors.New", "fmt.Errorf", "regexp.MustCompile":
		return true
	default:
		return false
	}
}
