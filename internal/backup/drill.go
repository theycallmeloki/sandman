package backup

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/consistency"
)

// DrillSchemaVersion is the schema version of the restore-drill result
// document.
const DrillSchemaVersion = 1

// DrillOptions configures an isolated restore drill.
type DrillOptions struct {
	// ArchivePath is the backup tar.gz to verify and extract.
	ArchivePath string
	// TargetDir is the isolated destination. Empty creates a temporary
	// directory. A supplied directory must not exist or must be empty; the
	// drill never writes into a non-empty directory.
	TargetDir string
	// Keep leaves the default temporary extraction directory in place.
	// Explicit TargetDir values are never removed by the drill.
	Keep bool
	// SkipRecordCheck disables JSON validation of critical restored records.
	SkipRecordCheck bool
	// Deep runs the semantic consistency graph verifier on the extracted
	// isolated archive root after extraction and record validation.
	Deep bool
	// Now is an optional clock for deterministic tests.
	Now func() time.Time
}

// DrillResult is the structured restore-drill outcome.
type DrillResult struct {
	SchemaVersion      int                     `json:"schemaVersion"`
	Status             string                  `json:"status"`
	Archive            string                  `json:"archive"`
	Target             string                  `json:"target,omitempty"`
	Kept               bool                    `json:"kept"`
	ManifestFormat     string                  `json:"manifestFormat"`
	ManifestVersion    int                     `json:"manifestVersion"`
	CreatedAt          string                  `json:"createdAt,omitempty"`
	FileCount          int                     `json:"fileCount"`
	TotalBytes         int64                   `json:"totalBytes"`
	RestoredFiles      int                     `json:"restoredFiles"`
	RecordsChecked     int                     `json:"recordsChecked"`
	InvalidRecords     []string                `json:"invalidRecords,omitempty"`
	StateInventoryOK   bool                    `json:"stateInventoryOk"`
	SemanticChecked    bool                    `json:"semanticChecked"`
	SemanticAllowances int                     `json:"semanticAllowances,omitempty"`
	SemanticIssues     []SemanticIssue         `json:"semanticIssues,omitempty"`
	RecordCheckSkipped bool                    `json:"recordCheckSkipped,omitempty"`
	DeepRequested      bool                    `json:"deepRequested,omitempty"`
	DeepCheck          *client.DeepCheckReport `json:"deepCheck,omitempty"`
	DurationMs         int64                   `json:"durationMs"`
	ErrorCode          string                  `json:"errorCode,omitempty"`
	Error              string                  `json:"error,omitempty"`
}

// RunDrill verifies an archive, extracts it into an isolated directory, and
// validates critical restored records without touching any live state
// directory. Explicit target directories are preserved; default temporary
// directories are removed unless Keep is set.
func RunDrill(opts DrillOptions) (*DrillResult, error) {
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	started := now()
	res := &DrillResult{
		SchemaVersion: DrillSchemaVersion,
		Archive:       filepath.Base(opts.ArchivePath),
		Status:        "failed",
	}
	fail := func(code string, err error) (*DrillResult, error) {
		res.ErrorCode = code
		res.Error = err.Error()
		res.DurationMs = now().Sub(started).Milliseconds()
		return res, err
	}
	if strings.TrimSpace(opts.ArchivePath) == "" {
		return fail("invalid_request", errors.New("archive path is required"))
	}
	f, err := os.Open(opts.ArchivePath)
	if err != nil {
		return fail("archive_unreadable", fmt.Errorf("open archive: %w", err))
	}
	verified, verifyErr := Verify(f)
	_ = f.Close()
	if verifyErr != nil {
		var semErr *SemanticError
		if errors.As(verifyErr, &semErr) {
			res.SemanticIssues = append([]SemanticIssue(nil), semErr.Issues...)
		}
		return fail("verification_failed", verifyErr)
	}
	res.ManifestFormat = verified.Manifest.Format
	res.ManifestVersion = verified.Manifest.Version
	res.CreatedAt = verified.Manifest.CreatedAt
	res.FileCount = verified.FileCount
	res.TotalBytes = verified.TotalBytes
	res.StateInventoryOK = true
	if verified.Semantic != nil {
		res.SemanticChecked = verified.Semantic.Checked
		res.SemanticAllowances = len(verified.Semantic.Allowances)
	}
	targetExisted := false
	if opts.TargetDir != "" {
		info, err := os.Stat(opts.TargetDir)
		switch {
		case err == nil && !info.IsDir():
			return fail("invalid_target", fmt.Errorf("target %q is not a directory", opts.TargetDir))
		case err == nil:
			entries, rerr := os.ReadDir(opts.TargetDir)
			if rerr != nil {
				return fail("invalid_target", fmt.Errorf("read target %q: %w", opts.TargetDir, rerr))
			}
			if len(entries) > 0 {
				return fail("invalid_target", fmt.Errorf("target %q must be empty; refusing to overwrite existing files", opts.TargetDir))
			}
			targetExisted = true
		case !os.IsNotExist(err):
			return fail("invalid_target", fmt.Errorf("inspect target %q: %w", opts.TargetDir, err))
		default:
			if err := os.MkdirAll(opts.TargetDir, 0o700); err != nil {
				return fail("invalid_target", fmt.Errorf("create target %q: %w", opts.TargetDir, err))
			}
		}
	}

	target := opts.TargetDir
	explicitTarget := target != ""
	if target == "" {
		dir, err := os.MkdirTemp("", "sandman-restore-drill-*")
		if err != nil {
			return fail("target_failed", fmt.Errorf("create temporary drill directory: %w", err))
		}
		target = dir
		res.Kept = opts.Keep
	} else {
		res.Kept = true
	}
	res.Target = target
	cleanup := func() {
		if explicitTarget {
			// The target was verified empty before extraction began; on
			// failure remove only what this drill wrote, preserving the
			// caller-owned directory itself.
			if entries, err := os.ReadDir(target); err == nil {
				for _, e := range entries {
					_ = os.RemoveAll(filepath.Join(target, e.Name()))
				}
			}
			if !targetExisted {
				_ = os.Remove(target)
			}
			res.Kept = targetExisted
			return
		}
		if !opts.Keep {
			_ = os.RemoveAll(target)
			res.Kept = false
		}
	}
	extracted, err := extractVerifiedArchive(opts.ArchivePath, target)
	if err != nil {
		cleanup()
		return fail("extract_failed", err)
	}
	res.RestoredFiles = extracted
	if extracted != res.FileCount {
		cleanup()
		return fail("extract_failed", fmt.Errorf("restored %d files, manifest declared %d", extracted, res.FileCount))
	}
	if !opts.SkipRecordCheck {
		checked, invalid, err := validateCriticalRecords(target)
		res.RecordsChecked = checked
		res.InvalidRecords = invalid
		if err != nil {
			cleanup()
			return fail("record_check_failed", err)
		}
	} else {
		res.RecordCheckSkipped = true
	}
	if opts.Deep {
		res.DeepRequested = true
		rep, derr := consistency.Run(consistency.Options{StateDir: target, Now: now})
		if derr != nil {
			cleanup()
			return fail("consistency_failed", fmt.Errorf("deep consistency check failed: %w", derr))
		}
		res.DeepCheck = &rep
		if rep.Status != "passed" || !rep.Complete {
			cleanup()
			msg := fmt.Sprintf("deep consistency check failed: %d violation(s)", rep.Summary.Violations)
			res.ErrorCode = "consistency_failed"
			res.Error = msg
			res.DurationMs = now().Sub(started).Milliseconds()
			return res, errors.New(msg)
		}
	}
	if !explicitTarget && !opts.Keep {
		_ = os.RemoveAll(target)
		res.Kept = false
	}
	res.Status = "success"
	res.DurationMs = now().Sub(started).Milliseconds()
	return res, nil
}

