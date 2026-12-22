package contracts

import (
	"fmt"
	"math"
	"sort"

	"sandman/client"
)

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
