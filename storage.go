package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	jobindex "sandman/internal/jobs/index"
	"sandman/internal/publication"
	"sandman/internal/retention"
	"sandman/internal/stateinventory"
)

// Job scratch subtrees are owned by internal/retention (retention.IsScratchDir);
// everything else under jobs/ is metadata.

type storageCommitOp struct {
	Path   string `json:"path"`
	SHA    string `json:"sha"`
	Size   uint64 `json:"size"`
	Delete bool   `json:"delete,omitempty"`
}

type storageCommitFile struct {
	Path string `json:"path"`
	SHA  string `json:"sha"`
	Size uint64 `json:"size"`
}

// storageCommitAttr is the subset of a commit record needed by storage
// accounting, attribution, and dry-run reachability. It decodes both the
// ordered-ops model and the legacy files fallback.
type storageCommitAttr struct {
	ID              string              `json:"id"`
	Repo            string              `json:"repo"`
	Branch          string              `json:"branch"`
	Description     string              `json:"description,omitempty"`
	ParentID        string              `json:"parentId,omitempty"`
	CreatedAt       string              `json:"createdAt,omitempty"`
	Started         bool                `json:"started"`
	Finished        bool                `json:"finished"`
	Lifecycle       string              `json:"lifecycle,omitempty"`
	ManagedJobID    string              `json:"managedJobId,omitempty"`
	ManagedPipeline string              `json:"managedPipeline,omitempty"`
	Provenance      []string            `json:"provenance,omitempty"`
	Ops             []storageCommitOp   `json:"ops,omitempty"`
	Files           []storageCommitFile `json:"files,omitempty"`
}

func (c *storageCommitAttr) logicalBytes() int64 {
	var total int64
	if len(c.Ops) > 0 {
		for _, op := range c.Ops {
			total += int64(op.Size)
		}
		return total
	}
	for _, f := range c.Files {
		total += int64(f.Size)
	}
	return total
}

func (c *storageCommitAttr) shas() []string {
	out := make([]string, 0, len(c.Ops)+len(c.Files))
	for _, op := range c.Ops {
		if op.SHA != "" {
			out = append(out, op.SHA)
		}
	}
	for _, f := range c.Files {
		if f.SHA != "" {
			out = append(out, f.SHA)
		}
	}
	return out
}

// readStorageRepoCommits reads every commit record in every repository
// directory (including the internal spec repository). No job history is
// scanned here; repository commits are the storage report's logical index.
func (d *daemon) readStorageRepoCommits() ([]string, map[string][]*storageCommitAttr, error) {
	reposDir := filepath.Join(d.state, stateinventory.RootRepos)
	entries, err := os.ReadDir(reposDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, map[string][]*storageCommitAttr{}, nil
		}
		return nil, nil, fmt.Errorf("storage: repos: %w", err)
	}
	var repos []string
	byRepo := map[string][]*storageCommitAttr{}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		repos = append(repos, e.Name())
		commitsDir := filepath.Join(reposDir, e.Name(), "commits")
		commits, err := os.ReadDir(commitsDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, nil, fmt.Errorf("storage: repo %s: %w", e.Name(), err)
		}
		for _, ce := range commits {
			if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(commitsDir, ce.Name()))
			if err != nil {
				return nil, nil, fmt.Errorf("storage: commit %s/%s: %w", e.Name(), ce.Name(), err)
			}
			var rec storageCommitAttr
			if err := json.Unmarshal(b, &rec); err != nil {
				return nil, nil, fmt.Errorf("storage: commit %s/%s: %w", e.Name(), ce.Name(), err)
			}
			if rec.ID == "" {
				rec.ID = strings.TrimSuffix(ce.Name(), ".json")
			}
			if rec.Repo == "" {
				rec.Repo = e.Name()
			}
			if rec.CreatedAt == "" {
				if info, err := ce.Info(); err == nil {
					rec.CreatedAt = info.ModTime().UTC().Format(time.RFC3339Nano)
				}
			}
			byRepo[e.Name()] = append(byRepo[e.Name()], &rec)
		}
	}
	sort.Strings(repos)
	return repos, byRepo, nil
}

