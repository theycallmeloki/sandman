// Package templates implements the six offline project templates used by
// `sandman init` and the template manifest consumed by `sandman dev`.
//
// Templates are deterministic fixtures embedded in the binary. Generation
// never contacts the network, a control plane, or a container runtime.
package templates

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	projectpkg "sandman/internal/project"
	"sandman/internal/store"
)

// TemplateNames is the closed set of supported template names, in the
// documented order. There are no aliases.
var TemplateNames = []string{
	"python-etl",
	"document-ocr",
	"embeddings",
	"model-evaluation",
	"image-processing",
	"repository-analysis",
}

const (
	TemplateVersion       = 1
	ManifestSchema        = 1
	RoleManaged           = "managed"
	RoleSeeded            = "seeded"
	manifestPath          = ".sandman/template.json"
	contextsPath          = ".sandman/contexts.yaml"
	workspaceBindingsPath = ".sandman/workspace.yaml"
)

//go:embed all:fixtures
var fixtures embed.FS

// Names returns a copy of the supported template names.
func Names() []string {
	return append([]string(nil), TemplateNames...)
}

// IsValid reports whether name is one of the six supported templates.
func IsValid(name string) bool {
	for _, n := range TemplateNames {
		if n == name {
			return true
		}
	}
	return false
}

// ManifestFile records one generated file's role and content digest.
type ManifestFile struct {
	Role   string `json:"role"`
	SHA256 string `json:"sha256"`
}

// SampleData maps one local sample directory to a repository branch. The
// directory is relative to the project root; published files keep their
// paths relative to that directory.
type SampleData struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Dir    string `json:"dir"`
}

// Manifest is the machine-readable `.sandman/template.json` document.
type Manifest struct {
	SchemaVersion   int                     `json:"schemaVersion"`
	Template        string                  `json:"template"`
	TemplateVersion int                     `json:"templateVersion"`
	Project         string                  `json:"project"`
	Files           map[string]ManifestFile `json:"files"`
	SampleData      []SampleData            `json:"sampleData"`
	PrimaryPipeline string                  `json:"primaryPipeline"`
}

// templateMeta is the per-template sample mapping and primary pipeline.
type templateMeta struct {
	primaryPipeline string
}

var templateMetas = map[string]templateMeta{
	"python-etl":          {primaryPipeline: "transform"},
	"document-ocr":        {primaryPipeline: "ocr"},
	"embeddings":          {primaryPipeline: "embed"},
	"model-evaluation":    {primaryPipeline: "evaluate"},
	"image-processing":    {primaryPipeline: "process"},
	"repository-analysis": {primaryPipeline: "analyze"},
}

// Scaffold is a rendered template: every generated file's bytes, its role,
// and the manifest describing the result. Paths are repo-relative POSIX.
type Scaffold struct {
	Template        string
	TemplateVersion int
	Project         string
	Files           map[string][]byte
	Roles           map[string]string
	Manifest        *Manifest
	SampleFiles     []SampleFile
}

// SampleFile is one sample data file for the init report.
type SampleFile struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
}

// ValidateProjectName reports whether an explicit project name satisfies
// the existing project safe-name rules.
func ValidateProjectName(name string) bool { return store.ValidName(name) }

// DeriveProjectName computes the default project name from a target
// directory's base name: lowercase, invalid characters replaced by '-',
// leading dots and dashes trimmed, falling back to "<template>-demo".
func DeriveProjectName(dir, template string) string {
	base := filepath.Base(filepath.Clean(dir))
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	name := strings.TrimLeft(b.String(), ".-")
	if name == "" || name == "." || name == ".." {
		return template + "-demo"
	}
	return name
}

