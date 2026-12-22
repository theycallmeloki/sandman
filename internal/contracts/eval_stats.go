package contracts

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// ---- distribution statistics ----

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

// ---- distribution and drift metrics ----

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
