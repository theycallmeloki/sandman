package main

// Promotion plan helpers: datum counts, quality contract projection, watch
// matching, downstream impact, delivery preview, and deterministic
// normalization used by the read-only promotion plan.

import (
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func promotionDatumCounts(rec *jobRec) client.PromotionDatumCounts {
	counts := client.PromotionDatumCounts{
		Processed: rec.Processed,
		Recovered: rec.Recovered,
		Failed:    rec.Failed,
		Skipped:   rec.Skipped,
	}
	ids := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			ids[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			ids[id] = true
		}
	}
	counts.Total = len(ids)
	if counts.Total == 0 {
		counts.Total = counts.Processed + counts.Recovered + counts.Failed + counts.Skipped
	}
	if counts.Processed+counts.Recovered+counts.Failed+counts.Skipped == 0 {
		for id := range ids {
			outcome := rec.DatumStates[id]
			if outcome == "" {
				outcome = rec.DatumResults[id].Outcome
			}
			switch outcome {
			case stateSuccess:
				counts.Processed++
			case stateRecovered:
				counts.Recovered++
			case stateFailure, stateFailed:
				counts.Failed++
			case stateSkipped:
				counts.Skipped++
			}
		}
	}
	return counts
}

func promotionProducerPartialOutput(rec *jobRec) bool {
	if rec == nil || rec.OutputCommit == "" {
		return false
	}
	// Killed/abandoned outputs are all-or-nothing empty, and a terminal
	// failure without any failed datum (for example a quality rejection of a
	// fully processed revision) is not partial datum output.
	if rec.State != stateFailure {
		return false
	}
	counts := promotionDatumCounts(rec)
	if counts.Processed+counts.Recovered == 0 {
		return false
	}
	return counts.Failed > 0
}

func promotionQualityContractToQualityContract(c *client.PromotionQualityContract) *quality.Contract {
	if c == nil {
		return nil
	}
	return &quality.Contract{
		SchemaVersion:        c.SchemaVersion,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
	}
}

func promotionQualityContract(c *quality.Contract) *client.PromotionQualityContract {
	if c == nil {
		return nil
	}
	return &client.PromotionQualityContract{
		SchemaVersion:        c.SchemaVersion,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
		DatasetContract:      qualityDatasetContractClient(c.DatasetContract),
	}
}

func qualityDatasetContractClient(ev *quality.DatasetContractEvidence) *client.QualityDatasetContract {
	if ev == nil {
		return nil
	}
	return &client.QualityDatasetContract{
		Name: ev.Name, Version: ev.Version, Hash: ev.Hash,
		BindingSource: ev.BindingSource, Enforcement: ev.Enforcement,
		Outcome: ev.Outcome, EvaluationID: ev.EvaluationID,
		ReportPath: ev.ReportPath, Findings: ev.Findings,
	}
}

// ---- downstream impact and delivery preview ----

type promotionWatch struct {
	key         string
	repo        string
	branch      string
	sizeTrigger bool
}

func promotionPipelineWatches(in *client.Input) []promotionWatch {
	leaves := inputLeaves(in)
	out := []promotionWatch{}
	for _, leaf := range leaves {
		if leaf.Input.Repo == "" {
			continue
		}
		branch := inputBranch(leaf.Input)
		isSizeTrigger := leaf.Input.Trigger != nil && leaf.Input.Trigger.SizeBytes > 0
		if !isSizeTrigger {
			out = append(out, promotionWatch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      branch,
				sizeTrigger: false,
			})
			continue
		}
		watched := leaf.Input.Trigger.Branch
		if watched == "" {
			watched = branch
		}
		if watched == branch {
			// A directly configured size trigger watching this branch:
			// commits accumulate bytes and only create a job when a
			// threshold unit fires.
			out = append(out, promotionWatch{
				key:         leaf.Key,
				repo:        leaf.Input.Repo,
				branch:      watched,
				sizeTrigger: true,
			})
			continue
		}
		// Saved pipelines keep the trigger's accumulation branch as the
		// leaf's Branch and the watched branch in Trigger.Branch. The
		// accumulation branch is a normal subscription; the watched branch
		// only accumulates bytes.
		out = append(out,
			promotionWatch{key: leaf.Key, repo: leaf.Input.Repo, branch: branch, sizeTrigger: false},
			promotionWatch{key: leaf.Key, repo: leaf.Input.Repo, branch: watched, sizeTrigger: true},
		)
	}
	return out
}

