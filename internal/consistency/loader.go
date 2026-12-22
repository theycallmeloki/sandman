package consistency

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
)

// Run executes a deep consistency check over opts.StateDir and returns the
// deterministic report. A graph with violations still returns (report, nil);
// scope/request/IO-before-enumeration failures return an error mapped by
// APIStatusForError.
func Run(opts Options) (client.DeepCheckReport, error) {
	if strings.TrimSpace(opts.StateDir) == "" {
		return client.DeepCheckReport{}, fmt.Errorf("%w: state directory is required", ErrInvalidRequest)
	}
	if opts.Repo != "" && opts.Job != "" {
		return client.DeepCheckReport{}, fmt.Errorf("%w: repo and job are mutually exclusive", ErrInvalidRequest)
	}
	if opts.Repo != "" && !store.ValidName(opts.Repo) {
		return client.DeepCheckReport{}, fmt.Errorf("%w: invalid repository name", ErrInvalidRequest)
	}
	if opts.Job != "" && !validJobID(opts.Job) {
		return client.DeepCheckReport{}, fmt.Errorf("%w: invalid job id", ErrInvalidRequest)
	}
	c := newChecker(opts)
	if err := c.load(); err != nil {
		return client.DeepCheckReport{}, err
	}
	if c.elapsedExceeded() {
		c.hitBound("maxDurationMs")
	}
	c.emitParseFindings()
	c.runChecks()
	return c.buildReport(), nil
}

