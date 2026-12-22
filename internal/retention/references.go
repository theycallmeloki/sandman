package retention

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// Reachability source names, matching the GC plan JSON contract.
const (
	SourceBranchHeads        = "branch_heads"
	SourceOpenCommits        = "open_commits"
	SourceRecoveryJournals   = "recovery_journals"
	SourcePendingDeliveries  = "pending_deliveries"
	SourceCommitRecords      = "commit_records"
	SourceTags               = "tags"
	SourceJobEvidence        = "job_evidence"
	SourceReplicationRecords = "replication_records"
)

// JobEvidenceRef is the blob evidence referenced by one durable job
// record: its reproducibility manifest datum results (per-datum input and
// output blob hashes) and, for legacy records without a manifest, the job
// record's own datum result file refs. These blobs can be unreferenced by
// any commit op (for example per-datum contributions concatenated into one
// output path, or a successful datum from a job whose output commit was
// closed empty), so blob GC must protect them explicitly.
type JobEvidenceRef struct {
	JobID string
	SHAs  []string
}

// CommitRef is the retention view of one durable commit record.
type CommitRef struct {
	ID          string
	Repo        string
	Branch      string
	ParentID    string
	Description string
	CreatedAt   string
	Finished    bool
	SHAs        []string
}

// BranchHead is one durable branch ref pointing at a commit id.
type BranchHead struct {
	Repo string
	Head string
}

// JournalRef is one recovery operation journal or transaction finish journal
// reference set. Each entry counts as one recovery-journal root.
type JournalRef struct {
	CommitID    string
	Repo        string
	PrevHead    string
	Pipelines   []string
	SpecCommits []string
}

// PipelineRef maps a pipeline name to its current spec commit.
type PipelineRef struct {
	Name       string
	SpecCommit string
}

// DeliveryRef is one pending delivery reference: an unresolved commit
// delivery (CommitID) or a pending trigger publication identified by the
// commit description it stamps.
type DeliveryRef struct {
	Repo        string
	CommitID    string
	Description string
}

// ReferencesInput is the complete blob-reference snapshot supplied by the
// caller. Building the reference set from it is pure and deterministic.
type ReferencesInput struct {
	Commits           []CommitRef
	BranchHeads       []BranchHead
	Tags              []string
	Journals          []JournalRef
	Pipelines         []PipelineRef
	PendingDeliveries []DeliveryRef
	JobEvidence       []JobEvidenceRef
	// ReplicationBlobs are blob digests protected by destination replica
	// revision records and active source export pins.
	ReplicationBlobs []string
	// JobEvidenceUnavailable counts durable job records that could not be
	// read or parsed to enumerate manifest/datum blob refs. When non-zero,
	// blob reachability is incomplete: blob GC is deferred rather than risk
	// deleting lineage/manifest evidence that could not be accounted for.
	JobEvidenceUnavailable int
}

// ReferenceSet is the immutable union of all blob SHAs reachable from
// retention safety roots, grouped by root source for GC plan reporting.
type ReferenceSet struct {
	roots                  map[string]int
	bySource               map[string]map[string]bool
	all                    map[string]bool
	jobEvidenceUnavailable int
}