func safeArchivePath(name string) (string, error) {
	cleaned := path.Clean(name)
	if cleaned == "." || cleaned == "" {
		return "", fmt.Errorf("invalid empty archive path")
	}
	if strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "\\") {
		return "", fmt.Errorf("unsafe archive path %q", name)
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("unsafe archive path %q", name)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("unsafe archive path %q", name)
		}
	}
	return cleaned, nil
}

func extractVerifiedArchive(archivePath, target string) (int, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return 0, fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, fmt.Errorf("read gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	root, err := filepath.Abs(target)
	if err != nil {
		return 0, fmt.Errorf("resolve target: %w", err)
	}
	extracted := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return extracted, fmt.Errorf("read tar: %w", err)
		}
		if hdr.Name == ManifestName {
			continue
		}
		clean, err := safeArchivePath(hdr.Name)
		if err != nil {
			return extracted, err
		}
		dst := filepath.Join(root, filepath.FromSlash(clean))
		rel, err := filepath.Rel(root, dst)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return extracted, fmt.Errorf("unsafe archive path %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return extracted, fmt.Errorf("create directory %q: %w", clean, err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return extracted, fmt.Errorf("create parent for %q: %w", clean, err)
			}
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				return extracted, fmt.Errorf("create %q: %w", clean, err)
			}
			_, copyErr := io.Copy(out, tr)
			closeErr := out.Close()
			if copyErr != nil {
				return extracted, fmt.Errorf("write %q: %w", clean, copyErr)
			}
			if closeErr != nil {
				return extracted, fmt.Errorf("close %q: %w", clean, closeErr)
			}
			extracted++
		default:
			return extracted, fmt.Errorf("unsupported archive entry type for %q", hdr.Name)
		}
	}
	return extracted, nil
}

func criticalRecordPath(rel string) bool {
	base := path.Base(rel)
	switch base {
	case "job.json", "config.json", "state.json", "versions.json":
		return true
	}
	if strings.HasPrefix(rel, "dispositions/") && strings.HasSuffix(rel, ".json") {
		return true
	}
	return strings.HasPrefix(rel, "metadata/") && strings.HasSuffix(rel, ".json")
}

func validateCriticalRecords(root string) (int, []string, error) {
	checked := 0
	var invalid []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if !strings.HasSuffix(slashRel, ".json") || !criticalRecordPath(slashRel) {
			return nil
		}
		checked++
		raw, err := os.ReadFile(p)
		if err != nil {
			invalid = append(invalid, slashRel)
			return nil
		}
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			invalid = append(invalid, slashRel)
		}
		return nil
	})
	if err != nil {
		return checked, invalid, fmt.Errorf("walk restored records: %w", err)
	}
	sort.Strings(invalid)
	if len(invalid) > 0 {
		return checked, invalid, fmt.Errorf("restored record validation failed for %d file(s): %s", len(invalid), strings.Join(invalid, ", "))
	}
	return checked, nil, nil
}
