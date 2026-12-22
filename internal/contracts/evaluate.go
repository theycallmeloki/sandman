package contracts

// Deterministic, bounded dataset contract evaluator (ADR 0011). Evaluation
// reads immutable file content supplied by the caller, validates format and
// schema conformance, contract compatibility, expectations, and optional
// revision/contract drift, and returns a schema-version-1 drift report. It
// never modifies files, refs, or control-plane state.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

func Evaluate(in Input) client.ContractReport {
	if in.Contract == nil {
		now := time.Now().UTC()
		if !in.EvaluationTime.IsZero() {
			now = in.EvaluationTime.UTC()
		}
		return client.ContractReport{
			SchemaVersion: 1,
			Contract:      in.ContractRef,
			Revision:      in.Revision,
			PathGlob:      in.PathGlob,
			Baseline:      nil,
			EvaluatedAt:   now.Format(time.RFC3339Nano),
			Outcome:       "unavailable",
			Checks:        []client.ContractCheckResult{},
			Findings:      []client.ContractFinding{},
			Metrics:       []client.ContractMetric{},
			Gaps:          []client.ContractGap{{Code: "evaluator_unavailable", Subject: "contract", Message: "contract document is unavailable"}},
			Complete:      false,
			Truncated:     false,
		}
	}
	doc := in.Contract
	now := time.Now().UTC()
	if !in.EvaluationTime.IsZero() {
		now = in.EvaluationTime.UTC()
	}
	maxFiles := in.MaxFiles
	if maxFiles <= 0 {
		maxFiles = defaultMaxFiles
	}
	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	maxRecords := in.MaxRecords
	if maxRecords <= 0 {
		maxRecords = defaultMaxRecords
	}
	ev := &evaluator{
		in: in, now: now, findSeen: map[string]bool{}, gapSeen: map[string]bool{},
		findings: []client.ContractFinding{}, gaps: []client.ContractGap{},
		metrics: []client.ContractMetric{},
	}

	// Deterministic file selection by pathGlob and sorted path order.
	selected := make([]FileSource, 0, len(in.Files))
	totalSelectedBytes := int64(0)
	for _, f := range in.Files {
		if MatchPathGlob(in.PathGlob, f.Path) {
			selected = append(selected, f)
			if f.Size > 0 {
				totalSelectedBytes += f.Size
			}
		}
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Path < selected[j].Path })
	if len(selected) == 0 {
		ev.addGap("no_matching_files", in.PathGlob, fmt.Sprintf("no dataset files match pathGlob %q", in.PathGlob))
	}

	// ---- format check and file parsing ----
	formatFindingsStart := len(ev.findings)
	formatUnavailable := false
	schemaUnavailable := false
	var records []rawRecord
	var fileFieldOrder []string
	fileProfiles := make([]parsedFile, 0, len(selected))
	bytesRead := int64(0)
	bytesBudgetExceeded := false
	if len(selected) > maxFiles {
		ev.truncated = true
		ev.addGap("evaluation_truncated", "files", fmt.Sprintf("selected %d files; evaluator limit is %d", len(selected), maxFiles))
		selected = selected[:maxFiles]
	}
	allowedExts := formatExtensions(doc.Format)
	for _, f := range selected {
		if bytesRead >= int64(maxBytes) {
			ev.truncated = true
			ev.addGap("evaluation_truncated", f.Path, fmt.Sprintf("byte budget of %d exceeded", maxBytes))
			bytesBudgetExceeded = true
			break
		}
		if ext := strings.ToLower(path.Ext(f.Path)); len(allowedExts) > 0 && !containsString(allowedExts, ext) {
			ev.addFinding("format_missing_extensions", "format", "breaking", f.Path, "", f.Path,
				fmt.Sprintf("file extension %q is not allowed for format %q", ext, doc.Format.Type),
				strings.Join(allowedExts, ","), ext, nil)
		}
		readLimit := int64(maxBytes) - bytesRead
		if f.Size > 0 && f.Size < readLimit {
			readLimit = f.Size
		}
		if readLimit <= 0 {
			readLimit = 1
		}
		data, err := readSource(f, readLimit)
		if err != nil {
			ev.addGap("format_unreadable", f.Path, "file content is unreadable")
			ev.addFinding("format_unreadable", "format", "breaking", f.Path, "", f.Path, "file content is unreadable", nil, nil, nil)
			formatUnavailable = true
			continue
		}
		if f.Size > readLimit {
			ev.truncated = true
			ev.addGap("evaluation_truncated", f.Path, fmt.Sprintf("file exceeds evaluation byte budget (%d)", maxBytes))
		}
		bytesRead += int64(len(data))
		// Compression validation is by magic/decoder behavior.
		compressed, cerr := applyCompression(doc.Format.Compression, data)
		if cerr != nil {
			if cerr.unsupported {
				ev.addGap("format_unreadable", f.Path, cerr.msg)
				ev.addFinding("format_unreadable", "format", "breaking", f.Path, "", f.Path, cerr.msg, nil, nil, nil)
				formatUnavailable = true
			} else {
				if cerr.mismatch {
					ev.addFinding("format_dialect_mismatch", "format", "breaking", f.Path, "", f.Path, cerr.msg,
						doc.Format.Compression, "content magic mismatch", nil)
				} else {
					ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, cerr.msg, nil, nil, nil)
				}
			}
			continue
		}
		textData, terr := decodeText(compressed, doc.Format.Encoding)
		if terr != nil {
			ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, terr.Error(), nil, nil, nil)
			continue
		}
		pf := parsedFile{Path: f.Path, Size: f.Size}
		switch doc.Format.Type {
		case "csv", "tsv":
			recs, order, perr := parseDelimited(doc.Format, doc.Schema, f.Path, textData, maxRecords-len(records))
			if perr != nil {
				ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, perr.Error(), nil, nil, nil)
				continue
			}
			if len(recs) > maxRecords-len(records) {
				ev.truncated = true
				ev.addGap("evaluation_truncated", f.Path, fmt.Sprintf("record budget of %d exceeded", maxRecords))
				recs = recs[:maxRecords-len(records)]
			}
			pf.Records = recs
			pf.FieldOrder = order
		case "json", "jsonl":
			recs, order, perr := parseJSONRecords(doc.Format.Type, f.Path, textData, maxRecords-len(records))
			if perr != nil {
				ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, perr.Error(), nil, nil, nil)
				continue
			}
			if len(recs) > maxRecords-len(records) {
				ev.truncated = true
				ev.addGap("evaluation_truncated", f.Path, fmt.Sprintf("record budget of %d exceeded", maxRecords))
				recs = recs[:maxRecords-len(records)]
			}
			pf.Records = recs
			pf.FieldOrder = order
		case "parquet":
			if len(data) < 8 || string(data[:4]) != "PAR1" || string(data[len(data)-4:]) != "PAR1" {
				ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, "file is not a valid parquet container (missing PAR1 magic)", nil, nil, nil)
				continue
			}
			ev.addGap("schema_unreadable", f.Path, "parquet schema inspection is unavailable in this evaluator")
			schemaUnavailable = true
		case "arrow":
			if !bytes.HasPrefix(data, []byte("ARROW1")) {
				ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, "file is not a valid arrow IPC container (missing ARROW1 magic)", nil, nil, nil)
				continue
			}
			ev.addGap("schema_unreadable", f.Path, "arrow schema inspection is unavailable in this evaluator")
			schemaUnavailable = true
		case "image":
			ct := sniffImageType(data)
			if ct == "" {
				ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, "unrecognized image content", nil, nil, nil)
				continue
			}
			if len(doc.Format.MimeTypes) > 0 && !containsString(doc.Format.MimeTypes, ct) {
				ev.addFinding("format_dialect_mismatch", "format", "breaking", f.Path, "", f.Path,
					fmt.Sprintf("image MIME type %q is not accepted by the contract", ct),
					doc.Format.MimeTypes, ct, nil)
			}
		case "text", "binary":
			// Content decodes as text for "text"; binary requires no parse.
		default:
			ev.addFinding("format_parse_error", "format", "breaking", f.Path, "", f.Path, fmt.Sprintf("unsupported format %q", doc.Format.Type), nil, nil, nil)
			continue
		}
		fileProfiles = append(fileProfiles, pf)
		records = append(records, pf.Records...)
		for _, fld := range pf.FieldOrder {
			if !containsString(fileFieldOrder, fld) {
				fileFieldOrder = append(fileFieldOrder, fld)
			}
		}
	}
	_ = bytesBudgetExceeded
	formatFindings := 0
	for _, f := range ev.findings[formatFindingsStart:] {
		if f.Kind == "format" {
			formatFindings++
		}
	}
	formatStatus := "passed"
	if formatFindings > 0 {
		formatStatus = "failed"
	}
	if formatUnavailable || ev.hasGap("no_matching_files", "") || ev.hasGap("format_unreadable", "") || ev.hasGap("evaluation_truncated", "") {
		if formatStatus != "failed" {
			formatStatus = "unavailable"
		}
	}
	// Extension/dialect mismatches are format failures even if recorded above.
	if len(selected) == 0 {
		formatStatus = "unavailable"
	}

	// ---- schema check ----
	schemaFindingsStart := len(ev.findings)
	schemaStatus := "passed"
	var currentProfile *client.ContractProfile
	var currentObserved map[string]string
	var currentObservedOrder []string
	if doc.Format.Type == "text" || doc.Format.Type == "image" || doc.Format.Type == "binary" || doc.Format.Type == "parquet" || doc.Format.Type == "arrow" {
		if doc.Schema == nil {
			schemaStatus = "skipped"
		} else if schemaUnavailable {
			schemaStatus = "unavailable"
		} else {
			// Structured validation over text/image/binary is optional; no
			// record parser exists for these container types.
			schemaStatus = "skipped"
		}
	} else if doc.Schema == nil {
		schemaStatus = "skipped"
	} else if len(selected) == 0 {
		schemaStatus = "unavailable"
	} else if formatUnavailable && len(records) == 0 {
		schemaStatus = "unavailable"
	} else if schemaUnavailable {
		schemaStatus = "unavailable"
	} else {
		ev.validateSchemaRecords(doc.Schema, records)
		currentObserved, currentObservedOrder = observedSchema(records, fileFieldOrder)
		currentProfile = buildProfile(records, doc.Schema, fileFieldOrder, &ev.truncated)
		currentProfile.Files = len(fileProfiles)
		currentProfile.Bytes = bytesRead
	}
	if schemaStatus != "unavailable" && schemaStatus != "skipped" {
		for _, f := range ev.findings[schemaFindingsStart:] {
			if f.Kind == "schema" {
				schemaStatus = "failed"
				break
			}
		}
	}

	// ---- compatibility check ----
	compatFindingsStart := len(ev.findings)
	compatStatus := ev.evaluateCompatibility(doc)
	compatFindings := 0
	for _, f := range ev.findings[compatFindingsStart:] {
		if f.Kind == "compatibility" {
			compatFindings++
		}
	}
	if compatStatus == "" {
		switch {
		case ev.hasGap("baseline_unavailable", "contract") && doc.Compatibility.Baseline != "" && doc.Compatibility.Baseline != "previous":
			compatStatus = "unavailable"
		case compatFindings == 0:
			compatStatus = "passed"
		default:
			compatStatus = "failed"
			for _, f := range ev.findings[compatFindingsStart:] {
				if f.Kind == "compatibility" && f.Severity == "warning" {
					compatStatus = "warning"
				}
			}
		}
	}

	// ---- expectations check ----
	expFindingsStart := len(ev.findings)
	expStatus := ev.evaluateExpectations(doc, selected, totalSelectedBytes, records, currentProfile, fileProfiles)
	expFindings := 0
	for _, f := range ev.findings[expFindingsStart:] {
		if f.Kind == "expectation" {
			expFindings++
		}
	}
	if expStatus == "" {
		if expFindings == 0 {
			expStatus = "passed"
		} else {
			expStatus = "warning"
			for _, f := range ev.findings[expFindingsStart:] {
				if f.Kind == "expectation" && f.Severity == "breaking" {
					expStatus = "failed"
				}
			}
		}
	}

	// ---- drift check ----
	driftFindingsStart := len(ev.findings)
	driftStatus := ev.evaluateDrift(doc, records, currentProfile, currentObserved, currentObservedOrder)
	driftFindings := 0
	hasDriftBreaking := false
	for _, f := range ev.findings[driftFindingsStart:] {
		if f.Kind == "drift" {
			driftFindings++
			if f.Severity == "breaking" {
				hasDriftBreaking = true
			}
		}
	}
	if driftStatus == "" {
		switch {
		case ev.hasGap("baseline_unavailable", "") && driftRequired(doc):
			driftStatus = "unavailable"
		case ev.hasGap("baseline_unavailable", ""):
			driftStatus = "warning"
		case hasDriftBreaking:
			driftStatus = "failed"
		case driftFindings > 0:
			driftStatus = "warning"
		default:
			driftStatus = "passed"
		}
	}

	// Required families determine aggregation.
	required := requiredFamilies(doc.Quality)
	checks := []client.ContractCheckResult{
		checkResult("format", formatStatus, required["format"], countKind(ev.findings, "format")),
		checkResult("schema", schemaStatus, required["schema"], countKind(ev.findings, "schema")),
		checkResult("compatibility", compatStatus, required["compatibility"], compatFindings),
		checkResult("expectations", expStatus, required["expectations"], expFindings),
		checkResult("drift", driftStatus, required["drift"], driftFindings),
	}
	// Non-required failures do not fail the overall report; they warn.
	for i := range checks {
		if !checks[i].Required && checks[i].Status == "failed" {
			checks[i].Status = "warning"
		}
	}
	checks[0].Summary = checkSummary(checks[0], len(selected), len(records))
	checks[1].Summary = checkSummary(checks[1], len(selected), len(records))
	checks[2].Summary = checkSummary(checks[2], 0, 0)
	checks[3].Summary = checkSummary(checks[3], len(records), 0)
	checks[4].Summary = checkSummary(checks[4], 0, 0)

	outcome := "pass"
	unavailable := false
	failed := false
	warned := false
	for _, c := range checks {
		switch c.Status {
		case "unavailable":
			if c.Required {
				unavailable = true
			} else {
				warned = true
			}
		case "failed":
			if c.Required {
				failed = true
			} else {
				warned = true
			}
		case "warning":
			warned = true
		}
	}
	if len(ev.findings) > 0 {
		for _, f := range ev.findings {
			if f.Severity == "breaking" && checkForKind(checks, f.Kind).Required {
				failed = true
			} else if f.Severity == "warning" || f.Severity == "breaking" {
				warned = true
			}
		}
	}
	switch {
	case ev.hasGap("evaluation_truncated", "") || unavailable:
		outcome = "unavailable"
	case failed:
		outcome = "fail"
	case warned:
		outcome = "warn"
	default:
		outcome = "pass"
	}

	// Sort findings by severity rank, then kind/code/subject/message.
	rank := map[string]int{"breaking": 0, "warning": 1, "info": 2}
	sort.SliceStable(ev.findings, func(i, j int) bool {
		a, b := ev.findings[i], ev.findings[j]
		if rank[a.Severity] != rank[b.Severity] {
			return rank[a.Severity] < rank[b.Severity]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Subject != b.Subject {
			return a.Subject < b.Subject
		}
		return a.Message < b.Message
	})
	sort.SliceStable(ev.metrics, func(i, j int) bool {
		a, b := ev.metrics[i], ev.metrics[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Field != b.Field {
			return a.Field < b.Field
		}
		return a.Kind < b.Kind
	})
	if ev.findings == nil {
		ev.findings = []client.ContractFinding{}
	}
	if ev.gaps == nil {
		ev.gaps = []client.ContractGap{}
	}
	if ev.metrics == nil {
		ev.metrics = []client.ContractMetric{}
	}

	// Baseline report reference.
	var baseline *client.ContractBaseline
	if in.BaselineRevision != nil {
		rev := in.BaselineRevision.Revision
		baseline = &client.ContractBaseline{Kind: "revision", Revision: &rev}
	} else if in.BaselineContractRef != nil && in.BaselineContract != nil {
		cref := *in.BaselineContractRef
		baseline = &client.ContractBaseline{Kind: "contract", Contract: &cref}
	}

	options := ""
	if !in.EvaluationTime.IsZero() {
		options = "evaluationTime=" + in.EvaluationTime.UTC().Format(time.RFC3339Nano)
	}
	baselineIdentity := "none"
	if in.BaselineRevision != nil {
		baselineIdentity = "revision:" + in.BaselineRevision.Revision.Repo + "@" + in.BaselineRevision.Revision.Commit
	}
	if in.BaselineContractRef != nil {
		baselineIdentity += "|contract:" + in.BaselineContractRef.Name + "@" + strconv.Itoa(in.BaselineContractRef.Version) + ":" + in.BaselineContractRef.Hash
	}
	key := EvaluationKey(KeyInput{
		ContractHash:   in.ContractRef.Hash,
		RevisionCommit: in.Revision.Commit,
		PathGlob:       in.PathGlob,
		Baseline:       baselineIdentity,
		Options:        options,
	})

	return client.ContractReport{
		SchemaVersion: 1,
		Contract:      in.ContractRef,
		Revision:      in.Revision,
		PathGlob:      in.PathGlob,
		Baseline:      baseline,
		EvaluatedAt:   now.Format(time.RFC3339Nano),
		EvaluationKey: key,
		Outcome:       outcome,
		Checks:        checks,
		Findings:      ev.findings,
		Metrics:       ev.metrics,
		Profile:       currentProfile,
		Gaps:          ev.gaps,
		Complete:      len(ev.gaps) == 0 && !ev.truncated,
		Truncated:     ev.truncated,
	}
}

// ---- observed schema and profiling ----

func inferRawType(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case json.Number:
		if strings.ContainsAny(x.String(), ".eE") {
			return "float64"
		}
		return "int64"
	case int, int64, int32, int16, int8:
		return "int64"
	case uint, uint64, uint32, uint16, uint8:
		return "uint64"
	case float64, float32:
		return "float64"
	case time.Time:
		return "timestamp"
	case string:
		s := strings.TrimSpace(x)
		if s == "true" || s == "false" {
			return "boolean"
		}
		if _, err := strconv.ParseInt(s, 10, 64); err == nil {
			return "int64"
		}
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			return "float64"
		}
		if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return "timestamp"
		}
		if _, err := time.Parse("2006-01-02", s); err == nil {
			return "date"
		}
		return "string"
	case map[string]any:
		return "struct"
	case []any:
		return "list"
	}
	return "string"
}

