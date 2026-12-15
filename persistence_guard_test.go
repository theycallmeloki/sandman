package main

// CI guard for authoritative persistence writes (audit finding 3.1).
//
// An authoritative persistence write returns an error. Discarding that error
// silently loses durable control-plane state: job/pipeline records, commit
// assembly, trigger/delivery journals, transaction journals, or the operation
// journal. This test parses every non-test Go source file in the repository
// and fails when an authoritative helper is called as a statement, through
// go/defer, or explicitly assigned only to blank identifiers.
//
// A deliberate best-effort write must be wrapped in a named helper that logs
// with context (for example saveDedupBestEffort for the rebuildable dedup
// table, or recordMutation for the audit trail) rather than calling the
// authoritative helper unchecked. If a wrapper genuinely cannot check the
// error, add its file/function/callee to persistenceGuardAllowlist with a
// rationale; the allowlist is intentionally explicit and reviewed.
//
// The guard is deterministic and readable-only; it runs as part of
// `go test -count=1 .` and can be run directly with:
//
//	go test -run '^TestPersistenceAuthoritativeWriteGuard$' .

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var authoritativePersistenceCalls = map[string]bool{
	// Daemon durable records and journals.
	"saveJob":              true,
	"persistJob":           true,
	"saveArtifactManifest": true,
	"savePipeline":         true,
	"persistPipeline":      true,
	"saveDedup":            true,
	"saveCommitDelivery":   true,
	"saveOperationJournal": true,
	"saveTriggerLedger":    true,
	"saveTriggerDelivery":  true,
	"saveTxJournal":        true,
	"removeTxJournal":      true,
	"archiveVersion":       true,
	// Store writes used directly by the control plane.
	"TombstoneRemoved": true,
	"SaveCommit":       true,
	"SetHead":          true,
	"CreateRepo":       true,
	"DeleteRepo":       true,
	"DeleteFile":       true,
	"OverwriteFile":    true,
	"PutFile":          true,
	"FinishCommit":     true,
}

// persistenceGuardAllowlist maps "<file>:<function>:<callee>" to the reviewed
// rationale for a deliberate unchecked call. Keep this empty for the fixed
// baseline; entries require an explicit best-effort wrapper decision.
var persistenceGuardAllowlist = map[string]string{}

type persistenceViolation struct {
	File     string
	Line     int
	Func     string
	Callee   string
	Location string
}

func (v persistenceViolation) String() string {
	return fmt.Sprintf("%s:%d: unchecked authoritative persistence call %s in %s", v.File, v.Line, v.Callee, v.Func)
}

func calledFunction(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.Ident:
		return fun.Name
	}
	return ""
}

func hasBlankOnlyLHS(assign *ast.AssignStmt) bool {
	if len(assign.Lhs) == 0 {
		return false
	}
	for _, lhs := range assign.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name != "_" {
			return false
		}
	}
	return true
}

func isCheckedParent(parent ast.Node) bool {
	switch parent.(type) {
	case *ast.ReturnStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.CaseClause, *ast.CallExpr, *ast.BinaryExpr:
		return true
	}
	return false
}

func enclosingFunction(parents map[ast.Node]ast.Node, n ast.Node) string {
	for cur := parents[n]; cur != nil; cur = parents[cur] {
		if fd, ok := cur.(*ast.FuncDecl); ok && fd.Name != nil {
			return fd.Name.Name
		}
	}
	return "<top-level>"
}

// findUncheckedPersistenceCalls returns violations in one parsed Go source.
func findUncheckedPersistenceCalls(filename string, src []byte) ([]persistenceViolation, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			return false
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})

	var out []persistenceViolation
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := calledFunction(call)
		if !authoritativePersistenceCalls[name] {
			return true
		}
		parent := parents[call]
		unchecked := false
		switch p := parent.(type) {
		case *ast.ExprStmt:
			unchecked = p.X == call
		case *ast.DeferStmt:
			unchecked = p.Call == call
		case *ast.GoStmt:
			unchecked = p.Call == call
		case *ast.AssignStmt:
			// An assignment to named variables is checked by the caller;
			// only explicit discard `_ = ...` is silent.
			unchecked = hasBlankOnlyLHS(p)
		case *ast.ValueSpec:
			if len(p.Names) > 0 {
				unchecked = true
				for _, id := range p.Names {
					if id.Name != "_" {
						unchecked = false
						break
					}
				}
			}
		default:
			// A checked call sits in an if init, an assignment, a return
			// statement, or as an argument to an error-reporting call.
			unchecked = !isCheckedParent(parent)
		}
		if !unchecked {
			return true
		}
		fn := enclosingFunction(parents, call)
		rel := filepath.ToSlash(filename)
		key := rel + ":" + fn + ":" + name
		if _, ok := persistenceGuardAllowlist[key]; ok {
			return true
		}
		pos := fset.Position(call.Pos())
		out = append(out, persistenceViolation{
			File:     rel,
			Line:     pos.Line,
			Func:     fn,
			Callee:   name,
			Location: pos.String(),
		})
		return true
	})
	return out, nil
}