func validJobID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.HasPrefix(id, ".") {
		return false
	}
	return !strings.ContainsAny(id, `/\`)
}

func (c *checker) readRel(rel string) ([]byte, error) {
	return c.readFile(rel)
}

func (c *checker) readJSONRecord(rel, kind, owner string, v any) (bool, bool) {
	b, err := c.readRel(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, false
		}
		if errors.Is(err, errBudget) {
			return true, false
		}
		c.appendParseErr(rel, "record is unreadable", kind, owner)
		return true, false
	}
	if err := json.Unmarshal(b, v); err != nil {
		c.appendParseErr(rel, parseErrMessage(rel, err), kind, owner)
		return true, false
	}
	return true, true
}

func (c *checker) discoverRepos() {
	entries, err := os.ReadDir(filepath.Join(c.stateDir, "repos"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == ".objects" || strings.HasPrefix(name, ".") {
			continue
		}
		c.repoDirs[name] = true
		c.repoOrder = append(c.repoOrder, name)
	}
	sort.Strings(c.repoOrder)
}

// ---- pipeline discovery ----

func (c *checker) loadPipelinesDiscovery() {
	dir := filepath.Join(c.stateDir, "pipelines")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".json")
		c.pipelineExists[name] = true
		rel := "pipelines/" + e.Name()
		var rec pipelineModel
		present, ok := c.readJSONRecord(rel, "pipeline", name, &rec)
		if !present || !ok {
			continue
		}
		rec.Name = rec.Pipeline.Name
		if rec.Name == "" {
			rec.Name = name
		}
		rec.Path = rel
		c.allPipelines[name] = &rec
	}
}

func (c *checker) selectPipeline(p *pipelineModel) {
	if p == nil || p.Selected {
		return
	}
	p.Selected = true
	c.pipelines[p.Name] = p
	c.selectedPipelineNames[p.Name] = true
	if p.Path != "" {
		c.selectedPaths[p.Path] = true
	}
	c.addNode("pipeline:" + p.Name)
}

// ---- repo/ref/commit loading ----

func (c *checker) loadRepo(ref string, selected bool) {
	if c.checkDeadline() {
		return
	}
	repoRel := "repos/" + ref
	repoNode := "repo:" + ref
	if selected {
		c.addNode(repoNode)
	}
	// refs
	refDir := filepath.Join(c.stateDir, "repos", ref, "refs")
	if entries, err := os.ReadDir(refDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".ref-tmp-") || strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			branch := e.Name()
			rel := repoRel + "/refs/" + branch
			refRec := &refRec{Repo: ref, Branch: branch, Path: rel}
			b, rerr := c.readRel(rel)
			if rerr != nil {
				if errors.Is(rerr, errBudget) {
					break
				}
				refRec.Empty = true
			} else {
				refRec.Commit = strings.TrimSpace(string(b))
				refRec.Empty = refRec.Commit == ""
			}
			if selected {
				c.selectedPaths[rel] = true
				c.addNode("ref:" + ref + "/" + branch)
				c.refs = append(c.refs, refRec)
			}
		}
	}
	// commits
	commitDir := filepath.Join(c.stateDir, "repos", ref, "commits")
	if entries, err := os.ReadDir(commitDir); err == nil {
		for _, e := range entries {
			if c.checkDeadline() {
				break
			}
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			id := strings.TrimSuffix(e.Name(), ".json")
			rel := repoRel + "/commits/" + e.Name()
			if selected {
				c.selectedPaths[rel] = true
			}
			c.loadCommitPath(ref, id, rel, selected)
		}
	}
}

func (c *checker) loadCommitPath(repo, id, rel string, selected bool) *commitRec {
	if c.commits[repo] == nil {
		c.commits[repo] = map[string]*commitRec{}
	}
	if rec, ok := c.commits[repo][id]; ok {
		if selected && !rec.selected {
			rec.selected = true
			if rec.path != "" {
				c.selectedPaths[rec.path] = true
			}
			c.addNode("commit:" + repo + "/" + id)
		}
		return rec
	}
	if c.checkDeadline() {
		return nil
	}
	_ = c.addNodeIfSelected(selected, "commit:"+repo+"/"+id)
	var rec commitRec
	present, ok := c.readJSONRecord(rel, "commit", repo, &rec)
	if !present {
		return nil
	}
	if !ok {
		return nil
	}
	rec.path = rel
	rec.selected = selected
	if selected {
		c.selectedPaths[rel] = true
	}
	c.commits[repo][id] = &rec
	return &rec
}

func (c *checker) addNodeIfSelected(selected bool, id string) bool {
	if !selected {
		return false
	}
	return c.addNode(id)
}

func (c *checker) loadCommitRepo(repo, id string, selected bool) *commitRec {
	if repo == "" || id == "" || !store.IsCommitID(id) {
		return nil
	}
	if c.commits[repo] == nil {
		c.commits[repo] = map[string]*commitRec{}
	}
	if rec, ok := c.commits[repo][id]; ok {
		if selected && !rec.selected {
			rec.selected = true
			c.selectedPaths[rec.path] = true
			c.addNode("commit:" + repo + "/" + id)
		}
		return rec
	}
	rel := "repos/" + repo + "/commits/" + id + ".json"
	return c.loadCommitPath(repo, id, rel, selected)
}

// findCommitRepo resolves a bare 16-hex commit id exactly: returns the owning
// repo, all matching repos if ambiguous, and whether any matching record file
// exists.
func (c *checker) findCommitRepo(id string) (repo string, ambiguous []string, found bool) {
	if !store.IsCommitID(id) {
		return "", nil, false
	}
	var matches []string
	for _, r := range c.repoOrder {
		if c.commits[r] != nil {
			if _, ok := c.commits[r][id]; ok {
				matches = append(matches, r)
				continue
			}
		}
		p := filepath.Join(c.stateDir, "repos", r, "commits", id+".json")
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			matches = append(matches, r)
		}
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return "", nil, false
	case 1:
		return matches[0], nil, true
	default:
		return "", matches, true
	}
}

// loadCommitClosure loads a commit and its parent/provenance ancestry as
// selected graph nodes, bounded by maxNodes and maxHistoryDepth.
func (c *checker) loadCommitClosure(repo, id string, depth int, visited map[string]bool) *commitRec {
	if c.checkDeadline() {
		return nil
	}
	if repo == "" || id == "" || !store.IsCommitID(id) {
		return nil
	}
	if depth > c.limits.maxHistoryDepth {
		c.hitBound("maxHistoryDepth")
		return nil
	}
	key := repo + "/" + id
	if visited[key] {
		if rec, ok := c.commits[repo][id]; ok {
			return rec
		}
		return nil
	}
	visited[key] = true
	rec := c.loadCommitRepo(repo, id, true)
	if rec == nil {
		return nil
	}
	if rec.ParentID != "" {
		c.loadCommitClosure(repo, rec.ParentID, depth+1, visited)
	}
	for _, prov := range rec.Provenance {
		targetRepo, amb, found := c.findCommitRepo(prov)
		if len(amb) > 0 || !found || targetRepo == "" {
			continue
		}
		c.loadCommitClosure(targetRepo, prov, depth+1, visited)
	}
	return rec
}

// ---- versions ----

func versionRel(pipe string, version int) string {
	return fmt.Sprintf("pipelines/versions/%s/%d.json", pipe, version)
}

func (c *checker) ensureVersionMaps(pipe string) {
	if c.versions[pipe] == nil {
		c.versions[pipe] = map[int]*pipelineVersionModel{}
	}
	if c.versionMissing[pipe] == nil {
		c.versionMissing[pipe] = map[int]bool{}
	}
	if c.versionParseFailed[pipe] == nil {
		c.versionParseFailed[pipe] = map[int]bool{}
	}
}

func (c *checker) loadVersion(pipe string, version int) *pipelineVersionModel {
	if pipe == "" || version <= 0 || !store.ValidName(pipe) {
		return nil
	}
	c.ensureVersionMaps(pipe)
	key := pipe + "\x00" + strconv.Itoa(version)
	if c.versionLoaded[key] {
		return c.versions[pipe][version]
	}
	c.versionLoaded[key] = true
	rel := versionRel(pipe, version)
	var rec pipelineVersionModel
	var raw struct {
		Pipeline   client.Pipeline `json:"pipeline"`
		State      string          `json:"state"`
		Stopped    bool            `json:"stopped,omitempty"`
		Version    int             `json:"version"`
		SpecCommit string          `json:"specCommit,omitempty"`
	}
	present, ok := c.readJSONRecord(rel, "version", pipe, &raw)
	if !present {
		c.versionMissing[pipe][version] = true
		return nil
	}
	if !ok {
		c.versionParseFailed[pipe][version] = true
		return nil
	}
	rec = pipelineVersionModel{
		Name:       raw.Pipeline.Name,
		Version:    raw.Version,
		Pipeline:   raw.Pipeline,
		State:      raw.State,
		Stopped:    raw.Stopped,
		SpecCommit: raw.SpecCommit,
		Path:       rel,
	}
	c.versions[pipe][version] = &rec
	return &rec
}

func (c *checker) loadAllVersionsForPipeline(pipe string) {
	dir := filepath.Join(c.stateDir, "pipelines", "versions", pipe)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if c.checkDeadline() {
			break
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		verStr := strings.TrimSuffix(e.Name(), ".json")
		ver, err := strconv.Atoi(verStr)
		if err != nil {
			continue
		}
		rel := versionRel(pipe, ver)
		if c.selectedPipelineNames[pipe] || c.mode == "full" {
			c.selectedPaths[rel] = true
		}
		if v := c.loadVersion(pipe, ver); v != nil {
			c.addNode(fmt.Sprintf("pipelineVersion:%s/%d", pipe, ver))
		}
	}
}

func (c *checker) loadJobReferencedVersions(job *jobModel) {
	if job == nil {
		return
	}
	if job.Version > 0 {
		rel := versionRel(job.Pipeline, job.Version)
		c.selectedPaths[rel] = true
		if v := c.loadVersion(job.Pipeline, job.Version); v != nil {
			c.addNode(fmt.Sprintf("pipelineVersion:%s/%d", job.Pipeline, job.Version))
		}
	}
	if p := c.allPipelines[job.Pipeline]; p != nil && p.Version > 0 {
		rel := versionRel(job.Pipeline, p.Version)
		c.selectedPaths[rel] = true
		if v := c.loadVersion(job.Pipeline, p.Version); v != nil {
			c.addNode(fmt.Sprintf("pipelineVersion:%s/%d", job.Pipeline, p.Version))
		}
	}
}

// ---- jobs, qualities, artifacts ----

func jobRel(id string) string      { return "jobs/" + id + "/job.json" }
func qualityRel(id string) string  { return "jobs/" + id + "/quality.json" }
func artifactRel(id string) string { return "artifacts/" + id + "/manifest.json" }

func (c *checker) loadJob(id string, selected bool) *jobModel {
	if id == "" || !validJobID(id) {
		return nil
	}
	if c.allJobs[id] != nil {
		j := c.allJobs[id]
		if selected && !j.Selected {
			j.Selected = true
			c.jobs[id] = j
			c.selectedJobIDs[id] = true
			c.selectedPaths[j.Path] = true
			c.addNode("job:" + id)
			c.loadJobEvidence(id)
		}
		return j
	}
	if c.jobLoaded[id] {
		return nil
	}
	c.jobLoaded[id] = true
	rel := jobRel(id)
	if _, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(rel))); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
	}
	c.jobExists[id] = true
	var rec jobModel
	present, ok := c.readJSONRecord(rel, "job", id, &rec)
	if !present || !ok {
		if selected {
			c.selectedPaths[rel] = true
		}
		return nil
	}
	rec.Path = rel
	rec.Selected = selected
	c.allJobs[id] = &rec
	if selected {
		c.jobs[id] = &rec
		c.selectedJobIDs[id] = true
		c.selectedPaths[rel] = true
		c.addNode("job:" + id)
		c.loadJobEvidence(id)
	}
	return &rec
}

func (c *checker) selectJob(id string) *jobModel {
	j := c.loadJob(id, true)
	if j != nil {
		c.selectedJobIDs[id] = true
	}
	return j
}

func (c *checker) loadJobEvidence(jobID string) {
	c.loadQuality(jobID, true)
	if info, err := os.Stat(filepath.Join(c.stateDir, "artifacts", jobID)); err == nil && info.IsDir() {
		c.loadArtifact(jobID, true)
	}
}

func (c *checker) loadQuality(jobID string, selected bool) *qualityModel {
	if jobID == "" || !validJobID(jobID) {
		return nil
	}
	if c.qualities[jobID] != nil {
		if selected {
			c.qualities[jobID].Selected = true
			if c.qualities[jobID].Path != "" {
				c.selectedPaths[c.qualities[jobID].Path] = true
			}
			c.addNode("qualityReport:" + jobID)
		}
		return c.qualities[jobID]
	}
	if c.qualityLoaded[jobID] {
		return nil
	}
	c.qualityLoaded[jobID] = true
	rel := qualityRel(jobID)
	if _, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(rel))); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
	}
	c.qualityExists[jobID] = true
	var rep client.QualityReport
	present, ok := c.readJSONRecord(rel, "quality", jobID, &rep)
	if !present {
		return nil
	}
	if selected {
		c.selectedPaths[rel] = true
	}
	if !ok {
		return nil
	}
	m := &qualityModel{Report: rep, Path: rel, JobIDDir: jobID, Selected: selected}
	c.qualities[jobID] = m
	if selected {
		c.addNode("qualityReport:" + jobID)
	}
	return m
}

func (c *checker) loadArtifact(jobID string, selected bool) *artifactModel {
	if jobID == "" || !validJobID(jobID) {
		return nil
	}
	if c.artifacts[jobID] != nil {
		if selected {
			c.artifacts[jobID].Selected = true
			c.selectedPaths[c.artifacts[jobID].Path] = true
			c.addNode("artifactManifest:" + jobID)
		}
		return c.artifacts[jobID]
	}
	if c.artifactLoaded[jobID] {
		return nil
	}
	c.artifactLoaded[jobID] = true
	rel := artifactRel(jobID)
	if _, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(rel))); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
	}
	c.artifactExists[jobID] = true
	var mf client.JobArtifacts
	present, ok := c.readJSONRecord(rel, "artifact", jobID, &mf)
	if !present {
		return nil
	}
	if selected {
		c.selectedPaths[rel] = true
	}
	if !ok {
		return nil
	}
	m := &artifactModel{Manifest: mf, Path: rel, JobIDDir: jobID, Selected: selected}
	c.artifacts[jobID] = m
	if selected {
		c.addNode("artifactManifest:" + jobID)
	}
	return m
}

func (c *checker) discoverArtifactDirs() {
	entries, err := os.ReadDir(filepath.Join(c.stateDir, "artifacts"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		c.artifactDirs = append(c.artifactDirs, e.Name())
		// exists check for manifest
	}
	sort.Strings(c.artifactDirs)
}

func (c *checker) discoverJobDirs() []string {
	entries, err := os.ReadDir(filepath.Join(c.stateDir, "jobs"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !validJobID(e.Name()) {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func (c *checker) loadAllJobsForSelection() {
	for _, id := range c.discoverJobDirs() {
		if c.checkDeadline() {
			break
		}
		if len(c.allJobs) >= c.limits.maxNodes {
			c.hitBound("maxNodes")
			break
		}
		c.loadJob(id, false)
	}
}

// ---- deliveries ----

func (c *checker) parseDeliveryBytes(rel string, compacted bool, b []byte) (*deliveryFile, error) {
	var raw struct {
		Key         string                `json:"key"`
		CommitID    string                `json:"commitId"`
		Repo        string                `json:"repo"`
		Branch      string                `json:"branch"`
		State       string                `json:"state"`
		Subscribers map[string]subOutcome `json:"subscribers"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	base := filepath.Base(rel)
	fileKey := strings.TrimSuffix(base, ".json")
	return &deliveryFile{
		Key:         raw.Key,
		CommitID:    raw.CommitID,
		Repo:        raw.Repo,
		Branch:      raw.Branch,
		State:       raw.State,
		Subscribers: raw.Subscribers,
		HasSubs:     raw.Subscribers != nil,
		Path:        rel,
		FileKey:     fileKey,
		Compacted:   compacted,
	}, nil
}