func mergeObservedType(a, b string) string {
	if a == "" || a == "null" {
		return b
	}
	if b == "" || b == "null" {
		return a
	}
	if a == b {
		return a
	}
	if (a == "int64" || a == "uint64") && (b == "float64" || b == "int64" || b == "uint64") {
		return "float64"
	}
	if (b == "int64" || b == "uint64") && a == "float64" {
		return "float64"
	}
	return "mixed"
}

func observedSchema(records []rawRecord, order []string) (map[string]string, []string) {
	types := map[string]string{}
	fieldOrder := append([]string(nil), order...)
	for _, rec := range records {
		for _, k := range rec.Order {
			if _, ok := types[k]; !ok {
				if !containsString(fieldOrder, k) {
					fieldOrder = append(fieldOrder, k)
				}
			}
			types[k] = mergeObservedType(types[k], inferRawType(rec.Raw[k]))
		}
	}
	return types, fieldOrder
}

func buildProfile(records []rawRecord, schema *client.ContractSchema, fileOrder []string, truncated *bool) *client.ContractProfile {
	prof := &client.ContractProfile{
		Files: 0, Records: int64(len(records)), Bytes: 0,
		Fields: []client.ContractFieldProfile{}, Truncated: truncated != nil && *truncated,
	}
	var names []string
	if schema != nil {
		for _, f := range schema.Fields {
			names = append(names, f.Name)
		}
	}
	for _, n := range fileOrder {
		if !containsString(names, n) {
			names = append(names, n)
		}
	}
	sort.SliceStable(names, func(i, j int) bool {
		if schema != nil {
			fi := schemaFieldIndex(schema, names[i])
			fj := schemaFieldIndex(schema, names[j])
			if fi >= 0 && fj >= 0 {
				return fi < fj
			}
			if fi >= 0 {
				return true
			}
			if fj >= 0 {
				return false
			}
		}
		return names[i] < names[j]
	})
	for _, name := range names {
		fp := client.ContractFieldProfile{Name: name}
		seen := map[string]bool{}
		nulls := int64(0)
		var numericCount int64
		var sum float64
		var minVal, maxVal any
		var minNum, maxNum float64
		haveNum := false
		for _, rec := range records {
			raw, present := rec.Raw[name]
			if !present {
				continue
			}
			fp.Present = true
			if cv, cok := rec.Coerced[name]; cok && cv == nil {
				nulls++
				continue
			}
			if raw == nil {
				nulls++
				continue
			}
			val := raw
			if rec.Coerced != nil {
				if cv, ok := rec.Coerced[name]; ok {
					val = cv
				}
			}
			if val == nil {
				nulls++
				continue
			}
			fp.ObservedType = mergeObservedType(fp.ObservedType, inferRawType(raw))
			if !seen[valueKey(val)] {
				if len(seen) >= maxDistinctTrack {
					fp.DistinctTruncated = true
				} else {
					seen[valueKey(val)] = true
					fp.DistinctCount++
				}
			}
			if n, ok := numericValue(val); ok {
				if !haveNum {
					minNum, maxNum = n, n
					minVal, maxVal = val, val
					haveNum = true
				} else {
					if n < minNum {
						minNum = n
						minVal = val
					}
					if n > maxNum {
						maxNum = n
						maxVal = val
					}
				}
				sum += n
				numericCount++
			}
			if n, ok := numericValue(raw); ok && !haveNum {
				_ = n
			}
		}
		fp.NullCount = nulls
		if len(records) > 0 {
			r := float64(nulls) / float64(len(records))
			fp.NullRatio = &r
		}
		if haveNum {
			fp.Minimum = minVal
			fp.Maximum = maxVal
			if numericCount > 0 {
				fp.Mean = sum / float64(numericCount)
			}
		}
		prof.Fields = append(prof.Fields, fp)
	}
	return prof
}

func schemaFieldIndex(schema *client.ContractSchema, name string) int {
	if schema == nil {
		return -1
	}
	for i, f := range schema.Fields {
		if f.Name == name {
			return i
		}
	}
	return -1
}

// ---- compatibility ----

type compatRules struct {
	addOptional        bool
	addRequired        bool
	removeOptional     bool
	removeRequired     bool
	typeWiden          bool
	typeNarrow         bool
	requiredToNullable bool
	nullableToRequired bool
	constraintRelax    bool
	constraintTighten  bool
	reorder            bool
	formatOption       bool
}

func reservedCompatRules(mode string, positional bool) compatRules {
	switch mode {
	case "backward":
		return compatRules{
			addOptional: true, addRequired: false,
			removeOptional: false, removeRequired: false,
			typeWiden: true, typeNarrow: false,
			requiredToNullable: true, nullableToRequired: false,
			constraintRelax: true, constraintTighten: false,
			reorder: !positional, formatOption: false,
		}
	case "forward":
		return compatRules{
			addOptional: false, addRequired: false,
			removeOptional: true, removeRequired: false,
			typeWiden: false, typeNarrow: true,
			requiredToNullable: false, nullableToRequired: true,
			constraintRelax: false, constraintTighten: true,
			reorder: !positional, formatOption: false,
		}
	case "full":
		b := reservedCompatRules("backward", positional)
		f := reservedCompatRules("forward", positional)
		return compatRules{
			addOptional:        b.addOptional && f.addOptional,
			addRequired:        b.addRequired && f.addRequired,
			removeOptional:     b.removeOptional && f.removeOptional,
			removeRequired:     b.removeRequired && f.removeRequired,
			typeWiden:          b.typeWiden && f.typeWiden,
			typeNarrow:         b.typeNarrow && f.typeNarrow,
			requiredToNullable: b.requiredToNullable && f.requiredToNullable,
			nullableToRequired: b.nullableToRequired && f.nullableToRequired,
			constraintRelax:    b.constraintRelax && f.constraintRelax,
			constraintTighten:  b.constraintTighten && f.constraintTighten,
			reorder:            b.reorder && f.reorder,
			formatOption:       b.formatOption && f.formatOption,
		}
	}
	return compatRules{}
}

