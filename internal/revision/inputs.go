package revision

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/provenance"
)

// CommitChecker is the narrow read-only port used to detect referenced input
// commits that are absent from the control plane.
type CommitChecker interface {
	CommitExists(commitID string) bool
}

func commitmentFromProvenance(c provenance.SourceCommitment) client.RevisionComparisonCommitment {
	path := append([]int{}, c.Path...)
	if path == nil {
		path = []int{}
	}
	return client.RevisionComparisonCommitment{
		Kind:                   c.Kind,
		Path:                   path,
		Key:                    c.Key,
		Name:                   c.Name,
		Repo:                   c.Repo,
		Branch:                 c.Branch,
		Commit:                 c.Commit,
		Connector:              c.Connector,
		Version:                c.Version,
		SpecHash:               c.SpecHash,
		SourceIdentityHash:     c.SourceIdentityHash,
		RunID:                  c.RunID,
		ManifestDigest:         c.ManifestDigest,
		BeforeCheckpointDigest: c.BeforeCheckpointDigest,
		AfterCheckpointDigest:  c.AfterCheckpointDigest,
	}
}

func commitmentIdentity(pipeline string, c client.RevisionComparisonCommitment) string {
	kind := c.Kind
	if kind == "" {
		kind = "input"
	}
	pathParts := make([]string, len(c.Path))
	for i, v := range c.Path {
		pathParts[i] = strconv.Itoa(v)
	}
	return strings.Join([]string{
		pipeline, kind, c.Connector, c.Repo, c.Branch, c.Key, c.Name, strings.Join(pathParts, ","),
	}, "\x00")
}

type commitmentEntry struct {
	pipeline   string
	commitment client.RevisionComparisonCommitment
}

func commitmentMap(side *client.RevisionComparisonInputSide) map[string]commitmentEntry {
	out := map[string]commitmentEntry{}
	if side == nil {
		return out
	}
	seen := map[string]int{}
	for _, p := range side.Producers {
		for _, c := range p.SourceCommitments {
			ident := commitmentIdentity(p.Pipeline, c)
			n := seen[ident]
			seen[ident] = n + 1
			out[ident+"\x00"+strconv.Itoa(n)] = commitmentEntry{pipeline: p.Pipeline, commitment: c}
		}
	}
	return out
}

