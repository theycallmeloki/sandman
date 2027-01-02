package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// architectureBoundaryPackages are the dependency-light packages carved out
// of the daemon. They must not depend on the root daemon package or the CLI,
// and they must not own package-level mutable state.
var architectureBoundaryPackages = []string{
	"internal/execution",
	"internal/datum",
	"internal/jobs",
	"internal/jobs/explain",
	"internal/backfill",
	"internal/cache",
	"internal/transactions",
	"internal/recovery",
	"internal/retention",
	"internal/logs",
	"internal/publication",
	"internal/project",
	"internal/workspace",
	"internal/watch",
	"internal/hoststats",
	"internal/placement",
}

// packageImportAllowlist pins the exact sandman/* imports each extracted
// domain package may use. These packages own narrow seams: client is the
// shared wire-type leaf, store is the persistence owner, and the others must
// not reach back up into API surfaces, execution, connectors, or scheduler
// packages that would couple a pure derivation to a runtime adapter.
// Investigation is the pure derivation package for journey and trace
// projections; it may depend on client wire types and the datum transform
// identity only.
var packageImportAllowlist = map[string]map[string]bool{
	"internal/revision": {
		"sandman/client":              true,
		"sandman/internal/assessment": true,
		"sandman/internal/provenance": true,
		"sandman/internal/store":      true,
	},
	"internal/assessment": {
		"sandman/client":                  true,
		"sandman/internal/project":        true,
		"sandman/internal/quality":        true,
		"sandman/internal/stateinventory": true,
	},
	"internal/execution": {
		"sandman/client":         true,
		"sandman/internal/store": true,
	},
	"internal/store": {
		"sandman/client":                  true,
		"sandman/internal/stateinventory": true,
	},
	"internal/connectors": {
		"sandman/client":                  true,
		"sandman/internal/store":          true,
		"sandman/internal/stateinventory": true,
	},
	"internal/workspace": {
		"sandman/client":             true,
		"sandman/internal/approvals": true,
	},
	"internal/approvals": {
		"sandman/client":                  true,
		"sandman/internal/promotion":      true,
		"sandman/internal/stateinventory": true,
	},
	"internal/promotion": {
		"sandman/client":                  true,
		"sandman/internal/assessment":     true,
		"sandman/internal/disposition":    true,
		"sandman/internal/execution":      true,
		"sandman/internal/quality":        true,
		"sandman/internal/stateinventory": true,
		"sandman/internal/store":          true,
	},
	"internal/investigation": {
		"sandman/client":         true,
		"sandman/internal/datum": true,
	},
}

// packageForbiddenImports keeps read-only derivations and persistence code
// from acquiring HTTP handlers or process-control runtime seams. Source
// connectors may speak HTTP by design, but must not spawn processes.
var packageForbiddenImports = map[string]map[string]bool{
	"internal/revision": {
		"net/http": true,
		"os/exec":  true,
	},
	"internal/assessment": {
		"net/http": true,
		"net":      true,
		"os/exec":  true,
	},
	"internal/execution": {
		"net/http": true,
		"net":      true,
		"os/exec":  true,
	},
	"internal/store": {
		"net/http": true,
		"net":      true,
		"os/exec":  true,
	},
	"internal/connectors": {
		"os/exec": true,
	},
	"internal/workspace": {
		"net/http": true,
		"os/exec":  true,
	},
	"internal/approvals": {
		"net/http": true,
		"os/exec":  true,
	},
	"internal/promotion": {
		"net/http": true,
		"os/exec":  true,
	},
	"internal/investigation": {
		"net/http": true,
		"net":      true,
		"os/exec":  true,
	},
}