func applyCompatOverrides(r compatRules, o *client.ContractCompatibilityRules) compatRules {
	if o == nil {
		return r
	}
	set := func(p *bool, dst *bool) {
		if p != nil {
			*dst = *p
		}
	}
	set(o.AllowAddOptionalField, &r.addOptional)
	set(o.AllowAddRequiredField, &r.addRequired)
	set(o.AllowRemoveField, &r.removeOptional)
	set(o.AllowRemoveField, &r.removeRequired)
	set(o.AllowTypeWiden, &r.typeWiden)
	set(o.AllowTypeNarrow, &r.typeNarrow)
	set(o.AllowRequiredToNullable, &r.requiredToNullable)
	set(o.AllowNullableToRequired, &r.nullableToRequired)
	set(o.AllowConstraintRelax, &r.constraintRelax)
	set(o.AllowConstraintTighten, &r.constraintTighten)
	set(o.AllowReorderFields, &r.reorder)
	set(o.AllowFormatOptionChange, &r.formatOption)
	return r
}

func (e *evaluator) evaluateCompatibility(doc *client.DatasetContract) string {
	if doc.Compatibility.Mode == "none" {
		return "skipped"
	}
	base := e.in.BaselineContract
	if base == nil {
		if e.in.BaselineContractExplicit {
			reason := "compatibility baseline contract is unavailable"
			e.addGap("baseline_unavailable", "contract", reason)
			e.addFinding("compatibility_baseline_missing", "compatibility", "warning", "compatibility", "", "",
				reason, doc.Compatibility.Baseline, nil, nil)
		}
		return ""
	}
	positional := isDelimitedFormat(doc.Format.Type) || isDelimitedFormat(base.Format.Type)
	rules := applyCompatOverrides(reservedCompatRules(doc.Compatibility.Mode, positional), doc.Compatibility.Rules)
	severity := "breaking"
	fail := doc.Compatibility.OnViolation != "warn"
	if !fail {
		severity = "warning"
	}
	emit := func(code, subject, message string, expected, actual any) {
		e.addFinding(code, "compatibility", severity, subject, subject, "", message, expected, actual, nil)
	}
	// Format option changes.
	if !rules.formatOption && formatOptionsDiffer(base.Format, doc.Format) {
		emit("compatibility_format_changed", "format",
			"format options changed between baseline and current contract", formatSummary(base.Format), formatSummary(doc.Format))
	}
	if base.Schema == nil || doc.Schema == nil {
		return ""
	}
	baseAllowExtra := base.Schema.EffectiveAllowExtraFields()
	baseFields := map[string]client.ContractField{}
	for _, f := range base.Schema.Fields {
		baseFields[f.Name] = f
	}
	curFields := map[string]client.ContractField{}
	for _, f := range doc.Schema.Fields {
		curFields[f.Name] = f
	}
	for _, cf := range doc.Schema.Fields {
		bf, ok := baseFields[cf.Name]
		if !ok {
			allowed := rules.addRequired
			if !cf.EffectiveRequired() {
				allowed = rules.addOptional
			}
			if baseAllowExtra {
				allowed = true
			}
			if !allowed {
				emit("compatibility_breaking", cf.Name,
					fmt.Sprintf("field %q was added and is not allowed by %s compatibility", cf.Name, doc.Compatibility.Mode),
					nil, cf.Name)
			}
			continue
		}
		// Type change classification.
		if !fieldTypesEqual(bf.Type, cf.Type) {
			widen := isTypeWiden(bf.Type, cf.Type)
			narrow := isTypeWiden(cf.Type, bf.Type)
			allowed := false
			switch {
			case widen:
				allowed = rules.typeWiden
			case narrow:
				allowed = rules.typeNarrow
			default:
				allowed = false
			}
			if !allowed {
				emit("compatibility_breaking", cf.Name,
					fmt.Sprintf("field %q type changed from %s to %s and is not allowed", cf.Name, typeString(bf.Type), typeString(cf.Type)),
					typeString(bf.Type), typeString(cf.Type))
			}
		}
		// Presence/nullability changes.
		if bf.EffectiveRequired() && !cf.EffectiveRequired() && !rules.requiredToNullable {
			emit("compatibility_breaking", cf.Name,
				fmt.Sprintf("field %q changed from required to optional", cf.Name), "required", "optional")
		}
		if !bf.EffectiveRequired() && cf.EffectiveRequired() && !rules.nullableToRequired {
			emit("compatibility_breaking", cf.Name,
				fmt.Sprintf("field %q changed from optional to required", cf.Name), "optional", "required")
		}
		if bf.EffectiveNullable() != cf.EffectiveNullable() {
			if cf.EffectiveNullable() && !rules.requiredToNullable {
				emit("compatibility_breaking", cf.Name,
					fmt.Sprintf("field %q changed from nullable=false to nullable=true", cf.Name), false, true)
			}
			if !cf.EffectiveNullable() && !rules.nullableToRequired {
				emit("compatibility_breaking", cf.Name,
					fmt.Sprintf("field %q changed from nullable=true to nullable=false", cf.Name), true, false)
			}
		}
		// Constraint changes.
		relax, tighten := compareConstraints(bf.Constraints, cf.Constraints)
		if relax && !rules.constraintRelax {
			emit("compatibility_breaking", cf.Name,
				fmt.Sprintf("field %q constraints were relaxed and are not allowed", cf.Name), nil, nil)
		}
		if tighten && !rules.constraintTighten {
			emit("compatibility_breaking", cf.Name,
				fmt.Sprintf("field %q constraints were tightened and are not allowed", cf.Name), nil, nil)
		}
	}
	for _, bf := range base.Schema.Fields {
		if _, ok := curFields[bf.Name]; ok {
			continue
		}
		allowed := rules.removeOptional
		presence := "optional"
		if bf.EffectiveRequired() {
			allowed = rules.removeRequired
			presence = "required"
		}
		allowed = allowed || baseAllowExtra
		if !allowed {
			emit("compatibility_breaking", bf.Name,
				fmt.Sprintf("field %q was removed and is not allowed by %s compatibility (%s field removal is breaking)", bf.Name, doc.Compatibility.Mode, presence),
				bf.Name, nil)
		}
	}
	// Primary key, unique key, and foreign key structural changes.
	if !stringSetsEqual(base.Schema.PrimaryKey, doc.Schema.PrimaryKey) {
		msg := fmt.Sprintf("primary key changed from %v to %v and is not allowed by %s compatibility", base.Schema.PrimaryKey, doc.Schema.PrimaryKey, doc.Compatibility.Mode)
		allowed := true
		switch {
		case len(base.Schema.PrimaryKey) == 0:
			msg = fmt.Sprintf("primary key %v was added and is not allowed by %s compatibility", doc.Schema.PrimaryKey, doc.Compatibility.Mode)
			allowed = rules.constraintTighten
		case len(doc.Schema.PrimaryKey) == 0:
			msg = fmt.Sprintf("primary key %v was removed and is not allowed by %s compatibility", base.Schema.PrimaryKey, doc.Compatibility.Mode)
			allowed = rules.constraintRelax
		default:
			allowed = rules.constraintTighten && rules.constraintRelax
		}
		if !allowed {
			emit("compatibility_breaking", "primaryKey", msg, base.Schema.PrimaryKey, doc.Schema.PrimaryKey)
		}
	}
	baseUnique := map[string]string{}
	for _, uk := range base.Schema.UniqueKeys {
		baseUnique[uniqueKeySignature(uk)] = uniqueKeyLabel(uk)
	}
	curUnique := map[string]string{}
	for _, uk := range doc.Schema.UniqueKeys {
		curUnique[uniqueKeySignature(uk)] = uniqueKeyLabel(uk)
	}
	for sig, label := range curUnique {
		if _, ok := baseUnique[sig]; ok {
			continue
		}
		if !rules.constraintTighten {
			emit("compatibility_breaking", label,
				fmt.Sprintf("unique key %s was added and is not allowed by %s compatibility", label, doc.Compatibility.Mode),
				nil, label)
		}
	}
	for sig, label := range baseUnique {
		if _, ok := curUnique[sig]; ok {
			continue
		}
		if !rules.constraintRelax {
			emit("compatibility_breaking", label,
				fmt.Sprintf("unique key %s was removed or changed and is not allowed by %s compatibility", label, doc.Compatibility.Mode),
				label, nil)
		}
	}
	baseFKs := map[string]string{}
	for _, fk := range base.Schema.ForeignKeys {
		baseFKs[foreignKeySignature(fk)] = foreignKeyLabel(fk)
	}
	curFKs := map[string]string{}
	for _, fk := range doc.Schema.ForeignKeys {
		curFKs[foreignKeySignature(fk)] = foreignKeyLabel(fk)
	}
	for sig, label := range curFKs {
		if _, ok := baseFKs[sig]; ok {
			continue
		}
		if !rules.constraintTighten {
			emit("compatibility_breaking", label,
				fmt.Sprintf("foreign key %s was added and is not allowed by %s compatibility", label, doc.Compatibility.Mode),
				nil, label)
		}
	}
	for sig, label := range baseFKs {
		if _, ok := curFKs[sig]; ok {
			continue
		}
		if !rules.constraintRelax {
			emit("compatibility_breaking", label,
				fmt.Sprintf("foreign key %s was removed or changed and is not allowed by %s compatibility", label, doc.Compatibility.Mode),
				label, nil)
		}
	}
	// Reorder detection.
	baseOrder := make([]string, 0, len(base.Schema.Fields))
	for _, f := range base.Schema.Fields {
		if _, ok := curFields[f.Name]; ok {
			baseOrder = append(baseOrder, f.Name)
		}
	}
	curOrder := make([]string, 0, len(doc.Schema.Fields))
	for _, f := range doc.Schema.Fields {
		if _, ok := baseFields[f.Name]; ok {
			curOrder = append(curOrder, f.Name)
		}
	}
	if !rules.reorder && !stringSlicesEqual(baseOrder, curOrder) {
		emit("compatibility_breaking", "schema",
			"field order changed and is not allowed by compatibility policy", baseOrder, curOrder)
	}
	return ""
}

// stringSetsEqual compares two field-name lists ignoring order.
func stringSetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := append([]string(nil), a...)
	bs := append([]string(nil), b...)
	sort.Strings(as)
	sort.Strings(bs)
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func uniqueKeyLabel(k client.ContractUniqueKey) string {
	if k.Name != "" {
		return k.Name
	}
	return "(" + strings.Join(k.Fields, ",") + ")"
}

func uniqueKeySignature(k client.ContractUniqueKey) string {
	return strings.Join(k.Fields, "\x1f")
}

func foreignKeyLabel(k client.ContractForeignKey) string {
	if k.Name != "" {
		return k.Name
	}
	return "(" + strings.Join(k.Fields, ",") + "->" + strings.Join(k.References, ",") + ")"
}

func foreignKeySignature(k client.ContractForeignKey) string {
	return strings.Join(k.Fields, "\x1f") + "->" + strings.Join(k.References, "\x1f")
}

func formatOptionsDiffer(a, b client.ContractFormat) bool {
	if a.Type != b.Type || a.Encoding != b.Encoding || a.Compression != b.Compression ||
		a.Delimiter != b.Delimiter || a.Quote != b.Quote || a.Escape != b.Escape {
		return true
	}
	if (a.Header == nil) != (b.Header == nil) {
		return true
	}
	if a.Header != nil && b.Header != nil && *a.Header != *b.Header {
		return true
	}
	if !stringSlicesEqual(a.Extensions, b.Extensions) || !stringSlicesEqual(a.MimeTypes, b.MimeTypes) {
		return true
	}
	return false
}

func formatSummary(f client.ContractFormat) string {
	return fmt.Sprintf("type=%s encoding=%s compression=%s delimiter=%q", f.Type, f.Encoding, f.Compression, f.Delimiter)
}

func fieldTypesEqual(a, b client.ContractFieldType) bool {
	if a.Type != b.Type {
		return false
	}
	switch a.Type {
	case "decimal":
		ap, as := 0, 0
		bp, bs := 0, 0
		if a.Precision != nil {
			ap = *a.Precision
		}
		if a.Scale != nil {
			as = *a.Scale
		}
		if b.Precision != nil {
			bp = *b.Precision
		}
		if b.Scale != nil {
			bs = *b.Scale
		}
		return ap == bp && as == bs
	case "timestamp":
		au, bu := a.Unit, b.Unit
		if au == "" {
			au = "micros"
		}
		if bu == "" {
			bu = "micros"
		}
		return au == bu && a.Timezone == b.Timezone
	case "struct":
		if len(a.Fields) != len(b.Fields) {
			return false
		}
		for i := range a.Fields {
			if a.Fields[i].Name != b.Fields[i].Name || !fieldTypesEqual(a.Fields[i].Type, b.Fields[i].Type) {
				return false
			}
		}
		return true
	case "list":
		return a.Element != nil && b.Element != nil && fieldTypesEqual(*a.Element, *b.Element)
	case "map":
		return a.Value != nil && b.Value != nil && fieldTypesEqual(*a.Value, *b.Value)
	}
	return true
}

