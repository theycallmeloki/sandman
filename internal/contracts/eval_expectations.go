package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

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
