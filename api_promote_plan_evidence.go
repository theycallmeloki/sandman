package main

// Promotion plan evidence resolution: source ancestry, content-addressed view
// blobs, open destination commits, provenance, and validation checks. Every
// operation here is read-only.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/disposition"
	"sandman/internal/promotion"
	"sandman/internal/provenance"
	"sandman/internal/quality"
	"sandman/internal/store"
)

// ---- evidence and diff ----

func (d *daemon) promotionAncestryGaps(rec *store.CommitRec) []client.PromotionGap {
	gaps := []client.PromotionGap{}
	seen := map[string]bool{rec.ID: true}
	for cur := rec; cur != nil; {
		if cur.Empty {
			break
		}
		parentID := cur.ParentID
		if parentID == "" {
			break
		}
		if seen[parentID] {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "commit ancestry contains a cycle"})
			break
		}
		parent, err := d.store.LoadCommit(cur.Repo, parentID)
		if err != nil {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not readable"})
			break
		}
		if parent.Repo != "" && cur.Repo != "" && parent.Repo != cur.Repo {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit belongs to another repository"})
			break
		}
		if !parent.Finished {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not finished"})
		}
		seen[parentID] = true
		cur = parent
	}
	return gaps
}

// promotionViewFiles resolves rec's view and verifies every referenced blob
// (readable, size-matching, content-addressed) while computing cached
// content hashes used by the diff. role prefixes gap items ("source_blob"
// or "base_blob").
func (d *daemon) promotionViewFiles(rec *store.CommitRec, role string) (map[string]promotionFile, []client.PromotionGap) {
	out := map[string]promotionFile{}
	view, err := d.store.ResolveViewByID(rec.ID)
	if err != nil {
		return out, []client.PromotionGap{{
			Item:   role + "_view",
			ID:     rec.ID,
			Reason: "resolved view is unavailable",
		}}
	}
	gaps := []client.PromotionGap{}
	for path, entry := range view {
		h := sha256.New()
		var total uint64
		broken := false
		for _, part := range entry.Parts() {
			if part.Overwrite {
				h = sha256.New()
				total = 0
			}
			b, err := d.store.ReadBlob(part.SHA)
			if err != nil {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob is not readable",
				})
				broken = true
				continue
			}
			if uint64(len(b)) != part.Size {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob size does not match the content-addressed record",
				})
				broken = true
				continue
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != part.SHA {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob content does not match its content address",
				})
				broken = true
				continue
			}
			_, _ = h.Write(b)
			total += part.Size
		}
		if broken {
			continue
		}
		out[path] = promotionFile{hash: hex.EncodeToString(h.Sum(nil)), size: total}
	}
	return out, promotionNormalizeGaps(gaps)
}

func promotionBuildDiff(base, head map[string]promotionFile, baseRevision, headRevision string, maxFiles int) client.PromotionDiff {
	diff := client.PromotionDiff{
		BaseRevision: baseRevision,
		HeadRevision: headRevision,
		Files:        []client.PromotionDiffFile{},
	}
	for _, f := range base {
		diff.BaseBytes += f.size
	}
	for _, f := range head {
		diff.HeadBytes += f.size
	}
	diff.DeltaBytes = int64(diff.HeadBytes) - int64(diff.BaseBytes)

	pathSet := make(map[string]struct{}, len(base)+len(head))
	for p := range base {
		pathSet[p] = struct{}{}
	}
	for p := range head {
		pathSet[p] = struct{}{}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		b, bok := base[p]
		h, hok := head[p]
		var entry client.PromotionDiffFile
		switch {
		case bok && hok:
			if b.hash == h.hash && b.size == h.size {
				continue
			}
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "modified",
				BaseHash:   b.hash,
				NewHash:    h.hash,
				BaseSize:   b.size,
				NewSize:    h.size,
				DeltaBytes: int64(h.size) - int64(b.size),
			}
			diff.Counts.Modified++
		case hok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "added",
				NewHash:    h.hash,
				BaseSize:   0,
				NewSize:    h.size,
				DeltaBytes: int64(h.size),
			}
			diff.Counts.Added++
		case bok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "deleted",
				BaseHash:   b.hash,
				BaseSize:   b.size,
				NewSize:    0,
				DeltaBytes: -int64(b.size),
			}
			diff.Counts.Deleted++
		}
		diff.TotalChanges++
		if len(diff.Files) < maxFiles {
			diff.Files = append(diff.Files, entry)
		}
	}
	diff.Truncated = diff.TotalChanges > len(diff.Files)
	return diff
}