func typeString(t client.ContractFieldType) string {
	switch t.Type {
	case "decimal":
		p, s := 0, 0
		if t.Precision != nil {
			p = *t.Precision
		}
		if t.Scale != nil {
			s = *t.Scale
		}
		return fmt.Sprintf("decimal(%d,%d)", p, s)
	case "timestamp":
		u := t.Unit
		if u == "" {
			u = "micros"
		}
		if t.Timezone != "" {
			return "timestamp(" + u + "," + t.Timezone + ")"
		}
		return "timestamp(" + u + ")"
	default:
		return t.Type
	}
}

func intWidth(t string) (int, bool) {
	switch t {
	case "int8":
		return 3, true
	case "int16":
		return 5, true
	case "int32":
		return 10, true
	case "int64":
		return 19, true
	case "uint8":
		return 3, true
	case "uint16":
		return 5, true
	case "uint32":
		return 10, true
	case "uint64":
		return 20, true
	}
	return 0, false
}

func isTypeWiden(from, to client.ContractFieldType) bool {
	order := func(t string) int {
		switch t {
		case "int8":
			return 1
		case "int16":
			return 2
		case "int32":
			return 3
		case "int64":
			return 4
		}
		return 0
	}
	uorder := func(t string) int {
		switch t {
		case "uint8":
			return 1
		case "uint16":
			return 2
		case "uint32":
			return 3
		case "uint64":
			return 4
		}
		return 0
	}
	if from.Type == to.Type {
		return false
	}
	// decimal widening: decimal(p1,s1) -> decimal(p2,s2) where integer digits and scale cover.
	if from.Type == "decimal" && to.Type == "decimal" {
		fp, fs := 0, 0
		tp, ts := 0, 0
		if from.Precision != nil {
			fp = *from.Precision
		}
		if from.Scale != nil {
			fs = *from.Scale
		}
		if to.Precision != nil {
			tp = *to.Precision
		}
		if to.Scale != nil {
			ts = *to.Scale
		}
		return ts >= fs && (tp-ts) >= (fp-fs)
	}
	if from.Type == "float32" && to.Type == "float64" {
		return true
	}
	if order(from.Type) > 0 && order(to.Type) > order(from.Type) {
		return true
	}
	if uorder(from.Type) > 0 && uorder(to.Type) > uorder(from.Type) {
		return true
	}
	// integer -> decimal when precision covers the integer width.
	if w, ok := intWidth(from.Type); ok && to.Type == "decimal" {
		tp, ts := 0, 0
		if to.Precision != nil {
			tp = *to.Precision
		}
		if to.Scale != nil {
			ts = *to.Scale
		}
		return tp-ts >= w
	}
	return false
}

func compareConstraints(a, b *client.ContractConstraints) (relax, tighten bool) {
	if a == nil && b == nil {
		return false, false
	}
	if a == nil {
		a = &client.ContractConstraints{}
	}
	if b == nil {
		b = &client.ContractConstraints{}
	}
	if !enumSetsEqual(a.Enum, b.Enum) {
		switch {
		case len(a.Enum) == 0:
			// An absent enum is unconstrained; introducing one tightens.
			tighten = true
		case len(b.Enum) == 0:
			// Dropping an enum relaxes to unconstrained.
			relax = true
		case isSubset(a.Enum, b.Enum):
			relax = true
		case isSubset(b.Enum, a.Enum):
			tighten = true
		default:
			relax, tighten = true, true
		}
	}
	if !floatPtrEqual(a.Minimum, b.Minimum) {
		if a.Minimum != nil && (b.Minimum == nil || *b.Minimum < *a.Minimum) {
			relax = true
		}
		if b.Minimum != nil && (a.Minimum == nil || *b.Minimum > *a.Minimum) {
			tighten = true
		}
	}
	if !floatPtrEqual(a.Maximum, b.Maximum) {
		if a.Maximum != nil && (b.Maximum == nil || *b.Maximum > *a.Maximum) {
			relax = true
		}
		if b.Maximum != nil && (a.Maximum == nil || *b.Maximum < *a.Maximum) {
			tighten = true
		}
	}
	if !intPtrEqual(a.MinLength, b.MinLength) {
		if a.MinLength != nil && (b.MinLength == nil || *b.MinLength < *a.MinLength) {
			relax = true
		}
		if b.MinLength != nil && (a.MinLength == nil || *b.MinLength > *a.MinLength) {
			tighten = true
		}
	}
	if !intPtrEqual(a.MaxLength, b.MaxLength) {
		if a.MaxLength != nil && (b.MaxLength == nil || *b.MaxLength > *a.MaxLength) {
			relax = true
		}
		if b.MaxLength != nil && (a.MaxLength == nil || *b.MaxLength < *a.MaxLength) {
			tighten = true
		}
	}
	if a.Pattern != b.Pattern {
		switch {
		case a.Pattern == "":
			tighten = true
		case b.Pattern == "":
			relax = true
		default:
			relax, tighten = true, true
		}
	}
	if a.Format != b.Format {
		switch {
		case a.Format == "":
			tighten = true
		case b.Format == "":
			relax = true
		default:
			relax, tighten = true, true
		}
	}
	if !boolPtrEqual(a.Unique, b.Unique) {
		if a.Unique != nil && *a.Unique && !ptrBool(b.Unique) {
			relax = true
		}
		if b.Unique != nil && *b.Unique && !ptrBool(a.Unique) {
			tighten = true
		}
	}
	if !intPtrEqual(a.MinItems, b.MinItems) {
		if a.MinItems != nil && (b.MinItems == nil || *b.MinItems < *a.MinItems) {
			relax = true
		}
		if b.MinItems != nil && (a.MinItems == nil || *b.MinItems > *a.MinItems) {
			tighten = true
		}
	}
	if !intPtrEqual(a.MaxItems, b.MaxItems) {
		if a.MaxItems != nil && (b.MaxItems == nil || *b.MaxItems > *a.MaxItems) {
			relax = true
		}
		if b.MaxItems != nil && (a.MaxItems == nil || *b.MaxItems < *a.MaxItems) {
			tighten = true
		}
	}
	return relax, tighten
}

func floatPtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
func intPtrEqual(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
func ptrBool(p *bool) bool { return p != nil && *p }

func enumSetsEqual(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	return isSubset(a, b) && isSubset(b, a)
}

func isSubset(subset, superset []any) bool {
	for _, s := range subset {
		found := false
		for _, x := range superset {
			if valuesEqual(s, x) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- expectations ----

func expectationsDeclared(exp client.ContractExpectations) bool {
	if exp.FileCount != nil || exp.RecordCount != nil || exp.Bytes != nil || exp.FileSizeBytes != nil ||
		exp.MaxNullRatio != nil || exp.MaxRowReduction != nil || exp.MaxDuplicateRatio != nil ||
		len(exp.FieldExpectations) > 0 || exp.Distribution != nil || exp.Freshness != nil ||
		exp.Embedding != nil || exp.ModelEvaluation != nil {
		return true
	}
	return false
}

func recordFieldNull(rec *rawRecord, name string) (present bool, isNull bool) {
	raw, present := rec.Raw[name]
	if !present {
		return false, false
	}
	if v, ok := rec.Coerced[name]; ok {
		return true, v == nil
	}
	return true, raw == nil
}

func recordFieldValue(rec *rawRecord, name string) (any, bool) {
	raw, present := rec.Raw[name]
	if !present {
		return nil, false
	}
	if v, ok := rec.Coerced[name]; ok {
		return v, true
	}
	return raw, true
}

func observedFieldNames(records []rawRecord) []string {
	seen := map[string]bool{}
	for i := range records {
		for k := range records[i].Raw {
			seen[k] = true
		}
	}
	names := make([]string, 0, len(seen))
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func canonicalRecordKey(rec *rawRecord) string {
	keys := make([]string, 0, len(rec.Raw))
	for k := range rec.Raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		v, _ := recordFieldValue(rec, k)
		b.WriteString(valueKey(v))
		b.WriteByte('\x1f')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func duplicateRowCount(records []rawRecord) int64 {
	seen := make(map[string]bool, len(records))
	var dups int64
	for i := range records {
		key := canonicalRecordKey(&records[i])
		if seen[key] {
			dups++
		} else {
			seen[key] = true
		}
	}
	return dups
}

func fieldNonNullCount(records []rawRecord, name string) int64 {
	var n int64
	for i := range records {
		if present, isNull := recordFieldNull(&records[i], name); present && !isNull {
			n++
		}
	}
	return n
}

func (e *evaluator) evaluateExpectations(doc *client.DatasetContract, files []FileSource, totalBytes int64, records []rawRecord, profile *client.ContractProfile, parsed []parsedFile) string {
	startFindings := len(e.findings)
	exp := doc.Expectations
	if len(files) == 0 {
		if expectationsDeclared(exp) {
			return "unavailable"
		}
		return "passed"
	}
	unavailable := false
	baselineAttempted := false
	baselineLoaded := false
	baselineTruncated := false
	var baselineRecords []rawRecord
	loadBaseline := func() ([]rawRecord, bool) {
		if baselineAttempted {
			return baselineRecords, baselineLoaded
		}
		baselineAttempted = true
		if e.in.BaselineRevision == nil {
			e.addGap("baseline_unavailable", "expectations", "no readable baseline revision is available for expectation evaluation")
			return nil, false
		}
		baseParsed, _, recs, trunc, err := parseNeutralFiles(doc.Format, e.in.BaselineRevision.Files)
		if err != nil {
			e.addGap("baseline_unavailable", "expectations", "baseline revision could not be read: "+err.Error())
			return nil, false
		}
		if trunc {
			baselineTruncated = true
			e.truncated = true
			e.addGap("evaluation_truncated", "baseline", "baseline profiling was truncated")
		}
		if len(e.in.BaselineRevision.Files) > 0 && len(baseParsed) == 0 {
			e.addGap("baseline_unavailable", "expectations", "baseline files could not be parsed for expectation evaluation")
			return nil, false
		}
		baselineRecords = recs
		baselineLoaded = true
		return baselineRecords, true
	}
	baselineUnavailable := func(subject, msg string, expected any) {
		unavailable = true
		e.addFinding("expectation_unavailable", "expectation", "warning", subject, "", "",
			msg, expected, nil, nil)
	}

	checkRange := func(name string, r *client.ContractIntRange, actual int64) {
		if r == nil {
			return
		}
		if r.Min != nil && actual < *r.Min {
			e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
				fmt.Sprintf("%s %d is below minimum %d", name, actual, *r.Min), *r.Min, actual, nil)
		}
		if r.Max != nil && actual > *r.Max {
			e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
				fmt.Sprintf("%s %d exceeds maximum %d", name, actual, *r.Max), *r.Max, actual, nil)
		}
	}
	checkRange("fileCount", exp.FileCount, int64(len(files)))
	checkRange("recordCount", exp.RecordCount, int64(len(records)))
	checkRange("bytes", exp.Bytes, totalBytes)
	if exp.FileSizeBytes != nil {
		for _, f := range files {
			checkRange("fileSizeBytes", exp.FileSizeBytes, f.Size)
		}
	}
	profileByName := map[string]client.ContractFieldProfile{}
	if profile != nil {
		for _, fp := range profile.Fields {
			profileByName[fp.Name] = fp
		}
	}
	if exp.MaxNullRatio != nil && len(records) > 0 {
		var fields []string
		if doc.Schema != nil && len(doc.Schema.Fields) > 0 {
			for _, f := range doc.Schema.Fields {
				fields = append(fields, f.Name)
			}
		} else {
			fields = observedFieldNames(records)
		}
		var nulls int64
		var denom int64
		for _, name := range fields {
			denom += int64(len(records))
			for i := range records {
				if present, isNull := recordFieldNull(&records[i], name); present && isNull {
					nulls++
				}
			}
		}
		if denom > 0 {
			ratio := float64(nulls) / float64(denom)
			if ratio > *exp.MaxNullRatio {
				e.addFinding("expectation_failed", "expectation", "breaking", "maxNullRatio", "", "",
					fmt.Sprintf("null ratio %.4f exceeds maxNullRatio %.4f", ratio, *exp.MaxNullRatio), *exp.MaxNullRatio, ratio,
					&client.ContractFindingEvidence{Metric: "nullRatio", ObservedValue: ratio, Threshold: exp.MaxNullRatio, SampleSize: new(len(records))})
				e.metrics = append(e.metrics, client.ContractMetric{
					Name: "nullRatio", Kind: "ratio", Current: ratio, Threshold: exp.MaxNullRatio, Status: "breaking",
				})
			}
		}
	}
	if exp.MaxDuplicateRatio != nil && len(records) > 0 {
		dups := duplicateRowCount(records)
		ratio := float64(dups) / float64(len(records))
		sample := len(records)
		if ratio > *exp.MaxDuplicateRatio {
			e.addFinding("expectation_failed", "expectation", "breaking", "maxDuplicateRatio", "", "",
				fmt.Sprintf("duplicate row ratio %.4f exceeds maxDuplicateRatio %.4f", ratio, *exp.MaxDuplicateRatio),
				*exp.MaxDuplicateRatio, ratio,
				&client.ContractFindingEvidence{Metric: "duplicateRatio", ObservedValue: ratio, Threshold: exp.MaxDuplicateRatio, SampleSize: &sample})
		}
		e.addMetric(client.ContractMetric{
			Name: "duplicateRatio", Kind: "ratio", Current: ratio, Threshold: exp.MaxDuplicateRatio,
			Status: map[bool]string{true: "breaking", false: "ok"}[ratio > *exp.MaxDuplicateRatio],
		})
	}
	if exp.MaxRowReduction != nil {
		baseRows, ok := loadBaseline()
		if !ok {
			baselineUnavailable("maxRowReduction", "maxRowReduction requires a readable baseline revision", *exp.MaxRowReduction)
		} else if baselineTruncated {
			baselineUnavailable("maxRowReduction", "maxRowReduction baseline was truncated; row reduction could not be confirmed", *exp.MaxRowReduction)
		} else if len(baseRows) == 0 {
			baselineUnavailable("maxRowReduction", "maxRowReduction baseline has no records", *exp.MaxRowReduction)
		} else {
			reduction := float64(int64(len(baseRows))-int64(len(records))) / float64(len(baseRows))
			if reduction < 0 {
				reduction = 0
			}
			sample := len(baseRows)
			commit := e.in.BaselineRevision.Revision.Commit
			if reduction > *exp.MaxRowReduction {
				e.addFinding("expectation_failed", "expectation", "breaking", "maxRowReduction", "", "",
					fmt.Sprintf("row reduction %.4f exceeds maxRowReduction %.4f (baseline %d rows, current %d rows)", reduction, *exp.MaxRowReduction, len(baseRows), len(records)),
					*exp.MaxRowReduction, reduction,
					&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "rowReduction", BaselineValue: len(baseRows), ObservedValue: len(records), Threshold: exp.MaxRowReduction, SampleSize: &sample})
			}
			e.addMetric(client.ContractMetric{
				Name: "rowReduction", Kind: "ratio", Baseline: len(baseRows), Current: len(records), Delta: &reduction,
				Threshold: exp.MaxRowReduction, Status: map[bool]string{true: "breaking", false: "ok"}[reduction > *exp.MaxRowReduction],
			})
		}
	}
	fieldKeys := make([]string, 0, len(exp.FieldExpectations))
	for k := range exp.FieldExpectations {
		fieldKeys = append(fieldKeys, k)
	}
	sort.Strings(fieldKeys)
	for _, name := range fieldKeys {
		fe := exp.FieldExpectations[name]
		fp, ok := profileByName[name]
		if !ok {
			e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
				fmt.Sprintf("field expectation references field %q with no observed values", name), nil, nil, nil)
			continue
		}
		if fe.MaxNullRatio != nil {
			var ratio float64
			if len(records) > 0 {
				ratio = float64(fp.NullCount) / float64(len(records))
			}
			if ratio > *fe.MaxNullRatio {
				e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
					fmt.Sprintf("field %q null ratio %.4f exceeds maxNullRatio %.4f", name, ratio, *fe.MaxNullRatio), *fe.MaxNullRatio, ratio, nil)
			}
		}
		if fe.MaxDuplicateRatio != nil {
			if fp.DistinctTruncated {
				unavailable = true
				e.addFinding("expectation_unavailable", "expectation", "warning", name, name, "",
					fmt.Sprintf("field %q distinct count is truncated; duplicate ratio could not be confirmed", name), nil, nil, nil)
			} else {
				nonNull := fieldNonNullCount(records, name)
				var ratio float64
				if nonNull > 0 {
					dups := nonNull - fp.DistinctCount
					if dups < 0 {
						dups = 0
					}
					ratio = float64(dups) / float64(nonNull)
				}
				if ratio > *fe.MaxDuplicateRatio {
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q duplicate ratio %.4f exceeds maxDuplicateRatio %.4f", name, ratio, *fe.MaxDuplicateRatio),
						*fe.MaxDuplicateRatio, ratio,
						&client.ContractFindingEvidence{Metric: "duplicateRatio", ObservedValue: ratio, Threshold: fe.MaxDuplicateRatio})
				}
			}
		}
		if fe.Unique != nil && *fe.Unique {
			if fp.DistinctTruncated {
				e.addFinding("expectation_unavailable", "expectation", "warning", name, name, "",
					fmt.Sprintf("field %q distinct count is truncated; uniqueness could not be confirmed", name), nil, nil, nil)
			} else if fp.DistinctCount != int64(len(records))-fp.NullCount && int64(len(records))-fp.NullCount > 0 {
				e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
					fmt.Sprintf("field %q is not unique", name), "unique", fp.DistinctCount, nil)
			}
		}
		if fe.Minimum != nil || fe.Maximum != nil {
			minNum, minOK := numericValue(fp.Minimum)
			maxNum, maxOK := numericValue(fp.Maximum)
			if !minOK || !maxOK {
				e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
					fmt.Sprintf("field %q has no numeric values for minimum/maximum expectation", name), nil, nil, nil)
			} else {
				if fe.Minimum != nil && minNum < *fe.Minimum {
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q minimum %.4g is below %.4g", name, minNum, *fe.Minimum), *fe.Minimum, minNum, nil)
				}
				if fe.Maximum != nil && maxNum > *fe.Maximum {
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q maximum %.4g exceeds %.4g", name, maxNum, *fe.Maximum), *fe.Maximum, maxNum, nil)
				}
			}
		}
		if len(fe.AllowedValues) > 0 {
			allowed := map[string]bool{}
			for _, av := range fe.AllowedValues {
				allowed[valueKey(av)] = true
			}
			for _, rec := range records {
				raw, ok := rec.Raw[name]
				if !ok || raw == nil {
					continue
				}
				val := raw
				if cv, ok := rec.Coerced[name]; ok {
					val = cv
				}
				if !allowed[valueKey(val)] {
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, rec.File,
						fmt.Sprintf("field %q contains a disallowed value", name), fe.AllowedValues, val, nil)
					break
				}
			}
		}
		if fe.MaxDistinctValues != nil && fp.DistinctCount > int64(*fe.MaxDistinctValues) {
			e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
				fmt.Sprintf("field %q has %d distinct values; max is %d", name, fp.DistinctCount, *fe.MaxDistinctValues), *fe.MaxDistinctValues, fp.DistinctCount, nil)
		}
	}
	if exp.Distribution != nil && (exp.Distribution.Enabled == nil || *exp.Distribution.Enabled) {
		if len(records) == 0 {
			baselineUnavailable("distribution", "distribution expectations require at least one current record", nil)
		} else {
			baseRows, ok := loadBaseline()
			switch {
			case !ok:
				baselineUnavailable("distribution", "distribution expectations require a readable baseline revision", nil)
			case baselineTruncated:
				baselineUnavailable("distribution", "distribution baseline was truncated; distribution changes could not be confirmed", nil)
			case len(baseRows) == 0:
				baselineUnavailable("distribution", "distribution expectations require a readable baseline with at least one record", nil)
			default:
				if e.evaluateDistributionExpectation(doc, exp.Distribution, records, baseRows) {
					unavailable = true
				}
			}
		}
	}
	if exp.Embedding != nil {
		if e.evaluateEmbeddingExpectation(exp.Embedding, records) {
			unavailable = true
		}
	}
	if exp.ModelEvaluation != nil {
		me := exp.ModelEvaluation
		curMetrics, ok := computeModelEvaluationMetrics(records, me.ExpectedField, me.PredictedField)
		if !ok {
			baselineUnavailable("modelEvaluation", "modelEvaluation found no rows with both expected and predicted labels", nil)
		} else {
			sample := curMetrics.samples
			checkMin := func(metric string, label string, actual float64, limit *float64) {
				if limit == nil {
					return
				}
				status := "ok"
				if actual < *limit {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", "modelEvaluation."+metric, metric, "",
						fmt.Sprintf("model evaluation %s %.4f is below %s %.4f", metric, actual, label, *limit),
						*limit, actual,
						&client.ContractFindingEvidence{Metric: "modelEvaluation." + metric, ObservedValue: actual, Threshold: limit, SampleSize: &sample})
				}
				e.addMetric(client.ContractMetric{
					Name: "modelEvaluation." + metric, Kind: "ratio", Field: metric,
					Current: actual, Threshold: limit, Status: status,
				})
			}
			checkMin("accuracy", "minAccuracy", curMetrics.accuracy, me.MinAccuracy)
			checkMin("precision", "minPrecision", curMetrics.precision, me.MinPrecision)
			checkMin("recall", "minRecall", curMetrics.recall, me.MinRecall)
			checkMin("f1", "minF1", curMetrics.f1, me.MinF1)
			if me.MaxRegression != nil {
				baseRows, baseOK := loadBaseline()
				switch {
				case !baseOK:
					baselineUnavailable("modelEvaluation", "modelEvaluation regression check requires a readable baseline revision", *me.MaxRegression)
				case baselineTruncated:
					baselineUnavailable("modelEvaluation", "modelEvaluation baseline was truncated; regression could not be confirmed", *me.MaxRegression)
				default:
					baseMetrics, baseMetricsOK := computeModelEvaluationMetrics(baseRows, me.ExpectedField, me.PredictedField)
					if !baseMetricsOK {
						baselineUnavailable("modelEvaluation", "modelEvaluation baseline has no rows with both expected and predicted labels", *me.MaxRegression)
					} else {
						commit := e.in.BaselineRevision.Revision.Commit
						baseSample := baseMetrics.samples
						checkRegression := func(metric string, baseV, curV float64) {
							drop := baseV - curV
							status := "ok"
							if drop > *me.MaxRegression {
								status = "breaking"
								e.addFinding("expectation_failed", "expectation", "breaking", "modelEvaluation", metric, "",
									fmt.Sprintf("model evaluation %s regressed by %.4f from baseline %.4f (maxRegression %.4f)", metric, drop, baseV, *me.MaxRegression),
									*me.MaxRegression, drop,
									&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "modelEvaluation." + metric, BaselineValue: baseV, ObservedValue: curV, Threshold: me.MaxRegression, SampleSize: &baseSample})
							}
							e.addMetric(client.ContractMetric{
								Name: "modelEvaluation." + metric, Kind: "delta", Field: metric,
								Baseline: baseV, Current: curV, Delta: &drop, Threshold: me.MaxRegression, Status: status,
							})
						}
						checkRegression("accuracy", baseMetrics.accuracy, curMetrics.accuracy)
						checkRegression("precision", baseMetrics.precision, curMetrics.precision)
						checkRegression("recall", baseMetrics.recall, curMetrics.recall)
						checkRegression("f1", baseMetrics.f1, curMetrics.f1)
					}
				}
			}
		}
	}
	if exp.Freshness != nil {
		e.evaluateFreshness(exp.Freshness, records)
	}
	if unavailable {
		for _, f := range e.findings[startFindings:] {
			if f.Kind == "expectation" && f.Severity == "breaking" {
				return ""
			}
		}
		return "unavailable"
	}
	return ""
}

func categoryDisplay(key string) string {
	for _, prefix := range []string{"s:", "n:", "t:", "j:", "v:"} {
		if strings.HasPrefix(key, prefix) {
			return strings.TrimPrefix(key, prefix)
		}
	}
	return key
}