func commitmentChangedFields(base, head client.RevisionComparisonCommitment) []string {
	fields := []struct {
		name string
		eq   bool
	}{
		{"kind", base.Kind == head.Kind},
		{"path", IntsEqual(base.Path, head.Path)},
		{"key", base.Key == head.Key},
		{"name", base.Name == head.Name},
		{"repo", base.Repo == head.Repo},
		{"branch", base.Branch == head.Branch},
		{"commit", base.Commit == head.Commit},
		{"connector", base.Connector == head.Connector},
		{"version", base.Version == head.Version},
		{"specHash", base.SpecHash == head.SpecHash},
		{"sourceIdentityHash", base.SourceIdentityHash == head.SourceIdentityHash},
		{"runId", base.RunID == head.RunID},
		{"manifestDigest", base.ManifestDigest == head.ManifestDigest},
		{"beforeCheckpointDigest", base.BeforeCheckpointDigest == head.BeforeCheckpointDigest},
		{"afterCheckpointDigest", base.AfterCheckpointDigest == head.AfterCheckpointDigest},
	}
	changed := []string{}
	for _, f := range fields {
		if !f.eq {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// BuildInputs derives the Q2 input-cause comparison over head and optional
// base sides, bounded by jobsLimit and checked against commit availability.
func BuildInputs(head, base *Side, jobsLimit int, checker CommitChecker) client.RevisionComparisonInputs {
	out := client.RevisionComparisonInputs{
		Head:           client.RevisionComparisonInputSide{Producers: []client.RevisionComparisonProducer{}, InputCommits: []string{}},
		Changes:        []client.RevisionComparisonInputChange{},
		ChangedCommits: []client.RevisionComparisonCommitChange{},
		MissingCommits: []string{},
	}
	headSide, headGaps := inputSideFor(head, jobsLimit, checker)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	var baseSide client.RevisionComparisonInputSide
	var baseGaps []client.DatasetGap
	if base != nil {
		baseSide, baseGaps = inputSideFor(base, jobsLimit, checker)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
	}
	if GapPresent(out.Gaps, "producer_jobs_truncated") {
		out.Truncated = true
	}
	missingSet := map[string]bool{}
	for _, g := range out.Gaps {
		if g.Code == "missing_input_commit" && g.Subject != "" {
			missingSet[g.Subject] = true
		}
	}
	for id := range missingSet {
		out.MissingCommits = append(out.MissingCommits, id)
	}
	sort.Strings(out.MissingCommits)

	out.Evidence = append(out.Evidence, Evidence("provenance", head.Resolved.Ref.Commit,
		"/api/v1/repos/"+url.PathEscape(head.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(head.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	for _, pr := range headSide.Producers {
		if pr.JobID != "" && pr.ManifestAvailable && pr.ManifestID != "" {
			out.Evidence = append(out.Evidence, Evidence("manifest", pr.JobID,
				"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
		}
	}
	if base != nil {
		out.Evidence = append(out.Evidence, Evidence("provenance", base.Resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(base.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(base.Resolved.Ref.Commit)+"/provenance", url.Values{}))
		for _, pr := range baseSide.Producers {
			if pr.JobID != "" && pr.ManifestAvailable && pr.ManifestID != "" {
				out.Evidence = append(out.Evidence, Evidence("manifest", pr.JobID,
					"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
			}
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}

	// Producer presence changes (without job identity, so a re-run of the
	// same pipeline does not look like an input change by itself).
	baseProducerKeys := producerPresenceSet(baseSide.Producers)
	headProducerKeys := producerPresenceSet(headSide.Producers)
	producerChanges := SetDifference(baseProducerKeys, headProducerKeys)
	producerAdded := SetDifference(headProducerKeys, baseProducerKeys)
	for _, key := range producerChanges {
		parts := strings.SplitN(key, "\x00", 3)
		out.Changes = append(out.Changes, client.RevisionComparisonInputChange{
			Pipeline: parts[1], Kind: "producer", Path: []int{}, Change: "removed", ChangedFields: []string{},
		})
	}
	for _, key := range producerAdded {
		parts := strings.SplitN(key, "\x00", 3)
		out.Changes = append(out.Changes, client.RevisionComparisonInputChange{
			Pipeline: parts[1], Kind: "producer", Path: []int{}, Change: "added", ChangedFields: []string{},
		})
	}

	baseMap := commitmentMap(&baseSide)
	headMap := commitmentMap(&headSide)
	keySet := map[string]bool{}
	for k := range baseMap {
		keySet[k] = true
	}
	for k := range headMap {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		be, bok := baseMap[key]
		he, hok := headMap[key]
		var change client.RevisionComparisonInputChange
		change.Path = []int{}
		change.ChangedFields = []string{}
		switch {
		case !bok && hok:
			change.Change = "added"
			change.Pipeline = he.pipeline
		case bok && !hok:
			change.Change = "removed"
			change.Pipeline = be.pipeline
		default:
			cf := commitmentChangedFields(be.commitment, he.commitment)
			change.Pipeline = he.pipeline
			change.ChangedFields = cf
			if len(cf) == 0 {
				change.Change = "unchanged"
			} else {
				change.Change = "changed"
			}
		}
		pick := he.commitment
		if !hok {
			pick = be.commitment
		}
		change.Kind = pick.Kind
		if change.Kind == "" {
			change.Kind = "input"
		}
		change.Path = append([]int{}, pick.Path...)
		if change.Path == nil {
			change.Path = []int{}
		}
		change.Key = pick.Key
		change.Name = pick.Name
		change.Repo = pick.Repo
		change.Branch = pick.Branch
		change.Connector = pick.Connector
		if bok {
			cp := be.commitment
			cp.Path = append([]int{}, cp.Path...)
			if cp.Path == nil {
				cp.Path = []int{}
			}
			change.Base = &cp
		}
		if hok {
			cp := he.commitment
			cp.Path = append([]int{}, cp.Path...)
			if cp.Path == nil {
				cp.Path = []int{}
			}
			change.Head = &cp
		}
		out.Changes = append(out.Changes, change)
	}
	sort.SliceStable(out.Changes, func(i, j int) bool {
		a, b := out.Changes[i], out.Changes[j]
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		return a.Change < b.Change
	})

	baseCommits := map[string]bool{}
	for _, id := range baseSide.InputCommits {
		baseCommits[id] = true
	}
	headCommits := map[string]bool{}
	for _, id := range headSide.InputCommits {
		headCommits[id] = true
	}
	commitSet := map[string]bool{}
	for id := range baseCommits {
		commitSet[id] = true
	}
	for id := range headCommits {
		commitSet[id] = true
	}
	commits := make([]string, 0, len(commitSet))
	for id := range commitSet {
		commits = append(commits, id)
	}
	sort.Strings(commits)
	for _, id := range commits {
		switch {
		case baseCommits[id] && !headCommits[id]:
			out.ChangedCommits = append(out.ChangedCommits, client.RevisionComparisonCommitChange{Commit: id, Change: "removed"})
		case !baseCommits[id] && headCommits[id]:
			out.ChangedCommits = append(out.ChangedCommits, client.RevisionComparisonCommitChange{Commit: id, Change: "added"})
		}
	}

	unresolved := false
	for _, g := range out.Gaps {
		if inputsCriticalGap(g.Code) {
			unresolved = true
			break
		}
	}
	if unresolved {
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "input_evidence_incomplete", "producer or input evidence is unavailable or truncated")
	} else if len(headSide.Producers) == 0 && len(baseSide.Producers) == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_producers", "neither revision has recorded producers")
	} else if inputsChanged(out.Changes, out.ChangedCommits) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func inputSideFor(side *Side, jobsLimit int, checker CommitChecker) (client.RevisionComparisonInputSide, []client.DatasetGap) {
	out := client.RevisionComparisonInputSide{
		Producers:    []client.RevisionComparisonProducer{},
		InputCommits: []string{},
	}
	if side == nil {
		return out, nil
	}
	gaps := append([]client.DatasetGap{}, side.ProvGaps...)
	if !side.ProvOK {
		return out, gaps
	}
	producers := side.Prov.Producers
	if len(producers) > jobsLimit {
		gaps = append(gaps, client.DatasetGap{
			Code:    "producer_jobs_truncated",
			Subject: side.Resolved.Ref.Commit,
			Message: fmt.Sprintf("producer list truncated at %d of %d", jobsLimit, len(producers)),
		})
		producers = producers[:jobsLimit]
	}
	commitSet := map[string]bool{}
	for _, p := range producers {
		origin := p.Kind
		if origin == "" {
			origin = "job"
		}
		commitments := make([]client.RevisionComparisonCommitment, 0, len(p.SourceCommitments))
		for _, c := range p.SourceCommitments {
			cm := commitmentFromProvenance(c)
			if cm.Commit != "" {
				commitSet[cm.Commit] = true
			}
			commitments = append(commitments, cm)
		}
		inputCommits := append([]string{}, p.InputCommits...)
		if inputCommits == nil {
			inputCommits = []string{}
		}
		for _, id := range inputCommits {
			if id != "" {
				commitSet[id] = true
			}
		}
		out.Producers = append(out.Producers, client.RevisionComparisonProducer{
			Origin:             origin,
			JobID:              p.JobID,
			Pipeline:           p.Pipeline,
			PipelineVersion:    p.PipelineVersion,
			PipelineVersionRef: p.PipelineVersionRef,
			SpecCommit:         p.SpecCommit,
			OutputCommit:       p.OutputCommit,
			State:              p.State,
			ManifestID:         p.ManifestID,
			ManifestAvailable:  p.ManifestAvailable,
			SourceCommitments:  commitments,
			InputCommits:       inputCommits,
		})
	}
	commits := make([]string, 0, len(commitSet))
	for id := range commitSet {
		commits = append(commits, id)
	}
	sort.Strings(commits)
	out.InputCommits = commits
	for _, id := range commits {
		if !checker.CommitExists(id) {
			gaps = append(gaps, client.DatasetGap{
				Code:    "missing_input_commit",
				Subject: id,
				Message: fmt.Sprintf("input commit %s referenced by revision %s is not present", id, side.Resolved.Ref.Commit),
			})
		}
	}
	return out, gaps
}

func inputsCriticalGap(code string) bool {
	switch code {
	case "provenance_unavailable", "missing_producer_job", "job_record_unreadable",
		"commit_record_missing", "commit_provenance_incomplete",
		"missing_input_commit", "missing_input_bindings", "producer_jobs_truncated":
		return true
	default:
		return false
	}
}

func inputsChanged(changes []client.RevisionComparisonInputChange, commits []client.RevisionComparisonCommitChange) bool {
	if len(commits) > 0 {
		return true
	}
	for _, c := range changes {
		if c.Change != "unchanged" {
			return true
		}
	}
	return false
}

func producerPresenceSet(producers []client.RevisionComparisonProducer) []string {
	counts := map[string]int{}
	out := []string{}
	for _, p := range producers {
		base := p.Origin + "\x00" + p.Pipeline
		n := counts[base]
		counts[base] = n + 1
		out = append(out, base+"\x00"+strconv.Itoa(n))
	}
	sort.Strings(out)
	return out
}