func (c *checker) deliveryRelPaths() []struct {
	rel       string
	compacted bool
} {
	var out []struct {
		rel       string
		compacted bool
	}
	addDir := func(dirRel string, compacted bool) {
		entries, err := os.ReadDir(filepath.Join(c.stateDir, filepath.FromSlash(dirRel)))
		if err != nil {
			return
		}
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
				continue
			}
			out = append(out, struct {
				rel       string
				compacted bool
			}{dirRel + "/" + e.Name(), compacted})
		}
	}
	addDir("deliveries", false)
	addDir("deliveries/.compacted", true)
	return out
}

func (c *checker) loadDeliveryPath(rel string, compacted bool, selected bool) *deliveryFile {
	if c.deliveryLoaded[rel] {
		if df := c.deliveries[rel]; df != nil {
			if selected && !df.Selected {
				df.Selected = true
				c.selectedPaths[rel] = true
			}
			return df
		}
		return nil
	}
	c.deliveryLoaded[rel] = true
	b, err := c.readRel(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errBudget) {
			return nil
		}
		c.appendParseErr(rel, "record is unreadable", "delivery", strings.TrimSuffix(filepath.Base(rel), ".json"))
		if selected {
			c.selectedPaths[rel] = true
		}
		return nil
	}
	df, perr := c.parseDeliveryBytes(rel, compacted, b)
	if perr != nil {
		c.appendParseErr(rel, parseErrMessage(rel, perr), "delivery", strings.TrimSuffix(filepath.Base(rel), ".json"))
		if selected {
			c.selectedPaths[rel] = true
		}
		return nil
	}
	df.Selected = selected
	c.deliveries[rel] = df
	if selected {
		c.selectedPaths[rel] = true
		c.addNode("delivery:" + df.FileKey)
	}
	return df
}

