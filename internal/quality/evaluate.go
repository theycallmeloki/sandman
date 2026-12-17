package quality

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/internal/project"
)

// Evaluate runs every quality expectation in ev.Quality against the supplied
// evidence and returns a deterministic structured report. Checks are ordered
// shorthand expectations first (minFiles, minDatums, maxFailureRatio,
// requiredPaths) in declaration order, then declared checks in declaration
// order.
func Evaluate(ctx context.Context, ev Evaluation) Report {
	if ctx == nil {
		ctx = context.Background()
	}
	report := Report{
		SchemaVersion: SchemaVersion,
		JobID:         ev.JobID,
		Pipeline:      ev.Pipeline,
		OutputCommit:  ev.OutputCommit,
		Quarantined:   false,
		Checks:        []CheckResult{},
	}
	q := ev.Quality
	if q == nil {
		report.Passed = true
		return report
	}

	files, filesErr := outputFiles(ev)
	if filesErr == nil {
		files = cloneFiles(files)
	}
	previous, previousAvailable := previousFiles(ev.Previous)

	// Shorthand expectations synthesize canonical built-in checks.
	if q.MinFiles != nil && *q.MinFiles > 0 {
		report.Checks = append(report.Checks, runBuiltin(ev, files, filesErr, CheckSpec{
			Name: project.QualityBuiltinMinFiles, Builtin: project.QualityBuiltinMinFiles,
			MinFiles: q.MinFiles,
		}, previous, previousAvailable))
	}
	if q.MinDatums != nil && *q.MinDatums > 0 {
		report.Checks = append(report.Checks, runBuiltin(ev, files, filesErr, CheckSpec{
			Name: project.QualityBuiltinMinDatums, Builtin: project.QualityBuiltinMinDatums,
			MinDatums: q.MinDatums,
		}, previous, previousAvailable))
	}
	if q.MaxFailureRatio != nil {
		report.Checks = append(report.Checks, runBuiltin(ev, files, filesErr, CheckSpec{
			Name: project.QualityBuiltinMaxFailureRatio, Builtin: project.QualityBuiltinMaxFailureRatio,
			MaxFailureRatio: q.MaxFailureRatio,
		}, previous, previousAvailable))
	}
	if len(q.RequiredPaths) > 0 {
		report.Checks = append(report.Checks, runBuiltin(ev, files, filesErr, CheckSpec{
			Name: project.QualityBuiltinRequiredPaths, Builtin: project.QualityBuiltinRequiredPaths,
			Paths: q.RequiredPaths,
		}, previous, previousAvailable))
	}

	for i := range q.Checks {
		ch := &q.Checks[i]
		spec := CheckSpec{
			Name:              ch.Name,
			Builtin:           ch.Builtin,
			Command:           ch.Command,
			Timeout:           ch.Timeout,
			ExpectedExitCode:  ch.ExpectedExitCode,
			Artifact:          ch.Artifact,
			MinFiles:          ch.MinFiles,
			MinDatums:         ch.MinDatums,
			MaxFailureRatio:   ch.MaxFailureRatio,
			Paths:             ch.Paths,
			Extensions:        ch.Extensions,
			Pattern:           ch.Pattern,
			SchemaPath:        ch.SchemaPath,
			MaxReductionRatio: ch.MaxReductionRatio,
			MinRetainedRatio:  ch.MinRetainedRatio,
		}
		if ch.Builtin != "" {
			report.Checks = append(report.Checks, runBuiltin(ev, files, filesErr, spec, previous, previousAvailable))
			continue
		}
		report.Checks = append(report.Checks, runCommand(ctx, ev, spec))
	}

	report.Passed = true
	for _, c := range report.Checks {
		if !c.Passed {
			report.Passed = false
			break
		}
	}
	return report
}