// readOnlyJobIndex reads the durable job index without rebuilding or writing
// it. A missing or corrupt index simply yields no job attribution; storage
// reporting and dry-run GC never mutate state.
func (d *daemon) readOnlyJobIndex() (map[string]client.Job, bool) {
	entries, err := jobindex.LoadFile(d.jobIndex().Path())
	if err != nil {
		return nil, false
	}
	return entries, true
}

func readOnlyActiveDeliveryState(state string) bool {
	return retention.IsPendingDeliveryState(state)
}

// readOnlyUnresolvedCommitDeliveries lists pending/delivering commit delivery
// records without touching the derived unresolved index. It reads the index
// file when valid and otherwise scans live delivery records read-only.
func (d *daemon) readOnlyUnresolvedCommitDeliveries() []publication.Record {
	store := d.runtime().deliveryStore
	var keys []string
	validIndex := false
	if b, err := os.ReadFile(store.IndexPath()); err == nil {
		var idx struct {
			Version int      `json:"version"`
			Keys    []string `json:"keys"`
		}
		if json.Unmarshal(b, &idx) == nil && idx.Version == 1 && idx.Keys != nil {
			keys = idx.Keys
			validIndex = true
		}
	}
	seen := map[string]bool{}
	out := make([]publication.Record, 0)
	add := func(rec publication.Record) {
		if rec.Key == "" || !readOnlyActiveDeliveryState(rec.State) || seen[rec.Key] {
			return
		}
		seen[rec.Key] = true
		out = append(out, rec)
	}
	if validIndex {
		for _, key := range keys {
			if rec, ok := store.Load(key); ok {
				add(rec)
			}
		}
	} else if entries, err := os.ReadDir(store.Dir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(store.Dir, e.Name()))
			if err != nil {
				continue
			}
			var rec publication.Record
			if json.Unmarshal(b, &rec) == nil {
				add(rec)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

type storagePipelineInfo struct {
	name       string
	specCommit string
}

// readStoragePipelines returns pipeline names and their current spec commit
// from the control-plane pipeline records. This is bounded metadata, not job
// history.
func (d *daemon) readStoragePipelines() map[string]storagePipelineInfo {
	out := map[string]storagePipelineInfo{}
	entries, err := os.ReadDir(filepath.Join(d.state, stateinventory.RootPipelines))
	if err != nil {
		return out
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.state, stateinventory.RootPipelines, e.Name()))
		if err != nil {
			continue
		}
		var rec pipelineRec
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		name := rec.Pipeline.Name
		if name == "" {
			name = strings.TrimSuffix(e.Name(), ".json")
		}
		out[name] = storagePipelineInfo{name: name, specCommit: rec.SpecCommit}
	}
	return out
}

func storageDeliveryPipelineOwner(rec publication.Record) string {
	if len(rec.Subscribers) == 1 {
		for p := range rec.Subscribers {
			return p
		}
	}
	return ""
}

type storagePendingOwner struct {
	repo     string
	pipeline string
}

type storageAttrCounts struct {
	Commits              int
	LogicalBytes         int64
	UniqueBlobBytes      int64
	Blobs                int
	MetadataBytes        int64
	JobScratchBytes      int64
	LogsBytes            int64
	PendingDeliveries    int
	PendingDeliveryBytes int64
}

type storageAttrEntry struct {
	name     string
	pipeline string
	repos    map[string]bool
	counts   storageAttrCounts
}

func storageEntryFromCounts(name string, c storageAttrCounts) client.StorageAttributionEntry {
	return client.StorageAttributionEntry{
		Name:                 name,
		Commits:              c.Commits,
		LogicalBytes:         c.LogicalBytes,
		UniqueBlobBytes:      c.UniqueBlobBytes,
		DedupSavingsBytes:    c.LogicalBytes - c.UniqueBlobBytes,
		Blobs:                c.Blobs,
		MetadataBytes:        c.MetadataBytes,
		JobScratchBytes:      c.JobScratchBytes,
		LogsBytes:            c.LogsBytes,
		PendingDeliveries:    c.PendingDeliveries,
		PendingDeliveryBytes: c.PendingDeliveryBytes,
	}
}