// loadDeliveryByKey resolves a delivery key live-first then compacted, for
// edge validation or scoped selection.
func (c *checker) loadDeliveryByKey(key string, selected bool) *deliveryFile {
	if key == "" || strings.ContainsAny(key, `/\`) || strings.HasPrefix(key, ".") {
		return nil
	}
	for _, item := range []struct {
		rel       string
		compacted bool
	}{
		{"deliveries/" + key + ".json", false},
		{"deliveries/.compacted/" + key + ".json", true},
	} {
		if df := c.loadDeliveryPath(item.rel, item.compacted, selected); df != nil {
			if selected {
				c.selectedDeliveryKeys[key] = true
				if c.deliveryByKey[key] == nil || !item.compacted {
					c.deliveryByKey[key] = df
				}
			}
			if !item.compacted {
				return df
			}
			if selected {
				continue
			}
			return df
		}
	}
	// If a live record exists in cache, it shadows compacted.
	if df := c.deliveries["deliveries/"+key+".json"]; df != nil {
		return df
	}
	return c.deliveries["deliveries/.compacted/"+key+".json"]
}

func (c *checker) selectDeliveryFile(df *deliveryFile) {
	if df == nil || df.Selected {
		return
	}
	df.Selected = true
	c.selectedPaths[df.Path] = true
	c.selectedDeliveryKeys[df.FileKey] = true
	c.addNode("delivery:" + df.FileKey)
	if !df.Compacted || c.deliveryByKey[df.FileKey] == nil {
		c.deliveryByKey[df.FileKey] = df
	}
	if !df.Compacted {
		// live shadows a compacted tombstone for the same key
		c.deliveryByKey[df.FileKey] = df
	}
}

func (c *checker) loadAllDeliveriesForSelection() []*deliveryFile {
	var out []*deliveryFile
	for _, item := range c.deliveryRelPaths() {
		if c.checkDeadline() {
			break
		}
		if len(out) >= c.limits.maxNodes {
			c.hitBound("maxNodes")
			break
		}
		df := c.loadDeliveryPath(item.rel, item.compacted, false)
		if df != nil {
			out = append(out, df)
		}
	}
	return out
}

// ---- promotions ----

func (c *checker) loadAllPromotions() {
	dir := filepath.Join(c.stateDir, "promotions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if c.checkDeadline() {
			break
		}
		if len(c.allPromotions) >= c.limits.maxNodes {
			c.hitBound("maxNodes")
			break
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		idFile := strings.TrimSuffix(e.Name(), ".json")
		rel := "promotions/" + e.Name()
		if c.promotionLoaded[rel] {
			continue
		}
		c.promotionLoaded[rel] = true
		var rec client.PromotionRecord
		present, ok := c.readJSONRecord(rel, "promotion", idFile, &rec)
		if !present {
			continue
		}
		if !ok {
			c.parseErrs = append(c.parseErrs, parseErr{Rel: rel, Msg: "record is not valid JSON", Kind: "promotion", Owner: idFile})
			continue
		}
		m := &promotionModel{Rec: rec, Path: rel, FileID: idFile}
		c.allPromotions = append(c.allPromotions, m)
	}
}

func (c *checker) selectPromotion(m *promotionModel) {
	if m == nil || m.Selected {
		return
	}
	m.Selected = true
	c.promotions[m.Rec.ID] = m
	if m.Path != "" {
		c.selectedPaths[m.Path] = true
	}
	c.addNode("promotion:" + m.Rec.ID)
}

func (c *checker) findPromotionByID(id string) *promotionModel {
	if id == "" {
		return nil
	}
	for _, m := range c.allPromotions {
		if m.Rec.ID == id || m.FileID == id {
			return m
		}
	}
	// on-demand file read (exact ID as filename)
	if strings.ContainsAny(id, `/\`) || strings.HasPrefix(id, ".") {
		return nil
	}
	rel := "promotions/" + id + ".json"
	if c.promotionLoaded[rel] {
		return nil
	}
	c.promotionLoaded[rel] = true
	var rec client.PromotionRecord
	present, ok := c.readJSONRecord(rel, "promotion", id, &rec)
	if !present || !ok {
		return nil
	}
	m := &promotionModel{Rec: rec, Path: rel, FileID: id}
	c.allPromotions = append(c.allPromotions, m)
	return m
}

// ---- tags ----

func (c *checker) loadTags() {
	entries, err := os.ReadDir(filepath.Join(c.stateDir, "tags"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if c.checkDeadline() {
			break
		}
		if len(c.tags) >= c.limits.maxNodes {
			c.hitBound("maxNodes")
			break
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		rel := "tags/" + e.Name()
		b, err := c.readRel(rel)
		if err != nil {
			if errors.Is(err, errBudget) {
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				c.tags = append(c.tags, &tagRec{Name: e.Name(), Path: rel})
			}
			continue
		}
		c.tags = append(c.tags, &tagRec{Name: e.Name(), Payload: strings.TrimSpace(string(b)), Path: rel})
	}
}

// ---- backups ----

func (c *checker) loadBackups() {
	backupDir := filepath.Join(c.stateDir, "backups")
	if entries, err := os.ReadDir(backupDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			c.backupsDirEntries[e.Name()] = true
		}
	}
	cfgRel := "backups/config.json"
	if _, err := os.Stat(filepath.Join(c.stateDir, "backups", "config.json")); err == nil {
		c.backupConfigPresent = true
		b, rerr := c.readRel(cfgRel)
		if rerr != nil {
			if errors.Is(rerr, errBudget) {
				return
			}
			c.backupConfigErr = "backup schedule config is unreadable"
		} else {
			var cfg client.BackupScheduleConfig
			if err := json.Unmarshal(b, &cfg); err != nil {
				c.backupConfigErr = "backup schedule config is not valid JSON"
			} else if err := validateBackupConfig(cfg); err != nil {
				c.backupConfigErr = err.Error()
			} else {
				c.backupConfig = &cfg
			}
		}
	}
	stateRel := "backups/state.json"
	if _, err := os.Stat(filepath.Join(c.stateDir, "backups", "state.json")); err == nil {
		c.backupStatePresent = true
		b, rerr := c.readRel(stateRel)
		if rerr != nil {
			if errors.Is(rerr, errBudget) {
				return
			}
			c.backupStateErr = "backup schedule state is unreadable"
		} else {
			var st backupStateModel
			if err := json.Unmarshal(b, &st); err != nil {
				c.backupStateErr = "backup schedule state is not valid JSON"
			} else if st.SchemaVersion != 0 && st.SchemaVersion != 1 {
				c.backupStateErr = fmt.Sprintf("backup schedule state has unsupported schemaVersion %d", st.SchemaVersion)
			} else {
				if st.LastArtifact != "" && strings.ContainsAny(st.LastArtifact, `/\`) {
					c.backupStateErr = "backup schedule lastArtifact is not a basename"
				} else {
					c.backupState = &st
				}
			}
		}
	}
}

func validateBackupConfig(cfg client.BackupScheduleConfig) error {
	interval, err := time.ParseDuration(cfg.Interval)
	if err != nil || interval < time.Millisecond {
		return fmt.Errorf("backup schedule config interval must be a positive duration of at least 1ms")
	}
	retentionAge, err := time.ParseDuration(cfg.RetentionAge)
	if err != nil || retentionAge <= 0 {
		return fmt.Errorf("backup schedule config retentionAge must be a positive duration")
	}
	if cfg.RetentionCount < 1 || cfg.RetentionCount > 1000 {
		return fmt.Errorf("backup schedule config retentionCount must be in 1..1000")
	}
	if cfg.MaxTotalBytes < 0 || cfg.MaxTotalBytes > (1<<40) {
		return fmt.Errorf("backup schedule config maxTotalBytes is out of range")
	}
	return nil
}

// ---- selection / scopes ----

func (c *checker) load() error {
	c.discoverRepos()
	c.discoverArtifactDirs()
	c.loadPipelinesDiscovery()
	c.loadAllPromotions()

	switch c.mode {
	case "full":
		c.loadFull()
	case "repo":
		if err := c.loadRepoScope(); err != nil {
			return err
		}
	case "job":
		if err := c.loadJobScope(); err != nil {
			return err
		}
	}
	return nil
}

func (c *checker) loadFull() {
	// all jobs and their evidence
	c.loadAllJobsForSelection()
	for _, id := range sortedKeysJobs(c.allJobs) {
		c.selectJob(id)
	}
	// artifact directories without manifests or with missing jobs
	for _, dir := range c.artifactDirs {
		if c.jobs[dir] == nil && c.allJobs[dir] == nil {
			// job dir may be corrupt or missing; mark manifest path if present
			c.loadArtifact(dir, false)
			if c.artifactExists[dir] {
				c.loadArtifact(dir, true)
			}
			c.addNode("artifactManifest:" + dir)
		} else if c.artifacts[dir] == nil {
			// manifest missing for an existing job dir
			c.addNode("artifactManifest:" + dir)
		}
	}
	// all pipelines + versions
	names := make([]string, 0, len(c.allPipelines))
	for name := range c.allPipelines {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := c.allPipelines[name]
		c.selectPipeline(p)
		c.loadAllVersionsForPipeline(p.Name)
	}
	// all repos refs/commits
	for _, repo := range c.repoOrder {
		c.loadRepo(repo, true)
	}
	// all deliveries
	for _, df := range c.loadAllDeliveriesForSelection() {
		c.selectDeliveryFile(df)
	}
	// all promotions
	for _, m := range c.allPromotions {
		c.selectPromotion(m)
	}
	// all parse errors for discovery-loaded records are in scope
	for _, pe := range c.parseErrs {
		if pe.Kind == "pipeline" || pe.Kind == "commit" || pe.Kind == "job" || pe.Kind == "version" ||
			pe.Kind == "quality" || pe.Kind == "artifact" || pe.Kind == "delivery" || pe.Kind == "promotion" {
			c.selectedPaths[pe.Rel] = true
		}
	}
	// tags
	c.loadTags()
	for _, t := range c.tags {
		t.Sel = true
		c.selectedPaths[t.Path] = true
		if t.Payload == "" {
			continue
		}
		if store.IsCommitID(t.Payload) {
			if repo, amb, found := c.findCommitRepo(t.Payload); found && len(amb) == 0 {
				c.tagPayloadCommitRepo[t.Name] = repo
				c.addNode("commit:" + repo + "/" + t.Payload)
			}
		}
		c.addNode("tag:" + t.Name)
	}
	c.loadBackups()
	c.loadAllDispositions()
}

func sortedKeysJobs(m map[string]*jobModel) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *checker) loadRepoScope() error {
	repo := c.scopeRepo
	info, err := os.Stat(filepath.Join(c.stateDir, "repos", repo))
	if err != nil || !info.IsDir() {
		return fmt.Errorf("%w: repository %q not found", ErrNotFound, repo)
	}
	c.addNode("repo:" + repo)
	// select pipelines: output repo == repo, input leaf watches repo, or
	// spec repo spec edges.
	for _, name := range sortedPipelineNames(c.allPipelines) {
		p := c.allPipelines[name]
		match := p.Name == repo
		if !match && repo == "spec" && p.SpecCommit != "" {
			match = true
		}
		if !match && p.Pipeline.Input != nil {
			match = inputWatchesRepo(p.Pipeline.Input, repo)
		}
		if match {
			c.selectPipeline(p)
			c.loadAllVersionsForPipeline(p.Name)
		}
	}
	if c.pipelineExists[repo] && c.allPipelines[repo] == nil {
		// corrupt pipeline record whose filename matches the scoped output repo
		c.selectedPaths["pipelines/"+repo+".json"] = true
	}
	if repo == "spec" {
		// corrupt pipeline record named spec? select path best-effort
		if p, ok := c.allPipelines["spec"]; ok {
			c.selectPipeline(p)
		}
	}
	// load scope repo refs/commits
	c.loadRepo(repo, true)
	// tags resolving into this repo
	c.loadTags()
	for _, t := range c.tags {
		if t.Payload != "" && store.IsCommitID(t.Payload) {
			if r, amb, found := c.findCommitRepo(t.Payload); found && len(amb) == 0 && r == repo {
				t.Sel = true
				c.selectedPaths[t.Path] = true
				c.addNode("tag:" + t.Name)
			}
		}
	}
	// jobs: selected pipeline or input binding watching repo or legacy input commit in repo
	c.loadAllJobsForSelection()
	for _, id := range sortedKeysJobs(c.allJobs) {
		j := c.allJobs[id]
		match := c.selectedPipelineNames[j.Pipeline]
		if !match {
			for _, b := range j.InputBindings {
				if b.Repo == repo {
					match = true
					break
				}
			}
		}
		if !match {
			for _, ic := range j.InputCommits {
				if !store.IsCommitID(ic) {
					continue
				}
				if _, err := os.Stat(filepath.Join(c.stateDir, "repos", repo, "commits", ic+".json")); err == nil {
					match = true
					break
				}
			}
		}
		if match {
			j.Selected = true
			c.jobs[id] = j
			c.selectedJobIDs[id] = true
			c.selectedPaths[j.Path] = true
			c.addNode("job:" + id)
			c.loadJobEvidence(id)
			c.loadJobReferencedVersions(j)
		}
	}
	// deliveries whose repo is scope
	for _, df := range c.loadAllDeliveriesForSelection() {
		if df.Repo == repo {
			c.selectDeliveryFile(df)
		}
	}
	// promotions source or destination repo is scope
	for _, m := range c.allPromotions {
		rec := m.Rec
		match := rec.Destination.Repo == repo || rec.Source.Repo == repo
		if !match && rec.Source.Commit != "" {
			if r, amb, found := c.findCommitRepo(rec.Source.Commit); found && len(amb) == 0 && r == repo {
				match = true
			}
		}
		if match {
			c.selectPromotion(m)
		}
	}
	// durable producer dispositions for this repo (by record repo or output commit)
	c.selectDispositionsForRepo(repo)
	// artifacts orphan warnings for selected jobs only (handled in checks)
	return nil
}

func sortedPipelineNames(m map[string]*pipelineModel) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func inputWatchesRepo(in *client.Input, repo string) bool {
	for _, leaf := range execution.InputLeaves(in) {
		if leaf.Input.Repo == repo {
			return true
		}
	}
	return false
}

func (c *checker) loadJobScope() error {
	jobID := c.scopeJob
	jobPath := filepath.Join(c.stateDir, "jobs", jobID, "job.json")
	if info, err := os.Stat(jobPath); err != nil || info.IsDir() {
		return fmt.Errorf("%w: job %q not found", ErrNotFound, jobID)
	}
	c.jobExists[jobID] = true
	job := c.selectJob(jobID)
	if job == nil {
		// corrupt target: record.parse finding will be emitted from selectedPaths
		c.selectedPaths[jobRel(jobID)] = true
		return nil
	}
	// replay chain
	visitedJobs := map[string]bool{jobID: true}
	cur := job
	for cur != nil && cur.ReplayOf != "" && !visitedJobs[cur.ReplayOf] {
		visitedJobs[cur.ReplayOf] = true
		next := c.selectJob(cur.ReplayOf)
		if next == nil {
			if c.jobPresent(cur.ReplayOf) {
				c.selectedPaths[jobRel(cur.ReplayOf)] = true
			}
			break
		}
		cur = next
	}
	// selected job IDs include replay chain
	chainIDs := make([]string, 0, len(visitedJobs))
	for id := range visitedJobs {
		c.selectedJobIDs[id] = true
		chainIDs = append(chainIDs, id)
	}
	sort.Strings(chainIDs)
	// pipelines/versions for selected jobs
	for _, id := range chainIDs {
		j := c.jobs[id]
		if j == nil {
			continue
		}
		if p := c.allPipelines[j.Pipeline]; p != nil {
			c.selectPipeline(p)
		} else if c.pipelineExists[j.Pipeline] {
			c.selectedPipelineNames[j.Pipeline] = true
			c.selectedPaths["pipelines/"+j.Pipeline+".json"] = true
		}
		c.loadJobReferencedVersions(j)
	}
	// commits closure: inputs, bindings, output, spec, manifest inputs, datum outputs
	visitedCommits := map[string]bool{}
	seenJob := map[string]bool{}
	var walkJob func(j *jobModel)
	walkJob = func(j *jobModel) {
		if j == nil || seenJob[j.ID] {
			return
		}
		seenJob[j.ID] = true
		for _, ic := range j.InputCommits {
			if r, amb, found := c.findCommitRepo(ic); found && len(amb) == 0 && r != "" {
				c.loadCommitClosure(r, ic, 0, visitedCommits)
			}
		}
		for _, b := range j.InputBindings {
			if b.Commit == "" {
				continue
			}
			if !store.IsCommitID(b.Commit) {
				continue
			}
			r := b.Repo
			if r == "" {
				r2, amb, found := c.findCommitRepo(b.Commit)
				if found && len(amb) == 0 {
					r = r2
				}
			}
			if r != "" {
				c.loadCommitClosure(r, b.Commit, 0, visitedCommits)
			}
		}
		if j.OutputCommit != "" && store.IsCommitID(j.OutputCommit) {
			c.loadCommitClosure(j.Pipeline, j.OutputCommit, 0, visitedCommits)
		}
		if j.SpecCommit != "" && store.IsCommitID(j.SpecCommit) {
			c.loadCommitClosure("spec", j.SpecCommit, 0, visitedCommits)
		}
		if j.Manifest != nil {
			for _, ic := range j.Manifest.InputCommits {
				if r, amb, found := c.findCommitRepo(ic); found && len(amb) == 0 && r != "" {
					c.loadCommitClosure(r, ic, 0, visitedCommits)
				}
			}
			for _, in := range j.Manifest.Inputs {
				if in.Commit == "" || !store.IsCommitID(in.Commit) {
					continue
				}
				r := in.Repo
				if r == "" {
					r2, amb, found := c.findCommitRepo(in.Commit)
					if found && len(amb) == 0 {
						r = r2
					}
				}
				if r != "" {
					c.loadCommitClosure(r, in.Commit, 0, visitedCommits)
				}
			}
			for _, dr := range j.Manifest.DatumResults {
				if dr.OutputCommit != "" && store.IsCommitID(dr.OutputCommit) {
					r := j.Pipeline
					c.loadCommitClosure(r, dr.OutputCommit, 0, visitedCommits)
				}
				if dr.CarriedFromOutputCommit != "" && store.IsCommitID(dr.CarriedFromOutputCommit) {
					if r, amb, found := c.findCommitRepo(dr.CarriedFromOutputCommit); found && len(amb) == 0 && r != "" {
						c.loadCommitClosure(r, dr.CarriedFromOutputCommit, 0, visitedCommits)
					}
				}
			}
		}
		for _, dr := range j.DatumResults {
			if dr.OutputCommit != "" && store.IsCommitID(dr.OutputCommit) {
				c.loadCommitClosure(j.Pipeline, dr.OutputCommit, 0, visitedCommits)
			}
			if dr.CarriedFromOutputCommit != "" && store.IsCommitID(dr.CarriedFromOutputCommit) {
				if r, amb, found := c.findCommitRepo(dr.CarriedFromOutputCommit); found && len(amb) == 0 && r != "" {
					c.loadCommitClosure(r, dr.CarriedFromOutputCommit, 0, visitedCommits)
				}
			}
		}
		if j.ReplayOf != "" {
			if orig := c.jobs[j.ReplayOf]; orig != nil {
				walkJob(orig)
			}
		}
	}
	for _, id := range chainIDs {
		walkJob(c.jobs[id])
	}
	// delivery named by jobs
	deliveryKeys := map[string]bool{}
	for _, id := range chainIDs {
		if j := c.jobs[id]; j != nil && j.Delivery != "" {
			deliveryKeys[j.Delivery] = true
		}
	}
	// promotions naming selected jobs
	selectedJobList := make([]string, 0, len(c.selectedJobIDs))
	for id := range c.selectedJobIDs {
		selectedJobList = append(selectedJobList, id)
	}
	sort.Strings(selectedJobList)
	for _, m := range c.allPromotions {
		match := false
		for _, pj := range m.Rec.Provenance.ProducerJobs {
			if c.selectedJobIDs[pj.JobID] {
				match = true
				break
			}
		}
		if !match {
			for _, ck := range m.Rec.Validation.Checks {
				if ck.Evidence.JobID != "" && c.selectedJobIDs[ck.Evidence.JobID] {
					match = true
					break
				}
			}
		}
		if match {
			c.selectPromotion(m)
			// referenced delivery keys
			rec := m.Rec
			if rec.Result.DeliveryKey != "" {
				deliveryKeys[rec.Result.DeliveryKey] = true
			}
			if rec.Status == "completed" && rec.Action == "promote" && !rec.NoChanges && rec.Result.DownstreamTriggered {
				deliveryKeys[promotionDeliveryKey(rec.Destination.Repo, rec.Destination.Branch, rec.ResultRevision)] = true
			}
		}
	}
	// load selected deliveries
	keysSorted := make([]string, 0, len(deliveryKeys))
	for k := range deliveryKeys {
		keysSorted = append(keysSorted, k)
	}
	sort.Strings(keysSorted)
	for _, k := range keysSorted {
		if df := c.loadDeliveryByKey(k, true); df != nil {
			c.selectDeliveryFile(df)
		}
	}
	outputCommits := map[string]bool{}
	for _, id := range chainIDs {
		if j := c.jobs[id]; j != nil && j.OutputCommit != "" {
			outputCommits[j.OutputCommit] = true
		}
	}
	c.selectDispositionsForJobs(c.selectedJobIDs, outputCommits)
	return nil
}

func (c *checker) emitParseFindings() {
	for _, pe := range c.parseErrs {
		if !c.selectedPaths[pe.Rel] {
			continue
		}
		msg := pe.Msg
		if msg == "" {
			msg = "record is not valid JSON"
		}
		c.finding("record.parse", SeverityViolation, pe.Rel, nil,
			fmt.Sprintf("authoritative record is unreadable: %s", msg), "", nil)
	}
}

var _ = filepath.Join