// serviceRuntimeImportAllowlist pins the root service-pipeline adapter's
// module imports. Service process/proxy runtime stays at the root and
// consumes execution planning, runners and store state through their narrow APIs; it
// must not reach into connectors, scheduler, revision, or other runtime
// subsystems directly.
var serviceRuntimeImportAllowlist = map[string]bool{
	"sandman/client":             true,
	"sandman/internal/execution": true,
	"sandman/internal/runner":    true,
	"sandman/internal/store":     true,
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

// extractedRootFilePrefixes list the root helper files that have moved into
// existing internal packages. Re-adding one at the module root would split
// policy across two owners and is rejected by the root extraction guard.
var extractedRootFilePrefixes = []string{
	"platform",
	"secretfs",
	"evidence_provenance",
}

// extractedRootHelperSymbols are the helper declarations that moved out of
// the root package. Root code calls the internal package instead; defining
// any of these names in package main is a regression.
var extractedRootHelperSymbols = map[string]bool{
	"defaultState":                      true,
	"stateFlagHelp":                     true,
	"linuxStateDir":                     true,
	"DefaultState":                      true,
	"StateFlagHelp":                     true,
	"secretDirMode":                     true,
	"secretFileMode":                    true,
	"ensureSecretDir":                   true,
	"writeSecretFile":                   true,
	"hardenSecretStore":                 true,
	"SecretDirMode":                     true,
	"SecretFileMode":                    true,
	"EnsureSecretDir":                   true,
	"WriteSecretFile":                   true,
	"HardenSecretStore":                 true,
	"lineageCorruptProducer":            true,
	"readCorruptProducerHint":           true,
	"CorruptProducer":                   true,
	"ReadCorruptProducerHint":           true,
	"packRef":                           true,
	"parsePackRef":                      true,
	"validatePackPath":                  true,
	"validatePipelineRequires":          true,
	"packSubview":                       true,
	"contextRequirementGaps":            true,
	"PackRef":                           true,
	"ParsePackRef":                      true,
	"ValidatePackPath":                  true,
	"ValidatePipelineRequires":          true,
	"PackSubview":                       true,
	"RequirementGaps":                   true,
	"CheckPipelineRequires":             true,
	"ReadJobEvidenceReferences":         true,
	"ReadDispositionEvidenceReferences": true,
	"readJobEvidenceReferences":         true,
	"readDispositionEvidenceReferences": true,
	"jobEvidenceRecord":                 true,
	"jobEvidenceFileRef":                true,
	"jobEvidenceDatumState":             true,
	"manifestDatumFileRefs":             true,
	"manifestDatumResult":               true,
	"manifestDatumResultsFor":           true,
	"assessmentDatumCounts":             true,
	"assessmentContractSnapshot":        true,
	"assessmentQuarantinePolicy":        true,
	"assessmentQuarantineEvidence":      true,
	"ownershipKindRepo":                 true,
	"ownershipKindPipeline":             true,
	"ownershipKindDeployment":           true,
	"OwnershipKindRepo":                 true,
	"OwnershipKindPipeline":             true,
	"OwnershipKindDeployment":           true,
	"emptyOwnership":                    true,
	"EmptyOwnership":                    true,
	"cloneOwnership":                    true,
	"CloneOwnership":                    true,
	"ownershipLookup":                   true,
	"OwnershipLookup":                   true,
	"ownershipSet":                      true,
	"OwnershipSet":                      true,
	"ownershipRemoveWorkspace":          true,
	"OwnershipRemoveWorkspace":          true,
	"ownershipCountWorkspace":           true,
	"OwnershipCountWorkspace":           true,
	"ownershipFilter":                   true,
	"OwnershipFilter":                   true,
	"deriveOwnership":                   true,
	"DeriveOwnership":                   true,
	"ownershipKindLabel":                true,
	"OwnershipKindLabel":                true,
	"normalizeOwnershipKind":            true,
	"NormalizeOwnershipKind":            true,
	"traceWorkerFrom":                   true,
	"traceTransformFrom":                true,
	"TraceWorkerFrom":                   true,
	"TraceTransformFrom":                true,
}

// TestArchitectureBoundaryImportDirections enforces the module import
// direction: the root package may depend downward on client/internal
// packages, internal packages depend only on client and other internal
// packages, client stays a public leaf package, and only the root package and
// internal/cli may import internal/cli.
func TestArchitectureBoundaryImportDirections(t *testing.T) {
	for _, rel := range moduleGoFiles(t) {
		src, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		for _, violation := range importBoundaryViolations(rel, src) {
			t.Errorf("%s: %s", rel, violation)
		}
	}
}

// TestArchitectureBoundaryPackageDependencies enforces the exact module
// dependency seams for revision, execution, store, and connectors, and keeps
// runtime/API imports out of the pure and persistence packages.
func TestArchitectureBoundaryPackageDependencies(t *testing.T) {
	checked := 0
	for dir, allowed := range packageImportAllowlist {
		forbidden := packageForbiddenImports[dir]
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			rel := path.Join(dir, name)
			src, err := os.ReadFile(filepath.FromSlash(rel))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			checked++
			for _, violation := range packageCouplingViolations(rel, src, allowed, forbidden) {
				t.Errorf("%s: %s", rel, violation)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no guarded package production Go files found")
	}
}

// TestArchitectureBoundaryExecutionService pins the root service-pipeline
// runtime seam to the service adapter files and their narrow imports.
func TestArchitectureBoundaryExecutionService(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read root package: %v", err)
	}
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		base := strings.TrimSuffix(name, ".go")
		if base != "service" && !strings.HasPrefix(base, "service_") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		checked++
		for _, violation := range serviceRuntimeViolations(name, src) {
			t.Errorf("%s: %s", name, violation)
		}
	}
	if checked == 0 {
		t.Fatal("no root service runtime Go files found")
	}
}