func sortedCategoryLabels(keys []string, limit int) string {
	labels := make([]string, 0, len(keys))
	for _, k := range keys {
		labels = append(labels, categoryDisplay(k))
	}
	sort.Strings(labels)
	if limit > 0 && len(labels) > limit {
		return strings.Join(labels[:limit], ",") + ",..."
	}
	return strings.Join(labels, ",")
}

type distributionFieldStats struct {
	rows            int
	nulls           int64
	nonNull         int64
	distinct        int64
	distinctTrunc   bool
	numericCount    int64
	sum             float64
	values          []float64
	counts          map[string]int64
	categoriesTrunc bool
}

func buildDistributionFieldStats(records []rawRecord, field string) distributionFieldStats {
	st := distributionFieldStats{rows: len(records), counts: map[string]int64{}}
	for i := range records {
		rec := &records[i]
		present, isNull := recordFieldNull(rec, field)
		if !present {
			continue
		}
		if isNull {
			st.nulls++
			continue
		}
		st.nonNull++
		val, _ := recordFieldValue(rec, field)
		if n, ok := numericValue(val); ok {
			st.values = append(st.values, n)
			st.sum += n
			st.numericCount++
		}
		key := valueKey(val)
		if _, exists := st.counts[key]; exists {
			st.counts[key]++
		} else if len(st.counts) < maxDistinctTrack {
			st.counts[key] = 1
		} else {
			st.distinctTrunc = true
			st.categoriesTrunc = true
		}
	}
	st.distinct = int64(len(st.counts))
	return st
}

func (st distributionFieldStats) nullRatio() float64 {
	if st.rows == 0 {
		return 0
	}
	return float64(st.nulls) / float64(st.rows)
}

func (st distributionFieldStats) distinctRatio() float64 {
	if st.rows == 0 {
		return 0
	}
	return float64(st.distinct) / float64(st.rows)
}

func (st distributionFieldStats) mean() (float64, bool) {
	if st.numericCount == 0 {
		return 0, false
	}
	return st.sum / float64(st.numericCount), true
}

func (st distributionFieldStats) distribution() map[string]float64 {
	out := map[string]float64{}
	if st.nonNull == 0 {
		return out
	}
	for k, n := range st.counts {
		out[k] = float64(n) / float64(st.nonNull)
	}
	return out
}

func distributionExpectationFields(doc *client.DatasetContract, policy *client.ContractDistributionExpectation, cur, base []rawRecord) []string {
	explicit := map[string]bool{}
	for _, n := range policy.NumericFields {
		explicit[n] = true
	}
	for _, n := range policy.CategoricalFields {
		explicit[n] = true
	}
	names := make([]string, 0, len(explicit))
	for n := range explicit {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[string]bool{}
	for _, n := range names {
		seen[n] = true
	}
	var auto []string
	addAuto := func(records []rawRecord) {
		for i := range records {
			for k := range records[i].Raw {
				if !seen[k] && !containsString(auto, k) {
					auto = append(auto, k)
				}
			}
		}
	}
	if doc.Schema != nil {
		for _, f := range doc.Schema.Fields {
			if !seen[f.Name] && !containsString(auto, f.Name) {
				auto = append(auto, f.Name)
			}
		}
	}
	addAuto(cur)
	addAuto(base)
	sort.Strings(auto)
	for _, n := range auto {
		if len(names) >= 64 {
			break
		}
		seen[n] = true
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (e *evaluator) evaluateDistributionExpectation(doc *client.DatasetContract, policy *client.ContractDistributionExpectation, records, baseRecords []rawRecord) bool {
	unavailable := false
	sampleSize := 10000
	if policy.SampleSize != nil {
		sampleSize = *policy.SampleSize
	}
	curSample := records
	if sampleSize > 0 && len(curSample) > sampleSize {
		curSample = curSample[:sampleSize]
	}
	baseSample := baseRecords
	if sampleSize > 0 && len(baseSample) > sampleSize {
		baseSample = baseSample[:sampleSize]
	}
	explicitNumeric := map[string]bool{}
	for _, n := range policy.NumericFields {
		explicitNumeric[n] = true
	}
	explicitCategorical := map[string]bool{}
	for _, n := range policy.CategoricalFields {
		explicitCategorical[n] = true
	}
	fields := distributionExpectationFields(doc, policy, curSample, baseSample)
	commit := ""
	if e.in.BaselineRevision != nil {
		commit = e.in.BaselineRevision.Revision.Commit
	}
	sample := len(curSample)
	if len(baseSample) < sample {
		sample = len(baseSample)
	}
	for _, name := range fields {
		cur := buildDistributionFieldStats(curSample, name)
		base := buildDistributionFieldStats(baseSample, name)
		numeric := explicitNumeric[name]
		categorical := explicitCategorical[name]
		if !numeric && !categorical {
			if cur.numericCount == cur.nonNull && base.numericCount == base.nonNull && cur.numericCount+base.numericCount > 0 {
				numeric = true
			} else {
				categorical = true
			}
		}
		if policy.MaxNullRatioDelta != nil {
			delta := math.Abs(cur.nullRatio() - base.nullRatio())
			status := "ok"
			if delta > *policy.MaxNullRatioDelta {
				status = "breaking"
				e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
					fmt.Sprintf("field %q null ratio changed by %.4f (threshold %.4f)", name, delta, *policy.MaxNullRatioDelta),
					*policy.MaxNullRatioDelta, delta,
					&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "nullRatio", BaselineValue: base.nullRatio(), ObservedValue: cur.nullRatio(), Threshold: policy.MaxNullRatioDelta, SampleSize: &sample})
			}
			d := delta
			e.addMetric(client.ContractMetric{Name: "nullRatio", Kind: "delta", Field: name, Baseline: base.nullRatio(), Current: cur.nullRatio(), Delta: &d, Threshold: policy.MaxNullRatioDelta, Status: status})
		}
		if policy.MaxDistinctRatioDelta != nil {
			if cur.distinctTrunc || base.distinctTrunc {
				unavailable = true
				e.addFinding("expectation_unavailable", "expectation", "warning", name, name, "",
					fmt.Sprintf("field %q distinct ratio is truncated; distribution change could not be confirmed", name), nil, nil, nil)
			} else {
				delta := math.Abs(cur.distinctRatio() - base.distinctRatio())
				status := "ok"
				if delta > *policy.MaxDistinctRatioDelta {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q distinct ratio changed by %.4f (threshold %.4f)", name, delta, *policy.MaxDistinctRatioDelta),
						*policy.MaxDistinctRatioDelta, delta,
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "distinctRatio", BaselineValue: base.distinctRatio(), ObservedValue: cur.distinctRatio(), Threshold: policy.MaxDistinctRatioDelta, SampleSize: &sample})
				}
				d := delta
				e.addMetric(client.ContractMetric{Name: "distinctRatio", Kind: "delta", Field: name, Baseline: base.distinctRatio(), Current: cur.distinctRatio(), Delta: &d, Threshold: policy.MaxDistinctRatioDelta, Status: status})
			}
		}
		if policy.MaxMeanShiftRatio != nil && numeric {
			bm, bok := base.mean()
			cm, cok := cur.mean()
			if bok && cok {
				denom := math.Abs(bm)
				if denom < 1e-9 {
					denom = 1
				}
				shift := math.Abs(cm-bm) / denom
				status := "ok"
				if shift > *policy.MaxMeanShiftRatio {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q mean shifted by ratio %.4f (threshold %.4f)", name, shift, *policy.MaxMeanShiftRatio),
						*policy.MaxMeanShiftRatio, shift,
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "meanShiftRatio", BaselineValue: bm, ObservedValue: cm, Threshold: policy.MaxMeanShiftRatio, SampleSize: &sample})
				}
				d := shift
				e.addMetric(client.ContractMetric{Name: "mean", Kind: "mean", Field: name, Baseline: bm, Current: cm, Delta: &d, Threshold: policy.MaxMeanShiftRatio, Status: status})
			}
		}
		if policy.MaxPSI != nil && (numeric || categorical) {
			if (numeric && cur.numericCount > 0 && base.numericCount > 0) ||
				(categorical && !cur.categoriesTrunc && !base.categoriesTrunc) {
				var psi float64
				if categorical {
					psi = computePSI(base.distribution(), cur.distribution(), true)
				} else {
					psi = computeNumericPSI(base.values, cur.values)
				}
				status := "ok"
				if psi > *policy.MaxPSI {
					status = "breaking"
					kindLabel := "numeric"
					if categorical {
						kindLabel = "categorical"
					}
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q %s distribution shifted (PSI %.4f > %.4f)", name, kindLabel, psi, *policy.MaxPSI),
						*policy.MaxPSI, psi,
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "psi", ObservedValue: psi, Threshold: policy.MaxPSI, SampleSize: &sample})
				}
				d := psi
				e.addMetric(client.ContractMetric{Name: "psi", Kind: "psi", Field: name, Delta: &d, Threshold: policy.MaxPSI, Status: status})
			} else if categorical && (cur.categoriesTrunc || base.categoriesTrunc) {
				unavailable = true
				e.addFinding("expectation_unavailable", "expectation", "warning", name, name, "",
					fmt.Sprintf("field %q categorical distribution is truncated; PSI could not be computed", name), nil, nil, nil)
			}
		}
		if categorical && (policy.MaxAddedCategories != nil || policy.MaxRemovedCategories != nil || policy.MaxCategoryShareDelta != nil) {
			if cur.categoriesTrunc || base.categoriesTrunc {
				unavailable = true
				e.addFinding("expectation_unavailable", "expectation", "warning", name, name, "",
					fmt.Sprintf("field %q categories are truncated; category changes could not be confirmed", name), nil, nil, nil)
				continue
			}
			baseDist := base.distribution()
			curDist := cur.distribution()
			var added, removed []string
			for k := range curDist {
				if _, ok := baseDist[k]; !ok {
					added = append(added, k)
				}
			}
			for k := range baseDist {
				if _, ok := curDist[k]; !ok {
					removed = append(removed, k)
				}
			}
			sort.Slice(added, func(i, j int) bool { return categoryDisplay(added[i]) < categoryDisplay(added[j]) })
			sort.Slice(removed, func(i, j int) bool { return categoryDisplay(removed[i]) < categoryDisplay(removed[j]) })
			if policy.MaxAddedCategories != nil {
				status := "ok"
				if len(added) > *policy.MaxAddedCategories {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q added %d categories compared with baseline (max %d): [%s]", name, len(added), *policy.MaxAddedCategories, sortedCategoryLabels(added, 8)),
						*policy.MaxAddedCategories, len(added),
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "addedCategories", ObservedValue: len(added), Threshold: new(float64(*policy.MaxAddedCategories)), SampleSize: &sample})
				}
				e.addMetric(client.ContractMetric{Name: "addedCategories", Kind: "count", Field: name, Current: len(added), Threshold: new(float64(*policy.MaxAddedCategories)), Status: status})
			}
			if policy.MaxRemovedCategories != nil {
				status := "ok"
				if len(removed) > *policy.MaxRemovedCategories {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q removed %d categories compared with baseline (max %d): [%s]", name, len(removed), *policy.MaxRemovedCategories, sortedCategoryLabels(removed, 8)),
						*policy.MaxRemovedCategories, len(removed),
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "removedCategories", ObservedValue: len(removed), Threshold: new(float64(*policy.MaxRemovedCategories)), SampleSize: &sample})
				}
				e.addMetric(client.ContractMetric{Name: "removedCategories", Kind: "count", Field: name, Current: len(removed), Threshold: new(float64(*policy.MaxRemovedCategories)), Status: status})
			}
			if policy.MaxCategoryShareDelta != nil {
				var maxDelta float64
				for k := range baseDist {
					if d := math.Abs(curDist[k] - baseDist[k]); d > maxDelta {
						maxDelta = d
					}
				}
				for k := range curDist {
					if d := math.Abs(curDist[k] - baseDist[k]); d > maxDelta {
						maxDelta = d
					}
				}
				status := "ok"
				if maxDelta > *policy.MaxCategoryShareDelta {
					status = "breaking"
					e.addFinding("expectation_failed", "expectation", "breaking", name, name, "",
						fmt.Sprintf("field %q category share changed by %.4f (threshold %.4f)", name, maxDelta, *policy.MaxCategoryShareDelta),
						*policy.MaxCategoryShareDelta, maxDelta,
						&client.ContractFindingEvidence{BaselineCommit: commit, Metric: "categoryShareDelta", ObservedValue: maxDelta, Threshold: policy.MaxCategoryShareDelta, SampleSize: &sample})
				}
				d := maxDelta
				e.addMetric(client.ContractMetric{Name: "categoryShareDelta", Kind: "delta", Field: name, Delta: &d, Threshold: policy.MaxCategoryShareDelta, Status: status})
			}
		}
	}
	return unavailable
}

