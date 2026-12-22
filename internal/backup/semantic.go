package backup

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"sandman/internal/disposition"
)

// Semantic verification checks the cross-file reference graph of a backup
// archive after the manifest/checksum pass: jobs' input/output/stats/spec
// commits, repository refs and parent chains, content-addressed blobs,
// pipeline specification commits, delivery references, active transaction
// journals, backfill plan/progress references, promotion/rollback evidence,
// and quarantine commits. It never mutates state.
//
// Legitimate retention and deletion states are explicitly allowed (never
// reported as issues) and recorded as allowances in the result:
//   - unreferenced .objects blobs may have been garbage collected (only
//     blobs referenced by commit ops or job datum evidence are checked);
//   - terminal job scratch trees and rotated logs are not required (job
//     records and repository evidence remain authoritative);
//   - terminal deliveries may be compacted to acknowledgement tombstones,
//     and a terminal delivered/suppressed delivery (or compacted tombstone)
//     may outlive a commit/job removed by operational deletion;
//   - a deleted branch does not make commits unreachable for audit/job
//     references (only existing refs are checked);
//   - immutable promotion audit records may reference a repository that was
//     later removed (the whole repo tree is absent); a present repo with a
//     missing commit is still corruption;
//   - an old failed/killed backfill item whose job record was removed may
//     retain an output-commit reference to the deleted job's commit.
type SemanticIssue struct {
	Code      string `json:"code"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference,omitempty"`
	Message   string `json:"message"`
}

// SemanticAllowance records a verified, explicitly tolerated deletion or
// retention state so operators can audit why a dangling-looking reference
// did not fail verification.
type SemanticAllowance struct {
	Code      string `json:"code"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference,omitempty"`
	Reason    string `json:"reason"`
}

// SemanticResult summarizes the semantic reference checks performed on an
// archive.
type SemanticResult struct {
	Checked         bool                `json:"checked"`
	Repos           int                 `json:"repos"`
	Commits         int                 `json:"commits"`
	Refs            int                 `json:"refs"`
	Jobs            int                 `json:"jobs"`
	Pipelines       int                 `json:"pipelines"`
	Deliveries      int                 `json:"deliveries"`
	Transactions    int                 `json:"transactions"`
	JournalEntries  int                 `json:"journalEntries"`
	Backfills       int                 `json:"backfills"`
	Promotions      int                 `json:"promotions"`
	QualityReports  int                 `json:"qualityReports"`
	Dispositions    int                 `json:"dispositions"`
	Allowances      []SemanticAllowance `json:"allowances,omitempty"`
	AllowanceCounts map[string]int      `json:"allowanceCounts,omitempty"`
}

// SemanticError reports every semantic inconsistency found in an archive.
type SemanticError struct {
	Issues []SemanticIssue `json:"issues"`
}

func (e *SemanticError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "backup semantic verify: inconsistent archive"
	}
	first := e.Issues[0]
	msg := fmt.Sprintf("backup semantic verify: %d inconsistency(ies): %s", len(e.Issues), formatSemanticIssue(first))
	if len(e.Issues) > 1 {
		msg += fmt.Sprintf("; and %d more", len(e.Issues)-1)
	}
	return msg
}

func formatSemanticIssue(i SemanticIssue) string {
	var b strings.Builder
	b.WriteString(i.Code)
	if i.Path != "" {
		b.WriteString(" at ")
		b.WriteString(i.Path)
	}
	if i.Reference != "" {
		b.WriteString(" (ref ")
		b.WriteString(i.Reference)
		b.WriteString(")")
	}
	if i.Message != "" {
		b.WriteString(": ")
		b.WriteString(i.Message)
	}
	return b.String()
}

type semBinding struct {
	Path   []int  `json:"path,omitempty"`
	Key    string `json:"key,omitempty"`
	Name   string `json:"name,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
}

type semOp struct {
	Path      string `json:"path"`
	SHA       string `json:"sha"`
	Size      uint64 `json:"size"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Delete    bool   `json:"delete,omitempty"`
}

type semCommit struct {
	ID         string   `json:"id"`
	Repo       string   `json:"repo"`
	Branch     string   `json:"branch"`
	ParentID   string   `json:"parentId,omitempty"`
	Finished   bool     `json:"finished"`
	Empty      bool     `json:"empty"`
	Ops        []semOp  `json:"ops,omitempty"`
	Files      []semOp  `json:"files,omitempty"`
	Provenance []string `json:"provenance,omitempty"`
	path       string
}

type semDatumFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size,omitempty"`
}

type semDatum struct {
	Outcome                 string         `json:"outcome"`
	OutputCommit            string         `json:"outputCommit,omitempty"`
	SpecCommit              string         `json:"specCommit,omitempty"`
	CarriedFromOutputCommit string         `json:"carriedFromOutputCommit,omitempty"`
	Files                   []semDatumFile `json:"files,omitempty"`
	InputFiles              []semDatumFile `json:"inputFiles,omitempty"`
}

type semManifestDatum struct {
	OutputCommit            string         `json:"outputCommit,omitempty"`
	CarriedFromOutputCommit string         `json:"carriedFromOutputCommit,omitempty"`
	OutputFiles             []semDatumFile `json:"outputFiles,omitempty"`
	InputFiles              []semDatumFile `json:"inputFiles,omitempty"`
}

type semManifest struct {
	OutputCommit string             `json:"outputCommit,omitempty"`
	InputCommits []string           `json:"inputCommits,omitempty"`
	Inputs       []semBinding       `json:"inputs,omitempty"`
	DatumResults []semManifestDatum `json:"datumResults,omitempty"`
}

type semQuarantine struct {
	Repository string `json:"repository,omitempty"`
	Branch     string `json:"branch,omitempty"`
	Commit     string `json:"commit,omitempty"`
}

type semJobQuality struct {
	Quarantine *semQuarantine `json:"quarantine,omitempty"`
}

type semJob struct {
	ID            string              `json:"id"`
	Pipeline      string              `json:"pipeline"`
	State         string              `json:"state"`
	InputCommits  []string            `json:"inputCommits,omitempty"`
	InputBindings []semBinding        `json:"inputBindings,omitempty"`
	OutputCommit  string              `json:"outputCommit,omitempty"`
	StatsCommit   string              `json:"statsCommit,omitempty"`
	SpecCommit    string              `json:"specCommit,omitempty"`
	BackfillID    string              `json:"backfillId,omitempty"`
	ReplayOf      string              `json:"replayOf,omitempty"`
	Delivery      string              `json:"delivery,omitempty"`
	DatumResults  map[string]semDatum `json:"datumResults,omitempty"`
	Manifest      *semManifest        `json:"manifest,omitempty"`
	Quality       *semJobQuality      `json:"quality,omitempty"`
	path          string
}