func (d *daemon) promotionOpenCommits(repo, branch string) ([]string, *promotionAPIError) {
	out := []string{}
	dir := filepath.Join(d.store.RepoDir(repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, promotionErr(500, "internal_error", "list destination commits: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.store.LoadCommit(repo, id)
		if err != nil {
			continue
		}
		if rec.Branch == branch && rec.Started && !rec.Finished {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// ---- provenance ----

func (d *daemon) promotionProvenance(sourceRec *store.CommitRec) (client.PromotionProvenance, *promotionAPIError) {
	prov := client.PromotionProvenance{
		SourceCommit:       sourceRec.ID,
		RecordedProvenance: append([]string{}, sourceRec.Provenance...),
		ProducerJobs:       []client.PromotionProducerJob{},
		Unavailable:        []client.PromotionGap{},
	}
	scan := d.scanPromotionDispositions(sourceRec.Repo, sourceRec.ID)
	managedSource := promotionSourceManaged(sourceRec, scan)
	gaps := []client.PromotionGap{}
	addGap := func(item, id, pipeline, reason string) {
		gaps = append(gaps, client.PromotionGap{Item: item, ID: id, Pipeline: pipeline, Reason: reason})
	}
	for _, id := range sourceRec.Provenance {
		if id == "" {
			continue
		}
		rec, err := d.store.LoadCommitByID(id)
		if err != nil {
			addGap("provenance_commit", id, "", "recorded provenance commit is unavailable")
			continue
		}
		if !rec.Finished {
			addGap("provenance_commit", id, rec.Branch, "recorded provenance commit is not finished")
		}
	}

	// Producer membership comes from the reverse provenance index for the
	// selected revision (verified and re-projected for this key when stale),
	// never from a scan of historical job directories.
	rev, lerr := d.lookupProvenanceReadOnly(sourceRec.Repo, sourceRec.ID)
	if lerr != nil {
		return prov, promotionErr(500, "internal_error", "resolve revision provenance: %v", lerr)
	}
	candidateSet := map[string]bool{}
	for _, p := range rev.Producers {
		if p.Kind == "job" && p.JobID != "" {
			candidateSet[p.JobID] = true
		}
	}
	for _, g := range rev.Gaps {
		if g.Code == provenance.GapMissingProducerJob && g.Subject != "" {
			candidateSet[g.Subject] = true
		}
	}
	if rev.CommitRecord.ManagedJobID != "" {
		candidateSet[rev.CommitRecord.ManagedJobID] = true
	}
	if sourceRec.ManagedJobID != "" {
		candidateSet[sourceRec.ManagedJobID] = true
	}
	if managedSource {
		for _, rec := range scan.Valid {
			if id := dispositionRecordJobID(rec); id != "" {
				candidateSet[id] = true
			}
		}
		for _, issue := range scan.Issues {
			if issue.JobID != "" {
				candidateSet[issue.JobID] = true
			}
		}
		if len(candidateSet) == 0 {
			id := sourceRec.ManagedJobID
			if id == "" {
				id = sourceRec.ID
			}
			candidateSet[id] = true
		}
	}
	candidates := make([]string, 0, len(candidateSet))
	for id := range candidateSet {
		if id != "" {
			candidates = append(candidates, id)
		}
	}
	sort.Strings(candidates)
	seenProducerJobs := map[string]bool{}
	for _, dirID := range candidates {
		b, err := os.ReadFile(filepath.Join(d.jobDir(dirID), "job.json"))
		if err != nil {
			continue
		}
		rec, derr := decodeJobRec(b)
		if derr != nil {
			var minimal struct {
				OutputCommit string `json:"outputCommit"`
				Pipeline     string `json:"pipeline"`
			}
			if json.Unmarshal(b, &minimal) == nil && minimal.OutputCommit == sourceRec.ID {
				addGap("job_record", dirID, minimal.Pipeline, "producing job record is unreadable")
			}
			continue
		}
		if rec.OutputCommit != sourceRec.ID {
			continue
		}
		jobID := rec.ID
		if jobID == "" {
			jobID = dirID
		}
		seenProducerJobs[jobID] = true
		planHash := rec.ExecutionPlanHash
		if planHash == "" && rec.ExecutionPlan != nil {
			planHash = rec.ExecutionPlan.IdentityHash()
		}
		bindings := []client.PromotionInputBinding{}
		if len(rec.InputBindings) > 0 {
			for _, b := range rec.InputBindings {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		} else if rec.Input != nil {
			manifestInputs, berr := d.lineageBindings(rec)
			if berr != nil {
				addGap("input_bindings", jobID, rec.Pipeline, "input bindings could not be reconstructed")
			}
			for _, b := range manifestInputs {
				p := append([]int{}, b.Path...)
				if p == nil {
					p = []int{}
				}
				bindings = append(bindings, client.PromotionInputBinding{
					Path: p, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
				})
			}
		}
		inputCommits := append([]string{}, rec.InputCommits...)
		if inputCommits == nil {
			inputCommits = []string{}
		}
		manifestAvailable := rec.Manifest != nil
		manifestID := ""
		if manifestAvailable {
			manifestID = rec.Manifest.ID
		} else {
			addGap("manifest", jobID, rec.Pipeline, "producing job manifest is unavailable")
		}
		image := rec.Image
		var digest *string
		if rec.ImageDigest != nil {
			digest = new(*rec.ImageDigest)
		}
		if rec.Manifest != nil {
			if image == "" {
				image = rec.Manifest.Image
			}
			if digest == nil && rec.Manifest.ImageDigest != nil {
				digest = new(*rec.Manifest.ImageDigest)
			}
		}
		if image == "" && rec.Transform != nil {
			image = rec.Transform.Image
		}
		execIdentityKey := ""
		if rec.ExecutionIdentity != nil {
			execIdentityKey = rec.ExecutionIdentity.Key()
		}
		qualitySummaryState := ""
		if rec.Quality != nil {
			qualitySummaryState = rec.Quality.State
		}
		pj := client.PromotionProducerJob{
			JobID:                   jobID,
			Pipeline:                rec.Pipeline,
			PipelineVersion:         rec.Version,
			SpecCommit:              rec.SpecCommit,
			ExecutionPlanHash:       planHash,
			ExecutionIdentityKey:    execIdentityKey,
			ManifestID:              manifestID,
			ManifestAvailable:       manifestAvailable,
			State:                   rec.State,
			OutputCommit:            rec.OutputCommit,
			Image:                   image,
			ImageDigest:             digest,
			InputBindings:           bindings,
			InputCommits:            inputCommits,
			Finished:                rec.Finished,
			Datums:                  promotionDatumCounts(rec),
			PartialOutput:           promotionProducerPartialOutput(rec),
			Eligible:                true,
			BlockingReasons:         []string{},
			QualityState:            qualitySummaryState,
			QualityContract:         promotionQualityContract(rec.QualityContract),
			ProducerRecordAvailable: true,
		}
		if managedSource {
			recs := scan.validForJob(jobID)
			issues := scan.issuesForJob(jobID)
			if len(recs) == 1 && len(issues) == 0 {
				drec := recs[0]
				pj.DispositionID = drec.ID
				pj.DispositionHash = drec.RecordHash
				pj.DispositionSource = drec.Source
				pj.DispositionCompleteness = drec.Completeness
				pj.DispositionOwnership = drec.Ownership
				if (rec.DispositionID != "" && rec.DispositionID != drec.ID) ||
					(rec.DispositionHash != "" && rec.DispositionHash != drec.RecordHash) {
					addGap("producer_disposition", jobID, rec.Pipeline, "job disposition anchors do not match the durable producer disposition")
				}
			} else {
				pj.DispositionSource = "missing"
				pj.DispositionCompleteness = disposition.CompletenessUnknown
				pj.DispositionOwnership = disposition.OwnershipManaged
			}
		}
		prov.ProducerJobs = append(prov.ProducerJobs, pj)
	}
	if managedSource {
		for _, jobID := range candidates {
			if jobID == "" || seenProducerJobs[jobID] {
				continue
			}
			recs := scan.validForJob(jobID)
			issues := scan.issuesForJob(jobID)
			if len(recs) == 1 && len(issues) == 0 {
				drec := recs[0]
				pj := d.dispositionSynthesizedProducer(drec, sourceRec.ID)
				addGap("job_record", jobID, pj.Pipeline, "producing job record is unavailable; durable producer disposition exists")
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
				continue
			}
			if len(issues) > 0 {
				issue := issues[0]
				pj := dispositionIssueProducer(issue, sourceRec.ID)
				addGap("producer_disposition", jobID, pj.Pipeline, issue.Code+": "+issue.Reason)
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
				continue
			}
			if len(recs) == 0 {
				pj := client.PromotionProducerJob{
					JobID:                   jobID,
					Pipeline:                sourceRec.ManagedPipeline,
					ManifestID:              "",
					ManifestAvailable:       false,
					State:                   stateValueMissing,
					OutputCommit:            sourceRec.ID,
					InputBindings:           []client.PromotionInputBinding{},
					InputCommits:            []string{},
					Eligible:                false,
					BlockingReasons:         []string{},
					DispositionSource:       "missing",
					DispositionCompleteness: disposition.CompletenessUnknown,
					DispositionOwnership:    disposition.OwnershipManaged,
					ProducerRecordAvailable: false,
				}
				addGap("producer_disposition", jobID, sourceRec.ManagedPipeline, "required durable producer disposition is missing for managed output revision")
				prov.ProducerJobs = append(prov.ProducerJobs, pj)
				seenProducerJobs[jobID] = true
			}
		}
		for i := range prov.ProducerJobs {
			pj := &prov.ProducerJobs[i]
			if !pj.ProducerRecordAvailable {
				continue
			}
			issues := scan.issuesForJob(pj.JobID)
			if len(issues) > 0 {
				for _, issue := range issues {
					addGap("producer_disposition", pj.JobID, pj.Pipeline, issue.Code+": "+issue.Reason)
				}
				continue
			}
			if pj.DispositionID == "" {
				addGap("producer_disposition", pj.JobID, pj.Pipeline, "required durable producer disposition is missing for managed output revision")
			}
		}
	}
	// Retained protected quality evidence can outlive a removed job record.
	// Never let that turn into "no producer / skipped": synthesize a blocked
	// producer entry and provenance gap so required evidence loss is explicit.
	// Candidates are bounded to the indexed producer set for this revision.
	for _, jobID := range candidates {
		if jobID == "" || seenProducerJobs[jobID] {
			continue
		}
		rep, rerr := quality.LoadProtectedReport(d.state, jobID)
		if rerr != nil || rep.Contract == nil || rep.Contract.OutputCommit != sourceRec.ID {
			continue
		}
		c := rep.Contract
		addGap("job_record", jobID, c.Pipeline, "producing job record is unavailable; retained quality evidence exists")
		prov.ProducerJobs = append(prov.ProducerJobs, client.PromotionProducerJob{
			JobID:                jobID,
			Pipeline:             c.Pipeline,
			PipelineVersion:      c.PipelineVersion,
			SpecCommit:           c.SpecCommit,
			ExecutionPlanHash:    c.ExecutionPlanHash,
			ExecutionIdentityKey: c.ExecutionIdentityKey,
			ManifestID:           "",
			ManifestAvailable:    false,
			State:                "missing",
			OutputCommit:         sourceRec.ID,
			InputBindings:        []client.PromotionInputBinding{},
			InputCommits:         []string{},
			Eligible:             false,
			BlockingReasons:      []string{"manifest_missing", "producer_state_missing"},
			QualityState:         c.Outcome,
			QualityContract:      promotionQualityContract(c),
		})
	}
	if !managedSource {
		for _, drec := range scan.Valid {
			if drec.Ownership != disposition.OwnershipManual {
				continue
			}
			jobID := dispositionRecordJobID(drec)
			if jobID == "" {
				jobID = sourceRec.ID
			}
			if seenProducerJobs[jobID] {
				continue
			}
			pj := d.dispositionSynthesizedProducer(drec, sourceRec.ID)
			pj.Eligible = false
			pj.BlockingReasons = []string{}
			pj.DispositionOwnership = disposition.OwnershipManual
			prov.ProducerJobs = append(prov.ProducerJobs, pj)
			seenProducerJobs[jobID] = true
		}
	}
	sort.Slice(prov.ProducerJobs, func(i, j int) bool {
		if prov.ProducerJobs[i].JobID != prov.ProducerJobs[j].JobID {
			return prov.ProducerJobs[i].JobID < prov.ProducerJobs[j].JobID
		}
		return prov.ProducerJobs[i].Pipeline < prov.ProducerJobs[j].Pipeline
	})
	prov.Unavailable = promotionNormalizeGaps(gaps)
	prov.Complete = len(prov.Unavailable) == 0
	return prov, nil
}

// ---- validation ----

func (d *daemon) promotionValidationChecks(sourceRec *store.CommitRec, prov client.PromotionProvenance) []client.PromotionCheck {
	scan := d.scanPromotionDispositions(sourceRec.Repo, sourceRec.ID)
	managedSource := promotionSourceManaged(sourceRec, scan)
	checks := []client.PromotionCheck{}
	if len(prov.Unavailable) > 0 {
		parts := make([]string, 0, len(prov.Unavailable))
		for _, g := range prov.Unavailable {
			label := g.Item
			if g.ID != "" {
				label += " " + g.ID
			}
			if g.Reason != "" {
				label += ": " + g.Reason
			}
			parts = append(parts, label)
		}
		checks = append(checks, client.PromotionCheck{
			ID:       "pipeline_provenance",
			Kind:     "provenance",
			Required: true,
			Status:   promotion.OutcomeUnavailable,
			Reason:   promotionBoundReason("provenance evidence gaps: " + strings.Join(parts, "; ")),
			Evidence: client.PromotionEvidence{
				OutputCommit: sourceRec.ID,
				State:        promotion.OutcomeUnavailable,
			},
		})
	}
	for i := range prov.ProducerJobs {
		pj := &prov.ProducerJobs[i]
		if pj.DispositionOwnership == disposition.OwnershipManual &&
			pj.DispositionSource == disposition.SourceManual && !pj.ProducerRecordAvailable {
			// Optional read-only manual disposition summary: manual revisions
			// remain governed by existing allowEmpty/validation policy and are
			// never promoted to managed job eligibility by a disposition.
			pj.Eligible = false
			pj.BlockingReasons = []string{}
			continue
		}
		summaryState := pj.QualityState
		if summaryState == quality.OutcomeAbsentPolicy {
			summaryState = ""
		}
		qualityChecked := false
		qualityState := ""
		currentReportHash := ""
		reportHashAvailable := false
		blockingCheckAdded := len(prov.Unavailable) > 0 && !managedSource

		addQualityCheck := func(id string, status string, reason string, ev client.PromotionEvidence) {
			qualityChecked = true
			if status != promotion.OutcomePassed {
				blockingCheckAdded = true
			}
			if ev.JobID == "" {
				ev.JobID = pj.JobID
			}
			if ev.OutputCommit == "" {
				ev.OutputCommit = pj.OutputCommit
			}
			if ev.ManifestID == "" {
				ev.ManifestID = pj.ManifestID
			}
			ev.QualityState = qualityState
			checks = append(checks, client.PromotionCheck{
				ID:       id,
				Kind:     "quality",
				Pipeline: pj.Pipeline,
				Required: true,
				Status:   status,
				Reason:   promotionBoundReason(reason),
				Evidence: ev,
			})
		}

		jobForEval, _ := d.loadJobRec(pj.JobID)
		if jobForEval != nil && jobForEval.OutputCommit != "" && jobForEval.OutputCommit != sourceRec.ID {
			jobForEval = nil
		}
		summaryPresent := jobForEval != nil && jobForEval.Quality != nil
		declaredQuality := d.archivedPipelineQualityForProducer(pj.Pipeline, pj.PipelineVersion)
		qr := d.verifyProducerQualityEvidence(producerQualityVerificationRequest{
			JobID:                pj.JobID,
			Pipeline:             pj.Pipeline,
			PipelineVersion:      pj.PipelineVersion,
			SpecCommit:           pj.SpecCommit,
			OutputCommit:         pj.OutputCommit,
			ExecutionPlanHash:    pj.ExecutionPlanHash,
			ExecutionIdentityKey: pj.ExecutionIdentityKey,
			SummaryState:         summaryState,
			SummaryPresent:       summaryPresent,
			ExpectedContract:     promotionQualityContractToQualityContract(pj.QualityContract),
			DeclaredQuality:      declaredQuality,
			JobDir:               d.jobDir(pj.JobID),
			StateRoot:            d.state,
		})
		switch {
		case qr.ReportMissing:
			if qr.AbsentPolicy {
				qualityState = quality.OutcomeAbsentPolicy
			} else {
				qualityState = quality.OutcomeUnavailable
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"required quality evidence is unavailable: quality report is missing",
					client.PromotionEvidence{State: promotion.OutcomeUnavailable})
			}
		case qr.ReportReadErr != nil:
			qualityState = quality.OutcomeUnavailable
			addQualityCheck("quality_report", promotion.OutcomeUnavailable,
				"quality report is unreadable: "+qr.ReportReadErr.Error(),
				client.PromotionEvidence{State: promotion.OutcomeUnavailable})
		default:
			if qr.ReportHash != "" {
				currentReportHash = qr.ReportHash
			}
			if qr.ReportAvailable && qr.ReportHashError == "" {
				reportHashAvailable = true
			}
			report := *qr.Report
			actualReportHash := qr.ReportHash
			rc := report.Contract
			expectedContract := pj.QualityContract
			vr := qr.Verification
			switch vr.EvidenceState {
			case quality.OutcomeWrongRevision:
				qualityState = quality.OutcomeWrongRevision
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"quality evidence belongs to a different revision or execution identity: "+quality.JoinReasons(vr.WrongRevision),
					client.PromotionEvidence{
						State:        promotion.OutcomeUnavailable,
						ReportHash:   actualReportHash,
						QualityState: quality.OutcomeWrongRevision,
					})
			case quality.OutcomeMismatchedHash:
				qualityState = quality.OutcomeMismatchedHash
				ev := client.PromotionEvidence{
					State:        promotion.OutcomeUnavailable,
					ReportHash:   actualReportHash,
					QualityState: quality.OutcomeMismatchedHash,
				}
				if expectedContract != nil {
					ev.PolicyHash = expectedContract.PolicyHash
					ev.ExpectedReportHash = expectedContract.ReportHash
				}
				addQualityCheck("quality_report", promotion.OutcomeUnavailable,
					"quality evidence integrity mismatch: "+quality.JoinReasons(vr.Mismatch), ev)
			default:
				if report.Passed {
					qualityState = quality.OutcomePassed
				} else {
					qualityState = quality.OutcomeFailed
				}
				policyHash := ""
				expectedReportHash := ""
				if expectedContract != nil {
					policyHash = expectedContract.PolicyHash
					expectedReportHash = expectedContract.ReportHash
				} else if rc != nil {
					policyHash = rc.PolicyHash
				}
				if policyHash == "" && rc != nil {
					policyHash = rc.PolicyHash
				}
				if expectedReportHash == "" && rc != nil {
					expectedReportHash = rc.ReportHash
				}
				baseEv := client.PromotionEvidence{
					State:              promotion.OutcomePassed,
					QualityState:       qualityState,
					PolicyHash:         policyHash,
					ReportHash:         actualReportHash,
					ExpectedReportHash: expectedReportHash,
				}
				if !report.Passed {
					baseEv.State = promotion.OutcomeFailed
				}
				if len(report.Checks) == 0 {
					if expectedContract != nil || !report.Passed {
						status := promotion.OutcomePassed
						reason := "quality report passed with no declared checks"
						if !report.Passed {
							status = promotion.OutcomeFailed
							reason = "quality report did not pass and recorded no checks"
						}
						addQualityCheck("quality", status, reason, baseEv)
					}
				} else {
					for _, c := range report.Checks {
						status := c.Status
						switch status {
						case quality.StatusPassed, quality.StatusFailed, promotion.OutcomeUnavailable, promotion.OutcomeSkipped:
						default:
							status = promotion.OutcomeUnavailable
						}
						id := c.Name
						if id == "" {
							id = "quality"
						}
						ev := baseEv
						ev.CheckID = id
						ev.State = status
						if c.ExitCode != nil {
							ev.ExitCode = new(*c.ExitCode)
						}
						if report.Quarantined {
							ev.State = "quarantined"
						}
						addQualityCheck(id, status, c.Reason, ev)
					}
				}
			}
		}

		// Producer execution eligibility (C1/C2/C5) is routed through the
		// authoritative promotion eligibility component: persisted assessments
		// are authoritative, legacy terminal records receive a documented
		// read-only derived assessment, and running/queued producers remain
		// unavailable because they are not terminal and have no assessment yet.
		var persistedAssessment *assessment.Assessment
		assessmentSource := ""
		assessmentLoadReason := ""
		var producerAssessment *assessment.Assessment
		if promotionAssessmentStateSupported(pj.State) {
			producerAssessment, assessmentSource, assessmentLoadReason = d.loadPromotionProducerAssessment(pj, jobForEval)
			if assessmentLoadReason == "" && producerAssessment == nil {
				producerAssessment = legacyPromotionAssessment(pj, qualityState, summaryState)
				assessmentSource = promotionAssessmentLegacy
			}
			if assessmentSource == promotionAssessmentPersisted {
				persistedAssessment = producerAssessment
			}
		}
		var dispositionEvidence *promotion.DispositionGateInput
		if managedSource {
			if pj.ProducerRecordAvailable && jobForEval == nil {
				pj.ProducerRecordAvailable = false
			}
			gate := d.producerDispositionGateInput(sourceRec, scan, pj, jobForEval, persistedAssessment)
			dispositionEvidence = &gate
		}
		eval := promotion.EvaluateProducerEligibility(promotion.ProducerEligibilityInput{
			JobID:                pj.JobID,
			State:                pj.State,
			PartialOutput:        pj.PartialOutput,
			Datums:               pj.Datums,
			ManifestAvailable:    pj.ManifestAvailable,
			SummaryState:         summaryState,
			QualityState:         qualityState,
			QualityChecked:       qualityChecked,
			PriorBlockingCheck:   blockingCheckAdded,
			ReportHashAvailable:  reportHashAvailable,
			CurrentReportHash:    currentReportHash,
			Assessment:           producerAssessment,
			AssessmentPersisted:  assessmentSource == promotionAssessmentPersisted,
			AssessmentLoadReason: assessmentLoadReason,
			ProducerManaged:      managedSource,
			DispositionEvidence:  dispositionEvidence,
		})
		if eval.SynthesizeQualityFailureCheck {
			addQualityCheck("quality", promotion.OutcomeFailed,
				"producer quality gate failed: "+summaryState,
				client.PromotionEvidence{State: promotion.OutcomeFailed})
			qualityChecked = true
		}
		if eval.Check != nil {
			checks = append(checks, client.PromotionCheck{
				ID:       "producer:" + pj.JobID,
				Kind:     "producer",
				Pipeline: pj.Pipeline,
				Required: true,
				Status:   eval.Check.Status,
				Reason:   promotionBoundReason(eval.Check.Detail),
				Evidence: client.PromotionEvidence{
					JobID:           pj.JobID,
					OutputCommit:    pj.OutputCommit,
					ManifestID:      pj.ManifestID,
					State:           pj.State,
					QualityState:    eval.QualityState,
					DispositionID:   pj.DispositionID,
					DispositionHash: pj.DispositionHash,
				},
			})
			blockingCheckAdded = true
		}
		pj.AssessmentOrigin = eval.AssessmentOrigin
		pj.AssessmentID = eval.AssessmentID
		pj.AssessmentHash = eval.AssessmentHash
		pj.Classification = eval.Classification
		pj.ProductionEligible = eval.ProductionEligible
		pj.QualityState = eval.QualityState
		pj.Eligible = eval.Eligible
		pj.BlockingReasons = eval.BlockingReasons
	}
	return checks
}