func embeddingVectorLength(v any) (int, bool) {
	switch x := v.(type) {
	case []any:
		return len(x), true
	case []float64:
		return len(x), true
	case []float32:
		return len(x), true
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		if strings.HasPrefix(s, "[") {
			var arr []any
			dec := json.NewDecoder(strings.NewReader(s))
			dec.UseNumber()
			if err := dec.Decode(&arr); err == nil {
				return len(arr), true
			}
			return 0, false
		}
		parts := strings.Split(s, ",")
		valid := len(parts) > 0
		for _, p := range parts {
			if _, err := strconv.ParseFloat(strings.TrimSpace(p), 64); err != nil {
				valid = false
				break
			}
		}
		if valid {
			return len(parts), true
		}
		return 0, false
	}
	return 0, false
}

func (e *evaluator) evaluateEmbeddingExpectation(exp *client.ContractEmbeddingExpectation, records []rawRecord) bool {
	minDim, maxDim := 1, 65536
	exact := false
	if exp.Dimensionality != nil {
		exact = true
		minDim, maxDim = *exp.Dimensionality, *exp.Dimensionality
	} else {
		if exp.MinDimensionality != nil {
			minDim = *exp.MinDimensionality
		}
		if exp.MaxDimensionality != nil {
			maxDim = *exp.MaxDimensionality
		}
	}
	checked := 0
	nonNullValues := 0
	violation := false
	invalid := false
	var firstDim int
	for i := range records {
		rec := &records[i]
		present, isNull := recordFieldNull(rec, exp.Field)
		if !present || isNull {
			continue
		}
		nonNullValues++
		val, _ := recordFieldValue(rec, exp.Field)
		dim, ok := embeddingVectorLength(val)
		if !ok {
			if !invalid {
				invalid = true
				e.addFinding("expectation_failed", "expectation", "breaking", exp.Field, exp.Field, rec.File,
					fmt.Sprintf("field %q value is not an embedding vector", exp.Field), "vector", "non-vector", nil)
			}
			continue
		}
		checked++
		if checked == 1 {
			firstDim = dim
		}
		if dim < minDim || dim > maxDim {
			violation = true
			sample := checked
			var expected any
			var threshold *float64
			if exact {
				expected = minDim
				threshold = new(float64(minDim))
			} else {
				expected = fmt.Sprintf("%d..%d", minDim, maxDim)
			}
			msg := fmt.Sprintf("field %q embedding dimensionality %d is outside expected range %d..%d", exp.Field, dim, minDim, maxDim)
			if exact {
				msg = fmt.Sprintf("field %q embedding dimensionality %d does not match expected %d", exp.Field, dim, minDim)
			}
			e.addFinding("expectation_failed", "expectation", "breaking", exp.Field, exp.Field, rec.File,
				msg, expected, dim,
				&client.ContractFindingEvidence{Metric: "embeddingDimensionality", ObservedValue: dim, Threshold: threshold, SampleSize: &sample})
		}
	}
	if nonNullValues == 0 {
		e.addFinding("expectation_unavailable", "expectation", "warning", exp.Field, exp.Field, "",
			fmt.Sprintf("embedding field %q has no vector values", exp.Field), nil, nil, nil)
		return true
	}
	status := "ok"
	if violation || invalid {
		status = "breaking"
	}
	e.addMetric(client.ContractMetric{
		Name: "embeddingDimensionality", Kind: "count", Field: exp.Field, Current: firstDim,
		Threshold: new(float64(minDim)), Status: status,
	})
	return false
}

type modelEvaluationMetrics struct {
	samples   int
	accuracy  float64
	precision float64
	recall    float64
	f1        float64
}

func modelLabel(rec *rawRecord, field string) (string, bool) {
	present, isNull := recordFieldNull(rec, field)
	if !present || isNull {
		return "", false
	}
	val, _ := recordFieldValue(rec, field)
	return strings.TrimSpace(scalarString(val)), true
}

func computeModelEvaluationMetrics(records []rawRecord, expectedField, predictedField string) (modelEvaluationMetrics, bool) {
	var out modelEvaluationMetrics
	labels := map[string]bool{}
	type pair struct{ expected, predicted string }
	pairs := make([]pair, 0, len(records))
	for i := range records {
		rec := &records[i]
		expected, eok := modelLabel(rec, expectedField)
		predicted, pok := modelLabel(rec, predictedField)
		if !eok || !pok {
			continue
		}
		if expected == "" && predicted == "" {
			continue
		}
		pairs = append(pairs, pair{expected: expected, predicted: predicted})
		labels[expected] = true
		labels[predicted] = true
	}
	if len(pairs) == 0 {
		return out, false
	}
	labelNames := make([]string, 0, len(labels))
	for l := range labels {
		labelNames = append(labelNames, l)
	}
	sort.Strings(labelNames)
	correct := 0
	for _, p := range pairs {
		if p.expected == p.predicted {
			correct++
		}
	}
	out.samples = len(pairs)
	out.accuracy = float64(correct) / float64(len(pairs))
	var sumPrecision, sumRecall, sumF1 float64
	for _, label := range labelNames {
		var tp, fp, fn int
		for _, p := range pairs {
			switch {
			case p.expected == label && p.predicted == label:
				tp++
			case p.expected != label && p.predicted == label:
				fp++
			case p.expected == label && p.predicted != label:
				fn++
			}
		}
		precision := 0.0
		if tp+fp > 0 {
			precision = float64(tp) / float64(tp+fp)
		}
		recall := 0.0
		if tp+fn > 0 {
			recall = float64(tp) / float64(tp+fn)
		}
		f1 := 0.0
		if precision+recall > 0 {
			f1 = 2 * precision * recall / (precision + recall)
		}
		sumPrecision += precision
		sumRecall += recall
		sumF1 += f1
	}
	if len(labelNames) > 0 {
		n := float64(len(labelNames))
		out.precision = sumPrecision / n
		out.recall = sumRecall / n
		out.f1 = sumF1 / n
	}
	return out, true
}

func (e *evaluator) evaluateFreshness(fr *client.ContractFreshness, records []rawRecord) {
	if fr.Field == "" {
		e.addFinding("expectation_unavailable", "expectation", "warning", "freshness", "", "",
			"freshness expectation has no field", nil, nil, nil)
		return
	}
	var latest time.Time
	found := false
	for _, rec := range records {
		raw, ok := rec.Raw[fr.Field]
		if !ok || raw == nil {
			continue
		}
		val := raw
		if cv, ok := rec.Coerced[fr.Field]; ok {
			val = cv
		}
		var t time.Time
		switch x := val.(type) {
		case time.Time:
			t = x
		case string:
			parsed, err := parseTimestampValue(x, "micros", "UTC")
			if err != nil {
				continue
			}
			t = parsed
		default:
			if n, ok := numericValue(val); ok {
				t = epochToTime(n, "micros")
			} else {
				continue
			}
		}
		if !found || t.After(latest) {
			latest = t
			found = true
		}
	}
	if !found {
		e.addFinding("expectation_freshness_failed", "expectation", "breaking", fr.Field, fr.Field, "",
			fmt.Sprintf("freshness field %q has no timestamp values", fr.Field), nil, nil, nil)
		return
	}
	ref := e.in.CommitTime
	if fr.RelativeTo == "evaluationTime" || ref.IsZero() {
		ref = e.now
	}
	if fr.MaxFutureSkew != "" && fr.MaxFutureSkew != "0" {
		if skew, err := time.ParseDuration(fr.MaxFutureSkew); err == nil {
			if latest.Sub(ref) > skew {
				e.addFinding("expectation_freshness_failed", "expectation", "breaking", fr.Field, fr.Field, "",
					fmt.Sprintf("field %q is newer than evaluation reference by more than maxFutureSkew", fr.Field),
					skew.String(), latest.Sub(ref).String(), nil)
			}
		}
	}
	if fr.MaxAge != "" && fr.MaxAge != "0" {
		if maxAge, err := time.ParseDuration(fr.MaxAge); err == nil {
			if ref.Sub(latest) > maxAge {
				e.addFinding("expectation_freshness_failed", "expectation", "breaking", fr.Field, fr.Field, "",
					fmt.Sprintf("field %q is older than maxAge %s", fr.Field, maxAge),
					maxAge.String(), ref.Sub(latest).String(),
					&client.ContractFindingEvidence{Metric: "freshness", BaselineValue: ref.Format(time.RFC3339Nano), ObservedValue: latest.Format(time.RFC3339Nano)})
			}
		}
	}
}

// ---- drift ----

func driftRequired(doc *client.DatasetContract) bool {
	if doc.Quality == nil {
		return false
	}
	for _, r := range doc.Quality.Required {
		if r == "drift" {
			return true
		}
	}
	return false
}

