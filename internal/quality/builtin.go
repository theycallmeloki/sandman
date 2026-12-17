package quality

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"sandman/internal/project"
)

func runBuiltin(ev Evaluation, files []File, filesErr error, spec CheckSpec, previous []File, previousAvailable bool) CheckResult {
	start := time.Now()
	res := CheckResult{
		Name:    spec.Name,
		Type:    TypeBuiltin,
		Builtin: spec.Builtin,
		Status:  StatusPassed,
		Passed:  true,
	}
	fail := func(reason string) {
		res.Passed = false
		res.Status = StatusFailed
		res.Reason = reason
	}
	finish := func() CheckResult {
		res.Duration, res.DurationMs = durationFrom(start)
		return res
	}

	needFiles := spec.Builtin != project.QualityBuiltinMinDatums && spec.Builtin != project.QualityBuiltinMaxFailureRatio
	if needFiles && filesErr != nil {
		res.Observed = map[string]any{"files": 0}
		res.Details = map[string]any{"error": filesErr.Error()}
		fail("read output: " + filesErr.Error())
		return finish()
	}

	switch spec.Builtin {
	case project.QualityBuiltinNonEmpty:
		res.Observed = map[string]any{"files": len(files)}
		res.Limit = map[string]any{"minFiles": 1}
		if len(files) == 0 {
			fail("output contains no files")
		}

	case project.QualityBuiltinMinFiles:
		minFiles := 1
		if spec.MinFiles != nil {
			minFiles = *spec.MinFiles
		}
		res.Observed = map[string]any{"files": len(files)}
		res.Limit = map[string]any{"minFiles": minFiles}
		if len(files) < minFiles {
			fail(fmt.Sprintf("output has %d file(s); at least %d required", len(files), minFiles))
		}

	case project.QualityBuiltinMinDatums:
		total, _ := datumCounts(ev.Datums)
		minDatums := 1
		if spec.MinDatums != nil {
			minDatums = *spec.MinDatums
		}
		res.Observed = map[string]any{"datums": total}
		res.Limit = map[string]any{"minDatums": minDatums}
		if total < minDatums {
			fail(fmt.Sprintf("job has %d datum(s); at least %d required", total, minDatums))
		}

	case project.QualityBuiltinMaxFailureRatio:
		total, failed, ratio := datumCountsWithRatio(ev.Datums)
		limit := 0.0
		if spec.MaxFailureRatio != nil {
			limit = *spec.MaxFailureRatio
		}
		res.Observed = map[string]any{
			"datums":       total,
			"failedDatums": failed,
			"failureRatio": ratio,
		}
		res.Limit = map[string]any{"maxFailureRatio": limit}
		if ratio > limit+1e-12 {
			fail(fmt.Sprintf("failed datum ratio %.4f exceeds maximum %.4f (%d of %d datums failed)", ratio, limit, failed, total))
		}

	case project.QualityBuiltinRequiredPaths:
		missing := make([]string, 0)
		badPatterns := make([]string, 0)
		for _, pattern := range spec.Paths {
			if _, err := matchGlob(pattern, ""); err != nil {
				badPatterns = append(badPatterns, pattern)
				continue
			}
			found := false
			for _, f := range files {
				ok, err := matchGlob(pattern, f.Path)
				if err != nil {
					badPatterns = append(badPatterns, pattern)
					found = true
					break
				}
				if ok {
					found = true
					break
				}
			}
			if !found {
				missing = append(missing, pattern)
			}
		}
		res.Observed = map[string]any{"files": len(files), "matched": len(spec.Paths) - len(missing) - len(badPatterns)}
		res.Limit = map[string]any{"requiredPaths": append([]string(nil), spec.Paths...)}
		if len(badPatterns) > 0 {
			res.Details = map[string]any{"invalidPatterns": badPatterns}
			fail(fmt.Sprintf("invalid required path pattern(s): %s", strings.Join(badPatterns, ", ")))
		} else if len(missing) > 0 {
			res.Details = map[string]any{"missingPaths": missing}
			fail(fmt.Sprintf("%d required output path(s) missing: %s", len(missing), strings.Join(missing, ", ")))
		}

	case project.QualityBuiltinExpectedExtensions:
		declared := append([]string(nil), spec.Extensions...)
		seenExt := map[string]int{}
		present := make([]string, 0, len(declared))
		for _, ext := range declared {
			key := strings.ToLower(ext)
			if _, dup := seenExt[key]; dup {
				continue
			}
			seenExt[key] = len(present)
			present = append(present, ext)
		}
		matched := make([]string, 0, len(present))
		missing := make([]string, 0)
		for _, ext := range present {
			key := strings.ToLower(ext)
			found := false
			for _, f := range files {
				if strings.ToLower(extensionOf(f.Path)) == key {
					found = true
					break
				}
			}
			if found {
				matched = append(matched, ext)
			} else {
				missing = append(missing, ext)
			}
		}
		res.Observed = map[string]any{
			"files":             len(files),
			"presentExtensions": matched,
		}
		res.Limit = map[string]any{"extensions": declared}
		if len(missing) > 0 {
			res.Details = map[string]any{"missingExtensions": missing}
			fail(fmt.Sprintf("output is missing expected extension(s): %s", strings.Join(missing, ", ")))
		}

	case project.QualityBuiltinSchema:
		runSchemaCheck(ev, files, spec, &res, fail)

	case project.QualityBuiltinMaxSizeReduction:
		limit := project.QualityDefaultMaxReductionRatio
		if spec.MaxReductionRatio != nil {
			limit = *spec.MaxReductionRatio
		}
		current := totalBytes(files)
		res.Limit = map[string]any{"maxReductionRatio": limit}
		if !previousAvailable {
			res.Observed = map[string]any{"currentBytes": current}
			res.Details = map[string]any{"previousAvailable": false}
			res.Reason = "no previous successful output to compare"
			break
		}
		prev := totalBytes(previous)
		reduction := 0.0
		if prev > 0 {
			reduction = float64(prev-current) / float64(prev)
		}
		res.Observed = map[string]any{
			"currentBytes":   current,
			"previousBytes":  prev,
			"reductionRatio": reduction,
		}
		res.Details = map[string]any{"previousAvailable": true}
		if reduction > limit+1e-12 {
			fail(fmt.Sprintf("output size shrank %.1f%% (limit %.1f%%)", reduction*100, limit*100))
		}

	case project.QualityBuiltinPreviousOutput:
		minRetained := project.QualityDefaultMinRetainedRatio
		if spec.MinRetainedRatio != nil {
			minRetained = *spec.MinRetainedRatio
		}
		current := totalBytes(files)
		res.Limit = map[string]any{"minRetainedRatio": minRetained}
		if !previousAvailable {
			res.Observed = map[string]any{"currentBytes": current}
			res.Details = map[string]any{"previousAvailable": false}
			res.Reason = "no previous successful output to compare"
			break
		}
		prev := totalBytes(previous)
		retained := 1.0
		if prev > 0 {
			retained = float64(current) / float64(prev)
		}
		res.Observed = map[string]any{
			"currentBytes":  current,
			"previousBytes": prev,
			"retainedRatio": retained,
		}
		res.Details = map[string]any{"previousAvailable": true}
		if retained+1e-12 < minRetained {
			fail(fmt.Sprintf("output retained %.1f%% of previous size; at least %.1f%% required", retained*100, minRetained*100))
		}

	default:
		res.Observed = map[string]any{}
		fail(fmt.Sprintf("unknown builtin check %q", spec.Builtin))
	}
	return finish()
}