func storageTotalsFromReport(out client.StorageReport, commits int) client.StorageAttributionTotals {
	return client.StorageAttributionTotals{
		Commits:              commits,
		LogicalBytes:         out.Repositories.LogicalBytes,
		UniqueBlobBytes:      out.Repositories.UniqueBlobBytes,
		DedupSavingsBytes:    out.Repositories.DedupSavingsBytes,
		Blobs:                out.Repositories.Blobs,
		MetadataBytes:        out.MetadataBytes,
		JobScratchBytes:      out.JobScratchBytes,
		LogsBytes:            out.LogsBytes,
		PendingDeliveries:    out.PendingDeliveries.Count,
		PendingDeliveryBytes: out.PendingDeliveries.Bytes,
	}
}

func storageUnattributed(total client.StorageAttributionTotals, entries []client.StorageAttributionEntry) client.StorageAttributionTotals {
	var sum client.StorageAttributionTotals
	for _, e := range entries {
		sum.Commits += e.Commits
		sum.LogicalBytes += e.LogicalBytes
		sum.UniqueBlobBytes += e.UniqueBlobBytes
		sum.DedupSavingsBytes += e.DedupSavingsBytes
		sum.Blobs += e.Blobs
		sum.MetadataBytes += e.MetadataBytes
		sum.JobScratchBytes += e.JobScratchBytes
		sum.LogsBytes += e.LogsBytes
		sum.PendingDeliveries += e.PendingDeliveries
		sum.PendingDeliveryBytes += e.PendingDeliveryBytes
	}
	return client.StorageAttributionTotals{
		Commits:              total.Commits - sum.Commits,
		LogicalBytes:         total.LogicalBytes - sum.LogicalBytes,
		UniqueBlobBytes:      total.UniqueBlobBytes - sum.UniqueBlobBytes,
		DedupSavingsBytes:    total.DedupSavingsBytes - sum.DedupSavingsBytes,
		Blobs:                total.Blobs - sum.Blobs,
		MetadataBytes:        total.MetadataBytes - sum.MetadataBytes,
		JobScratchBytes:      total.JobScratchBytes - sum.JobScratchBytes,
		LogsBytes:            total.LogsBytes - sum.LogsBytes,
		PendingDeliveries:    total.PendingDeliveries - sum.PendingDeliveries,
		PendingDeliveryBytes: total.PendingDeliveryBytes - sum.PendingDeliveryBytes,
	}
}