func (e *evaluator) evaluateDrift(doc *client.DatasetContract, records []rawRecord, profile *client.ContractProfile, observed map[string]string, order []string) string {
	policy := doc.Expectations.Drift
	if policy == nil || (policy.Enabled != nil && !*policy.Enabled) {
		return "skipped"
	}
	baselineMode := policy.Baseline
	if baselineMode == "" {
		baselineMode = "previous-revision"
	}
	if baselineMode == "none" {
		return "skipped"
	}
	if e.in.BaselineRevision == nil {
		e.addGap("baseline_unavailable", "revision", "no readable baseline revision is available for drift evaluation")
		e.addFinding("drift_baseline_unavailable", "drift", "warning", "baseline", "", "",
			"drift baseline is unavailable; current contract conformance was still evaluated", baselineMode, nil, nil)
		return ""
	}
	_, baseOrder, baseRecords, baseTruncated, err := parseNeutralFiles(doc.Format, e.in.BaselineRevision.Files)
	if err != nil {
		e.addGap("baseline_unavailable", "revision", "baseline revision could not be read: "+err.Error())
		e.addFinding("drift_baseline_unavailable", "drift", "warning", "baseline", "", "",
			"drift baseline is unreadable", nil, err.Error(), nil)
		return ""
	}
	if baseTruncated {
		e.truncated = true
		e.addGap("evaluation_truncated", "baseline", "baseline profiling was truncated")
	}
	baseObserved, _ := observedSchema(baseRecords, baseOrder)
	baseProfile := buildProfile(baseRecords, doc.Schema, baseOrder, &baseTruncated)
	if profile == nil {
		profile = buildProfile(records, doc.Schema, order, &e.truncated)
	}
	baseCommit := e.in.BaselineRevision.Revision.Commit

	schemaPolicy := policy.Schema
	allowAdded := schemaPolicy != nil && ptrBool(schemaPolicy.AllowAddedFields)
	allowRemoved := schemaPolicy != nil && ptrBool(schemaPolicy.AllowRemovedFields)
	allowType := schemaPolicy != nil && ptrBool(schemaPolicy.AllowTypeChanges)
	maxSeverity := "warning"
	if schemaPolicy != nil && schemaPolicy.MaxSeverity != "" {
		maxSeverity = schemaPolicy.MaxSeverity
	}
	if schemaPolicy == nil || schemaPolicy.Enabled == nil || *schemaPolicy.Enabled {
		names := make([]string, 0, len(observed)+len(baseObserved))
		seen := map[string]bool{}
		for n := range observed {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		for n := range baseObserved {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			ct, cok := observed[name]
			bt, bok := baseObserved[name]
			switch {
			case cok && !bok:
				if !allowAdded {
					e.addFinding("drift_schema_added_field", "drift", maxSeverity, name, name, "",
						fmt.Sprintf("field %q was added compared with baseline", name), nil, ct, nil)
				}
			case !cok && bok:
				if !allowRemoved {
					e.addFinding("drift_schema_removed_field", "drift", maxSeverity, name, name, "",
						fmt.Sprintf("field %q was removed compared with baseline", name), bt, nil, nil)
				}
			case cok && bok && ct != bt && !allowType:
				e.addFinding("drift_schema_type_changed", "drift", maxSeverity, name, name, "",
					fmt.Sprintf("field %q type changed from %s to %s compared with baseline", name, bt, ct), bt, ct, nil)
			}
		}
	}

	dist := policy.Distribution
	if dist == nil || dist.Enabled == nil || *dist.Enabled {
		nullThreshold := 0.2
		distinctThreshold := 0.2
		meanThreshold := 0.5
		psiThreshold := 0.25
		if dist != nil {
			if dist.MaxNullRatioDelta != nil {
				nullThreshold = *dist.MaxNullRatioDelta
			}
			if dist.MaxDistinctRatioDelta != nil {
				distinctThreshold = *dist.MaxDistinctRatioDelta
			}
			if dist.MaxMeanShiftRatio != nil {
				meanThreshold = *dist.MaxMeanShiftRatio
			}
			if dist.MaxPSI != nil {
				psiThreshold = *dist.MaxPSI
			}
		}
		baseByField := map[string]client.ContractFieldProfile{}
		for _, fp := range baseProfile.Fields {
			baseByField[fp.Name] = fp
		}
		curByField := map[string]client.ContractFieldProfile{}
		for _, fp := range profile.Fields {
			curByField[fp.Name] = fp
		}
		fieldNames := make([]string, 0, len(curByField))
		for n := range curByField {
			fieldNames = append(fieldNames, n)
		}
		sort.Strings(fieldNames)
		for _, name := range fieldNames {
			cur := curByField[name]
			base, ok := baseByField[name]
			if !ok {
				continue
			}
			// Null ratio delta.
			if nullThreshold > 0 && cur.NullRatio != nil && base.NullRatio != nil {
				delta := math.Abs(*cur.NullRatio - *base.NullRatio)
				status := "ok"
				if delta > nullThreshold {
					status = "warning"
					e.addFinding("drift_null_ratio_changed", "drift", "warning", name, name, "",
						fmt.Sprintf("field %q null ratio changed by %.4f (threshold %.4f)", name, delta, nullThreshold),
						*base.NullRatio, *cur.NullRatio,
						&client.ContractFindingEvidence{BaselineCommit: baseCommit, Metric: "nullRatio", BaselineValue: *base.NullRatio, ObservedValue: *cur.NullRatio, Threshold: &nullThreshold})
				}
				d := delta
				e.addMetric(client.ContractMetric{Name: "nullRatio", Kind: "delta", Field: name, Baseline: *base.NullRatio, Current: *cur.NullRatio, Delta: &d, Threshold: &nullThreshold, Status: status})
			}
			// Distinct ratio delta.
			if distinctThreshold > 0 {
				var bRatio, cRatio float64
				if len(baseRecords) > 0 {
					bRatio = float64(base.DistinctCount) / float64(len(baseRecords))
				}
				if len(records) > 0 {
					cRatio = float64(cur.DistinctCount) / float64(len(records))
				}
				delta := math.Abs(cRatio - bRatio)
				status := "ok"
				if delta > distinctThreshold {
					status = "warning"
					e.addFinding("drift_distinct_ratio_changed", "drift", "warning", name, name, "",
						fmt.Sprintf("field %q distinct ratio changed by %.4f (threshold %.4f)", name, delta, distinctThreshold),
						bRatio, cRatio,
						&client.ContractFindingEvidence{BaselineCommit: baseCommit, Metric: "distinctRatio", BaselineValue: bRatio, ObservedValue: cRatio, Threshold: &distinctThreshold})
				}
				d := delta
				e.addMetric(client.ContractMetric{Name: "distinctRatio", Kind: "delta", Field: name, Baseline: bRatio, Current: cRatio, Delta: &d, Threshold: &distinctThreshold, Status: status})
			}
			// Mean shift.
			if meanThreshold > 0 {
				bm, bok := numericValue(base.Mean)
				cm, cok := numericValue(cur.Mean)
				if bok && cok {
					denom := math.Abs(bm)
					if denom < 1e-9 {
						denom = 1
					}
					shift := math.Abs(cm-bm) / denom
					status := "ok"
					if shift > meanThreshold {
						status = "warning"
						e.addFinding("drift_mean_shift", "drift", "warning", name, name, "",
							fmt.Sprintf("field %q mean shifted by ratio %.4f (threshold %.4f)", name, shift, meanThreshold),
							bm, cm,
							&client.ContractFindingEvidence{BaselineCommit: baseCommit, Metric: "meanShiftRatio", BaselineValue: bm, ObservedValue: cm, Threshold: &meanThreshold})
					}
					d := shift
					e.addMetric(client.ContractMetric{Name: "mean", Kind: "mean", Field: name, Baseline: bm, Current: cm, Delta: &d, Threshold: &meanThreshold, Status: status})
				}
			}
		}
		// PSI for requested categorical and numeric fields.
		if psiThreshold > 0 && dist != nil {
			for _, name := range dist.CategoricalFields {
				psi := computePSI(categoricalDistribution(baseRecords, name), categoricalDistribution(records, name), true)
				status := "ok"
				if psi > psiThreshold {
					status = "warning"
					e.addFinding("drift_distribution_shift", "drift", "warning", name, name, "",
						fmt.Sprintf("field %q categorical distribution shifted (PSI %.4f > %.4f)", name, psi, psiThreshold),
						nil, psi,
						&client.ContractFindingEvidence{BaselineCommit: baseCommit, Metric: "psi", ObservedValue: psi, Threshold: &psiThreshold})
				}
				d := psi
				e.addMetric(client.ContractMetric{Name: "psi", Kind: "psi", Field: name, Delta: &d, Threshold: &psiThreshold, Status: status})
			}
			for _, name := range dist.NumericFields {
				baseVals := numericValues(baseRecords, name)
				curVals := numericValues(records, name)
				psi := computeNumericPSI(baseVals, curVals)
				status := "ok"
				if psi > psiThreshold {
					status = "warning"
					e.addFinding("drift_distribution_shift", "drift", "warning", name, name, "",
						fmt.Sprintf("field %q numeric distribution shifted (PSI %.4f > %.4f)", name, psi, psiThreshold),
						nil, psi,
						&client.ContractFindingEvidence{BaselineCommit: baseCommit, Metric: "psi", ObservedValue: psi, Threshold: &psiThreshold})
				}
				d := psi
				e.addMetric(client.ContractMetric{Name: "psi", Kind: "psi", Field: name, Delta: &d, Threshold: &psiThreshold, Status: status})
			}
		}
	}
	return ""
}

func parseNeutralFiles(format client.ContractFormat, files []FileSource) ([]parsedFile, []string, []rawRecord, bool, error) {
	selected := append([]FileSource(nil), files...)
	sort.Slice(selected, func(i, j int) bool { return selected[i].Path < selected[j].Path })
	if len(selected) > defaultMaxFiles {
		selected = selected[:defaultMaxFiles]
	}
	var allRecords []rawRecord
	var order []string
	var parsed []parsedFile
	truncated := false
	for _, f := range selected {
		data, err := f.Read()
		if err != nil {
			continue
		}
		decoded, terr := decodeText(data, format.Encoding)
		if terr != nil {
			continue
		}
		var recs []rawRecord
		var fileOrder []string
		switch format.Type {
		case "csv", "tsv":
			r, ord, perr := parseDelimited(format, nil, f.Path, decoded, defaultMaxRecords-len(allRecords))
			if perr != nil {
				continue
			}
			recs, fileOrder = r, ord
		case "json", "jsonl":
			r, ord, perr := parseJSONRecords(format.Type, f.Path, decoded, defaultMaxRecords-len(allRecords))
			if perr != nil {
				continue
			}
			recs, fileOrder = r, ord
		default:
			continue
		}
		if len(allRecords)+len(recs) > defaultMaxRecords {
			truncated = true
			recs = recs[:defaultMaxRecords-len(allRecords)]
		}
		for _, fld := range fileOrder {
			if !containsString(order, fld) {
				order = append(order, fld)
			}
		}
		allRecords = append(allRecords, recs...)
		parsed = append(parsed, parsedFile{Path: f.Path, Size: f.Size, Records: recs, FieldOrder: fileOrder})
	}
	return parsed, order, allRecords, truncated, nil
}

func categoricalDistribution(records []rawRecord, field string) map[string]float64 {
	counts := map[string]int{}
	total := 0
	for _, rec := range records {
		raw, ok := rec.Raw[field]
		if !ok || raw == nil {
			continue
		}
		val := raw
		if rec.Coerced != nil {
			if cv, ok := rec.Coerced[field]; ok {
				val = cv
			}
		}
		counts[valueKey(val)]++
		total++
	}
	out := map[string]float64{}
	if total == 0 {
		return out
	}
	for k, n := range counts {
		out[k] = float64(n) / float64(total)
	}
	return out
}

func numericValues(records []rawRecord, field string) []float64 {
	var out []float64
	for _, rec := range records {
		raw, ok := rec.Raw[field]
		if !ok || raw == nil {
			continue
		}
		val := raw
		if rec.Coerced != nil {
			if cv, ok := rec.Coerced[field]; ok {
				val = cv
			}
		}
		if n, ok := numericValue(val); ok {
			out = append(out, n)
		}
	}
	return out
}

func computePSI(base, cur map[string]float64, categorical bool) float64 {
	if len(base) == 0 && len(cur) == 0 {
		return 0
	}
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range cur {
		keys[k] = true
	}
	const eps = 1e-6
	orderedKeys := make([]string, 0, len(keys))
	for k := range keys {
		orderedKeys = append(orderedKeys, k)
	}
	sort.Strings(orderedKeys)
	var psi float64
	for _, k := range orderedKeys {
		b := base[k]
		c := cur[k]
		if categorical {
			b += eps
			c += eps
		}
		if b > 0 && c > 0 {
			psi += (c - b) * math.Log(c/b)
		} else if b > 0 {
			psi += b * 4
		} else if c > 0 {
			psi += c * 4
		}
	}
	return psi
}

func computeNumericPSI(base, cur []float64) float64 {
	if len(base) == 0 && len(cur) == 0 {
		return 0
	}
	minV, maxV := math.Inf(1), math.Inf(-1)
	for _, v := range base {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	for _, v := range cur {
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	const bins = 10
	baseHist := make([]float64, bins)
	curHist := make([]float64, bins)
	if maxV == minV {
		if len(base) > 0 {
			baseHist[0] = 1
		}
		if len(cur) > 0 {
			curHist[0] = 1
		}
	} else {
		binOf := func(v float64) int {
			idx := int((v - minV) / (maxV - minV) * bins)
			if idx < 0 {
				idx = 0
			}
			if idx >= bins {
				idx = bins - 1
			}
			return idx
		}
		for _, v := range base {
			baseHist[binOf(v)] += 1 / float64(len(base))
		}
		for _, v := range cur {
			curHist[binOf(v)] += 1 / float64(len(cur))
		}
	}
	baseDist := map[string]float64{}
	curDist := map[string]float64{}
	for i := range bins {
		key := strconv.Itoa(i)
		baseDist[key] = baseHist[i]
		curDist[key] = curHist[i]
	}
	const eps = 1e-6
	var psi float64
	for i := range bins {
		b := baseHist[i] + eps
		c := curHist[i] + eps
		psi += (c - b) * math.Log(c/b)
	}
	return psi
}

// ---- shared helpers ----

func requiredFamilies(q *client.ContractQuality) map[string]bool {
	out := map[string]bool{}
	if q != nil && len(q.Required) > 0 {
		for _, r := range q.Required {
			out[r] = true
		}
		return out
	}
	for _, r := range []string{"format", "schema", "compatibility", "expectations"} {
		out[r] = true
	}
	return out
}

func checkResult(kind, status string, required bool, findings int) client.ContractCheckResult {
	return client.ContractCheckResult{Kind: kind, Status: status, Required: required, Findings: findings}
}

func checkSummary(c client.ContractCheckResult, a, b int) string {
	return fmt.Sprintf("%s %s (findings=%d)", c.Kind, c.Status, c.Findings)
}

func countKind(findings []client.ContractFinding, kind string) int {
	n := 0
	for _, f := range findings {
		if f.Kind == kind {
			n++
		}
	}
	return n
}

func checkForKind(checks []client.ContractCheckResult, kind string) client.ContractCheckResult {
	want := kind
	if kind == "expectation" {
		want = "expectations"
	}
	for _, c := range checks {
		if c.Kind == want {
			return c
		}
	}
	return client.ContractCheckResult{}
}