// TestArchitectureBoundaryRootExtraction keeps low-level helpers out of the
// root package after extraction. Moved helper files and declarations belong
// in their internal package; root code should keep only binary/daemon wiring.
func TestArchitectureBoundaryRootExtraction(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read root package: %v", err)
	}
	checked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		checked++
		for _, violation := range rootExtractionViolations(name, src) {
			t.Errorf("%s: %s", name, violation)
		}
	}
	if checked == 0 {
		t.Fatal("no root production Go files found")
	}
}

func TestArchitectureBoundaryRejectsForbiddenImports(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		src  string
		want string
	}{
		{
			name: "internal package imports root main",
			rel:  "internal/store/example.go",
			src:  "package store\nimport \"sandman\"\n",
			want: "package main is not importable",
		},
		{
			name: "internal package imports internal/cli",
			rel:  "internal/jobs/example.go",
			src:  "package jobs\nimport \"sandman/internal/cli\"\n",
			want: "only the root package and internal/cli may import internal/cli",
		},
		{
			name: "internal/cli may import another internal package",
			rel:  "internal/cli/example.go",
			src:  "package cli\nimport \"sandman/internal/store\"\n",
			want: "",
		},
		{
			name: "internal package may import client",
			rel:  "internal/store/example.go",
			src:  "package store\nimport \"sandman/client\"\n",
			want: "",
		},
		{
			name: "internal package imports a non-internal module package",
			rel:  "internal/store/example.go",
			src:  "package store\nimport \"sandman/cli\"\n",
			want: "internal packages may import only sandman/client and sandman/internal/...",
		},
		{
			name: "client imports an internal package",
			rel:  "client/example.go",
			src:  "package client\nimport \"sandman/internal/store\"\n",
			want: "sandman/client is a public leaf package",
		},
		{
			name: "root imports client and internal packages",
			rel:  "example.go",
			src:  "package main\nimport (\n\t\"sandman/client\"\n\t\"sandman/internal/store\"\n)\n",
			want: "",
		},
		{
			name: "root imports a non-client non-internal module package",
			rel:  "example.go",
			src:  "package main\nimport \"sandman/conformance\"\n",
			want: "root package may import only sandman/client and sandman/internal/...",
		},
		{
			name: "conformance test imports root main",
			rel:  "conformance/example_test.go",
			src:  "package conformance\nimport \"sandman\"\n",
			want: "package main is not importable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectureViolations(t, importBoundaryViolations(tc.rel, []byte(tc.src)), tc.want)
		})
	}
}