type semQualityReport struct {
	JobID        string         `json:"jobId,omitempty"`
	OutputCommit string         `json:"outputCommit,omitempty"`
	Quarantine   *semQuarantine `json:"quarantine,omitempty"`
	path         string
	jobDirID     string
}

type semPipelineRef struct {
	Pipeline struct {
		Name string `json:"name"`
	} `json:"pipeline"`
	SpecCommit string `json:"specCommit,omitempty"`
	Version    int    `json:"version"`
	path       string
	name       string
	versionDir string
	versionNum int
}

type semDelivery struct {
	Key         string `json:"key"`
	CommitID    string `json:"commitId,omitempty"`
	Repo        string `json:"repo,omitempty"`
	Branch      string `json:"branch,omitempty"`
	State       string `json:"state,omitempty"`
	Subscribers map[string]struct {
		State string `json:"state,omitempty"`
		JobID string `json:"jobId,omitempty"`
	} `json:"subscribers,omitempty"`
	path      string
	compacted bool
	fileKey   string
}

type semTxOp struct {
	Kind       string `json:"kind"`
	SpecCommit string `json:"specCommit,omitempty"`
	Baseline   int    `json:"baseline,omitempty"`
}

type semTxJournal struct {
	Repos []struct {
		Name string `json:"name"`
	} `json:"repos,omitempty"`
	Ops []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		SpecCommit string `json:"specCommit,omitempty"`
		PrevRecord string `json:"prevRecord,omitempty"`
	} `json:"ops,omitempty"`
}

type semTxOutcome struct {
	ID            string `json:"id"`
	TransactionID string `json:"transactionId,omitempty"`
	Status        string `json:"status,omitempty"`
}

