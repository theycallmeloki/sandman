package consistency

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
)

func (c *checker) runChecks() {
	c.checkSchema()
	c.checkBackups()
	c.checkRefs()
	c.checkCommits()
	c.checkTags()
	c.checkBlobHygiene()
	c.checkPipelines()
	c.checkJobs()
	c.checkArtifacts()
	c.checkDeliveries()
	c.checkPromotions()
	c.checkDispositions()
}

func (c *checker) checkSchema() {
	// commits
	for _, rec := range c.selectedCommitList() {
		node := "commit:" + owningRepo(rec) + "/" + owningCommitID(rec)
		if !isLowerHex(rec.ID, 16) {
			c.violationDetail("record.schema", node, nil, "commit id is not a 16-hex lowercase id", map[string]any{"field": "id"})
		}
	}
	// pipelines and selected versions
	for _, p := range c.selectedPipelineList() {
		node := "pipeline:" + p.Name
		if p.Pipeline.Name == "" || !store.ValidName(p.Pipeline.Name) {
			c.violationDetail("record.schema", node, nil, "pipeline name is missing or invalid", map[string]any{"field": "pipeline.name"})
		} else if base := strings.TrimSuffix(filepath.Base(p.Path), ".json"); base != "" && base != "." && p.Pipeline.Name != base {
			c.violationDetail("record.schema", node, []string{p.Path}, "pipeline record name does not match its filename", map[string]any{"field": "pipeline.name"})
		}
		if p.Version <= 0 {
			c.violationDetail("record.schema", node, nil, "pipeline version must be positive", map[string]any{"field": "version"})
		}
		if p.State != "" && !validPipelineState(p.State) {
			c.violationDetail("record.schema", node, nil, "pipeline state is not in the durable vocabulary", map[string]any{"field": "state"})
		}
	}
	for _, pipe := range c.selectedPipelineNameList() {
		vs := c.versions[pipe]
		nums := make([]int, 0, len(vs))
		for n := range vs {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		for _, n := range nums {
			v := vs[n]
			node := fmt.Sprintf("pipelineVersion:%s/%d", pipe, n)
			if v.Name == "" || !store.ValidName(v.Name) || v.Name != pipe {
				c.violationDetail("record.schema", node, []string{v.Path}, "pipeline version archive name does not match its directory", map[string]any{"field": "pipeline.name"})
			}
			if v.Version <= 0 || v.Version != n {
				c.violationDetail("record.schema", node, []string{v.Path}, "pipeline version archive number does not match its filename", map[string]any{"field": "version"})
			}
			if v.Pipeline.Name != "" && v.Pipeline.Name != pipe {
				c.violationDetail("record.schema", node, []string{v.Path}, "pipeline version pipeline snapshot name does not match its directory", map[string]any{"field": "pipeline.name"})
			}
		}
	}
	// jobs
	for _, j := range c.selectedJobList() {
		node := "job:" + j.ID
		dirID := jobDirIDFromPath(j.Path)
		if j.ID == "" || j.ID != dirID {
			c.violationDetail("record.schema", node, []string{j.Path}, "job record id is missing or does not match its directory", map[string]any{"field": "id"})
		}
		if j.Pipeline == "" || !store.ValidName(j.Pipeline) {
			c.violationDetail("record.schema", node, nil, "job pipeline identity is missing or invalid", map[string]any{"field": "pipeline"})
		}
		if j.Version < 0 {
			c.violationDetail("record.schema", node, nil, "job pipeline version is invalid", map[string]any{"field": "version"})
		}
		if j.InputBindingVersion < 0 || j.InputBindingVersion > 1 {
			c.violationDetail("record.schema", node, nil, "job inputBindingVersion is unsupported", map[string]any{"field": "inputBindingVersion"})
		}
		if j.Manifest != nil && j.Manifest.SchemaVersion > client.ManifestSchemaVersion {
			c.violationDetail("record.schema", "manifest:"+j.ID, []string{"job:" + j.ID}, "manifest declares a newer unsupported schemaVersion", map[string]any{"field": "manifest.schemaVersion"})
		}
	}
	// qualities
	for _, j := range c.selectedJobList() {
		qm := c.qualities[j.ID]
		if qm == nil {
			continue
		}
		node := "qualityReport:" + j.ID
		if qm.Report.SchemaVersion != 0 && qm.Report.SchemaVersion != 1 {
			c.violationDetail("record.schema", node, []string{qm.Path}, "quality report declares an unsupported schemaVersion", map[string]any{"field": "schemaVersion"})
		}
		if qm.Report.JobID == "" {
			c.violationDetail("record.schema", node, []string{qm.Path}, "quality report jobId is empty", map[string]any{"field": "jobId"})
		}
		if qm.Report.Pipeline == "" {
			c.violationDetail("record.schema", node, []string{qm.Path}, "quality report pipeline is empty", map[string]any{"field": "pipeline"})
		}
		for _, ck := range qm.Report.Checks {
			if ck.Name == "" {
				c.violationDetail("record.schema", node, []string{qm.Path}, "quality report check name is empty", map[string]any{"field": "checks.name"})
			}
			if ck.Status != "passed" && ck.Status != "failed" {
				c.violationDetail("record.schema", node, []string{qm.Path}, "quality report check status is invalid", map[string]any{"field": "checks.status"})
			}
		}
	}
	// artifacts
	for _, j := range c.selectedJobList() {
		am := c.artifacts[j.ID]
		if am == nil {
			continue
		}
		node := "artifactManifest:" + j.ID
		if am.Manifest.SchemaVersion != 0 && am.Manifest.SchemaVersion != 1 {
			c.violationDetail("record.schema", node, []string{am.Path}, "artifact manifest declares an unsupported schemaVersion", map[string]any{"field": "schemaVersion"})
		}
		if am.Manifest.JobID == "" {
			c.violationDetail("record.schema", node, []string{am.Path}, "artifact manifest jobId is empty", map[string]any{"field": "jobId"})
		}
	}
	// deliveries: schema identity fields/state belong to delivery.* checks
	// promotions: schemaVersion
	for _, m := range c.selectedPromotionList() {
		node := "promotion:" + m.FileID
		if m.Rec.SchemaVersion != 1 {
			c.violationDetail("record.schema", node, []string{m.Path}, "promotion record schemaVersion must be 1", map[string]any{"field": "schemaVersion"})
		}
	}
}

func validPipelineState(s string) bool {
	switch s {
	case "running", "paused", "standby", "failure", "crashed", "stopped":
		return true
	}
	return false
}

func (c *checker) checkBackups() {
	if c.mode != "full" {
		return
	}
	if c.backupConfigErr != "" {
		c.finding("backup.config", SeverityViolation, "backups/config.json", nil,
			"backup schedule config is invalid: "+c.backupConfigErr, "", nil)
	}
	if c.backupStateErr != "" {
		c.finding("backup.config", SeverityViolation, "backups/state.json", nil,
			"backup schedule state is invalid: "+c.backupStateErr, "", nil)
	}
	if !c.backupStatePresent && c.backupStateErr == "" {
		c.warning("backup.config", "backups/state.json", nil,
			"backup schedule observation state is absent; it is recreated by scheduled runs")
	}
	if c.backupState != nil && c.backupState.LastArtifact != "" && !c.backupsDirEntries[c.backupState.LastArtifact] {
		c.finding("backup.last_artifact_missing", SeverityWarning, "backupArchive:"+c.backupState.LastArtifact,
			[]string{"backups/state.json"},
			"recorded last backup artifact is absent (scheduled archive retention or external removal)",
			"retention_backup_archive", nil)
	}
}

// ---- helpers ----

func isLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func isStrictRelPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, '\x00') {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func owningRepo(rec *commitRec) string {
	if rec.path != "" {
		parts := strings.Split(rec.path, "/")
		if len(parts) >= 2 {
			return parts[1]
		}
	}
	return rec.Repo
}

func owningCommitID(rec *commitRec) string {
	if rec.path != "" {
		return strings.TrimSuffix(filepath.Base(rec.path), ".json")
	}
	return rec.ID
}

func jobDirIDFromPath(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}

func (c *checker) selectedCommitList() []*commitRec {
	var out []*commitRec
	for _, repo := range c.repoOrder {
		m := c.commits[repo]
		if m == nil {
			continue
		}
		ids := make([]string, 0, len(m))
		for id := range m {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			rec := m[id]
			if rec != nil && rec.selected {
				out = append(out, rec)
			}
		}
	}
	// include selected commits from repos not in repoOrder (none normally)
	return out
}

func (c *checker) selectedPipelineList() []*pipelineModel {
	names := c.selectedPipelineNameList()
	out := make([]*pipelineModel, 0, len(names))
	for _, name := range names {
		if p := c.pipelines[name]; p != nil {
			out = append(out, p)
		} else if p := c.allPipelines[name]; p != nil {
			out = append(out, p)
		}
	}
	return out
}

func (c *checker) selectedPipelineNameList() []string {
	out := make([]string, 0, len(c.selectedPipelineNames))
	for name := range c.selectedPipelineNames {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (c *checker) selectedJobList() []*jobModel {
	ids := make([]string, 0, len(c.jobs))
	for id := range c.jobs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]*jobModel, 0, len(ids))
	for _, id := range ids {
		if j := c.jobs[id]; j != nil && j.Selected {
			out = append(out, j)
		}
	}
	return out
}

func (c *checker) selectedPromotionList() []*promotionModel {
	var out []*promotionModel
	seen := map[string]bool{}
	for _, m := range c.allPromotions {
		if m == nil || !m.Selected {
			continue
		}
		key := m.Path
		if key == "" {
			key = m.Rec.ID
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rec.ID != out[j].Rec.ID {
			return out[i].Rec.ID < out[j].Rec.ID
		}
		return out[i].FileID < out[j].FileID
	})
	return out
}

func (c *checker) selectedDeliveryFileList() []*deliveryFile {
	paths := make([]string, 0, len(c.deliveries))
	for p, df := range c.deliveries {
		if df != nil && df.Selected {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	out := make([]*deliveryFile, 0, len(paths))
	for _, p := range paths {
		out = append(out, c.deliveries[p])
	}
	return out
}

func (c *checker) repoDirExists(repo string) bool {
	if repo == "" {
		return false
	}
	return c.repoDirs[repo]
}

func (c *checker) getCommit(repo, id string) *commitRec {
	if repo == "" || id == "" || !store.IsCommitID(id) {
		return nil
	}
	rec := c.loadCommitRepo(repo, id, false)
	if rec != nil {
		c.addNode("commit:" + repo + "/" + id)
	}
	return rec
}

func (c *checker) resolveUniqueCommit(id, ownerNode string, ownerRelated []string) (*commitRec, string, string) {
	if !store.IsCommitID(id) {
		return nil, "", "invalid"
	}
	repo, amb, found := c.findCommitRepo(id)
	if len(amb) > 1 {
		rel := make([]string, 0, len(amb))
		for _, r := range amb {
			rel = append(rel, "repo:"+r)
		}
		c.violation("commit_id_ambiguous", ownerNode, rel,
			"commit id resolves to more than one repository; use an explicit repository reference")
		return nil, "", "ambiguous"
	}
	if !found {
		return nil, "", "missing"
	}
	rec := c.getCommit(repo, id)
	if rec == nil {
		return nil, repo, "unreadable"
	}
	return rec, repo, "ok"
}

func (c *checker) checkRefs() {
	for _, ref := range c.refs {
		subject := "ref:" + ref.Repo + "/" + ref.Branch
		c.addNode(subject)
		if ref.Empty || ref.Commit == "" {
			c.violation("ref.head_exists", subject, []string{ref.Path}, "branch ref is empty")
			continue
		}
		if !store.IsCommitID(ref.Commit) {
			c.violation("ref.head_exists", subject, []string{ref.Path}, "branch ref target is not a valid 16-hex commit id")
			continue
		}
		target := "commit:" + ref.Repo + "/" + ref.Commit
		c.addEdge(subject, "ref_points_to", target)
		rec := c.getCommit(ref.Repo, ref.Commit)
		if rec == nil {
			c.violation("ref.head_exists", subject, []string{target}, "branch ref target commit does not exist in the same repository")
			continue
		}
		if !rec.Finished {
			c.violation("ref.head_finished", subject, []string{target}, "branch ref points at an unfinished commit")
		}
	}
}

func (c *checker) checkCommits() {
	commits := c.selectedCommitList()
	for _, rec := range commits {
		if c.checkDeadline() {
			break
		}
		repo := owningRepo(rec)
		idFile := owningCommitID(rec)
		node := "commit:" + repo + "/" + idFile
		c.addNode(node)
		if rec.ID != idFile || rec.Repo != repo {
			c.violation("commit.id_matches_file", node, []string{rec.path},
				"commit record id/repo does not match its filename and repository directory")
		}
	}
	for _, rec := range commits {
		if c.checkDeadline() {
			break
		}
		repo := owningRepo(rec)
		idFile := owningCommitID(rec)
		node := "commit:" + repo + "/" + idFile
		// parent existence and finished state
		if rec.ParentID != "" {
			parentNode := "commit:" + repo + "/" + rec.ParentID
			if !store.IsCommitID(rec.ParentID) {
				c.violation("commit.parent_exists", node, nil, "commit parent id is not a valid 16-hex commit id")
			} else {
				c.addEdge(node, "commit_parent", parentNode)
				parent := c.getCommit(repo, rec.ParentID)
				if parent == nil {
					c.violation("commit.parent_exists", node, []string{parentNode},
						"commit parent does not exist in the same repository")
				} else if !parent.Finished {
					c.violation("commit.parent_finished", node, []string{parentNode},
						"commit parent is not finished")
				}
			}
		}
		// parent cycle detection bounded
		if rec.ParentID != "" && c.hasParentCycle(rec, repo) {
			c.violation("commit.parent_finished", node, nil, "commit parent links contain a cycle")
		}
		// provenance edges
		for _, prov := range rec.Provenance {
			if prov == "" {
				continue
			}
			if !store.IsCommitID(prov) {
				c.violation("commit.provenance_exists", node, nil, "provenance commit id is not a valid 16-hex commit id")
				continue
			}
			if prov == rec.ID || prov == idFile {
				c.violation("commit.provenance_exists", node, []string{node}, "commit provenance references the commit itself")
				continue
			}
			target, trepo, status := c.resolveUniqueCommit(prov, node, nil)
			switch status {
			case "ambiguous":
				continue
			case "missing", "unreadable", "invalid":
				c.violation("commit.provenance_exists", node, []string{"commit:" + trepo + "/" + prov},
					"provenance commit does not resolve to a unique commit record")
				continue
			}
			targetNode := "commit:" + trepo + "/" + prov
			c.addEdge(node, "commit_provenance", targetNode)
			if !target.Finished {
				c.violation("commit.provenance_exists", node, []string{targetNode},
					"provenance commit is not finished")
			}
		}
		// ops blobs
		for _, op := range rec.allOps() {
			if op.Delete {
				continue
			}
			if !isLowerHex(op.SHA, 64) {
				c.violationDetail("commit.blob_present", node, []string{rec.path},
					"file operation has an invalid blob digest", map[string]any{"path": op.Path, "field": "sha"})
				continue
			}
			blobNode := "blob:" + op.SHA
			c.addEdge(node, "commit_blob", blobNode)
			exists, size := c.statBlob(op.SHA)
			if !exists {
				c.violationDetail("commit.blob_present", node, []string{blobNode},
					"referenced blob is missing from the object store", map[string]any{"path": op.Path, "field": "sha"})
				continue
			}
			c.addNode(blobNode)
			if uint64(size) != op.Size {
				c.violationDetail("commit.blob_present", node, []string{blobNode},
					"referenced blob size does not match the recorded operation size",
					map[string]any{"path": op.Path, "recordedSize": op.Size, "actualSize": size})
			}
			if c.verifyBlobs {
				if bad, ok := c.verifyBlobDigest(op.SHA); ok && bad {
					c.violationDetail("commit.blob_digest", node, []string{blobNode},
						"blob content digest does not match its content address", map[string]any{"path": op.Path})
				}
			}
		}
	}
	// provenance cycles (bounded DFS over selected commits)
	c.checkProvenanceCycles(commits)
	if c.mode == "full" || c.mode == "repo" {
		c.checkUnreachableFinished(commits)
	}
}

func (c *checker) hasParentCycle(rec *commitRec, repo string) bool {
	seen := map[string]bool{rec.ID: true}
	cur := rec
	for i := 0; i <= c.limits.maxHistoryDepth && cur != nil && cur.ParentID != ""; i++ {
		if seen[cur.ParentID] {
			return true
		}
		seen[cur.ParentID] = true
		next := c.getCommit(repo, cur.ParentID)
		if next == nil {
			return false
		}
		cur = next
		if i == c.limits.maxHistoryDepth {
			c.hitBound("maxHistoryDepth")
			return false
		}
	}
	return false
}

func (c *checker) checkProvenanceCycles(commits []*commitRec) {
	// Build adjacency among selected commits by bare id resolution cache.
	dir := map[string][]string{}
	byID := map[string][]string{}
	for _, rec := range commits {
		repo := owningRepo(rec)
		id := owningCommitID(rec)
		byID[id] = append(byID[id], repo+"/"+id)
		if len(rec.Provenance) > 0 {
			dir[repo+"/"+id] = append([]string{}, rec.Provenance...)
		}
	}
	color := map[string]int{}
	var stack []string
	reported := map[string]bool{}
	var visit func(key string, depth int)
	visit = func(key string, depth int) {
		if c.stopped {
			return
		}
		if depth > c.limits.maxHistoryDepth {
			c.hitBound("maxHistoryDepth")
			return
		}
		color[key] = 1
		stack = append(stack, key)
		for _, prov := range dir[key] {
			repo, amb, found := c.findCommitRepo(prov)
			if len(amb) > 0 || !found || repo == "" {
				continue
			}
			next := repo + "/" + prov
			if _, ok := dir[next]; !ok {
				// provenance target may be selected without outgoing edges
				if _, loaded := byID[prov]; !loaded {
					continue
				}
			}
			switch color[next] {
			case 0:
				visit(next, depth+1)
			case 1:
				if !reported[next] {
					reported[next] = true
					repoName := strings.SplitN(next, "/", 2)[0]
					idPart := strings.TrimPrefix(next, repoName+"/")
					c.violation("commit.provenance_exists", "commit:"+repoName+"/"+idPart, nil,
						"commit provenance links contain a cycle")
				}
			}
		}
		stack = stack[:len(stack)-1]
		color[key] = 2
	}
	keys := make([]string, 0, len(dir))
	for k := range dir {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if color[k] == 0 {
			visit(k, 0)
		}
	}
}

func (c *checker) checkUnreachableFinished(commits []*commitRec) {
	reachable := map[string]bool{}
	var walk func(repo, id string, depth int)
	walk = func(repo, id string, depth int) {
		if id == "" || depth > c.limits.maxHistoryDepth {
			if depth > c.limits.maxHistoryDepth {
				c.hitBound("maxHistoryDepth")
			}
			return
		}
		key := repo + "/" + id
		if reachable[key] {
			return
		}
		reachable[key] = true
		rec := c.getCommit(repo, id)
		if rec == nil {
			return
		}
		if rec.ParentID != "" {
			walk(repo, rec.ParentID, depth+1)
		}
		for _, prov := range rec.Provenance {
			r, amb, found := c.findCommitRepo(prov)
			if found && len(amb) == 0 && r != "" {
				walk(r, prov, depth+1)
			}
		}
	}
	// roots: refs, tags, open commits' parent chains, selected pipelines/jobs/deliveries
	for _, ref := range c.refs {
		if ref.Commit != "" && store.IsCommitID(ref.Commit) {
			walk(ref.Repo, ref.Commit, 0)
		}
	}
	for _, t := range c.tags {
		if t.Sel && store.IsCommitID(t.Payload) {
			if r, amb, found := c.findCommitRepo(t.Payload); found && len(amb) == 0 {
				walk(r, t.Payload, 0)
			}
		}
	}
	for _, rec := range commits {
		if !rec.Finished {
			repo := owningRepo(rec)
			if rec.ParentID != "" {
				walk(repo, rec.ParentID, 0)
			}
		}
	}
	for _, p := range c.selectedPipelineList() {
		if p.SpecCommit != "" && store.IsCommitID(p.SpecCommit) {
			walk("spec", p.SpecCommit, 0)
		}
	}
	for _, pipe := range c.selectedPipelineNameList() {
		for _, v := range c.versions[pipe] {
			if v != nil && v.SpecCommit != "" && store.IsCommitID(v.SpecCommit) {
				walk("spec", v.SpecCommit, 0)
			}
		}
	}
	for _, j := range c.selectedJobList() {
		if j.OutputCommit != "" && store.IsCommitID(j.OutputCommit) {
			walk(j.Pipeline, j.OutputCommit, 0)
		}
		for _, ic := range j.InputCommits {
			if r, amb, found := c.findCommitRepo(ic); found && len(amb) == 0 {
				walk(r, ic, 0)
			}
		}
	}
	for _, df := range c.selectedDeliveryFileList() {
		if df.CommitID != "" && store.IsCommitID(df.CommitID) {
			walk(df.Repo, df.CommitID, 0)
		}
	}
	for _, m := range c.selectedPromotionList() {
		rec := m.Rec
		if rec.Source.Commit != "" && store.IsCommitID(rec.Source.Commit) {
			r := rec.Source.Repo
			if r == "" {
				r, _, _ = c.findCommitRepo(rec.Source.Commit)
			}
			if r != "" {
				walk(r, rec.Source.Commit, 0)
			}
		}
		if rec.ResultRevision != "" && store.IsCommitID(rec.ResultRevision) {
			walk(rec.Destination.Repo, rec.ResultRevision, 0)
		}
	}
	for _, rec := range commits {
		if c.checkDeadline() {
			break
		}
		if !rec.Finished {
			continue
		}
		repo := owningRepo(rec)
		id := owningCommitID(rec)
		if reachable[repo+"/"+id] {
			continue
		}
		c.warning("commit.unreachable_finished", "commit:"+repo+"/"+id, nil,
			"finished commit is not reachable from any ref head, tag, provenance root, or open-commit parent chain")
	}
}

func (c *checker) checkTags() {
	for _, t := range c.tags {
		if !t.Sel {
			continue
		}
		subject := "tag:" + t.Name
		c.addNode(subject)
		if t.Payload == "" {
			c.violation("tag.payload", subject, []string{t.Path}, "tag payload is empty")
			continue
		}
		if store.IsCommitID(t.Payload) {
			repo, amb, found := c.findCommitRepo(t.Payload)
			if len(amb) > 1 {
				rel := make([]string, 0, len(amb))
				for _, r := range amb {
					rel = append(rel, "repo:"+r)
				}
				c.violation("commit_id_ambiguous", subject, rel,
					"tag payload commit id resolves to more than one repository")
				continue
			}
			if !found {
				c.violation("tag.payload", subject, []string{t.Path},
					"tag payload commit id does not resolve to a commit record")
				continue
			}
			if repo != "" {
				c.addNode("commit:" + repo + "/" + t.Payload)
			}
		}
	}
}

func (c *checker) statBlob(sha string) (bool, int64) {
	if !isLowerHex(sha, 64) {
		return false, 0
	}
	if r, ok := c.blobStat[sha]; ok {
		return r.exists, r.size
	}
	rel := "repos/.objects/" + sha[:2] + "/" + sha[2:]
	info, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(rel)))
	res := blobStatResult{}
	if err == nil && !info.IsDir() {
		res.exists = true
		res.size = info.Size()
	}
	c.blobStat[sha] = res
	return res.exists, res.size
}

// verifyBlobDigest streams a referenced object once and reports whether its
// SHA-256 differs from the content address. The second result is false when
// verification was skipped due to a scan bound.
func (c *checker) verifyBlobDigest(sha string) (bad bool, checked bool) {
	if !isLowerHex(sha, 64) {
		return false, false
	}
	if c.blobHashChecked[sha] {
		return c.blobHash[sha] != "", true
	}
	if c.checkDeadline() {
		return false, false
	}
	rel := "repos/.objects/" + sha[:2] + "/" + sha[2:]
	f, err := os.Open(filepath.Join(c.stateDir, filepath.FromSlash(rel)))
	if err != nil {
		return false, false
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 32*1024)
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			if err := c.consumeStreamBytes(int64(n)); err != nil {
				return false, false
			}
			_, _ = h.Write(buf[:n])
		}
		if rerr != nil {
			if rerr != io.EOF {
				return false, false
			}
			break
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	c.blobHashChecked[sha] = true
	if sum != sha {
		c.blobHash[sha] = "digest mismatch"
		return true, true
	}
	c.blobHash[sha] = ""
	return false, true
}

func (c *checker) checkBlobHygiene() {
	if c.mode != "full" {
		return
	}
	objectsRel := "repos/.objects"
	entries, err := os.ReadDir(filepath.Join(c.stateDir, filepath.FromSlash(objectsRel)))
	if err != nil {
		return
	}
	for _, e := range entries {
		if c.stopped {
			break
		}
		name := e.Name()
		if strings.HasSuffix(name, ".tmp") || strings.HasPrefix(name, ".") {
			continue
		}
		if !e.IsDir() {
			rel := objectsRel + "/" + name
			if !isLowerHex(name, 64) {
				c.warning("blob.store_hygiene", rel, nil, "object store entry is not a valid content-addressed blob name")
			}
			continue
		}
		if !isLowerHex(name, 2) {
			c.warning("blob.store_hygiene", objectsRel+"/"+name, nil,
				"object store directory name is not a 2-hex lowercase prefix")
			continue
		}
		sub, rerr := os.ReadDir(filepath.Join(c.stateDir, filepath.FromSlash(objectsRel), name))
		if rerr != nil {
			continue
		}
		for _, f := range sub {
			if c.stopped {
				break
			}
			if f.IsDir() {
				continue
			}
			fn := f.Name()
			if strings.HasPrefix(fn, ".") || strings.HasSuffix(fn, ".tmp") {
				continue
			}
			rel := objectsRel + "/" + name + "/" + fn
			if !isLowerHex(name+fn, 64) {
				c.warning("blob.store_hygiene", rel, nil, "object store file name is not a valid content-addressed blob name")
			}
		}
	}
}

func (c *checker) checkPipelines() {
	for _, p := range c.selectedPipelineList() {
		if c.checkDeadline() {
			break
		}
		node := "pipeline:" + p.Name
		// spec commit
		if p.SpecCommit == "" {
			c.warning("pipeline.spec_missing_legacy", node, nil,
				"legacy pipeline record has no spec commit")
		} else if !store.IsCommitID(p.SpecCommit) {
			c.violation("pipeline.spec_exists", node, nil, "pipeline specCommit is not a valid 16-hex commit id")
		} else {
			specNode := "commit:spec/" + p.SpecCommit
			c.addEdge(node, "pipeline_spec", specNode)
			spec := c.getCommit("spec", p.SpecCommit)
			if spec == nil {
				c.violation("pipeline.spec_exists", node, []string{specNode},
					"pipeline spec commit does not exist in the internal spec repository")
			} else if !spec.Finished {
				c.violation("pipeline.spec_exists", node, []string{specNode},
					"pipeline spec commit is not finished")
			}
		}
		// current version archive
		if p.Version > 0 {
			v := c.versions[p.Name][p.Version]
			if v == nil && !c.versionParseFailed[p.Name][p.Version] {
				v = c.loadVersion(p.Name, p.Version)
			}
			verNode := fmt.Sprintf("pipelineVersion:%s/%d", p.Name, p.Version)
			if v == nil {
				if c.versionParseFailed[p.Name][p.Version] {
					c.violation("pipeline.version_current", node, []string{verNode},
						"current pipeline version archive does not parse")
				} else {
					c.violation("pipeline.version_current", node, []string{verNode},
						"current pipeline version archive is missing")
				}
			} else {
				c.addEdge(node, "pipeline_version", verNode)
				if v.Name != p.Name || v.Version != p.Version || v.Pipeline.Name != p.Name {
					c.violation("pipeline.version_current", node, []string{verNode},
						"current pipeline version archive does not match the pipeline name/version")
				} else if !reflect.DeepEqual(v.Pipeline, p.Pipeline) {
					c.violation("pipeline.version_current", node, []string{verNode},
						"current pipeline version archive definition differs from the current pipeline record")
				}
			}
		}
		// input repos
		if p.Pipeline.Input != nil {
			for _, leaf := range execution.InputLeaves(p.Pipeline.Input) {
				repo := leaf.Input.Repo
				if repo == "" {
					continue
				}
				if repo == p.Pipeline.Name {
					c.violation("pipeline.input_repos", node, nil,
						"pipeline input references its own output repository")
					continue
				}
				if !c.repoDirExists(repo) {
					c.violation("pipeline.input_repos", node, []string{"repo:" + repo},
						"pipeline input repository does not exist")
				}
			}
		}
		if !c.repoDirExists(p.Pipeline.Name) {
			c.warning("pipeline.output_repo", node, []string{"repo:" + p.Pipeline.Name},
				"pipeline output repository is absent")
		}
	}
	// version spec edges for selected pipelines' loaded versions
	for _, pipe := range c.selectedPipelineNameList() {
		vs := c.versions[pipe]
		nums := make([]int, 0, len(vs))
		for n := range vs {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		for _, n := range nums {
			v := vs[n]
			if v == nil || v.SpecCommit == "" {
				continue
			}
			node := fmt.Sprintf("pipelineVersion:%s/%d", pipe, n)
			if !store.IsCommitID(v.SpecCommit) {
				c.violation("pipeline.version_spec", node, []string{v.Path},
					"pipeline version specCommit is not a valid 16-hex commit id")
				continue
			}
			specNode := "commit:spec/" + v.SpecCommit
			c.addEdge(node, "version_spec", specNode)
			spec := c.getCommit("spec", v.SpecCommit)
			if spec == nil {
				c.violation("pipeline.version_spec", node, []string{specNode},
					"pipeline version spec commit does not exist in the internal spec repository")
			} else if !spec.Finished {
				c.violation("pipeline.version_spec", node, []string{specNode},
					"pipeline version spec commit is not finished")
			}
		}
	}
}

var _ = json.Marshal
var _ = time.Parse
var _ = strings.Join