// BuildReferences computes the referenced blob set from branch heads, open
// commits, recovery journals, pending deliveries, commit records, and tags.
// Parent ancestry is walked for every commit root; all commit records are
// treated as durable references (matching real GC's safety).
func BuildReferences(in ReferencesInput) ReferenceSet {
	commits := append([]CommitRef(nil), in.Commits...)
	byRepo := map[string]map[string]*CommitRef{}
	byID := map[string]*CommitRef{}
	allCommits := make([]*CommitRef, 0, len(commits))
	for i := range commits {
		c := &commits[i]
		if byRepo[c.Repo] == nil {
			byRepo[c.Repo] = map[string]*CommitRef{}
		}
		byRepo[c.Repo][c.ID] = c
		if _, ok := byID[c.ID]; !ok {
			byID[c.ID] = c
		}
		allCommits = append(allCommits, c)
	}
	findCommit := func(repo, id string) *CommitRef {
		if id == "" {
			return nil
		}
		if repo != "" {
			if m := byRepo[repo]; m != nil {
				if c := m[id]; c != nil {
					return c
				}
			}
		}
		return byID[id]
	}
	roots := map[string]int{}
	bySource := map[string]map[string]bool{}
	addSHAs := func(source string, c *CommitRef) {
		if bySource[source] == nil {
			bySource[source] = map[string]bool{}
		}
		for _, sha := range c.SHAs {
			if sha != "" {
				bySource[source][sha] = true
			}
		}
	}
	markCommit := func(source, repo, id string) bool {
		seen := map[string]bool{}
		marked := false
		curRepo, curID := repo, id
		for curID != "" {
			key := curRepo + "\x00" + curID
			if seen[key] {
				break
			}
			seen[key] = true
			c := findCommit(curRepo, curID)
			if c == nil {
				break
			}
			marked = true
			addSHAs(source, c)
			if c.Repo != "" {
				curRepo = c.Repo
			}
			curID = c.ParentID
		}
		return marked
	}

	for _, ref := range in.BranchHeads {
		if ref.Head == "" {
			continue
		}
		roots[SourceBranchHeads]++
		markCommit(SourceBranchHeads, ref.Repo, ref.Head)
	}
	for _, c := range allCommits {
		if !OpenCommit(*c) {
			continue
		}
		roots[SourceOpenCommits]++
		markCommit(SourceOpenCommits, c.Repo, c.ID)
	}

	pipelines := map[string]string{}
	for _, p := range in.Pipelines {
		if p.Name != "" && p.SpecCommit != "" {
			pipelines[p.Name] = p.SpecCommit
		}
	}
	for _, j := range in.Journals {
		roots[SourceRecoveryJournals]++
		if j.CommitID != "" {
			markCommit(SourceRecoveryJournals, j.Repo, j.CommitID)
		}
		if j.PrevHead != "" {
			markCommit(SourceRecoveryJournals, j.Repo, j.PrevHead)
		}
		for _, name := range j.Pipelines {
			if spec := pipelines[name]; spec != "" {
				markCommit(SourceRecoveryJournals, "spec", spec)
			}
		}
		for _, spec := range j.SpecCommits {
			if spec != "" {
				markCommit(SourceRecoveryJournals, "spec", spec)
			}
		}
	}

	triggerDescriptions := map[string]bool{}
	for _, d := range in.PendingDeliveries {
		roots[SourcePendingDeliveries]++
		if d.CommitID != "" {
			markCommit(SourcePendingDeliveries, d.Repo, d.CommitID)
		}
		if d.Description != "" {
			triggerDescriptions[d.Description] = true
		}
	}
	if len(triggerDescriptions) > 0 {
		for _, c := range allCommits {
			if c.Description != "" && triggerDescriptions[c.Description] {
				markCommit(SourcePendingDeliveries, c.Repo, c.ID)
			}
		}
	}

	roots[SourceCommitRecords] = len(allCommits)
	for _, c := range allCommits {
		addSHAs(SourceCommitRecords, c)
	}

	for _, sha := range in.Tags {
		if sha == "" {
			continue
		}
		roots[SourceTags]++
		if bySource[SourceTags] == nil {
			bySource[SourceTags] = map[string]bool{}
		}
		bySource[SourceTags][sha] = true
	}

	// Durable job records carry manifest/datum blob references that may
	// not be reachable from any commit op. Treat every readable job record
	// as a protection root so lineage, trace, compare, and failed-only
	// replay evidence stay intact under GC.
	if bySource[SourceReplicationRecords] == nil {
		bySource[SourceReplicationRecords] = map[string]bool{}
	}
	for _, sha := range in.ReplicationBlobs {
		if sha == "" {
			continue
		}
		roots[SourceReplicationRecords]++
		bySource[SourceReplicationRecords][sha] = true
	}

	for _, je := range in.JobEvidence {
		roots[SourceJobEvidence]++
		if bySource[SourceJobEvidence] == nil {
			bySource[SourceJobEvidence] = map[string]bool{}
		}
		for _, sha := range je.SHAs {
			if sha == "" {
				continue
			}
			bySource[SourceJobEvidence][sha] = true
		}
	}

	all := map[string]bool{}
	for _, set := range bySource {
		for sha := range set {
			all[sha] = true
		}
	}
	return ReferenceSet{roots: roots, bySource: bySource, all: all, jobEvidenceUnavailable: in.JobEvidenceUnavailable}
}

// JobEvidenceUnavailable reports how many durable job records could not be
// read/parsed when the reference snapshot was built.
func (r ReferenceSet) JobEvidenceUnavailable() int {
	return r.jobEvidenceUnavailable
}