// Build renders the template fixture for project. It only reads embedded
// assets and never touches the filesystem.
func Build(template, project string) (*Scaffold, error) {
	if !IsValid(template) {
		return nil, fmt.Errorf("unknown template %q; choose one of: %s", template, strings.Join(TemplateNames, ", "))
	}
	if !ValidateProjectName(project) {
		return nil, fmt.Errorf("invalid project name %q: use a safe name without path separators or a leading dot", project)
	}
	root := path.Join("fixtures", template)
	out := &Scaffold{
		Template:        template,
		TemplateVersion: TemplateVersion,
		Project:         project,
		Files:           map[string][]byte{},
		Roles:           map[string]string{},
	}
	err := fs.WalkDir(fixtures, root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("template fixture path escapes root: %s", p)
		}
		data, err := fixtures.ReadFile(p)
		if err != nil {
			return err
		}
		rendered := []byte(strings.ReplaceAll(string(data), "{{PROJECT}}", project))
		rendered = normalizeLF(rendered)
		out.Files[rel] = rendered
		if rel == "sandman.yaml" || rel == "README.md" || rel == ".gitignore" {
			out.Roles[rel] = RoleManaged
		} else if strings.HasPrefix(rel, "data/") {
			out.Roles[rel] = RoleSeeded
		} else {
			return fmt.Errorf("template fixture %s has no file role", p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	out.Files[contextsPath] = []byte(contextsYAML(project))
	out.Roles[contextsPath] = RoleSeeded

	bindingsBytes, err := projectpkg.WorkspaceBindingsYAML(projectpkg.WorkspaceBindings{
		APIVersion:   projectpkg.WorkspaceBindingsAPIVersion,
		Kind:         projectpkg.WorkspaceBindingsKind,
		Workspace:    project,
		Environments: map[string]projectpkg.WorkspaceBinding{"dev": {Context: "dev"}},
	})
	if err != nil {
		return nil, fmt.Errorf("render workspace bindings: %w", err)
	}
	out.Files[workspaceBindingsPath] = bindingsBytes
	out.Roles[workspaceBindingsPath] = RoleSeeded

	// Deterministic sample file ordering and manifest content.
	sampleDirs := []string{"data"}
	var sampleFiles []SampleFile
	filesInData := map[string]string{} // relative to data dir -> full path
	for rel := range out.Files {
		if strings.HasPrefix(rel, "data/") {
			filesInData[strings.TrimPrefix(rel, "data/")] = rel
		}
	}
	names := make([]string, 0, len(filesInData))
	for rel := range filesInData {
		names = append(names, rel)
	}
	sort.Strings(names)
	for _, rel := range names {
		sampleFiles = append(sampleFiles, SampleFile{Repo: "raw", Branch: "master", Path: rel})
	}
	out.SampleFiles = sampleFiles

	m := &Manifest{
		SchemaVersion:   ManifestSchema,
		Template:        template,
		TemplateVersion: TemplateVersion,
		Project:         project,
		Files:           map[string]ManifestFile{},
		SampleData:      []SampleData{},
		PrimaryPipeline: templateMetas[template].primaryPipeline,
	}
	for _, dir := range sampleDirs {
		m.SampleData = append(m.SampleData, SampleData{Repo: "raw", Branch: "master", Dir: dir})
	}
	for rel, data := range out.Files {
		m.Files[rel] = ManifestFile{Role: out.Roles[rel], SHA256: SHA256Hex(data)}
	}
	out.Manifest = m
	return out, nil
}

func contextsYAML(project string) string {
	return "apiVersion: sandman.contexts/v1\n" +
		"kind: Contexts\n" +
		"contexts:\n" +
		"  dev:\n" +
		"    address: 127.0.0.1:14242\n" +
		"    project: " + project + "\n" +
		"  # prod:\n" +
		"  #   address: <control-plane-host>:4242\n" +
		"  #   project: " + project + "\n" +
		"  #   authUser: sandman\n" +
		"  #   authPasswordEnv: SANDMAN_PROD_PASSWORD\n"
}

func normalizeLF(data []byte) []byte {
	s := string(data)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return []byte(s)
}

// SHA256Hex returns the lowercase hex SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ManifestBytes renders the manifest deterministically (sorted map keys,
// indented JSON, trailing LF, no timestamps).
func (s *Scaffold) ManifestBytes() ([]byte, error) {
	b, err := json.MarshalIndent(s.Manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ManifestPath is the project-relative manifest path.
func ManifestPath() string { return manifestPath }

// ParseManifest parses and strictly validates a template manifest document.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("parse template manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks manifest schema, template membership, project name, file
// digests, sample mappings, and primary pipeline presence.
func (m *Manifest) Validate() error {
	if m == nil {
		return fmt.Errorf("template manifest is missing")
	}
	if m.SchemaVersion != ManifestSchema {
		return fmt.Errorf("unsupported template manifest schemaVersion %d (want %d)", m.SchemaVersion, ManifestSchema)
	}
	if !IsValid(m.Template) {
		return fmt.Errorf("unknown template %q in template manifest", m.Template)
	}
	if m.TemplateVersion < 1 {
		return fmt.Errorf("invalid templateVersion %d in template manifest", m.TemplateVersion)
	}
	if !ValidateProjectName(m.Project) {
		return fmt.Errorf("invalid project name %q in template manifest", m.Project)
	}
	if m.Files == nil {
		return fmt.Errorf("template manifest files map is missing")
	}
	for rel, f := range m.Files {
		if rel == "" || strings.HasPrefix(rel, "/") || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("invalid file path %q in template manifest", rel)
		}
		if f.Role != RoleManaged && f.Role != RoleSeeded {
			return fmt.Errorf("invalid role %q for %q in template manifest", f.Role, rel)
		}
		if len(f.SHA256) != 64 {
			return fmt.Errorf("invalid sha256 for %q in template manifest", rel)
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return fmt.Errorf("invalid sha256 for %q in template manifest", rel)
		}
	}
	for _, sd := range m.SampleData {
		if sd.Repo == "" || sd.Branch == "" || sd.Dir == "" {
			return fmt.Errorf("incomplete sampleData mapping in template manifest")
		}
		if strings.HasPrefix(sd.Dir, "/") || path.Clean(sd.Dir) != sd.Dir || strings.HasPrefix(sd.Dir, "../") || sd.Dir == "." {
			return fmt.Errorf("invalid sampleData dir %q in template manifest", sd.Dir)
		}
	}
	if m.PrimaryPipeline == "" {
		return fmt.Errorf("template manifest is missing primaryPipeline")
	}
	return nil
}

// ReadManifestFile reads and parses a manifest from path.
func ReadManifestFile(p string) (*Manifest, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return ParseManifest(data)
}
