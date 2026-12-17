package main

// CI guard for the central persistent-state ownership registry.
//
// Every state root under the daemon state directory must be declared in
// internal/stateinventory. This test scans both production Go source (state
// path joins) and a seeded state directory, and fails on an undeclared root.
// It also validates every declaration's lifecycle fields and proves with a
// synthetic violation that an undeclared authoritative directory is caught.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"sandman/internal/stateinventory"
)

// findUndeclaredStateRoots scans a state directory's top-level entries.
// Ignored/temp patterns are skipped; every other entry must be a declared
// lifecycle root with a valid declaration.
func findUndeclaredStateRoots(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return checkStateRootNames(names), nil
}

func checkStateRootNames(names []string) []string {
	var violations []string
	for _, name := range names {
		if stateinventory.IsIgnoredTopLevel(name) {
			continue
		}
		e, ok := stateinventory.Lookup(name)
		if !ok {
			violations = append(violations, "undeclared state root "+strconv.Quote(name))
			continue
		}
		if err := stateinventory.ValidateEntry(e); err != nil {
			violations = append(violations, "invalid declaration for "+strconv.Quote(name)+": "+err.Error())
		}
	}
	sort.Strings(violations)
	return violations
}

func isStateExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "state" || e.Name == "stateDir" || e.Name == "stateRoot" ||
			e.Name == "daemonStateDir" || e.Name == "StateDir"
	case *ast.SelectorExpr:
		return e.Sel.Name == "state" || e.Sel.Name == "stateDir" || e.Sel.Name == "StateDir"
	case *ast.StarExpr:
		return isStateExpr(e.X)
	case *ast.ParenExpr:
		return isStateExpr(e.X)
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok &&
			(sel.Sel.Name == "StateDir" || sel.Sel.Name == "stateDir") {
			return true
		}
	}
	return false
}

func stringExpr(expr ast.Expr, consts map[string]string) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			return "", false
		}
		return s, true
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.ParenExpr:
		return stringExpr(e.X, consts)
	}
	return "", false
}

// scanStateRootLiterals parses one Go source and reports every direct
// filepath.Join(<state>, "root", ...) whose root is not declared by the
// registry.
func scanStateRootLiterals(filename string, src []byte, consts map[string]string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	var violations []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Join" {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "filepath" {
			return true
		}
		if len(call.Args) < 2 || !isStateExpr(call.Args[0]) {
			return true
		}
		root, ok := stringExpr(call.Args[1], consts)
		if !ok || root == "" || strings.ContainsAny(root, `/\`) {
			return true
		}
		if _, declared := stateinventory.Lookup(root); !declared {
			pos := fset.Position(call.Pos())
			violations = append(violations, pos.String()+": undeclared state root "+strconv.Quote(root))
		}
		return true
	})
	return violations, nil
}

func collectDirConsts(files []string) (map[string]string, error) {
	values := map[string]string{}
	ambiguous := map[string]bool{}
	for _, name := range files {
		src, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, ident := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					val, err := strconv.Unquote(lit.Value)
					if err != nil {
						continue
					}
					if prev, exists := values[ident.Name]; exists && prev != val {
						ambiguous[ident.Name] = true
						continue
					}
					values[ident.Name] = val
				}
			}
		}
	}
	for name := range ambiguous {
		delete(values, name)
	}
	return values, nil
}

func scanRepositoryStateRoots(root string) ([]string, error) {
	byDir := map[string][]string{}
	var dirs []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), "._") {
				return filepath.SkipDir
			}
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), "._") ||
			!strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		dir := filepath.Dir(path)
		if _, ok := byDir[dir]; !ok {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(dirs)
	var violations []string
	for _, dir := range dirs {
		files := byDir[dir]
		sort.Strings(files)
		consts, err := collectDirConsts(files)
		if err != nil {
			return nil, err
		}
		for _, name := range files {
			src, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			found, err := scanStateRootLiterals(name, src, consts)
			if err != nil {
				return nil, err
			}
			violations = append(violations, found...)
		}
	}
	sort.Strings(violations)
	return violations, nil
}

func TestStateOwnershipRegistryGuard(t *testing.T) {
	if err := stateinventory.Validate(); err != nil {
		t.Fatalf("state registry validation: %v", err)
	}

	t.Run("seed state directory", func(t *testing.T) {
		state := t.TempDir()
		for _, e := range stateinventory.All() {
			p := filepath.Join(state, e.Name)
			if e.Kind == stateinventory.KindFile {
				if err := os.WriteFile(p, []byte("seed\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// Ignored/temp files are not violations.
		for _, tmp := range []string{"registry.tmp", ".tmp-interrupted"} {
			if err := os.WriteFile(filepath.Join(state, tmp), []byte("tmp"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := findUndeclaredStateRoots(state)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Fatalf("declared state directory flagged: %v", got)
		}

		// Synthetic violation: an undeclared authoritative directory must fail.
		if err := os.MkdirAll(filepath.Join(state, "new-authoritative-state"), 0o755); err != nil {
			t.Fatal(err)
		}
		got, err = findUndeclaredStateRoots(state)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.Contains(got[0], "new-authoritative-state") {
			t.Fatalf("synthetic undeclared directory not caught: %v", got)
		}
	})

	t.Run("seeded source violation", func(t *testing.T) {
		src := []byte("package main\n\nimport \"path/filepath\"\n\nfunc f(stateDir string) string {\n\treturn filepath.Join(stateDir, \"new-authoritative-state\")\n}\n")
		got, err := scanStateRootLiterals("synthetic.go", src, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !strings.Contains(got[0], "new-authoritative-state") {
			t.Fatalf("synthetic source violation not caught: %v", got)
		}
		valid := []byte("package main\n\nimport \"path/filepath\"\n\nconst healthDirName = \"health\"\n\nfunc f(stateDir string) string {\n\treturn filepath.Join(stateDir, healthDirName)\n}\n")
		consts := map[string]string{"healthDirName": "health"}
		if got, err := scanStateRootLiterals("valid.go", valid, consts); err != nil || len(got) != 0 {
			t.Fatalf("declared source root flagged: %v (%v)", got, err)
		}
	})

	t.Run("repository source", func(t *testing.T) {
		got, err := scanRepositoryStateRoots(".")
		if err != nil {
			t.Fatalf("scan repository: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("production source uses undeclared state roots:\n%s", strings.Join(got, "\n"))
		}
	})
}