func scanPersistenceGuard(root string) ([]persistenceViolation, error) {
	var violations []persistenceViolation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path == root {
				return nil
			}
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "vendor" || name == "node_modules" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found, err := findUncheckedPersistenceCalls(path, src)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		violations = append(violations, found...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(violations, func(i, j int) bool {
		if violations[i].File != violations[j].File {
			return violations[i].File < violations[j].File
		}
		return violations[i].Line < violations[j].Line
	})
	return violations, nil
}

func TestPersistenceAuthoritativeWriteGuard(t *testing.T) {
	violations, err := scanPersistenceGuard(".")
	if err != nil {
		t.Fatalf("scan persistence writes: %v", err)
	}
	if len(violations) > 0 {
		var b strings.Builder
		b.WriteString("unchecked authoritative persistence writes must be checked and propagated/recorded, or wrapped in an explicit logged best-effort helper (then allowlisted with rationale):\n")
		for _, v := range violations {
			b.WriteString("  " + v.String() + "\n")
		}
		t.Fatal(b.String())
	}

	// The guard must actually fail on seeded ignored calls: a guard that
	// cannot fire is worse than no guard.
	bad := []byte(`package sample

func bad(d *daemon, rec *jobRec, p *pipelineRec, st *store.Store) {
	d.saveJob(rec)
	d.savePipeline(p)
	d.saveDedup("p", nil)
	d.saveCommitDelivery(commitDelivery{})
	d.saveOperationJournal(&operationRecord{})
	d.saveTriggerLedger("p", 0, triggerLedgerState{})
	d.saveTriggerDelivery(triggerDelivery{})
	d.saveTxJournal("id", &txJournal{})
	d.archiveVersion(p)
	d.persistJob(rec, "x")
	d.persistPipeline(p, "x")
	st.TombstoneRemoved("c", "dir")
	st.SaveCommit(nil)
	st.SetHead("r", "b", "i")
	_ = d.saveJob(rec)
	go d.saveJob(rec)
	defer d.savePipeline(p)
}
`)
	seeded, err := findUncheckedPersistenceCalls("seeded.go", bad)
	if err != nil {
		t.Fatalf("parse seeded source: %v", err)
	}
	if len(seeded) != 17 {
		t.Fatalf("seeded ignored calls detected = %d, want 17: %v", len(seeded), seeded)
	}
	seen := map[string]int{}
	for _, v := range seeded {
		seen[v.Callee]++
	}
	for _, name := range []string{"saveJob", "savePipeline", "saveDedup", "saveCommitDelivery", "saveOperationJournal", "saveTriggerLedger", "saveTriggerDelivery", "saveTxJournal", "archiveVersion", "persistJob", "persistPipeline", "TombstoneRemoved", "SaveCommit", "SetHead"} {
		if seen[name] == 0 {
			t.Fatalf("seeded guard missed ignored %s call: %v", name, seeded)
		}
	}

	// Checked calls must pass: assignment, if-init, argument, and return.
	good := []byte(`package sample

func good(d *daemon, rec *jobRec, p *pipelineRec, st *store.Store) error {
	if err := d.saveJob(rec); err != nil {
		return err
	}
	if err := d.savePipeline(p); err != nil {
		return err
	}
	if err := d.saveDedup("p", nil); err != nil {
		return err
	}
	if err := st.TombstoneRemoved("c", "dir"); err != nil {
		return err
	}
	if err := st.SaveCommit(nil); err != nil {
		return err
	}
	return st.SetHead("r", "b", "i")
}
`)
	clean, err := findUncheckedPersistenceCalls("good.go", good)
	if err != nil {
		t.Fatalf("parse clean source: %v", err)
	}
	if len(clean) != 0 {
		t.Fatalf("checked calls reported as violations: %v", clean)
	}
}