// storageReport accounts for state bytes without scanning job history: job
// metadata is the durable index/control-plane files, while scratch is counted
// by walking the state tree once. Repository logical bytes come from commit
// records; unique blob bytes come from the content-addressed object tree.
func (d *daemon) storageReport(now time.Time) (client.StorageReport, error) {
	out := client.StorageReport{
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
		Dispositions: client.StorageDispositionRoot{
			Root: stateinventory.RootDispositions,
		},
	}

	repoNames, commitsByRepo, err := d.readStorageRepoCommits()
	if err != nil {
		return out, err
	}
	out.Repositories.Repos = len(repoNames)

	pipelines := d.readStoragePipelines()
	pipelineNames := map[string]bool{}
	specPipeline := map[string]string{}
	for name, info := range pipelines {
		pipelineNames[name] = true
		if info.specCommit != "" {
			specPipeline[info.specCommit] = name
		}
	}
	jobIndex, jobIndexOK := d.readOnlyJobIndex()
	jobPipeline := map[string]string{}
	outputCommitPipeline := map[string]string{}
	if jobIndexOK {
		jobIDs := make([]string, 0, len(jobIndex))
		for id := range jobIndex {
			jobIDs = append(jobIDs, id)
		}
		sort.Strings(jobIDs)
		for _, id := range jobIDs {
			j := jobIndex[id]
			if j.Pipeline == "" {
				continue
			}
			jobPipeline[id] = j.Pipeline
			pipelineNames[j.Pipeline] = true
			if j.OutputCommit != "" {
				if prev, ok := outputCommitPipeline[j.OutputCommit]; !ok || j.Pipeline < prev {
					outputCommitPipeline[j.OutputCommit] = j.Pipeline
				}
			}
		}
	}

	repoEntries := map[string]*storageAttrEntry{}
	ensureRepo := func(name string) *storageAttrEntry {
		e := repoEntries[name]
		if e == nil {
			e = &storageAttrEntry{name: name}
			if pipelineNames[name] {
				e.pipeline = name
			}
			repoEntries[name] = e
		}
		return e
	}
	for _, repo := range repoNames {
		ensureRepo(repo)
	}
	pipelineEntries := map[string]*storageAttrEntry{}
	ensurePipeline := func(name string) *storageAttrEntry {
		e := pipelineEntries[name]
		if e == nil {
			e = &storageAttrEntry{name: name, repos: map[string]bool{}}
			pipelineEntries[name] = e
		}
		return e
	}
	for name := range pipelineNames {
		ensurePipeline(name)
	}

	// Logical repository data and commit references for attribution.
	repoRefs := map[string]map[string]bool{}
	revRepoRefs := map[string]map[string]bool{}
	revPipelineRefs := map[string]map[string]bool{}
	totalCommits := 0
	for _, repo := range repoNames {
		re := ensureRepo(repo)
		refs := map[string]bool{}
		repoRefs[repo] = refs
		for _, c := range commitsByRepo[repo] {
			totalCommits++
			logical := c.logicalBytes()
			out.Repositories.LogicalBytes += logical
			re.counts.Commits++
			re.counts.LogicalBytes += logical

			pipelineOwner := ""
			if pipelineNames[c.Repo] {
				pipelineOwner = c.Repo
			} else if p, ok := specPipeline[c.ID]; ok {
				pipelineOwner = p
			} else {
				best := ""
				for _, prov := range c.Provenance {
					if p, ok := specPipeline[prov]; ok && (best == "" || p < best) {
						best = p
					}
				}
				if best != "" {
					pipelineOwner = best
				} else if p, ok := outputCommitPipeline[c.ID]; ok {
					pipelineOwner = p
				}
			}
			var pe *storageAttrEntry
			if pipelineOwner != "" {
				pe = ensurePipeline(pipelineOwner)
				pe.counts.Commits++
				pe.counts.LogicalBytes += logical
				pe.repos[repo] = true
			}
			for _, sha := range c.shas() {
				if sha == "" {
					continue
				}
				refs[sha] = true
				if revRepoRefs[sha] == nil {
					revRepoRefs[sha] = map[string]bool{}
				}
				revRepoRefs[sha][repo] = true
				if pe != nil {
					if revPipelineRefs[sha] == nil {
						revPipelineRefs[sha] = map[string]bool{}
					}
					revPipelineRefs[sha][pipelineOwner] = true
				}
			}
		}
	}

	pendingOwners := map[string]storagePendingOwner{}
	pendingRecords := make([]storagePendingOwner, 0)
	pendingCount := 0
	for _, rec := range d.readOnlyUnresolvedCommitDeliveries() {
		pendingCount++
		owner := storagePendingOwner{repo: rec.Repo, pipeline: storageDeliveryPipelineOwner(rec)}
		pendingRecords = append(pendingRecords, owner)
		pendingOwners[filepath.Clean(d.runtime().deliveryStore.Path(rec.Key))] = owner
	}
	if triggerRecs, err := d.allTriggerDeliveriesChecked(); err == nil {
		for _, rec := range triggerRecs {
			pendingCount++
			owner := storagePendingOwner{repo: rec.Repo, pipeline: rec.Pipeline}
			pendingRecords = append(pendingRecords, owner)
			pendingOwners[filepath.Clean(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID))] = owner
		}
	}
	out.PendingDeliveries.Count = pendingCount
	for _, owner := range pendingRecords {
		if owner.repo != "" {
			if re, ok := repoEntries[owner.repo]; ok {
				re.counts.PendingDeliveries++
			}
		}
		if owner.pipeline != "" {
			pe := ensurePipeline(owner.pipeline)
			pe.counts.PendingDeliveries++
		}
	}

	objectSizes := map[string]int64{}
	objectBlobEligible := map[string]bool{}
	repoMeta := map[string]int64{}
	pipelineMeta := map[string]int64{}
	repoScratch := map[string]int64{}
	pipelineScratch := map[string]int64{}
	repoLogs := map[string]int64{}
	pipelineLogs := map[string]int64{}
	repoPending := map[string]int64{}
	pipelinePending := map[string]int64{}

	// Single walk over the state tree: classify regular files into storage
	// categories and attribute them to repo/pipeline owners using the
	// registered state root names. Paths are never returned; only aggregates
	// leave this function.
	reposPrefix := stateinventory.RootRepos + "/"
	objectsPrefix := stateinventory.RootRepos + "/.objects/"
	logsPrefix := stateinventory.RootLogs + "/"
	jobsPrefix := stateinventory.RootJobs + "/"
	pipelinesPrefix := stateinventory.RootPipelines + "/"
	dispositionsPrefix := stateinventory.RootDispositions + "/"
	dispositionCommits := map[string]bool{}
	err = filepath.WalkDir(d.state, func(path string, de os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if de.IsDir() {
			return nil
		}
		info, err := de.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(d.state, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		size := info.Size()
		pendingOwner, isPendingPath := pendingOwners[filepath.Clean(path)]
		switch {
		case strings.HasPrefix(rel, objectsPrefix):
			parts := strings.Split(rel, "/")
			if len(parts) >= 4 {
				sha := parts[2] + parts[3]
				objectSizes[sha] = size
				objectBlobEligible[sha] = !strings.HasPrefix(parts[3], ".") && !strings.HasSuffix(parts[3], ".tmp")
			}
			out.Repositories.UniqueBlobBytes += size
			if !strings.HasPrefix(de.Name(), ".") && !strings.HasSuffix(de.Name(), ".tmp") {
				out.Repositories.Blobs++
			}
		case strings.HasPrefix(rel, logsPrefix):
			out.LogsBytes += size
			parts := strings.Split(rel, "/")
			if len(parts) >= 2 {
				if id, ok := retention.LogJobID(parts[1]); ok {
					if p := jobPipeline[id]; p != "" {
						pipelineLogs[p] += size
					}
				}
			}
		case strings.HasPrefix(rel, jobsPrefix):
			parts := strings.Split(rel, "/")
			if len(parts) >= 3 && retention.IsScratchDir(parts[2]) {
				out.JobScratchBytes += size
				if p := jobPipeline[parts[1]]; p != "" {
					pipelineScratch[p] += size
				}
			} else {
				out.MetadataBytes += size
				if len(parts) >= 2 {
					if p := jobPipeline[parts[1]]; p != "" {
						pipelineMeta[p] += size
					}
				}
			}
		case isPendingPath:
			out.PendingDeliveries.Bytes += size
			if pendingOwner.repo != "" {
				repoPending[pendingOwner.repo] += size
			}
			if pendingOwner.pipeline != "" {
				pipelinePending[pendingOwner.pipeline] += size
			}
		case strings.HasPrefix(rel, dispositionsPrefix):
			// Dispositions remain part of MetadataBytes (no double-count
			// change in attribution totals); the dedicated root summary is
			// a redacted per-root breakdown with counts and bytes only.
			out.MetadataBytes += size
			out.Dispositions.Bytes += size
			parts := strings.Split(rel, "/")
			if len(parts) >= 3 && storeValidJobID(parts[1]) {
				dispositionCommits[parts[1]] = true
				name := parts[2]
				if strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") && !strings.HasSuffix(name, ".tmp") {
					out.Dispositions.Records++
				}
			}
		default:
			out.MetadataBytes += size
			if strings.HasPrefix(rel, reposPrefix) {
				parts := strings.Split(rel, "/")
				if len(parts) >= 2 && parts[1] != ".objects" {
					repo := parts[1]
					repoMeta[repo] += size
					if pipelineNames[repo] {
						pipelineMeta[repo] += size
					}
				}
			} else if strings.HasPrefix(rel, pipelinesPrefix) {
				parts := strings.Split(rel, "/")
				if len(parts) >= 2 {
					name := strings.TrimSuffix(parts[1], ".json")
					if name != "" && !strings.HasPrefix(name, ".") {
						pipelineMeta[name] += size
					}
				}
			}
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return out, fmt.Errorf("storage: walk state: %w", err)
	}
	if out.Repositories.LogicalBytes > out.Repositories.UniqueBlobBytes {
		out.Repositories.DedupSavingsBytes = out.Repositories.LogicalBytes - out.Repositories.UniqueBlobBytes
	}
	out.Dispositions.Commits = len(dispositionCommits)

	// Allocate each object file to one deterministic owner: the
	// lexicographically first referencing repository/pipeline. Object files
	// referenced by no commit remain unattributed.
	objectSHAs := make([]string, 0, len(objectSizes))
	for sha := range objectSizes {
		objectSHAs = append(objectSHAs, sha)
	}
	sort.Strings(objectSHAs)
	for _, sha := range objectSHAs {
		size := objectSizes[sha]
		if repos := revRepoRefs[sha]; len(repos) > 0 {
			owner := sortedMapKey(repos)
			re := ensureRepo(owner)
			re.counts.UniqueBlobBytes += size
			if objectBlobEligible[sha] {
				re.counts.Blobs++
			}
		}
		if pipes := revPipelineRefs[sha]; len(pipes) > 0 {
			owner := sortedMapKey(pipes)
			pe := ensurePipeline(owner)
			pe.counts.UniqueBlobBytes += size
			if objectBlobEligible[sha] {
				pe.counts.Blobs++
			}
		}
	}

	for repo, e := range repoEntries {
		e.counts.MetadataBytes = repoMeta[repo]
		e.counts.JobScratchBytes = repoScratch[repo]
		e.counts.LogsBytes = repoLogs[repo]
		e.counts.PendingDeliveryBytes = repoPending[repo]
	}
	for name, e := range pipelineEntries {
		e.counts.MetadataBytes = pipelineMeta[name]
		e.counts.JobScratchBytes = pipelineScratch[name]
		e.counts.LogsBytes = pipelineLogs[name]
		e.counts.PendingDeliveryBytes = pipelinePending[name]
	}

	repoList := make([]client.StorageAttributionEntry, 0, len(repoEntries))
	for _, name := range sortedMapKeys(repoEntries) {
		e := repoEntries[name]
		entry := storageEntryFromCounts(name, e.counts)
		entry.Pipeline = e.pipeline
		repoList = append(repoList, entry)
	}
	pipelineList := make([]client.StorageAttributionEntry, 0, len(pipelineEntries))
	for _, name := range sortedMapKeys(pipelineEntries) {
		e := pipelineEntries[name]
		entry := storageEntryFromCounts(name, e.counts)
		entry.Repositories = sortedMapKeys(e.repos)
		pipelineList = append(pipelineList, entry)
	}
	totals := storageTotalsFromReport(out, totalCommits)
	out.Attribution = client.StorageAttribution{
		ByRepository: client.StorageAttributionBreakdown{
			Entries:      repoList,
			Unattributed: storageUnattributed(totals, repoList),
			Totals:       totals,
		},
		ByPipeline: client.StorageAttributionBreakdown{
			Entries:      pipelineList,
			Unattributed: storageUnattributed(totals, pipelineList),
			Totals:       totals,
		},
	}

	refs := d.retentionReferencesFrom(repoNames, commitsByRepo)
	reclaim := retention.ReclaimableBlobs(d.state, retention.BuildReferences(refs))
	out.ReclaimableKnown = reclaim.Known
	out.ReclaimableBytes = reclaim.Bytes
	out.ReclaimableObjects = reclaim.Objects
	out.Capacity = client.StorageCapacity(d.storageHealth())
	return out, nil
}

func sortedMapKey(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}

func sortedMapKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

const gcBlobCandidateReason = retention.GCBlobCandidateReason
const gcScratchCandidateReason = retention.GCScratchCandidateReason
