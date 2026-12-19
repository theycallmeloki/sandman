package consistency

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
	"sandman/internal/store"
)

func promotionDeliveryKey(repo, branch, revision string) string {
	return publication.Key(repo, branch, revision)
}

func (c *checker) checkPromotions() {
	for _, m := range c.selectedPromotionList() {
		if c.checkDeadline() {
			break
		}
		subject := "promotion:" + m.FileID
		c.addNode(subject)
		c.checkPromotionIdentity(m, subject)
		c.checkPromotionLifecycle(m, subject)
		c.checkPromotionEvidence(m, subject)
		c.checkPromotionDelivery(m, subject)
		c.checkPromotionRollback(m, subject)
	}
}

func (c *checker) checkPromotionIdentity(m *promotionModel, subject string) {
	rec := m.Rec
	if rec.SchemaVersion != 1 {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion record schemaVersion must be 1", map[string]any{"field": "schemaVersion"})
	}
	if rec.ID == "" || rec.ID != m.FileID {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion record id does not match its filename", map[string]any{"field": "id"})
	}
	if rec.IdempotencyKey == "" {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion idempotencyKey is empty", map[string]any{"field": "idempotencyKey"})
	} else if expected := promotion.PromotionID(rec.IdempotencyKey); rec.ID != expected {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion record id is not deterministically derived from idempotencyKey", map[string]any{"field": "id"})
	}
	if !isLowerHex(rec.RequestHash, 64) {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion requestHash is not a 64-hex lowercase hash", map[string]any{"field": "requestHash"})
	}
	if !isLowerHex(rec.PlanHash, 64) {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion planHash is not a 64-hex lowercase hash", map[string]any{"field": "planHash"})
	}
	if rec.Action != promotion.ActionPromote && rec.Action != promotion.ActionRollback {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion action is not in the durable vocabulary", map[string]any{"field": "action"})
	}
	if !validPromotionStatus(rec.Status) {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion status is not in the durable vocabulary", map[string]any{"field": "status"})
	}
	// destination repository/branch
	if rec.Destination.Repo == "" || !store.ValidName(rec.Destination.Repo) || rec.Destination.Repo == "spec" {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion destination repository is missing or invalid", map[string]any{"field": "destination.repo"})
	}
	if !validBranchComponent(rec.Destination.Branch) {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion destination branch is missing or invalid", map[string]any{"field": "destination.branch"})
	}
	if rec.Destination.Ref != "" {
		destRef, err := promotion.ParseDestinationRef(rec.Destination.Ref)
		if err != nil || destRef.Bare || destRef.Repo != rec.Destination.Repo || destRef.Branch != rec.Destination.Branch {
			c.violationDetail("promotion.identity", subject, []string{m.Path},
				"promotion destination ref does not match its repository/branch snapshot", map[string]any{"field": "destination.ref"})
		}
	}
	// source revision fields match action
	if !store.IsCommitID(rec.Source.Commit) {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion source commit is not a valid 16-hex commit id", map[string]any{"field": "source.commit"})
	}
	if rec.Source.Repo == "" || !store.ValidName(rec.Source.Repo) || rec.Source.Repo == "spec" {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion source repository is missing or invalid", map[string]any{"field": "source.repo"})
	}
	if !rec.Source.Finished {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion source snapshot is not finished", map[string]any{"field": "source.finished"})
	}
	if rec.ResultRevision != "" && rec.Source.Commit != "" && rec.ResultRevision != rec.Source.Commit {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promotion resultRevision does not match the source revision", map[string]any{"field": "resultRevision"})
	}
	if rec.Action == promotion.ActionRollback {
		if rec.RollbackOf == "" {
			c.violationDetail("promotion.identity", subject, []string{m.Path},
				"rollback promotion has no rollbackOf target", map[string]any{"field": "rollbackOf"})
		}
		if rec.Source.Repo != "" && rec.Destination.Repo != "" && rec.Source.Repo != rec.Destination.Repo {
			c.violationDetail("promotion.identity", subject, []string{m.Path},
				"rollback source repository does not match the destination repository", map[string]any{"field": "source.repo"})
		}
	} else if rec.Action == promotion.ActionPromote && rec.RollbackOf != "" {
		c.violationDetail("promotion.identity", subject, []string{m.Path},
			"promote record carries a rollbackOf target", map[string]any{"field": "rollbackOf"})
	}
}