type semJournal struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	CommitID string `json:"commitId,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	PrevHead string `json:"prevHead,omitempty"`
	path     string
}

type semFrozenPipeline struct {
	Name       string `json:"name"`
	Version    int    `json:"version"`
	SpecCommit string `json:"specCommit,omitempty"`
}

type semBackfillItem struct {
	Pipeline          string             `json:"pipeline"`
	Revision          string             `json:"revision"`
	Branch            string             `json:"branch"`
	DestinationBranch string             `json:"destinationBranch,omitempty"`
	State             string             `json:"state"`
	JobID             string             `json:"jobId,omitempty"`
	OutputCommit      string             `json:"outputCommit,omitempty"`
	Provenance        []string           `json:"provenance,omitempty"`
	SpecCommit        string             `json:"specCommit,omitempty"`
	InputBindings     []semBinding       `json:"inputBindings,omitempty"`
	FrozenPipeline    *semFrozenPipeline `json:"frozenPipeline,omitempty"`
}

type semBackfillHeader struct {
	SchemaVersion int    `json:"schemaVersion"`
	StorageLayout string `json:"storageLayout,omitempty"`
	Generation    int    `json:"generation,omitempty"`
	ID            string `json:"id"`
	State         string `json:"state,omitempty"`
	Repo          string `json:"repo,omitempty"`
	Plan          struct {
		Total     int `json:"total"`
		ChunkSize int `json:"chunkSize"`
		Chunks    int `json:"chunks"`
	} `json:"plan"`
	Items           []semBackfillItem   `json:"items,omitempty"`
	FrozenPipelines []semFrozenPipeline `json:"frozenPipelines,omitempty"`
	path            string
	id              string
}

type semBackfillPlanMeta struct {
	ID         string `json:"id"`
	Generation int    `json:"generation"`
	Plan       struct {
		Total     int `json:"total"`
		ChunkSize int `json:"chunkSize"`
		Chunks    int `json:"chunks"`
	} `json:"plan"`
	FrozenPipelines []semFrozenPipeline `json:"frozenPipelines,omitempty"`
}

type semBackfillPlanChunk struct {
	Chunk int               `json:"chunk"`
	Items []semBackfillItem `json:"items"`
}

type semBackfillProgressEntry struct {
	Index        int      `json:"index"`
	State        string   `json:"state"`
	JobID        string   `json:"jobId,omitempty"`
	OutputCommit string   `json:"outputCommit,omitempty"`
	Provenance   []string `json:"provenance,omitempty"`
}

type semBackfillProgressChunk struct {
	Chunk   int                        `json:"chunk"`
	Entries []semBackfillProgressEntry `json:"entries"`
}

type semPromotion struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Action        string `json:"action"`
	Status        string `json:"status"`
	Source        struct {
		Ref    string `json:"ref"`
		Repo   string `json:"repo,omitempty"`
		Branch string `json:"branch,omitempty"`
		Commit string `json:"commit,omitempty"`
		Parent string `json:"parent,omitempty"`
	} `json:"source"`
	Destination struct {
		Ref           string `json:"ref"`
		Repo          string `json:"repo,omitempty"`
		Branch        string `json:"branch,omitempty"`
		PriorHead     string `json:"priorHead,omitempty"`
		ResultingHead string `json:"resultingHead,omitempty"`
	} `json:"destination"`
	ExpectedDestinationHead string  `json:"expectedDestinationHead,omitempty"`
	ResultRevision          string  `json:"resultRevision,omitempty"`
	RollbackRevision        *string `json:"rollbackRevision,omitempty"`
	RollbackOf              string  `json:"rollbackOf,omitempty"`
	Provenance              struct {
		SourceCommit string   `json:"sourceCommit,omitempty"`
		Recorded     []string `json:"recordedProvenance,omitempty"`
		ProducerJobs []struct {
			JobID         string       `json:"jobId"`
			Pipeline      string       `json:"pipeline"`
			SpecCommit    string       `json:"specCommit,omitempty"`
			OutputCommit  string       `json:"outputCommit,omitempty"`
			InputCommits  []string     `json:"inputCommits,omitempty"`
			InputBindings []semBinding `json:"inputBindings,omitempty"`
		} `json:"producerJobs,omitempty"`
	} `json:"provenance"`
	Validation struct {
		Checks []struct {
			Evidence struct {
				JobID        string `json:"jobId,omitempty"`
				OutputCommit string `json:"outputCommit,omitempty"`
			} `json:"evidence"`
		} `json:"checks,omitempty"`
	} `json:"validation"`
	Result struct {
		FromHead    string `json:"fromHead,omitempty"`
		ToHead      string `json:"toHead,omitempty"`
		DeliveryKey string `json:"deliveryKey,omitempty"`
	} `json:"result"`
	Delivery struct {
		Key string `json:"key,omitempty"`
	} `json:"delivery"`
	path string
}

type semChecker struct {
	entries   map[string]Entry
	meta      map[string][]byte
	res       SemanticResult
	issues    []SemanticIssue
	allow     []SemanticAllowance
	issueSeen map[string]bool
	allowSeen map[string]bool
	ordered   bool

	repoSet       map[string]bool
	commitsByRepo map[string]map[string]*semCommit
	commitsByID   map[string][]*semCommit
	commitByPath  map[string]*semCommit
	commitPaths   []string
	branchRefs    map[string]string // archive path -> trimmed commit id

	jobs      map[string]*semJob
	jobPaths  []string
	qualities []*semQualityReport

	pipelines     []*semPipelineRef
	deliveries    map[string]*semDelivery
	deliveryPaths []string
	transactions  []string
	journals      []*semJournal
	backfills     map[string]*semBackfillHeader
	backfillPaths []string
	promotions    []*semPromotion
}

func verifySemanticsWithMode(entries map[string]Entry, meta map[string][]byte, ordered bool) (*SemanticResult, error) {
	c := &semChecker{
		entries:       entries,
		meta:          meta,
		ordered:       ordered,
		issueSeen:     map[string]bool{},
		allowSeen:     map[string]bool{},
		repoSet:       map[string]bool{},
		commitsByRepo: map[string]map[string]*semCommit{},
		commitsByID:   map[string][]*semCommit{},
		commitByPath:  map[string]*semCommit{},
		branchRefs:    map[string]string{},
		jobs:          map[string]*semJob{},
		deliveries:    map[string]*semDelivery{},
		backfills:     map[string]*semBackfillHeader{},
	}
	c.parseRepositories()
	c.parseJobs()
	c.parseDispositions()
	c.parsePipelines()
	c.parseDeliveries()
	c.parseTransactions()
	c.parseJournal()
	c.parseBackfills()
	c.parsePromotions()

	c.res.Checked = true
	c.res.Repos = len(c.repoSet)
	c.res.Commits = len(c.commitPaths)
	c.res.Refs = len(c.branchRefs)
	c.res.Jobs = len(c.jobPaths)
	c.res.Pipelines = len(c.pipelines)
	c.res.Deliveries = len(c.deliveryPaths)
	c.res.Transactions = len(c.transactions)
	c.res.JournalEntries = len(c.journals)
	c.res.Backfills = len(c.backfillPaths)
	c.res.Promotions = len(c.promotions)
	c.res.QualityReports = len(c.qualities)

	sort.Slice(c.issues, func(i, j int) bool {
		a, b := c.issues[i], c.issues[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Reference != b.Reference {
			return a.Reference < b.Reference
		}
		return a.Message < b.Message
	})
	// Deduplicate identical issues produced by overlapping references.
	uniq := c.issues[:0]
	for _, issue := range c.issues {
		if len(uniq) > 0 {
			prev := uniq[len(uniq)-1]
			if prev.Code == issue.Code && prev.Path == issue.Path && prev.Reference == issue.Reference {
				continue
			}
		}
		uniq = append(uniq, issue)
	}
	c.issues = uniq
	sort.Slice(c.allow, func(i, j int) bool {
		a, b := c.allow[i], c.allow[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Reference < b.Reference
	})
	if len(c.allow) > 0 {
		uniqA := c.allow[:0]
		counts := map[string]int{}
		for _, a := range c.allow {
			if len(uniqA) > 0 {
				prev := uniqA[len(uniqA)-1]
				if prev.Code == a.Code && prev.Path == a.Path && prev.Reference == a.Reference {
					continue
				}
			}
			uniqA = append(uniqA, a)
			counts[a.Code]++
		}
		c.allow = uniqA
		c.res.Allowances = c.allow
		c.res.AllowanceCounts = counts
	}
	if len(c.issues) > 0 {
		return nil, &SemanticError{Issues: c.issues}
	}
	return &c.res, nil
}

func (c *semChecker) issue(code, path, ref, msg string) {
	key := code + "\x00" + path + "\x00" + ref
	if c.issueSeen[key] {
		return
	}
	c.issueSeen[key] = true
	c.issues = append(c.issues, SemanticIssue{Code: code, Path: path, Reference: ref, Message: msg})
}

func (c *semChecker) allowance(code, path, ref, reason string) {
	key := code + "\x00" + path + "\x00" + ref
	if c.allowSeen[key] {
		return
	}
	c.allowSeen[key] = true
	c.allow = append(c.allow, SemanticAllowance{Code: code, Path: path, Reference: ref, Reason: reason})
}

func (c *semChecker) commitExists(ref, repo string) (found bool, repoAbsent bool) {
	if ref == "" {
		return true, false
	}
	if repo != "" {
		if c.repoSet[repo] {
			return c.commitsByRepo[repo][ref] != nil, false
		}
		if len(c.commitsByID[ref]) > 0 {
			return true, true
		}
		return false, true
	}
	return len(c.commitsByID[ref]) > 0, false
}

func isCanonicalCommitID(s string) bool {
	if len(s) != 16 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// isCanonicalJobID reports whether id has the daemon-generated job id shape:
// a non-empty node prefix followed by a hyphen and 12 lowercase hex chars.
// Synthetic fixtures and legacy opaque labels are not treated as durable job
// references.
func isCanonicalJobID(s string) bool {
	idx := strings.LastIndex(s, "-")
	if idx <= 0 || len(s)-idx-1 != 12 {
		return false
	}
	_, err := hex.DecodeString(s[idx+1:])
	return err == nil
}

func (c *semChecker) checkCommitRef(code, path, ref, repo string, allowDeletedRepo bool, reason string) {
	if ref == "" || !isCanonicalCommitID(ref) {
		return
	}
	found, repoAbsent := c.commitExists(ref, repo)
	if found {
		return
	}
	if allowDeletedRepo && repoAbsent && repo != "" {
		c.allowance("deleted_repository", path, ref, reason)
		return
	}
	if repo != "" && c.repoSet[repo] {
		c.issue(code, path, ref, fmt.Sprintf("commit %s is missing from repository %q", ref, repo))
		return
	}
	c.issue(code, path, ref, fmt.Sprintf("commit %s is missing from the archive", ref))
}

func (c *semChecker) checkBlob(path, sha string) {
	if sha == "" {
		return
	}
	okHex := len(sha) == 64
	if okHex {
		if _, err := hex.DecodeString(sha); err != nil {
			okHex = false
		}
	}
	if !okHex {
		c.issue("missing_cas_object", path, sha, fmt.Sprintf("invalid content-addressed object digest %q", sha))
		return
	}
	if _, ok := c.entries["repos/.objects/"+sha[:2]+"/"+sha[2:]]; !ok {
		c.issue("missing_cas_object", path, sha, fmt.Sprintf("content-addressed object %s is missing from the archive", sha))
	}
}

func splitPath(p string) []string {
	return strings.Split(p, "/")
}

func (c *semChecker) parseRepositories() {
	refPaths := make([]string, 0)
	defaultPaths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "repos/") {
			continue
		}
		parts := splitPath(p)
		if len(parts) < 2 || parts[1] == "" || parts[1] == ".objects" {
			continue
		}
		c.repoSet[parts[1]] = true
		if len(parts) == 4 && parts[2] == "commits" && strings.HasSuffix(parts[3], ".json") {
			c.parseCommitPath(p, parts[1], strings.TrimSuffix(parts[3], ".json"))
			continue
		}
		if len(parts) == 4 && parts[2] == "refs" {
			if strings.HasPrefix(parts[3], ".ref-tmp-") || strings.HasSuffix(parts[3], ".tmp") {
				continue
			}
			refPaths = append(refPaths, p)
			continue
		}
		if len(parts) == 3 && parts[2] == "default" {
			defaultPaths = append(defaultPaths, p)
		}
	}

	sort.Strings(c.commitPaths)
	for _, p := range c.commitPaths {
		rec := c.commitByPath[p]
		if rec == nil {
			continue
		}
		repo := splitPath(p)[1]
		if rec.ID != "" && rec.ID != strings.TrimSuffix(splitPath(p)[3], ".json") {
			c.issue("commit_id_mismatch", p, rec.ID, "commit record id does not match its filename")
		}
		if rec.Repo != "" && rec.Repo != repo {
			c.issue("commit_repo_mismatch", p, rec.Repo, fmt.Sprintf("commit record repo %q does not match directory %q", rec.Repo, repo))
		}
		if rec.ParentID != "" && isCanonicalCommitID(rec.ParentID) {
			if rec.ParentID == rec.ID {
				c.issue("parent_cycle", p, rec.ParentID, "commit is its own parent")
			} else if c.commitsByRepo[repo][rec.ParentID] == nil {
				c.issue("missing_parent_commit", p, rec.ParentID, fmt.Sprintf("parent commit %s is missing from repository %q", rec.ParentID, repo))
			}
		}
		ops := rec.Ops
		if len(rec.Files) > 0 {
			ops = append(append([]semOp(nil), ops...), rec.Files...)
		}
		for _, op := range ops {
			if op.Delete {
				continue
			}
			c.checkBlob(p, op.SHA)
		}
		for _, prov := range rec.Provenance {
			if prov == "" || !isCanonicalCommitID(prov) {
				continue
			}
			if c.commitsByID[prov] == nil {
				c.issue("missing_provenance_commit", p, prov, fmt.Sprintf("provenance commit %s is missing from the archive", prov))
			}
		}
	}
	// Detect parent chains that loop (each cycle reported once per re-entrant node).
	repos := make([]string, 0, len(c.commitsByRepo))
	for repo := range c.commitsByRepo {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		c.checkParentCycles(repo)
	}

	sort.Strings(refPaths)
	for _, p := range refPaths {
		parts := splitPath(p)
		repo, branch := parts[1], parts[3]
		head := strings.TrimSpace(string(c.meta[p]))
		c.branchRefs[p] = head
		if head == "" {
			if len(c.commitsByRepo[repo]) == 0 && !c.ordered {
				continue
			}
			c.issue("dangling_branch_head", p, "", fmt.Sprintf("branch %q has an empty head", branch))
			continue
		}
		if !isCanonicalCommitID(head) {
			if len(c.commitsByRepo[repo]) == 0 && !c.ordered {
				continue
			}
			c.issue("dangling_branch_head", p, head, fmt.Sprintf("branch %q has non-commit head %q", branch, head))
			continue
		}
		rec := c.commitsByRepo[repo][head]
		if rec == nil {
			if len(c.commitsByRepo[repo]) == 0 && !c.ordered {
				continue
			}
			c.issue("dangling_branch_head", p, head, fmt.Sprintf("branch %q points at missing commit %s", branch, head))
			continue
		}
		if !rec.Finished {
			c.issue("branch_head_unfinished", p, head, fmt.Sprintf("branch %q points at unfinished commit %s", branch, head))
		}
	}
	sort.Strings(defaultPaths)
	for _, p := range defaultPaths {
		branch := strings.TrimSpace(string(c.meta[p]))
		if branch == "" {
			continue
		}
		repo := splitPath(p)[1]
		if _, ok := c.entries["repos/"+repo+"/refs/"+branch]; !ok {
			c.issue("missing_default_branch", p, branch, fmt.Sprintf("default branch %q has no ref file", branch))
		}
	}
}

func (c *semChecker) parseCommitPath(p, repo, id string) {
	b, ok := c.meta[p]
	if !ok {
		return
	}
	var rec semCommit
	if err := json.Unmarshal(b, &rec); err != nil {
		c.issue("invalid_commit_record", p, "", fmt.Sprintf("commit record is not valid JSON: %v", err))
		return
	}
	rec.path = p
	if rec.ID == "" {
		rec.ID = id
	}
	if c.commitsByRepo[repo] == nil {
		c.commitsByRepo[repo] = map[string]*semCommit{}
	}
	c.commitsByRepo[repo][id] = &rec
	c.commitsByID[id] = append(c.commitsByID[id], &rec)
	c.commitPaths = append(c.commitPaths, p)
	c.commitByPath[p] = &rec
}

func (c *semChecker) checkParentCycles(repo string) {
	commits := c.commitsByRepo[repo]
	if len(commits) == 0 {
		return
	}
	ids := make([]string, 0, len(commits))
	for id := range commits {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	state := map[string]int{}
	for _, start := range ids {
		if state[start] != 0 {
			continue
		}
		var stack []string
		cur := start
		for cur != "" {
			if state[cur] == 1 {
				rec := commits[cur]
				path := ""
				if rec != nil {
					path = rec.path
				}
				c.issue("parent_cycle", path, cur, "commit parent chain contains a cycle")
				break
			}
			if state[cur] == 2 {
				break
			}
			state[cur] = 1
			stack = append(stack, cur)
			rec := commits[cur]
			if rec == nil {
				break
			}
			cur = rec.ParentID
		}
		for _, id := range stack {
			state[id] = 2
		}
	}
}

func (c *semChecker) parseJobs() {
	// job.json and quality.json under jobs/<id>/.
	for p := range c.entries {
		parts := splitPath(p)
		if len(parts) != 3 || parts[0] != "jobs" || parts[1] == "" {
			continue
		}
		switch parts[2] {
		case "job.json":
			b, ok := c.meta[p]
			if !ok {
				continue
			}
			var job semJob
			if err := json.Unmarshal(b, &job); err != nil {
				// JSON record validity is checked by the restore-drill
				// critical-record pass (and historical verifiers did not
				// interpret job records); semantic checks only apply to
				// decodable records so that drill keeps reporting
				// record_check_failed with the invalid relative path.
				continue
			}
			job.path = p
			jobDirID := parts[1]
			if job.ID != "" && job.ID != jobDirID {
				c.issue("job_id_mismatch", p, job.ID, fmt.Sprintf("job record id %q does not match directory %q", job.ID, jobDirID))
			}
			if job.ID == "" {
				job.ID = jobDirID
			}
			c.jobs[jobDirID] = &job
			c.jobPaths = append(c.jobPaths, p)
			c.checkJob(&job)
		case "quality.json":
			b, ok := c.meta[p]
			if !ok {
				continue
			}
			var rep semQualityReport
			if err := json.Unmarshal(b, &rep); err != nil {
				c.issue("invalid_quality_record", p, "", fmt.Sprintf("quality report is not valid JSON: %v", err))
				continue
			}
			rep.path = p
			rep.jobDirID = parts[1]
			if rep.JobID != "" && rep.JobID != rep.jobDirID {
				c.issue("job_id_mismatch", p, rep.JobID, fmt.Sprintf("quality report job id %q does not match directory %q", rep.JobID, rep.jobDirID))
			}
			c.qualities = append(c.qualities, &rep)
			c.checkQualityReport(&rep)
		}
	}
	sort.Strings(c.jobPaths)
}

func (c *semChecker) checkJob(job *semJob) {
	path := job.path
	for _, id := range job.InputCommits {
		c.checkCommitRef("missing_input_commit", path, id, "", false, "")
	}
	for _, b := range job.InputBindings {
		c.checkCommitRef("missing_input_commit", path, b.Commit, b.Repo, false, "")
	}
	outputRepo := job.Pipeline
	if !c.repoSet[outputRepo] {
		outputRepo = ""
	}
	c.checkCommitRef("missing_output_commit", path, job.OutputCommit, outputRepo, false, "")
	c.checkCommitRef("missing_stats_commit", path, job.StatsCommit, outputRepo, false, "")
	c.checkCommitRef("missing_spec_commit", path, job.SpecCommit, "spec", false, "")
	if job.Manifest != nil {
		c.checkCommitRef("missing_output_commit", path, job.Manifest.OutputCommit, outputRepo, false, "")
		for _, id := range job.Manifest.InputCommits {
			c.checkCommitRef("missing_input_commit", path, id, "", false, "")
		}
		for _, b := range job.Manifest.Inputs {
			c.checkCommitRef("missing_input_commit", path, b.Commit, b.Repo, false, "")
		}
		for _, d := range job.Manifest.DatumResults {
			c.checkCommitRef("missing_output_commit", path, d.OutputCommit, outputRepo, false, "")
			c.checkCommitRef("missing_output_commit", path, d.CarriedFromOutputCommit, "", false, "")
			for _, f := range d.OutputFiles {
				c.checkBlob(path, f.Hash)
			}
			for _, f := range d.InputFiles {
				c.checkBlob(path, f.Hash)
			}
		}
	}
	datumKeys := make([]string, 0, len(job.DatumResults))
	for id := range job.DatumResults {
		datumKeys = append(datumKeys, id)
	}
	sort.Strings(datumKeys)
	for _, id := range datumKeys {
		d := job.DatumResults[id]
		c.checkCommitRef("missing_output_commit", path, d.OutputCommit, outputRepo, false, "")
		c.checkCommitRef("missing_output_commit", path, d.CarriedFromOutputCommit, "", false, "")
		c.checkCommitRef("missing_spec_commit", path, d.SpecCommit, "spec", false, "")
		for _, f := range d.Files {
			c.checkBlob(path, f.Hash)
		}
		for _, f := range d.InputFiles {
			c.checkBlob(path, f.Hash)
		}
	}
	if job.Quality != nil && job.Quality.Quarantine != nil {
		q := job.Quality.Quarantine
		c.checkCommitRef("missing_quarantine_commit", path, q.Commit, q.Repository, false, "")
	}
}

func (c *semChecker) checkQualityReport(rep *semQualityReport) {
	c.checkCommitRef("missing_quality_output_commit", rep.path, rep.OutputCommit, "", false, "")
	if rep.Quarantine != nil {
		c.checkCommitRef("missing_quarantine_commit", rep.path, rep.Quarantine.Commit, rep.Quarantine.Repository, false, "")
	}
}

// parseDispositions validates immutable producer disposition documents and
// their output-revision references. A disposition whose producing job was
// deleted is an explicit valid allowance; a missing output commit is an
// integrity issue.
func (c *semChecker) parseDispositions() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "dispositions/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		parts := splitPath(p)
		if len(parts) != 4 {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		parts := splitPath(p)
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		rec, err := disposition.Decode(b)
		if err != nil {
			c.issue("invalid_disposition_record", p, "", fmt.Sprintf("producer disposition is invalid: %v", err))
			continue
		}
		c.res.Dispositions++
		if rec.OutputCommit != parts[1] {
			c.issue("disposition_subject_mismatch", p, rec.OutputCommit, fmt.Sprintf("disposition outputCommit %q does not match directory %q", rec.OutputCommit, parts[1]))
		}
		expectedFile := rec.FileName()
		if expectedFile != parts[2] {
			c.issue("disposition_subject_mismatch", p, parts[2], fmt.Sprintf("disposition producer file %q does not match record filename %q", parts[2], expectedFile))
		}
		c.checkCommitRef("missing_disposition_output_commit", p, rec.OutputCommit, rec.Repo, false, "")
		for _, id := range rec.Inputs.InputCommits {
			c.checkCommitRef("missing_disposition_input_commit", p, id, "", false, "")
		}
		for _, bind := range rec.Inputs.Bindings {
			c.checkCommitRef("missing_disposition_input_commit", p, bind.Commit, bind.Repo, false, "")
		}
		if rec.Producer.JobID != "" && isCanonicalJobID(rec.Producer.JobID) && c.jobs[rec.Producer.JobID] == nil {
			c.allowance("deleted_job_disposition", p, rec.Producer.JobID, "producer disposition outlives its deleted job record")
		}
	}
}

func (c *semChecker) parsePipelines() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "pipelines/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		parts := splitPath(p)
		var ref semPipelineRef
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		if err := json.Unmarshal(b, &ref); err != nil {
			c.issue("invalid_pipeline_record", p, "", fmt.Sprintf("pipeline record is not valid JSON: %v", err))
			continue
		}
		ref.path = p
		switch {
		case len(parts) == 2:
			ref.name = strings.TrimSuffix(parts[1], ".json")
			if ref.Pipeline.Name != "" && ref.Pipeline.Name != ref.name {
				c.issue("pipeline_name_mismatch", p, ref.Pipeline.Name, fmt.Sprintf("pipeline name %q does not match filename %q", ref.Pipeline.Name, ref.name))
			}
		case len(parts) == 4 && parts[1] == "versions" && strings.HasSuffix(parts[3], ".json"):
			ref.name = parts[2]
			ref.versionDir = parts[2]
			ref.versionNum = parseVersionFilename(parts[3])
			if ref.Pipeline.Name != "" && ref.Pipeline.Name != ref.name {
				c.issue("pipeline_name_mismatch", p, ref.Pipeline.Name, fmt.Sprintf("pipeline name %q does not match version directory %q", ref.Pipeline.Name, ref.name))
			}
			if ref.versionNum >= 0 && ref.Version > 0 && ref.Version != ref.versionNum {
				c.issue("pipeline_version_mismatch", p, fmt.Sprintf("%d", ref.Version), fmt.Sprintf("record version %d does not match archive filename version %d", ref.Version, ref.versionNum))
			}
		default:
			continue
		}
		c.pipelines = append(c.pipelines, &ref)
		c.checkCommitRef("missing_spec_commit", p, ref.SpecCommit, "spec", false, "")
	}
}

func parseVersionFilename(name string) int {
	name = strings.TrimSuffix(name, ".json")
	n := 0
	if name == "" {
		return -1
	}
	for _, r := range name {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func (c *semChecker) parseDeliveries() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "deliveries/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		parts := splitPath(p)
		if len(parts) == 3 && parts[1] == ".index" {
			continue
		}
		if len(parts) > 3 {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		var rec semDelivery
		if err := json.Unmarshal(b, &rec); err != nil {
			c.issue("invalid_delivery_record", p, "", fmt.Sprintf("delivery record is not valid JSON: %v", err))
			continue
		}
		rec.path = p
		parts := splitPath(p)
		if len(parts) == 3 && parts[1] == ".compacted" {
			rec.compacted = true
			rec.fileKey = strings.TrimSuffix(parts[2], ".json")
		} else {
			rec.fileKey = strings.TrimSuffix(parts[1], ".json")
		}
		if rec.Key != "" && rec.Key != rec.fileKey {
			c.issue("delivery_key_mismatch", p, rec.Key, fmt.Sprintf("delivery key %q does not match filename key %q", rec.Key, rec.fileKey))
		}
		if rec.Key == "" {
			rec.Key = rec.fileKey
		}
		c.deliveries[rec.Key] = &rec
		c.deliveryPaths = append(c.deliveryPaths, p)
		c.checkDelivery(&rec)
	}
}

func (c *semChecker) checkDelivery(rec *semDelivery) {
	path := rec.path
	terminal := rec.State == "delivered" || rec.State == "suppressed"
	if rec.CommitID != "" && isCanonicalCommitID(rec.CommitID) {
		found, _ := c.commitExists(rec.CommitID, rec.Repo)
		if !found {
			if terminal {
				c.allowance("deleted_commit_delivery", path, rec.CommitID, "terminal delivery acknowledgement retained after commit deletion")
			} else {
				c.issue("missing_delivery_commit", path, rec.CommitID, fmt.Sprintf("active delivery %s references missing commit %s", rec.State, rec.CommitID))
			}
		}
	}
	subs := make([]string, 0, len(rec.Subscribers))
	for name := range rec.Subscribers {
		subs = append(subs, name)
	}
	sort.Strings(subs)
	for _, name := range subs {
		out := rec.Subscribers[name]
		if out.JobID == "" || !isCanonicalJobID(out.JobID) {
			continue
		}
		if c.jobs[out.JobID] != nil {
			continue
		}
		if terminal {
			c.allowance("deleted_job_delivery", path, out.JobID, "terminal delivery subscriber job removed after delivery completion")
		} else {
			c.issue("missing_delivery_job", path, out.JobID, fmt.Sprintf("active delivery subscriber %q references missing job %s", name, out.JobID))
		}
	}
}

func (c *semChecker) parseTransactions() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "transactions/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		parts := splitPath(p)
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		switch {
		case len(parts) == 2 && strings.HasPrefix(parts[1], "outcome-"):
			var out semTxOutcome
			if err := json.Unmarshal(b, &out); err != nil {
				c.issue("invalid_transaction_record", p, "", fmt.Sprintf("deployment outcome is not valid JSON: %v", err))
				continue
			}
			c.transactions = append(c.transactions, p)
		case len(parts) == 3 && parts[1] != "":
			id := parts[1]
			file := parts[2]
			switch {
			case file == "journal.json":
				var j semTxJournal
				if err := json.Unmarshal(b, &j); err != nil {
					c.issue("invalid_transaction_record", p, "", fmt.Sprintf("transaction finish journal is not valid JSON: %v", err))
					continue
				}
				c.transactions = append(c.transactions, p)
				for _, op := range j.Ops {
					c.checkCommitRef("missing_spec_commit", p, op.SpecCommit, "spec", false, "")
					if op.PrevRecord != "" {
						if _, ok := c.entries["transactions/"+id+"/"+op.PrevRecord]; !ok {
							c.issue("missing_transaction_backup", p, op.PrevRecord, fmt.Sprintf("transaction rollback backup %q is missing", op.PrevRecord))
						}
					}
				}
			case strings.HasPrefix(file, "op-") && strings.HasSuffix(file, "-record.json"):
				var rec semPipelineRef
				if err := json.Unmarshal(b, &rec); err != nil {
					c.issue("invalid_transaction_record", p, "", fmt.Sprintf("transaction rollback pipeline record is not valid JSON: %v", err))
					continue
				}
				c.transactions = append(c.transactions, p)
				c.checkCommitRef("missing_spec_commit", p, rec.SpecCommit, "spec", false, "")
			case strings.HasSuffix(file, ".json"):
				var op semTxOp
				if err := json.Unmarshal(b, &op); err != nil {
					c.issue("invalid_transaction_record", p, "", fmt.Sprintf("transaction operation record is not valid JSON: %v", err))
					continue
				}
				// op-*-dedup.json is a dedup backup, not a staged operation;
				// only files whose JSON decodes as an operation with a known
				// kind are counted/checked as operations.
				if op.Kind == "" {
					c.transactions = append(c.transactions, p)
					continue
				}
				c.transactions = append(c.transactions, p)
				c.checkCommitRef("missing_spec_commit", p, op.SpecCommit, "spec", false, "")
			}
		}
	}
}

func (c *semChecker) parseJournal() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "journal/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		if strings.Contains(p, ".tmp") {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		var rec semJournal
		if err := json.Unmarshal(b, &rec); err != nil {
			c.issue("invalid_journal_record", p, "", fmt.Sprintf("operation journal record is not valid JSON: %v", err))
			continue
		}
		rec.path = p
		c.journals = append(c.journals, &rec)
		if rec.CommitID != "" {
			c.checkCommitRef("missing_journal_commit", p, rec.CommitID, rec.Repo, false, "")
		}
		if rec.PrevHead != "" {
			c.checkCommitRef("missing_journal_prev_head", p, rec.PrevHead, rec.Repo, false, "")
		}
	}
}

func (c *semChecker) parseBackfills() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "backfills/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		parts := splitPath(p)
		if len(parts) != 2 {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		var hdr semBackfillHeader
		if err := json.Unmarshal(b, &hdr); err != nil {
			c.issue("invalid_backfill_record", p, "", fmt.Sprintf("backfill record is not valid JSON: %v", err))
			continue
		}
		hdr.path = p
		id := strings.TrimSuffix(splitPath(p)[1], ".json")
		hdr.id = id
		if hdr.ID != "" && hdr.ID != id {
			c.issue("backfill_id_mismatch", p, hdr.ID, fmt.Sprintf("backfill id %q does not match filename %q", hdr.ID, id))
		}
		if hdr.ID == "" {
			hdr.ID = id
		}
		c.backfills[id] = &hdr
		c.backfillPaths = append(c.backfillPaths, p)
		c.checkBackfillHeader(&hdr)
	}
}

func (c *semChecker) checkFrozenPipelines(path string, fps []semFrozenPipeline) {
	for _, fp := range fps {
		c.checkCommitRef("missing_spec_commit", path, fp.SpecCommit, "spec", false, "")
	}
}

func (c *semChecker) checkBackfillHeader(hdr *semBackfillHeader) {
	path := hdr.path
	c.checkFrozenPipelines(path, hdr.FrozenPipelines)
	if hdr.StorageLayout != "chunked-v1" {
		for _, item := range hdr.Items {
			c.checkBackfillItem(path, hdr.Repo, item)
		}
		return
	}
	gen := hdr.Generation
	genPrefix := fmt.Sprintf("backfills/%s/gen-%06d", hdr.id, gen)
	metaPath := genPrefix + "/plan/meta.json"
	b, ok := c.meta[metaPath]
	if !ok {
		c.issue("missing_backfill_plan", path, metaPath, fmt.Sprintf("chunked backfill %s generation %d is missing plan metadata", hdr.id, gen))
		return
	}
	var meta semBackfillPlanMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		c.issue("invalid_backfill_record", metaPath, "", fmt.Sprintf("backfill plan metadata is not valid JSON: %v", err))
		return
	}
	if meta.ID != "" && meta.ID != hdr.id {
		c.issue("backfill_id_mismatch", metaPath, meta.ID, fmt.Sprintf("plan metadata id %q does not match backfill %q", meta.ID, hdr.id))
	}
	if meta.Generation != 0 && meta.Generation != gen {
		c.issue("backfill_generation_mismatch", metaPath, fmt.Sprintf("%d", meta.Generation), fmt.Sprintf("plan metadata generation %d does not match manifest generation %d", meta.Generation, gen))
	}
	c.checkFrozenPipelines(metaPath, meta.FrozenPipelines)
	chunks := meta.Plan.Chunks
	if chunks == 0 {
		chunks = hdr.Plan.Chunks
	}
	for chunk := range chunks {
		cp := fmt.Sprintf("%s/plan/chunk-%06d.json", genPrefix, chunk)
		cb, ok := c.meta[cp]
		if !ok {
			c.issue("missing_backfill_plan", path, cp, fmt.Sprintf("backfill plan chunk %d is missing", chunk))
			continue
		}
		var pc semBackfillPlanChunk
		if err := json.Unmarshal(cb, &pc); err != nil {
			c.issue("invalid_backfill_record", cp, "", fmt.Sprintf("backfill plan chunk is not valid JSON: %v", err))
			continue
		}
		for _, item := range pc.Items {
			c.checkBackfillItem(cp, hdr.Repo, item)
		}
	}
	// Mutable progress chunks are optional (absence means no terminal entries),
	// but every present shard and every entry reference must agree.
	progressPrefix := genPrefix + "/progress/"
	progressPaths := make([]string, 0)
	for p := range c.entries {
		if strings.HasPrefix(p, progressPrefix) && strings.HasSuffix(p, ".json") {
			progressPaths = append(progressPaths, p)
		}
	}
	sort.Strings(progressPaths)
	for _, pp := range progressPaths {
		pb, ok := c.meta[pp]
		if !ok {
			continue
		}
		var pc semBackfillProgressChunk
		if err := json.Unmarshal(pb, &pc); err != nil {
			c.issue("invalid_backfill_record", pp, "", fmt.Sprintf("backfill progress chunk is not valid JSON: %v", err))
			continue
		}
		for _, entry := range pc.Entries {
			c.checkBackfillProgress(pp, hdr.Repo, entry)
		}
	}
}

func (c *semChecker) checkBackfillItem(path, repo string, item semBackfillItem) {
	c.checkCommitRef("missing_backfill_revision", path, item.Revision, repo, false, "")
	c.checkCommitRef("missing_spec_commit", path, item.SpecCommit, "spec", false, "")
	for _, b := range item.InputBindings {
		c.checkCommitRef("missing_backfill_revision", path, b.Commit, b.Repo, false, "")
	}
	if item.FrozenPipeline != nil {
		c.checkCommitRef("missing_spec_commit", path, item.FrozenPipeline.SpecCommit, "spec", false, "")
	}
	for _, prov := range item.Provenance {
		c.checkCommitRef("missing_backfill_provenance", path, prov, "", false, "")
	}
	if item.OutputCommit != "" {
		c.checkCommitRef("missing_backfill_output_commit", path, item.OutputCommit, "", false, "")
	}
	if item.JobID != "" && isCanonicalJobID(item.JobID) && c.jobs[item.JobID] == nil {
		c.issue("missing_backfill_job", path, item.JobID, fmt.Sprintf("backfill item references missing job %s", item.JobID))
	}
}

func (c *semChecker) checkBackfillProgress(path, repo string, entry semBackfillProgressEntry) {
	terminal := entry.State == "failure" || entry.State == "killed" || entry.State == "skipped"
	jobDeleted := entry.JobID != "" && isCanonicalJobID(entry.JobID) && c.jobs[entry.JobID] == nil
	if entry.OutputCommit != "" && isCanonicalCommitID(entry.OutputCommit) {
		found, _ := c.commitExists(entry.OutputCommit, "")
		if !found {
			if terminal && jobDeleted {
				c.allowance("deleted_job_backfill_ref", path, entry.OutputCommit, "terminal backfill item retains an output-commit reference to a deleted job")
			} else {
				c.issue("missing_backfill_output_commit", path, entry.OutputCommit, "backfill progress references missing output commit")
			}
		}
	}
	if entry.JobID != "" && isCanonicalJobID(entry.JobID) && c.jobs[entry.JobID] == nil {
		if terminal {
			c.allowance("deleted_job_backfill_ref", path, entry.JobID, "terminal backfill item retains a reference to a deleted job")
		} else {
			c.issue("missing_backfill_job", path, entry.JobID, fmt.Sprintf("backfill progress references missing job %s", entry.JobID))
		}
	}
	for _, prov := range entry.Provenance {
		c.checkCommitRef("missing_backfill_provenance", path, prov, "", false, "")
	}
}

func (c *semChecker) parsePromotions() {
	paths := make([]string, 0)
	for p := range c.entries {
		if !strings.HasPrefix(p, "promotions/") || !strings.HasSuffix(p, ".json") {
			continue
		}
		if len(splitPath(p)) != 2 {
			continue
		}
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		b, ok := c.meta[p]
		if !ok {
			continue
		}
		var rec semPromotion
		if err := json.Unmarshal(b, &rec); err != nil {
			c.issue("invalid_promotion_record", p, "", fmt.Sprintf("promotion record is not valid JSON: %v", err))
			continue
		}
		rec.path = p
		id := strings.TrimSuffix(splitPath(p)[1], ".json")
		if rec.ID != "" && rec.ID != id {
			c.issue("promotion_id_mismatch", p, rec.ID, fmt.Sprintf("promotion id %q does not match filename %q", rec.ID, id))
		}
		c.promotions = append(c.promotions, &rec)
		c.checkPromotion(&rec)
	}
}

func (c *semChecker) checkPromotion(rec *semPromotion) {
	path := rec.path
	const allowReason = "immutable promotion audit history for a repository deleted operationally"
	check := func(ref, repo string) {
		c.checkCommitRef("missing_promotion_commit", path, ref, repo, true, allowReason)
	}
	srcRepo := rec.Source.Repo
	if srcRepo == "" {
		srcRepo = rec.Destination.Repo
	}
	dstRepo := rec.Destination.Repo
	check(rec.Source.Commit, srcRepo)
	check(rec.Source.Parent, srcRepo)
	check(rec.Destination.PriorHead, dstRepo)
	check(rec.Destination.ResultingHead, dstRepo)
	check(rec.ExpectedDestinationHead, dstRepo)
	if rec.ResultRevision != "" {
		repo := srcRepo
		if repo == "" {
			repo = dstRepo
		}
		check(rec.ResultRevision, repo)
	}
	if rec.RollbackRevision != nil {
		check(*rec.RollbackRevision, dstRepo)
	}
	check(rec.RollbackOf, dstRepo)
	check(rec.Result.FromHead, dstRepo)
	check(rec.Result.ToHead, dstRepo)
	check(rec.Provenance.SourceCommit, srcRepo)
	for _, prov := range rec.Provenance.Recorded {
		check(prov, "")
	}
	for _, pj := range rec.Provenance.ProducerJobs {
		check(pj.OutputCommit, srcRepo)
		for _, id := range pj.InputCommits {
			check(id, "")
		}
		for _, b := range pj.InputBindings {
			check(b.Commit, b.Repo)
		}
		c.checkCommitRef("missing_spec_commit", path, pj.SpecCommit, "spec", false, "")
	}
	for _, chk := range rec.Validation.Checks {
		check(chk.Evidence.OutputCommit, srcRepo)
	}
	if rec.Result.DeliveryKey != "" {
		if _, ok := c.deliveries[rec.Result.DeliveryKey]; !ok {
			c.issue("missing_promotion_delivery", path, rec.Result.DeliveryKey, "completed promotion delivery record is missing from the archive")
		}
	}
}