func promotionMatchWatches(watches []promotionWatch, repo, branch string) []promotionWatch {
	out := []promotionWatch{}
	for _, w := range watches {
		if w.repo == repo && w.branch == branch {
			out = append(out, w)
		}
	}
	return out
}

func promotionUniqueKeys(watches []promotionWatch) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, w := range watches {
		if w.key == "" || seen[w.key] {
			continue
		}
		seen[w.key] = true
		out = append(out, w.key)
	}
	sort.Strings(out)
	return out
}

func promotionEntryReason(info client.PipelineInfo, watches []promotionWatch) (bool, string) {
	if info.Stopped {
		return false, "pipeline is stopped"
	}
	if info.State == stateFailure || info.State == stateCrashed {
		return false, "pipeline is not running (state: " + info.State + ")"
	}
	if info.Service != nil {
		return false, "service pipeline does not trigger per commit"
	}
	hasNonSize := false
	for _, w := range watches {
		if !w.sizeTrigger {
			hasNonSize = true
			break
		}
	}
	if !hasNonSize {
		return false, "size-trigger input accumulates bytes and only creates a job when a threshold unit fires"
	}
	return true, ""
}

func (d *daemon) promotionDownstream(destRepo, destBranch, gateReason string) ([]client.PromotionDownstreamEntry, client.PromotionDownstreamSummary, *promotionAPIError) {
	summary := client.PromotionDownstreamSummary{}
	infos, err := d.listPipelinesFiltered(nil, "", true)
	if err != nil {
		return nil, summary, promotionErr(500, "internal_error", "list pipelines: %v", err)
	}
	byName := map[string]client.PipelineInfo{}
	watches := map[string][]promotionWatch{}
	names := []string{}
	for _, info := range infos {
		if info.Input == nil {
			continue
		}
		byName[info.Name] = info
		watches[info.Name] = promotionPipelineWatches(info.Input)
		names = append(names, info.Name)
	}
	sort.Strings(names)

	type entryState struct {
		role    string
		hop     int
		repo    string
		branch  string
		watches []promotionWatch
	}
	entries := map[string]*entryState{}
	for _, name := range names {
		matched := promotionMatchWatches(watches[name], destRepo, destBranch)
		if len(matched) == 0 {
			continue
		}
		entries[name] = &entryState{
			role:    "direct",
			hop:     0,
			repo:    destRepo,
			branch:  destBranch,
			watches: matched,
		}
	}

	// Shortest-hop propagation through each affected pipeline's output
	// repository (named after the pipeline) and output branch.
	for changed := true; changed; {
		changed = false
		upstreams := make([]string, 0, len(entries))
		for name := range entries {
			upstreams = append(upstreams, name)
		}
		sort.Slice(upstreams, func(i, j int) bool {
			if entries[upstreams[i]].hop != entries[upstreams[j]].hop {
				return entries[upstreams[i]].hop < entries[upstreams[j]].hop
			}
			return upstreams[i] < upstreams[j]
		})
		for _, upName := range upstreams {
			up := entries[upName]
			outBranch := byName[upName].OutputBranch
			if outBranch == "" {
				outBranch = store.DefaultBranch
			}
			for _, name := range names {
				if name == upName {
					continue
				}
				matched := promotionMatchWatches(watches[name], upName, outBranch)
				if len(matched) == 0 {
					continue
				}
				newHop := up.hop + 1
				cur := entries[name]
				if cur != nil && cur.role == "direct" {
					continue
				}
				if cur == nil || newHop < cur.hop {
					entries[name] = &entryState{
						role:    "downstream",
						hop:     newHop,
						repo:    upName,
						branch:  outBranch,
						watches: matched,
					}
					changed = true
					continue
				}
				if newHop == cur.hop {
					before := len(cur.watches)
					for _, w := range matched {
						dup := false
						for _, existing := range cur.watches {
							if existing == w {
								dup = true
								break
							}
						}
						if !dup {
							cur.watches = append(cur.watches, w)
						}
					}
					if upName < cur.repo || (upName == cur.repo && outBranch < cur.branch) {
						cur.repo, cur.branch = upName, outBranch
					}
					if len(cur.watches) != before {
						changed = true
					}
				}
			}
		}
	}

	out := make([]client.PromotionDownstreamEntry, 0, len(entries))
	entryNames := make([]string, 0, len(entries))
	for name := range entries {
		entryNames = append(entryNames, name)
	}
	sort.Slice(entryNames, func(i, j int) bool {
		a, b := entries[entryNames[i]], entries[entryNames[j]]
		if a.role != b.role {
			return a.role < b.role
		}
		if a.hop != b.hop {
			return a.hop < b.hop
		}
		return entryNames[i] < entryNames[j]
	})
	for _, name := range entryNames {
		st := entries[name]
		info := byName[name]
		willTrigger := false
		reason := ""
		if gateReason != "" {
			reason = gateReason
		} else {
			willTrigger, reason = promotionEntryReason(info, st.watches)
		}
		inputKeys := []string{}
		if st.role == "direct" {
			inputKeys = promotionUniqueKeys(st.watches)
		}
		estimated := 0
		if willTrigger {
			estimated = 1
		}
		out = append(out, client.PromotionDownstreamEntry{
			Pipeline:      name,
			Role:          st.role,
			Hop:           st.hop,
			Repo:          st.repo,
			Branch:        st.branch,
			State:         info.State,
			Stopped:       info.Stopped,
			WillTrigger:   willTrigger,
			Reason:        reason,
			InputKeys:     inputKeys,
			EstimatedJobs: estimated,
		})
		if st.role == "direct" {
			summary.Direct++
		} else {
			summary.Downstream++
		}
		if willTrigger {
			summary.WillTrigger++
			summary.EstimatedJobs++
		}
	}
	return out, summary, nil
}