func TestArchitectureBoundaryRejectsPackageCoupling(t *testing.T) {
	cases := []struct {
		name      string
		rel       string
		src       string
		allowed   map[string]bool
		forbidden map[string]bool
		want      string
	}{
		{
			name:    "revision imports execution",
			rel:     "internal/revision/example.go",
			src:     "package revision\nimport \"sandman/internal/execution\"\n",
			allowed: packageImportAllowlist["internal/revision"],
			want:    "internal/revision may import only",
		},
		{
			name:    "revision imports connectors",
			rel:     "internal/revision/example.go",
			src:     "package revision\nimport \"sandman/internal/connectors\"\n",
			allowed: packageImportAllowlist["internal/revision"],
			want:    "internal/revision may import only",
		},
		{
			name:      "revision imports net/http",
			rel:       "internal/revision/example.go",
			src:       "package revision\nimport \"net/http\"\n",
			allowed:   packageImportAllowlist["internal/revision"],
			forbidden: packageForbiddenImports["internal/revision"],
			want:      "internal/revision boundary forbids",
		},
		{
			name:    "execution imports connectors",
			rel:     "internal/execution/example.go",
			src:     "package execution\nimport \"sandman/internal/connectors\"\n",
			allowed: packageImportAllowlist["internal/execution"],
			want:    "internal/execution may import only",
		},
		{
			name:      "execution imports os/exec",
			rel:       "internal/execution/example.go",
			src:       "package execution\nimport \"os/exec\"\n",
			allowed:   packageImportAllowlist["internal/execution"],
			forbidden: packageForbiddenImports["internal/execution"],
			want:      "internal/execution boundary forbids",
		},
		{
			name:    "store imports connectors",
			rel:     "internal/store/example.go",
			src:     "package store\nimport \"sandman/internal/connectors\"\n",
			allowed: packageImportAllowlist["internal/store"],
			want:    "internal/store may import only",
		},
		{
			name:    "connectors import revision",
			rel:     "internal/connectors/example.go",
			src:     "package connectors\nimport \"sandman/internal/revision\"\n",
			allowed: packageImportAllowlist["internal/connectors"],
			want:    "internal/connectors may import only",
		},
		{
			name:    "connectors may import store and client",
			rel:     "internal/connectors/example.go",
			src:     "package connectors\nimport (\n\t\"sandman/client\"\n\trepostore \"sandman/internal/store\"\n)\n",
			allowed: packageImportAllowlist["internal/connectors"],
			want:    "",
		},
		{
			name:      "connectors refuse process execution",
			rel:       "internal/connectors/example.go",
			src:       "package connectors\nimport \"os/exec\"\n",
			allowed:   packageImportAllowlist["internal/connectors"],
			forbidden: packageForbiddenImports["internal/connectors"],
			want:      "internal/connectors boundary forbids",
		},
		{
			name:    "assessment imports execution",
			rel:     "internal/assessment/example.go",
			src:     "package assessment\nimport \"sandman/internal/execution\"\n",
			allowed: packageImportAllowlist["internal/assessment"],
			want:    "internal/assessment may import only",
		},
		{
			name:      "assessment imports net/http",
			rel:       "internal/assessment/example.go",
			src:       "package assessment\nimport \"net/http\"\n",
			allowed:   packageImportAllowlist["internal/assessment"],
			forbidden: packageForbiddenImports["internal/assessment"],
			want:      "internal/assessment boundary forbids",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectureViolations(t, packageCouplingViolations(tc.rel, []byte(tc.src), tc.allowed, tc.forbidden), tc.want)
		})
	}
}

func TestArchitectureBoundaryRejectsServiceCoupling(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		src  string
		want string
	}{
		{
			name: "service runtime imports connectors",
			rel:  "service.go",
			src:  "package main\nimport \"sandman/internal/connectors\"\n",
			want: "service pipeline runtime may import only",
		},
		{
			name: "service runtime imports scheduler",
			rel:  "service_proxy.go",
			src:  "package main\nimport \"sandman/internal/scheduler\"\n",
			want: "service pipeline runtime may import only",
		},
		{
			name: "service runtime imports allowed seams",
			rel:  "service.go",
			src:  "package main\nimport (\n\t\"sandman/client\"\n\t\"sandman/internal/execution\"\n\t\"sandman/internal/runner\"\n\t\"sandman/internal/store\"\n)\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectureViolations(t, serviceRuntimeViolations(tc.rel, []byte(tc.src)), tc.want)
		})
	}
}

func TestArchitectureBoundaryRejectsReaddedRootHelpers(t *testing.T) {
	cases := []struct {
		name string
		file string
		src  string
		want string
	}{
		{
			name: "moved file returns",
			file: "platform.go",
			src:  "package main\nfunc helper() {}\n",
			want: "extracted low-level helper file must live in its internal package",
		},
		{
			name: "moved file variant returns",
			file: "secretfs_extra.go",
			src:  "package main\nfunc helper() {}\n",
			want: "extracted low-level helper file must live in its internal package",
		},
		{
			name: "moved function returns",
			file: "example.go",
			src:  "package main\nfunc parsePackRef(s string) (string, error) { return s, nil }\n",
			want: "root package must not redeclare extracted helper parsePackRef",
		},
		{
			name: "moved exported symbol returns",
			file: "example.go",
			src:  "package main\nconst EnsureSecretDir = \"x\"\n",
			want: "root package must not redeclare extracted helper EnsureSecretDir",
		},
		{
			name: "moved retention scanner returns",
			file: "example.go",
			src:  "package main\nfunc ReadJobEvidenceReferences(stateDir string) (any, int) { return nil, 0 }\n",
			want: "root package must not redeclare extracted helper ReadJobEvidenceReferences",
		},
		{
			name: "moved assessment projection returns",
			file: "example.go",
			src:  "package main\nfunc assessmentDatumCounts(rec any) (int, int, int, int, int) { return 0, 0, 0, 0, 0 }\n",
			want: "root package must not redeclare extracted helper assessmentDatumCounts",
		},
		{
			name: "daemon method remains allowed",
			file: "context_require.go",
			src:  "package main\nfunc (d *daemon) contextRequirementReason(r any) string { return \"\" }\n",
			want: "",
		},
		{
			name: "unrelated root helper remains allowed",
			file: "example.go",
			src:  "package main\nfunc normalizeName(s string) string { return s }\n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertArchitectureViolations(t, rootExtractionViolations(tc.file, []byte(tc.src)), tc.want)
		})
	}
}

func moduleGoFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read root package: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
			files = append(files, entry.Name())
		}
	}
	for _, dir := range []string{"client", "internal", "conformance", "cli", "scripts"} {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if strings.HasSuffix(d.Name(), ".go") {
				files = append(files, filepath.ToSlash(p))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	sort.Strings(files)
	return files
}

func importBoundaryViolations(rel string, src []byte) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ImportsOnly)
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	isRoot := dir == ""
	isClient := dir == "client" || strings.HasPrefix(dir, "client/")
	isInternal := dir == "internal" || strings.HasPrefix(dir, "internal/")
	isInternalCLI := dir == "internal/cli" || strings.HasPrefix(dir, "internal/cli/")
	var violations []string
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case importPath == "sandman" || strings.HasPrefix(importPath, "sandman/cmd/"):
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": package main is not importable")
		case isClient && strings.HasPrefix(importPath, "sandman/"):
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": sandman/client is a public leaf package")
		case isInternal && !isInternalCLI &&
			(importPath == "sandman/internal/cli" || strings.HasPrefix(importPath, "sandman/internal/cli/")):
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": only the root package and internal/cli may import internal/cli")
		case isInternal && strings.HasPrefix(importPath, "sandman/") &&
			importPath != "sandman/client" && !strings.HasPrefix(importPath, "sandman/internal/"):
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": internal packages may import only sandman/client and sandman/internal/...")
		case isRoot && strings.HasPrefix(importPath, "sandman/") &&
			importPath != "sandman/client" && !strings.HasPrefix(importPath, "sandman/internal/"):
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": root package may import only sandman/client and sandman/internal/...")
		}
	}
	return violations
}

func packageCouplingViolations(rel string, src []byte, allowed, forbidden map[string]bool) []string {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ImportsOnly)
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	var violations []string
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if forbidden[importPath] {
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": "+dir+" boundary forbids "+importPath)
			continue
		}
		if strings.HasPrefix(importPath, "sandman/") && !allowed[importPath] {
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": "+dir+" may import only the allowlisted sandman packages")
		}
	}
	return violations
}

func serviceRuntimeViolations(rel string, src []byte) []string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, parser.ImportsOnly)
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	var violations []string
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if strings.HasPrefix(importPath, "sandman/") && !serviceRuntimeImportAllowlist[importPath] {
			violations = append(violations, "forbidden import "+strconv.Quote(importPath)+": service pipeline runtime may import only sandman/client, sandman/internal/execution, sandman/internal/runner, and sandman/internal/store")
		}
	}
	return violations
}

func rootExtractionViolations(name string, src []byte) []string {
	base := strings.TrimSuffix(name, ".go")
	for _, prefix := range extractedRootFilePrefixes {
		if base == prefix || strings.HasPrefix(base, prefix+"_") {
			return []string{"extracted low-level helper file must live in its internal package: " + name}
		}
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	var violations []string
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if extractedRootHelperSymbols[d.Name.Name] {
				violations = append(violations, "root package must not redeclare extracted helper "+d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if extractedRootHelperSymbols[s.Name.Name] {
						violations = append(violations, "root package must not redeclare extracted helper "+s.Name.Name)
					}
				case *ast.ValueSpec:
					for _, ident := range s.Names {
						if extractedRootHelperSymbols[ident.Name] {
							violations = append(violations, "root package must not redeclare extracted helper "+ident.Name)
						}
					}
				}
			}
		}
	}
	return violations
}

func assertArchitectureViolations(t *testing.T, violations []string, want string) {
	t.Helper()
	if want == "" {
		if len(violations) != 0 {
			t.Fatalf("unexpected violations: %v", violations)
		}
		return
	}
	if len(violations) == 0 {
		t.Fatalf("expected violation containing %q", want)
	}
	for _, violation := range violations {
		if strings.Contains(violation, want) {
			return
		}
	}
	t.Fatalf("violations %v do not contain %q", violations, want)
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
			assertArchitectureViolations(t, architectureViolations("x.go", []byte(tc.src), nil), tc.want)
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
