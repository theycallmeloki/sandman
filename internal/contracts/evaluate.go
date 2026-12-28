package contracts

// Deterministic, bounded dataset contract evaluator (ADR 0011). Evaluation
// reads immutable file content supplied by the caller, validates format and
// schema conformance, contract compatibility, expectations, and optional
// revision/contract drift, and returns a schema-version-1 drift report. It
// never modifies files, refs, or control-plane state.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

func Evaluate(in Input) client.ContractReport {
	if in.Contract == nil {
		return unavailableReport(in)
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
	formatStatus := resolveFormatStatus(ev, formatFindingsStart, formatUnavailable, len(selected))

	// ---- schema check ----
	schemaFindingsStart := len(ev.findings)
	schemaStatus := schemaStatusBeforeValidation(doc, len(selected), formatUnavailable, schemaUnavailable, len(records))
	var currentProfile *client.ContractProfile
	var currentObserved map[string]string
	var currentObservedOrder []string
	if schemaStatus == "passed" {
		ev.validateSchemaRecords(doc.Schema, records)
		currentObserved, currentObservedOrder = observedSchema(records, fileFieldOrder)
		currentProfile = buildProfile(records, doc.Schema, fileFieldOrder, &ev.truncated)
		currentProfile.Files = len(fileProfiles)
		currentProfile.Bytes = bytesRead
	}
	schemaStatus = resolveSchemaStatus(ev, schemaFindingsStart, schemaStatus)

	// ---- compatibility check ----
	compatFindingsStart := len(ev.findings)
	compatStatus := ev.evaluateCompatibility(doc)
	compatStatus, compatFindings := resolveCompatibilityStatus(ev, compatFindingsStart, compatStatus, doc)

	// ---- expectations check ----
	expFindingsStart := len(ev.findings)
	expStatus := ev.evaluateExpectations(doc, selected, totalSelectedBytes, records, currentProfile, fileProfiles)
	expStatus, expFindings := resolveExpectationStatus(ev, expFindingsStart, expStatus)

	// ---- drift check ----
	driftFindingsStart := len(ev.findings)
	driftStatus := ev.evaluateDrift(doc, records, currentProfile, currentObserved, currentObservedOrder)
	driftStatus, driftFindings := resolveDriftStatus(ev, driftFindingsStart, driftStatus, doc)

	checks := constructChecks(ev, doc, reportCheckState{
		formatStatus:        formatStatus,
		schemaStatus:        schemaStatus,
		compatibilityStatus: compatStatus,
		expectationStatus:   expStatus,
		driftStatus:         driftStatus,
		compatibilityCount:  compatFindings,
		expectationCount:    expFindings,
		driftCount:          driftFindings,
		selectedFiles:       len(selected),
		records:             len(records),
	})
	outcome := resolveOutcome(ev, checks)
	return constructReport(in, now, ev, checks, outcome, currentProfile)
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
		var allowed bool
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