func (d *daemon) promotionDeliveryPreview(repo, branch, resultRevision string, noChanges bool) client.PromotionDelivery {
	key := publicationKey(repo, branch, resultRevision)
	rec, existing := d.loadCommitDelivery(key)
	preview := client.PromotionDelivery{
		Key:      key,
		Existing: existing,
		Action:   "none",
	}
	if existing {
		preview.ExistingState = rec.State
	}
	if noChanges {
		preview.Notify = false
		preview.Action = "none"
		preview.Reason = "no-op promotion does not notify downstream"
		return preview
	}
	if !existing {
		preview.Notify = true
		preview.Action = "create"
		return preview
	}
	switch rec.State {
	case deliveryDelivered:
		preview.Notify = false
		preview.Action = "already_delivered"
		preview.Reason = "delivery already delivered for this revision"
	case deliverySuppressed:
		preview.Notify = true
		preview.Action = "promote"
	case deliveryPending, deliveryDelivering:
		if rec.Notify {
			preview.Notify = true
			preview.Action = "resume"
		} else {
			preview.Notify = true
			preview.Action = "promote"
		}
	default:
		// Legacy/never-started record: Promoted() makes it pending+notify.
		preview.Notify = true
		preview.Action = "promote"
	}
	return preview
}

// ---- deterministic normalization helpers ----

func promotionNormalizeGaps(gaps []client.PromotionGap) []client.PromotionGap {
	seen := map[string]bool{}
	out := make([]client.PromotionGap, 0, len(gaps))
	for _, g := range gaps {
		key := g.Item + "\x00" + g.ID + "\x00" + g.Pipeline + "\x00" + g.Reason
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Item != b.Item {
			return a.Item < b.Item
		}
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		return a.Reason < b.Reason
	})
	return out
}

func promotionNormalizeBlocking(blocking []client.PromotionBlocking) []client.PromotionBlocking {
	out := make([]client.PromotionBlocking, 0, len(blocking))
	for _, b := range blocking {
		if len(b.CheckIDs) > 0 {
			sorted := append([]string{}, b.CheckIDs...)
			sort.Strings(sorted)
			b.CheckIDs = sorted
		}
		if len(b.Reasons) > 0 {
			sorted := append([]string{}, b.Reasons...)
			sort.Strings(sorted)
			b.Reasons = sorted
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func promotionNormalizeStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func promotionBoundReason(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	const maxReasonBytes = 512
	if len(s) <= maxReasonBytes {
		return s
	}
	cut := maxReasonBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}