// Referenced reports whether sha is protected by any retention safety root.
func (r ReferenceSet) Referenced(sha string) bool {
	return r.all[sha]
}

// Reachability summarizes each root source's present protected objects and
// bytes. A blob reachable from several sources is counted by each, matching
// the GC plan contract.
func (r ReferenceSet) Reachability(objectSizes map[string]int64) client.GCReachability {
	summary := func(source string) client.GCReachSource {
		out := client.GCReachSource{Roots: r.roots[source]}
		for sha := range r.bySource[source] {
			if size, ok := objectSizes[sha]; ok {
				out.ProtectedObjects++
				out.ProtectedBytes += size
			}
		}
		return out
	}
	return client.GCReachability{
		BranchHeads:        summary(SourceBranchHeads),
		OpenCommits:        summary(SourceOpenCommits),
		RecoveryJournals:   summary(SourceRecoveryJournals),
		PendingDeliveries:  summary(SourcePendingDeliveries),
		CommitRecords:      summary(SourceCommitRecords),
		Tags:               summary(SourceTags),
		JobEvidence:        summary(SourceJobEvidence),
		ReplicationRecords: summary(SourceReplicationRecords),
	}
}

// CountStaleOpenCommits counts open commits older than age using their
// created timestamp.
func CountStaleOpenCommits(commits []CommitRef, now time.Time, age time.Duration) int {
	n := 0
	for _, c := range commits {
		if !OpenCommit(c) {
			continue
		}
		created, ok := parseRecordTime(c.CreatedAt)
		if !ok || now.Sub(created) <= age {
			continue
		}
		n++
	}
	return n
}

// ScanObjects inventories the content-addressed object store. known is false
// when the object tree or an entry cannot be read; a missing object store is
// known and empty.
func ScanObjects(stateDir string) (map[string]int64, bool) {
	out := map[string]int64{}
	objectsDir := objectStoreDir(stateDir)
	entries, err := os.ReadDir(objectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, true
		}
		return out, false
	}
	known := true
	for _, e := range entries {
		if !e.IsDir() || len(e.Name()) != 2 {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(objectsDir, e.Name()))
		if err != nil {
			known = false
			continue
		}
		for _, b := range sub {
			if b.IsDir() {
				continue
			}
			info, err := b.Info()
			if err != nil {
				known = false
				continue
			}
			out[e.Name()+b.Name()] = info.Size()
		}
	}
	return out, known
}

// ReclaimableBlobs estimates unreferenced object files/bytes using the same
// reference policy as the retention plan. An unreadable object tree reports
// Known=false rather than zero.
func ReclaimableBlobs(stateDir string, refs ReferenceSet) client.ReclaimableStorage {
	if refs.JobEvidenceUnavailable() > 0 {
		return client.ReclaimableStorage{Known: false}
	}
	sizes, known := ScanObjects(stateDir)
	out := client.ReclaimableStorage{Known: known}
	for sha, size := range sizes {
		if refs.Referenced(sha) {
			continue
		}
		out.Objects++
		out.Bytes += size
	}
	return out
}

// PlanUnreferencedBlobs computes the retention plan's unreferenced blob
// category from the same reference safety policy.
func PlanUnreferencedBlobs(stateDir string, refs ReferencesInput, now time.Time) client.RetentionCategory {
	cat := client.RetentionCategory{Name: stateinventory.RetentionCategory(stateinventory.RetentionUnreferencedBlobs)}
	if refs.JobEvidenceUnavailable > 0 {
		cat.Detail = fmt.Sprintf("blob collection deferred: %d job record(s) unreadable; lineage/manifest evidence cannot be verified", refs.JobEvidenceUnavailable)
		return cat
	}
	set := BuildReferences(refs)
	reclaim := ReclaimableBlobs(stateDir, set)
	if !reclaim.Known {
		cat.Detail = "object store unknown"
		return cat
	}
	cat.Remove = reclaim.Objects
	cat.RemoveBytes = reclaim.Bytes
	if stale := CountStaleOpenCommits(refs.Commits, now, DefaultStaleOpenCommitAge); stale > 0 {
		cat.Detail = fmt.Sprintf("%d stale open commit(s) referenced blobs are protected", stale)
	}
	return cat
}

func sortedObjectSHAs(sizes map[string]int64) []string {
	shas := make([]string, 0, len(sizes))
	for sha := range sizes {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	return shas
}