func validPromotionStatus(s string) bool {
	switch s {
	case promotion.StatusOpen, promotion.StatusApplied, promotion.StatusCompleted, promotion.StatusNoop,
		promotion.StatusRejected, promotion.StatusConflict, promotion.StatusAborted:
		return true
	}
	return false
}

func validBranchComponent(b string) bool {
	return b != "" && b != "." && b != ".." && !strings.ContainsAny(b, `/\`)
}

func (c *checker) checkPromotionLifecycle(m *promotionModel, subject string) {
	rec := m.Rec
	switch rec.Status {
	case promotion.StatusCompleted:
		if rec.Error != nil {
			c.violation("promotion.lifecycle", subject, nil,
				"completed promotion must not carry a structured error")
		}
		if !rec.Result.Applied || !rec.Result.BranchMoved {
			c.violation("promotion.lifecycle", subject, nil,
				"completed promotion result flags are not coherent")
		}
		if rec.Result.ToHead != "" && rec.ResultRevision != "" && rec.Result.ToHead != rec.ResultRevision {
			c.violation("promotion.lifecycle", subject, nil,
				"completed promotion result toHead does not match resultRevision")
		}
		if rec.Result.FromHead != "" && rec.Destination.PriorHead != "" && rec.Result.FromHead != rec.Destination.PriorHead {
			c.violation("promotion.lifecycle", subject, nil,
				"completed promotion result fromHead does not match destination priorHead")
		}
	case promotion.StatusNoop:
		if rec.Error != nil {
			c.violation("promotion.lifecycle", subject, nil, "no-op promotion must not carry an error")
		}
		if !rec.NoChanges {
			c.violation("promotion.lifecycle", subject, nil, "no-op promotion must record noChanges")
		}
		if rec.Result.Applied || rec.Result.BranchMoved || rec.Result.DownstreamTriggered {
			c.violation("promotion.lifecycle", subject, nil,
				"no-op promotion claims applied, branch movement, or downstream trigger")
		}
	case promotion.StatusRejected, promotion.StatusConflict, promotion.StatusAborted:
		if rec.Error == nil || rec.Error.Code == "" || rec.Error.Message == "" {
			c.violation("promotion.lifecycle", subject, nil,
				"refused/aborted promotion must carry a structured error code and message")
		}
		if rec.Result.DownstreamTriggered {
			c.violation("promotion.lifecycle", subject, nil,
				"refused/aborted promotion must not claim a downstream trigger")
		}
	case promotion.StatusOpen, promotion.StatusApplied:
		// transient recoverable states
	}
	if rec.Action == promotion.ActionRollback && rec.Result.DownstreamTriggered {
		c.violation("promotion.lifecycle", subject, nil,
			"rollback promotion must not claim a downstream trigger")
	}
	if rec.Action == promotion.ActionRollback && rec.RollbackOf == "" {
		// already reported by identity; lifecycle also requires a named original
		c.violation("promotion.lifecycle", subject, nil,
			"rollback promotion does not name its original promotion")
	}
	if rec.Action != promotion.ActionRollback && rec.RollbackOf != "" {
		c.violation("promotion.lifecycle", subject, nil,
			"non-rollback promotion names a rollbackOf target")
	}
}

func (c *checker) checkPromotionEvidence(m *promotionModel, subject string) {
	rec := m.Rec
	// source snapshot / commit
	var sourceRec *commitRec
	if store.IsCommitID(rec.Source.Commit) {
		if rec.Source.Repo != "" && store.ValidName(rec.Source.Repo) {
			if !c.repoDirExists(rec.Source.Repo) {
				c.allowed("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
					"promotion source repository was removed by explicit deletion", "explicit_repo_or_branch_deletion")
			} else {
				sourceRec = c.getCommit(rec.Source.Repo, rec.Source.Commit)
				if sourceRec == nil {
					c.allowed("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
						"promotion source commit was removed by explicit deletion", "explicit_commit_deletion")
				} else {
					if sourceRec.Repo != "" && sourceRec.Repo != rec.Source.Repo {
						c.violation("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
							"promotion source snapshot repository does not match the commit record")
					}
					if sourceRec.Finished != rec.Source.Finished {
						c.violation("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
							"promotion source snapshot finished state does not match the commit record")
					}
					if rec.Source.Empty && !sourceRec.Empty {
						c.violation("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
							"promotion source snapshot empty flag does not match the commit record")
					}
					if rec.Source.OriginBranch != "" && sourceRec.Branch != "" && rec.Source.OriginBranch != sourceRec.Branch {
						c.violation("promotion.evidence", subject, []string{"commit:" + rec.Source.Repo + "/" + rec.Source.Commit},
							"promotion source origin branch does not match the commit record")
					}
					c.addEdge(subject, "promotion_source", "commit:"+rec.Source.Repo+"/"+rec.Source.Commit)
				}
			}
		} else if rec.Source.Repo == "" {
			r, amb, found := c.findCommitRepo(rec.Source.Commit)
			if len(amb) > 1 {
				rel := make([]string, 0, len(amb))
				for _, x := range amb {
					rel = append(rel, "repo:"+x)
				}
				c.violation("commit_id_ambiguous", subject, rel,
					"promotion source commit id resolves to more than one repository")
			} else if found && r != "" {
				sourceRec = c.getCommit(r, rec.Source.Commit)
				if sourceRec == nil {
					c.allowed("promotion.evidence", subject, []string{"commit:" + r + "/" + rec.Source.Commit},
						"promotion source commit was removed by explicit deletion", "explicit_commit_deletion")
				} else {
					if sourceRec.Finished != rec.Source.Finished {
						c.violation("promotion.evidence", subject, []string{"commit:" + r + "/" + rec.Source.Commit},
							"promotion source snapshot finished state does not match the commit record")
					}
					c.addEdge(subject, "promotion_source", "commit:"+r+"/"+rec.Source.Commit)
				}
			} else {
				c.allowed("promotion.evidence", subject, nil,
					"promotion source commit was removed by explicit deletion", "explicit_commit_deletion")
			}
		}
	}
	// provenance internal consistency
	if rec.Provenance.SourceCommit != "" && rec.Source.Commit != "" && rec.Provenance.SourceCommit != rec.Source.Commit {
		c.violation("promotion.evidence", subject, nil,
			"embedded provenance sourceCommit does not match the source snapshot commit")
	}
	if sourceRec != nil {
		if !equalStringSlices(normalizeOrdered(rec.Provenance.RecordedProvenance), normalizeOrdered(sourceRec.Provenance)) {
			c.violation("promotion.evidence", subject, nil,
				"embedded recorded provenance does not match the source commit provenance")
		}
	}
	if rec.Provenance.Complete && len(rec.Provenance.Unavailable) > 0 {
		c.violation("promotion.evidence", subject, nil,
			"promotion provenance claims completeness while listing unavailable evidence")
	}
	producerIDs := map[string]bool{}
	for i := range rec.Provenance.ProducerJobs {
		pj := rec.Provenance.ProducerJobs[i]
		producerIDs[pj.JobID] = true
		if pj.JobID == "" || pj.Pipeline == "" {
			c.violation("promotion.evidence", subject, nil,
				"embedded producer job identity is incomplete")
		}
		if pj.State == "" {
			c.violation("promotion.evidence", subject, nil,
				"embedded producer job state is empty")
		} else if pj.State != "missing" && !validJobState(pj.State) {
			c.violation("promotion.evidence", subject, nil,
				"embedded producer job state is not in the vocabulary")
		}
		if pj.ManifestAvailable && pj.ManifestID == "" {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer job claims an available manifest without an id")
		}
		if len(pj.InputBindings) > 0 {
			bindCommits := map[string]bool{}
			for _, b := range pj.InputBindings {
				if b.Commit != "" {
					if !store.IsCommitID(b.Commit) {
						c.violationDetail("promotion.evidence", subject, []string{"job:" + pj.JobID},
							"embedded producer input binding commit is not valid", map[string]any{"field": "inputBindings.commit"})
					}
					bindCommits[b.Commit] = true
				}
			}
			if !equalStringSet(mapKeys(bindCommits), normalizeSet(pj.InputCommits)) {
				c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer input bindings do not agree with its inputCommits")
			}
		}
		live := c.loadJob(pj.JobID, false)
		if live == nil {
			if c.jobPresent(pj.JobID) {
				c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer job record is unreadable")
			} else if pj.Pipeline != "" && !c.pipelineExists[pj.Pipeline] {
				c.allowed("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer job was removed by explicit pipeline deletion", "explicit_pipeline_deletion")
			} else {
				c.allowed("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer job was removed by explicit job deletion", "explicit_job_deletion")
			}
			continue
		}
		c.addEdge(subject, "promotion_producer_job", "job:"+pj.JobID)
		if live.Pipeline != pj.Pipeline {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer pipeline does not match the live job record")
		}
		if pj.PipelineVersion != 0 && live.Version != pj.PipelineVersion {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer pipelineVersion does not match the live job record")
		}
		if pj.SpecCommit != "" && live.SpecCommit != "" && pj.SpecCommit != live.SpecCommit {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer specCommit does not match the live job record")
		}
		if pj.State != live.State {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer state does not match the live job record")
		}
		if pj.OutputCommit != "" && live.OutputCommit != "" && pj.OutputCommit != live.OutputCommit {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer outputCommit does not match the live job record")
		}
		if pj.Finished != "" && live.Finished != "" && pj.Finished != live.Finished {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer finished timestamp does not match the live job record")
		}
		if !equalStringSet(normalizeSet(pj.InputCommits), normalizeSet(live.InputCommits)) {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer inputCommits do not match the live job record")
		}
		if pj.ManifestAvailable {
			if live.Manifest == nil {
				c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer manifest is marked available but the live job has no manifest")
			} else if pj.ManifestID != "" && live.Manifest.ID != pj.ManifestID {
				c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
					"embedded producer manifestId does not match the live job manifest")
			}
		}
		if pj.QualityState != "" && live.Quality != nil && live.Quality.State != "" && live.Quality.State != pj.QualityState {
			c.violation("promotion.evidence", subject, []string{"job:" + pj.JobID},
				"embedded producer qualityState does not match the live job quality summary")
		}
	}
	// validation evidence
	val := rec.Validation
	if val.Policy != "" && val.Policy != promotion.PolicyRequire && val.Policy != promotion.PolicyAdvisory {
		c.violationDetail("promotion.evidence", subject, nil,
			"embedded validation policy is not in the vocabulary", map[string]any{"field": "validation.policy"})
	}
	if val.Outcome != "" && !validValidationOutcome(val.Outcome) {
		c.violationDetail("promotion.evidence", subject, nil,
			"embedded validation outcome is not in the vocabulary", map[string]any{"field": "validation.outcome"})
	}
	if val.Revision != "" && rec.Source.Commit != "" && val.Revision != rec.Source.Commit {
		c.violation("promotion.evidence", subject, nil,
			"embedded validation revision does not match the source revision")
	}
	for _, ck := range val.Checks {
		if ck.ID == "" {
			c.violation("promotion.evidence", subject, nil, "embedded validation check has an empty id")
		}
		if ck.Status != "" && !validValidationCheckStatus(ck.Status) {
			c.violationDetail("promotion.evidence", subject, nil,
				"embedded validation check status is not in the vocabulary", map[string]any{"id": ck.ID})
		}
		ev := ck.Evidence
		if ev.JobID == "" {
			continue
		}
		live := c.loadJob(ev.JobID, false)
		if live == nil {
			if producerIDs[ev.JobID] {
				continue // producer allowance already emitted
			}
			if c.jobPresent(ev.JobID) {
				c.violation("promotion.evidence", subject, []string{"job:" + ev.JobID},
					"validation evidence producer job record is unreadable")
			} else {
				c.violation("promotion.evidence", subject, []string{"job:" + ev.JobID},
					"validation evidence references a job that is not present and not an embedded producer job")
			}
			continue
		}
		c.addEdge(subject, "promotion_evidence_job", "job:"+ev.JobID)
		if ev.OutputCommit != "" && live.OutputCommit != "" && ev.OutputCommit != live.OutputCommit {
			c.violation("promotion.evidence", subject, []string{"job:" + ev.JobID},
				"validation evidence outputCommit does not match the live job record")
		}
		if ev.ManifestID != "" && live.Manifest != nil && live.Manifest.ID != ev.ManifestID {
			c.violation("promotion.evidence", subject, []string{"job:" + ev.JobID},
				"validation evidence manifestId does not match the live job manifest")
		}
		if ev.CheckID != "" {
			qm := c.qualities[ev.JobID]
			if qm == nil {
				qm = c.loadQuality(ev.JobID, false)
			}
			if qm == nil {
				c.violation("promotion.evidence", subject, []string{"job:" + ev.JobID},
					"validation quality evidence references a missing quality report")
			} else {
				var reportCheck *client.QualityCheckResult
				for i := range qm.Report.Checks {
					if qm.Report.Checks[i].Name == ev.CheckID {
						reportCheck = &qm.Report.Checks[i]
						break
					}
				}
				if reportCheck == nil {
					c.violationDetail("promotion.evidence", subject, []string{"job:" + ev.JobID},
						"embedded validation check id is not present in the quality report", map[string]any{"id": ev.CheckID})
				} else {
					if ck.Status != "" && reportCheck.Status != "" && ck.Status != reportCheck.Status {
						c.violationDetail("promotion.evidence", subject, []string{"job:" + ev.JobID},
							"embedded validation check status disagrees with the quality report check",
							map[string]any{"id": ev.CheckID})
					}
					if ev.State != "" && ev.State != reportCheck.Status {
						if ev.State != "quarantined" || !qm.Report.Quarantined {
							c.violationDetail("promotion.evidence", subject, []string{"job:" + ev.JobID},
								"embedded validation evidence state disagrees with the quality report check",
								map[string]any{"id": ev.CheckID, "field": "evidence.state"})
						}
					}
				}
			}
		}
	}
	// diff internal consistency
	c.checkPromotionDiff(subject, rec.Diff, rec)
	// destination snapshot consistency
	c.checkPromotionDestination(subject, rec)
}

func normalizeOrdered(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := append([]string{}, in...)
	return out
}

func validValidationOutcome(s string) bool {
	switch s {
	case promotion.OutcomePassed, promotion.OutcomeFailed, promotion.OutcomeUnavailable, promotion.OutcomeSkipped:
		return true
	}
	return false
}

func validValidationCheckStatus(s string) bool {
	switch s {
	case promotion.OutcomePassed, promotion.OutcomeFailed, promotion.OutcomeUnavailable, promotion.OutcomeSkipped:
		return true
	}
	return false
}

func (c *checker) checkPromotionDiff(subject string, d client.PromotionDiff, rec client.PromotionRecord) {
	if d.DeltaBytes != int64(d.HeadBytes)-int64(d.BaseBytes) {
		c.violation("promotion.evidence", subject, nil,
			"promotion diff deltaBytes does not match headBytes-baseBytes")
	}
	countsTotal := d.Counts.Added + d.Counts.Modified + d.Counts.Deleted
	if countsTotal != d.TotalChanges {
		c.violation("promotion.evidence", subject, nil,
			"promotion diff counts do not sum to totalChanges")
	}
	if !d.Truncated && len(d.Files) != d.TotalChanges {
		c.violation("promotion.evidence", subject, nil,
			"non-truncated promotion diff file list does not match totalChanges")
	}
	if d.Truncated && len(d.Files) >= maxInt(1, d.TotalChanges) {
		c.violation("promotion.evidence", subject, nil,
			"truncated promotion diff file list is not smaller than totalChanges")
	}
	seen := map[string]bool{}
	var added, modified, deleted int
	for _, f := range d.Files {
		if !isStrictRelPath(f.Path) {
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff file path is not a strict relative path", map[string]any{"path": f.Path})
		}
		if seen[f.Path] {
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff file path is duplicated", map[string]any{"path": f.Path})
		}
		seen[f.Path] = true
		switch f.Change {
		case "added":
			added++
			if f.BaseSize != 0 || f.BaseHash != "" {
				c.violationDetail("promotion.evidence", subject, nil,
					"added promotion diff file carries base content evidence", map[string]any{"path": f.Path})
			}
		case "modified":
			modified++
		case "deleted":
			deleted++
			if f.NewSize != 0 || f.NewHash != "" {
				c.violationDetail("promotion.evidence", subject, nil,
					"deleted promotion diff file carries new content evidence", map[string]any{"path": f.Path})
			}
		default:
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff file change kind is invalid", map[string]any{"path": f.Path})
		}
		if f.BaseHash != "" && !isLowerHex(f.BaseHash, 64) {
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff baseHash is not a valid SHA-256 digest", map[string]any{"path": f.Path})
		}
		if f.NewHash != "" && !isLowerHex(f.NewHash, 64) {
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff newHash is not a valid SHA-256 digest", map[string]any{"path": f.Path})
		}
		if f.DeltaBytes != int64(f.NewSize)-int64(f.BaseSize) {
			c.violationDetail("promotion.evidence", subject, nil,
				"promotion diff file deltaBytes does not match newSize-baseSize", map[string]any{"path": f.Path})
		}
	}
	if !d.Truncated {
		if added != d.Counts.Added || modified != d.Counts.Modified || deleted != d.Counts.Deleted {
			c.violation("promotion.evidence", subject, nil,
				"promotion diff listed file changes do not match recorded counts")
		}
	}
	if d.HeadRevision != "" && rec.ResultRevision != "" && d.HeadRevision != rec.ResultRevision {
		c.violation("promotion.evidence", subject, nil,
			"promotion diff headRevision does not match resultRevision")
	}
	if d.BaseRevision != "" && rec.Destination.PriorHead != "" && d.BaseRevision != rec.Destination.PriorHead {
		c.violation("promotion.evidence", subject, nil,
			"promotion diff baseRevision does not match destination priorHead")
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (c *checker) checkPromotionDestination(subject string, rec client.PromotionRecord) {
	repo := rec.Destination.Repo
	branch := rec.Destination.Branch
	if repo == "" || branch == "" {
		return
	}
	nonTerminal := rec.Status == promotion.StatusOpen || rec.Status == promotion.StatusApplied
	repoExists := c.repoDirExists(repo)
	if !repoExists {
		if nonTerminal {
			c.violation("promotion.evidence", subject, []string{"repo:" + repo},
				"non-terminal promotion destination repository is missing")
		} else {
			c.allowed("promotion.evidence", subject, []string{"repo:" + repo},
				"historical promotion destination repository was removed by explicit deletion", "explicit_repo_or_branch_deletion")
		}
	} else if !branchRefPresent(c.stateDir, repo, branch) {
		if nonTerminal {
			c.violation("promotion.evidence", subject, []string{"ref:" + repo + "/" + branch},
				"non-terminal promotion destination branch ref is missing")
		} else {
			c.allowed("promotion.evidence", subject, []string{"ref:" + repo + "/" + branch},
				"historical promotion destination branch ref was removed by explicit deletion", "explicit_repo_or_branch_deletion")
		}
	}
	// snapshot commit existence / finished state
	checkHead := func(id, field string) {
		if id == "" || !store.IsCommitID(id) {
			return
		}
		if !repoExists {
			return
		}
		recC := c.getCommit(repo, id)
		if recC == nil {
			c.allowed("promotion.evidence", subject, []string{"commit:" + repo + "/" + id},
				"promotion destination snapshot commit was removed by explicit deletion", "explicit_commit_deletion")
			return
		}
		c.addEdge(subject, "promotion_destination", "commit:"+repo+"/"+id)
		if recC.Repo != "" && recC.Repo != repo {
			c.violationDetail("promotion.evidence", subject, []string{"commit:" + repo + "/" + id},
				"promotion destination snapshot commit belongs to a different repository", map[string]any{"field": field})
		}
		if !recC.Finished {
			c.violationDetail("promotion.evidence", subject, []string{"commit:" + repo + "/" + id},
				"promotion destination snapshot commit is not finished", map[string]any{"field": field})
		}
	}
	checkHead(rec.Destination.PriorHead, "destination.priorHead")
	checkHead(rec.Destination.ResultingHead, "destination.resultingHead")
	checkHead(rec.ExpectedDestinationHead, "expectedDestinationHead")
	checkHead(rec.ResultRevision, "resultRevision")
	if rec.Status != promotion.StatusConflict &&
		rec.ExpectedDestinationHead != "" && rec.Destination.PriorHead != "" &&
		rec.ExpectedDestinationHead != rec.Destination.PriorHead {
		c.violation("promotion.evidence", subject, nil,
			"expectedDestinationHead does not match destination priorHead snapshot")
	}
	if rec.Destination.Ref != "" {
		expected := repo + "@" + branch
		if rec.Destination.Ref != expected {
			c.violation("promotion.evidence", subject, nil,
				"destination ref does not match destination repo/branch snapshot")
		}
	}
	if rec.Status == promotion.StatusCompleted || rec.Status == promotion.StatusNoop {
		if rec.Destination.ResultingHead != rec.ResultRevision {
			c.violation("promotion.evidence", subject, nil,
				"destination resultingHead does not match resultRevision")
		}
	}
	if rec.Status != promotion.StatusConflict &&
		rec.Result.FromHead != "" && rec.Destination.PriorHead != "" && rec.Result.FromHead != rec.Destination.PriorHead {
		c.violation("promotion.evidence", subject, nil,
			"result fromHead does not match destination priorHead")
	}
}

func branchRefPresent(stateDir, repo, branch string) bool {
	if branch == "" || strings.ContainsAny(branch, `/\`) {
		return false
	}
	p := filepath.Join(stateDir, "repos", repo, "refs", branch)
	b, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(b)) != ""
}

func (c *checker) checkPromotionDelivery(m *promotionModel, subject string) {
	rec := m.Rec
	if rec.Status == promotion.StatusNoop || rec.Action == promotion.ActionRollback {
		if rec.Result.DownstreamTriggered {
			c.violation("promotion.delivery", subject, nil,
				"no-op/rollback promotion claims downstream delivery")
		}
		if rec.Result.DeliveryKey != "" {
			c.violation("promotion.delivery", subject, nil,
				"no-op/rollback promotion records a downstream delivery key")
		}
		return
	}
	if rec.Action != promotion.ActionPromote || rec.Status != promotion.StatusCompleted || rec.NoChanges {
		return
	}
	require := rec.Result.DownstreamTriggered || rec.Result.DeliveryKey != "" || rec.Delivery.Key != ""
	if !require {
		return
	}
	expected := promotionDeliveryKey(rec.Destination.Repo, rec.Destination.Branch, rec.ResultRevision)
	if rec.Result.DeliveryKey != "" && rec.Result.DeliveryKey != expected {
		c.violation("promotion.delivery", subject, nil,
			"promotion delivery key does not match destination/revision key derivation")
	}
	key := rec.Result.DeliveryKey
	if key == "" {
		key = expected
	}
	df := c.loadDeliveryByKey(key, false)
	if df == nil {
		c.violation("promotion.delivery", subject, []string{"delivery:" + key},
			"promotion claims a downstream delivery but no live or compacted delivery record exists")
		return
	}
	c.addEdge(subject, "promotion_delivery", "delivery:"+key)
	if df.Key != expected || df.CommitID != rec.ResultRevision || df.Repo != rec.Destination.Repo || df.Branch != rec.Destination.Branch {
		c.violation("promotion.delivery", subject, []string{"delivery:" + key},
			"promotion delivery record identity does not match the promotion destination/result revision")
	}
}

func (c *checker) checkPromotionRollback(m *promotionModel, subject string) {
	rec := m.Rec
	if rec.Action != promotion.ActionRollback && rec.RollbackOf == "" {
		return
	}
	if rec.RollbackOf == "" {
		c.violation("promotion.rollback", subject, nil,
			"rollback promotion does not name its original promotion")
		return
	}
	if rec.RollbackOf == rec.ID || rec.RollbackOf == m.FileID {
		c.violation("promotion.rollback", subject, nil,
			"rollback promotion targets itself")
		return
	}
	target := c.findPromotionByID(rec.RollbackOf)
	if target == nil {
		c.violation("promotion.rollback", subject, []string{"promotion:" + rec.RollbackOf},
			"rollback target promotion record does not exist")
		return
	}
	c.addEdge(subject, "promotion_rollback", "promotion:"+target.Rec.ID)
	if target.Rec.Destination.Repo != rec.Destination.Repo || target.Rec.Destination.Branch != rec.Destination.Branch {
		c.violation("promotion.rollback", subject, []string{"promotion:" + target.Rec.ID},
			"rollback destination does not match the target promotion destination")
	}
	expectedRev := ""
	if target.Rec.RollbackRevision != nil && *target.Rec.RollbackRevision != "" {
		expectedRev = *target.Rec.RollbackRevision
	} else if target.Rec.Destination.PriorHead != "" {
		expectedRev = target.Rec.Destination.PriorHead
	}
	if expectedRev != "" && rec.ResultRevision != expectedRev {
		c.violation("promotion.rollback", subject, []string{"promotion:" + target.Rec.ID},
			"rollback result revision does not match the target rollback snapshot")
	}
	if target.Rec.Action == promotion.ActionRollback {
		c.violation("promotion.rollback", subject, []string{"promotion:" + target.Rec.ID},
			"rollback promotion targets another rollback record")
	}
	// chain/cycle detection bounded
	seen := map[string]bool{rec.ID: true, m.FileID: true}
	cur := target
	for i := 0; i <= c.limits.maxHistoryDepth && cur != nil; i++ {
		id := cur.Rec.ID
		if id == "" {
			id = cur.FileID
		}
		if seen[id] {
			c.violation("promotion.rollback", subject, []string{"promotion:" + id},
				"rollback promotion chain contains a cycle")
			return
		}
		seen[id] = true
		if cur.Rec.RollbackOf == "" {
			return
		}
		cur = c.findPromotionByID(cur.Rec.RollbackOf)
		if i == c.limits.maxHistoryDepth {
			c.hitBound("maxHistoryDepth")
			return
		}
	}
}

var _ = fmt.Sprintf
