package templates

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// File actions reported by init.
const (
	ActionCreated   = "created"
	ActionUnchanged = "unchanged"
	ActionKept      = "kept"
	ActionReplaced  = "replaced"
)

// InitOptions configures one init run.
type InitOptions struct {
	Template  string
	Directory string
	Name      string
	Force     bool
}

// InitFile is one generated path's reported result.
type InitFile struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

// InitConflict is one path that blocks init.
type InitConflict struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// InitReport is the stable schema-version-1 report emitted by init.
type InitReport struct {
	SchemaVersion   int            `json:"schemaVersion"`
	Template        string         `json:"template"`
	TemplateVersion int            `json:"templateVersion"`
	Project         string         `json:"project"`
	Directory       string         `json:"directory"`
	Files           []InitFile     `json:"files"`
	SampleData      []SampleFile   `json:"sampleData"`
	Conflicts       []InitConflict `json:"conflicts"`
	NextSteps       []string       `json:"nextSteps"`
}

// Init generates the template into the target directory. Conflicts are
// reported in the returned report (with no files written); a non-nil error
// is reserved for invalid options or filesystem failures.
func Init(opts InitOptions) (*InitReport, error) {
	if !IsValid(opts.Template) {
		return nil, fmt.Errorf("unknown template %q; choose one of: %s", opts.Template, strings.Join(TemplateNames, ", "))
	}
	dir := opts.Directory
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve target directory: %w", err)
	}
	name := opts.Name
	if name == "" {
		name = DeriveProjectName(abs, opts.Template)
	}
	if !ValidateProjectName(name) {
		return nil, fmt.Errorf("invalid project name %q: use a safe name without path separators or a leading dot", name)
	}

	sc, err := Build(opts.Template, name)
	if err != nil {
		return nil, err
	}
	manifestBytes, err := sc.ManifestBytes()
	if err != nil {
		return nil, err
	}

	report := &InitReport{
		SchemaVersion:   1,
		Template:        opts.Template,
		TemplateVersion: sc.TemplateVersion,
		Project:         name,
		Directory:       abs,
		Files:           []InitFile{},
		SampleData:      append([]SampleFile{}, sc.SampleFiles...),
		Conflicts:       []InitConflict{},
		NextSteps:       []string{"cd " + abs, "sandman dev --once"},
	}
	addConflict := func(p, reason string) {
		report.Conflicts = append(report.Conflicts, InitConflict{Path: p, Reason: reason})
	}

	rootReal := abs
	targetExists := false
	if info, statErr := os.Stat(abs); statErr == nil {
		targetExists = true
		if !info.IsDir() {
			return nil, fmt.Errorf("target path %s exists and is not a directory", abs)
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			rootReal = r
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("stat target directory: %w", statErr)
	}

	if targetExists {
		if info, err := os.Lstat(filepath.Join(abs, ".sandman")); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				resolved, rerr := filepath.EvalSymlinks(filepath.Join(abs, ".sandman"))
				if rerr != nil || !isWithin(rootReal, resolved) {
					addConflict(".sandman", "symlink escapes project directory")
				}
			} else if !info.IsDir() {
				addConflict(".sandman", "exists and is not a directory")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect .sandman: %w", err)
		}
	}

	manifestAbs := filepath.Join(abs, ".sandman", "template.json")
	var existing *Manifest
	var existingManifestBytes []byte
	manifestExists := false
	manifestErr := error(nil)
	if data, err := os.ReadFile(manifestAbs); err == nil {
		manifestExists = true
		existingManifestBytes = data
		existing, manifestErr = ParseManifest(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		manifestExists = true
		manifestErr = err
	}

	templateMismatch := false
	if manifestExists {
		switch {
		case manifestErr != nil:
			addConflict(manifestPath, "invalid template manifest: "+manifestErr.Error())
		case existing.Template != opts.Template:
			templateMismatch = true
			addConflict(manifestPath, fmt.Sprintf("template_mismatch: directory was initialized from %q, not %q; use a fresh directory", existing.Template, opts.Template))
		}
	}
	projectMismatch := manifestExists && manifestErr == nil && !templateMismatch && existing.Project != name
	if projectMismatch && !opts.Force {
		addConflict(manifestPath, fmt.Sprintf("project mismatch: manifest records project %q, requested %q; use --force to replace generated files", existing.Project, name))
	}

	relPaths := make([]string, 0, len(sc.Files))
	for rel := range sc.Files {
		relPaths = append(relPaths, rel)
	}
	sort.Strings(relPaths)

	actions := map[string]string{}
	conflict := func(rel, reason string) {
		addConflict(rel, reason)
	}

	for _, rel := range relPaths {
		desired := sc.Files[rel]
		role := sc.Roles[rel]
		disk := filepath.Join(abs, filepath.FromSlash(rel))

		if escapes, _ := pathEscapes(rootReal, abs, rel); escapes {
			actions[rel] = ActionKept
			conflict(rel, "path escapes project directory through a symlink")
			continue
		}
		info, statErr := os.Lstat(disk)
		exists := statErr == nil
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect %s: %w", rel, statErr)
		}
		var actual []byte
		if exists && info.Mode().IsRegular() {
			b, err := os.ReadFile(disk)
			if err != nil {
				return nil, fmt.Errorf("read %s: %w", rel, err)
			}
			actual = b
		}

		var rec ManifestFile
		inManifest := false
		if manifestExists && manifestErr == nil && !templateMismatch {
			rec, inManifest = existing.Files[rel]
		}

		switch role {
		case RoleManaged:
			switch {
			case !exists:
				actions[rel] = ActionCreated
			case info.Mode()&os.ModeSymlink != 0:
				actions[rel] = ActionKept
				conflict(rel, "managed path is a symlink")
			case !info.Mode().IsRegular():
				actions[rel] = ActionKept
				conflict(rel, "managed path exists and is not a regular file")
			case bytes.Equal(actual, desired):
				actions[rel] = ActionUnchanged
			case inManifest && rec.Role == RoleManaged:
				actualHash := SHA256Hex(actual)
				if actualHash != rec.SHA256 {
					if opts.Force {
						actions[rel] = ActionReplaced
					} else {
						actions[rel] = ActionKept
						conflict(rel, "managed file modified: checksum differs from the template manifest (use --force to replace)")
					}
				} else if opts.Force {
					actions[rel] = ActionReplaced
				} else {
					actions[rel] = ActionKept
					conflict(rel, "managed file does not match generated template content (use --force to replace)")
				}
			case inManifest && rec.Role != role:
				actions[rel] = ActionKept
				conflict(rel, "file role changed in template manifest")
			default:
				actions[rel] = ActionKept
				conflict(rel, "unmanaged path exists with different content; --force does not overwrite unmanaged paths")
			}
		case RoleSeeded:
			switch {
			case !exists:
				actions[rel] = ActionCreated
			case info.Mode().IsRegular():
				if bytes.Equal(actual, desired) {
					actions[rel] = ActionUnchanged
				} else if inManifest && rec.Role == RoleSeeded && SHA256Hex(actual) == rec.SHA256 {
					actions[rel] = ActionUnchanged
				} else if inManifest && rec.Role == RoleSeeded && SHA256Hex(actual) != rec.SHA256 {
					actions[rel] = ActionKept
				} else {
					actions[rel] = ActionKept
				}
			default:
				actions[rel] = ActionKept
			}
		default:
			return nil, fmt.Errorf("unknown file role %q for %s", role, rel)
		}
	}

	// The manifest itself is written last and is not checksummed inside
	// itself.
	var manifestAction string
	switch {
	case !manifestExists:
		manifestAction = ActionCreated
	case manifestErr != nil || templateMismatch:
		manifestAction = ActionKept
	case projectMismatch:
		if opts.Force {
			manifestAction = ActionReplaced
		} else {
			manifestAction = ActionKept
		}
	case bytes.Equal(existingManifestBytes, manifestBytes):
		manifestAction = ActionUnchanged
	case opts.Force:
		manifestAction = ActionReplaced
	default:
		manifestAction = ActionKept
		addConflict(manifestPath, "template manifest differs from generated content (use --force to replace)")
	}
	actions[manifestPath] = manifestAction

	allPaths := append([]string{}, relPaths...)
	allPaths = append(allPaths, manifestPath)
	sort.Strings(allPaths)
	for _, rel := range allPaths {
		report.Files = append(report.Files, InitFile{Path: rel, Action: actions[rel]})
	}
	if len(report.Conflicts) > 0 {
		sort.SliceStable(report.Conflicts, func(i, j int) bool {
			if report.Conflicts[i].Path == report.Conflicts[j].Path {
				return report.Conflicts[i].Reason < report.Conflicts[j].Reason
			}
			return report.Conflicts[i].Path < report.Conflicts[j].Path
		})
		return report, nil
	}

	if err := writeInit(abs, relPaths, actions, sc.Files, manifestPath, manifestBytes); err != nil {
		return nil, err
	}
	return report, nil
}