func datumCounts(datums []Datum) (total, failed int) {
	total = len(datums)
	for _, d := range datums {
		if strings.EqualFold(strings.TrimSpace(d.Outcome), "failed") {
			failed++
		}
	}
	return total, failed
}

func datumCountsWithRatio(datums []Datum) (total, failed int, ratio float64) {
	total, failed = datumCounts(datums)
	if total > 0 {
		ratio = float64(failed) / float64(total)
	}
	return total, failed, ratio
}

func runSchemaCheck(ev Evaluation, files []File, spec CheckSpec, res *CheckResult, fail func(string)) {
	pattern := spec.Pattern
	if pattern == "" {
		pattern = project.QualityDefaultSchemaPattern
	}
	res.Limit = map[string]any{"schemaPath": spec.SchemaPath, "pattern": pattern}

	matched := make([]string, 0)
	for _, f := range files {
		ok, err := matchGlob(pattern, f.Path)
		if err != nil {
			res.Observed = map[string]any{"matchedFiles": 0}
			fail(fmt.Sprintf("invalid schema pattern %q: %v", pattern, err))
			return
		}
		if ok {
			matched = append(matched, f.Path)
		}
	}
	res.Observed = map[string]any{"matchedFiles": len(matched)}
	if len(matched) == 0 {
		res.Details = map[string]any{"files": matched}
		fail(fmt.Sprintf("no output files match schema pattern %q", pattern))
		return
	}
	if err := checkRelativeLiteral(spec.SchemaPath); err != nil {
		fail("invalid schemaPath: " + err.Error())
		return
	}
	var schemaBytes []byte
	var err error
	if ev.ReadSchema != nil {
		schemaBytes, err = ev.ReadSchema(spec.SchemaPath)
	} else {
		base := ev.SchemaDir
		if base == "" {
			base = ev.OutDir
		}
		if base == "" {
			fail("schema check requires an output or schema directory")
			return
		}
		var full string
		full, err = pathInDir(base, spec.SchemaPath)
		if err == nil {
			schemaBytes, err = os.ReadFile(full)
		}
	}
	if err != nil {
		res.Details = map[string]any{"files": matched, "error": err.Error()}
		fail(fmt.Sprintf("read schema %q: %v", spec.SchemaPath, err))
		return
	}
	schema, err := decodeJSON(schemaBytes)
	if err != nil {
		res.Details = map[string]any{"files": matched, "error": err.Error()}
		fail(fmt.Sprintf("invalid schema %q: %v", spec.SchemaPath, err))
		return
	}

	fileErrors := []map[string]any{}
	for _, rel := range matched {
		if ev.OutDir == "" {
			fileErrors = append(fileErrors, map[string]any{"file": rel, "error": "output directory unavailable"})
			continue
		}
		full, err := pathInDir(ev.OutDir, rel)
		if err != nil {
			fileErrors = append(fileErrors, map[string]any{"file": rel, "error": err.Error()})
			continue
		}
		b, err := os.ReadFile(full)
		if err != nil {
			fileErrors = append(fileErrors, map[string]any{"file": rel, "error": err.Error()})
			continue
		}
		value, err := decodeJSON(b)
		if err != nil {
			fileErrors = append(fileErrors, map[string]any{"file": rel, "error": "invalid JSON: " + err.Error()})
			continue
		}
		errs := validateJSONSchema(schema, value, "$")
		if len(errs) > 0 {
			msgs := make([]string, 0, len(errs))
			for _, e := range errs {
				msgs = append(msgs, e.message)
			}
			sort.Strings(msgs)
			fileErrors = append(fileErrors, map[string]any{"file": rel, "errors": msgs})
		}
	}
	if len(fileErrors) > 0 {
		res.Details = map[string]any{"files": matched, "errors": fileErrors}
		fail(fmt.Sprintf("schema validation failed for %d of %d matched file(s)", len(fileErrors), len(matched)))
		return
	}
	res.Details = map[string]any{"files": matched}
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	// Reject trailing content after the first JSON value.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("trailing data after JSON value")
		}
		return nil, err
	}
	return v, nil
}