// CheckSpec is the flattened check declaration consumed by the built-in and
// command evaluators.
type CheckSpec struct {
	Name              string
	Builtin           string
	Command           []string
	Timeout           string
	ExpectedExitCode  *int
	Artifact          string
	MinFiles          *int
	MinDatums         *int
	MaxFailureRatio   *float64
	Paths             []string
	Extensions        []string
	Pattern           string
	SchemaPath        string
	MaxReductionRatio *float64
	MinRetainedRatio  *float64
}

func outputFiles(ev Evaluation) ([]File, error) {
	if ev.Files != nil {
		out := cloneFiles(ev.Files)
		sortFiles(out)
		return out, nil
	}
	if strings.TrimSpace(ev.OutDir) == "" {
		return []File{}, nil
	}
	return Snapshot(ev.OutDir)
}

// Snapshot walks dir and returns its regular files sorted by relative path.
// Symlinks and other non-regular entries are ignored so a staged output
// cannot point evaluation outside the output root.
func Snapshot(dir string) ([]File, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	out := []File{}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, File{Path: filepath.ToSlash(rel), Size: fi.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sortFiles(out)
	return out, nil
}

func previousFiles(prev *Output) ([]File, bool) {
	if prev == nil {
		return nil, false
	}
	if prev.Files != nil {
		out := cloneFiles(prev.Files)
		sortFiles(out)
		return out, true
	}
	if strings.TrimSpace(prev.Dir) != "" {
		files, err := Snapshot(prev.Dir)
		if err != nil {
			// A previous directory that cannot be read is treated as
			// unavailable evidence, never as a silent empty output.
			return nil, false
		}
		return files, true
	}
	return []File{}, true
}

func cloneFiles(in []File) []File {
	if in == nil {
		return nil
	}
	out := make([]File, len(in))
	copy(out, in)
	return out
}

func sortFiles(files []File) {
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
}

// matchGlob reports whether relative path p matches pattern using Go
// path.Match syntax per path component (the quality schema's glob rule).
func matchGlob(pattern, p string) (bool, error) {
	if pattern == p {
		return true, nil
	}
	patParts := strings.Split(pattern, "/")
	pathParts := strings.Split(p, "/")
	if len(patParts) != len(pathParts) {
		return false, nil
	}
	for i := range patParts {
		ok, err := pathpkg.Match(patParts[i], pathParts[i])
		if err != nil {
			return false, err
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}

func extensionOf(p string) string {
	return pathpkg.Ext(p)
}

func totalBytes(files []File) int64 {
	var total int64
	for _, f := range files {
		if f.Size > 0 {
			total += f.Size
		}
	}
	return total
}

func pathInDir(dir, rel string) (string, error) {
	if err := checkRelativeLiteral(rel); err != nil {
		return "", err
	}
	full := filepath.Join(dir, filepath.FromSlash(rel))
	cleanDir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	cleanFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if cleanFull != cleanDir && !strings.HasPrefix(cleanFull, cleanDir+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes %s", rel, dir)
	}
	return cleanFull, nil
}

func checkRelativeLiteral(p string) error {
	if p == "" {
		return fmt.Errorf("empty path")
	}
	if strings.ContainsAny(p, "\x00\r\n") {
		return fmt.Errorf("path contains control characters")
	}
	if strings.Contains(p, "\\") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("path must be relative with forward slashes")
	}
	if strings.ContainsAny(p, "*?[]") {
		return fmt.Errorf("path must be literal")
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("path contains invalid component")
		}
	}
	if i := strings.Index(p, ":"); i > 0 {
		scheme := p[:i]
		if validScheme(scheme) {
			return fmt.Errorf("path must not use a URL scheme")
		}
	}
	return nil
}

func validScheme(s string) bool {
	if s == "" || !isASCIILetter(s[0]) {
		return false
	}
	for _, r := range s[1:] {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '+' || r == '.' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func isASCIILetter(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func durationFrom(start time.Time) (string, float64) {
	return formatDuration(time.Since(start))
}