func writeInit(root string, relPaths []string, actions map[string]string, files map[string][]byte, manifestPath string, manifestBytes []byte) error {
	_, statErr := os.Stat(root)
	rootExisted := statErr == nil
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create target directory: %w", err)
	}
	if !rootExisted {
		_ = os.Chmod(root, 0o755)
	}
	writeOne := func(rel string, data []byte) error {
		dest := filepath.Join(root, filepath.FromSlash(rel))
		parent := filepath.Dir(dest)
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("create directory for %s: %w", rel, err)
		}
		if parent != root {
			_ = os.Chmod(parent, 0o755)
		}
		tmp, err := os.CreateTemp(parent, ".sandman-init-*")
		if err != nil {
			return fmt.Errorf("stage %s: %w", rel, err)
		}
		tmpName := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpName)
			}
		}()
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("write %s: %w", rel, err)
		}
		if err := tmp.Chmod(0o644); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("chmod %s: %w", rel, err)
		}
		if err := tmp.Close(); err != nil {
			return fmt.Errorf("close %s: %w", rel, err)
		}
		if err := os.Rename(tmpName, dest); err != nil {
			return fmt.Errorf("rename %s: %w", rel, err)
		}
		cleanup = false
		return nil
	}
	for _, rel := range relPaths {
		action := actions[rel]
		if action != ActionCreated && action != ActionReplaced {
			continue
		}
		if err := writeOne(rel, files[rel]); err != nil {
			return err
		}
	}
	if action := actions[manifestPath]; action == ActionCreated || action == ActionReplaced {
		if err := writeOne(manifestPath, manifestBytes); err != nil {
			return err
		}
	}
	return nil
}

func isWithin(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func pathEscapes(rootReal, rootAbs, rel string) (bool, error) {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	cur := rootAbs
	for i := range len(parts) - 1 {
		cur = filepath.Join(cur, parts[i])
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil || !isWithin(rootReal, resolved) {
				return true, nil
			}
		}
	}
	return false, nil
}
