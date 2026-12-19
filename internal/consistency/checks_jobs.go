package consistency

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func isTerminalJob(state string) bool {
	switch state {
	case "success", "failure", "killed", "skipped":
		return true
	}
	return false
}

func isNonTerminalJob(state string) bool {
	switch state {
	case "running", "queued", "standby", "paused":
		return true
	}
	return false
}

func validJobState(state string) bool {
	return isTerminalJob(state) || isNonTerminalJob(state)
}

func (c *checker) checkJobs() {
	for _, j := range c.selectedJobList() {
		if c.checkDeadline() {
			break
		}
		c.checkJobPipelineAndVersion(j)
		c.checkJobSpec(j)
		c.checkJobInputs(j)
		c.checkJobOutput(j)
		c.checkJobState(j)
		c.checkJobManifest(j)
		c.checkJobDatumLinks(j)
		c.checkJobReplay(j)
		c.checkJobDelivery(j)
		c.checkJobQuality(j)
	}
}

func (c *checker) checkJobPipelineAndVersion(j *jobModel) {
	node := "job:" + j.ID
	c.addNode(node)
	if j.Pipeline != "" {
		pNode := "pipeline:" + j.Pipeline
		if _, ok := c.allPipelines[j.Pipeline]; ok || c.pipelineExists[j.Pipeline] {
			c.addEdge(node, "job_pipeline", pNode)
		} else {
			if isTerminalJob(j.State) {
				c.allowed("job.pipeline_exists", node, []string{pNode},
					"terminal job references a pipeline record removed by explicit deletion",
					"explicit_pipeline_deletion")
			} else {
				c.violation("job.pipeline_exists", node, []string{pNode},
					"job references a pipeline record that does not exist")
			}
		}
	}
	if j.Version > 0 {
		if j.Pipeline != "" && store.ValidName(j.Pipeline) {
			v := c.versions[j.Pipeline][j.Version]
			if v == nil && !c.versionLoaded[j.Pipeline+"\x00"+strconv.Itoa(j.Version)] {
				v = c.loadVersion(j.Pipeline, j.Version)
			}
			verNode := fmt.Sprintf("pipelineVersion:%s/%d", j.Pipeline, j.Version)
			if v == nil {
				if c.versionParseFailed[j.Pipeline][j.Version] {
					c.violation("job.version_exists", node, []string{verNode},
						"job pipeline version archive does not parse")
				} else {
					c.violation("job.version_exists", node, []string{verNode},
						"job pipeline version archive is missing")
				}
			} else {
				c.addEdge(node, "job_version", verNode)
				if v.Name != j.Pipeline || v.Version != j.Version || v.Pipeline.Name != j.Pipeline {
					c.violation("job.version_exists", node, []string{verNode},
						"job pipeline version archive belongs to a different pipeline/version")
				}
			}
		} else {
			c.violation("job.version_exists", node, nil,
				"job pipeline version cannot be resolved because the pipeline name is invalid")
		}
	} else if j.Version == 0 {
		c.warning("job.version_missing_legacy", node, nil,
			"legacy job record has no pipeline version archive")
	}
}

func (c *checker) checkJobSpec(j *jobModel) {
	node := "job:" + j.ID
	if j.SpecCommit == "" {
		c.warning("job.spec_missing_legacy", node, nil, "legacy job record has no spec commit")
		return
	}
	if !store.IsCommitID(j.SpecCommit) {
		c.violation("job.spec_exists", node, nil, "job specCommit is not a valid 16-hex commit id")
		return
	}
	specNode := "commit:spec/" + j.SpecCommit
	c.addEdge(node, "job_spec", specNode)
	spec := c.getCommit("spec", j.SpecCommit)
	if spec == nil {
		c.violation("job.spec_exists", node, []string{specNode},
			"job spec commit does not exist in the internal spec repository")
	} else if !spec.Finished {
		c.violation("job.spec_exists", node, []string{specNode}, "job spec commit is not finished")
	}
}

func (c *checker) checkJobInputs(j *jobModel) {
	node := "job:" + j.ID
	hasBindings := len(j.InputBindings) > 0 || j.InputBindingVersion >= 1
	if hasBindings {
		// structural validation and duplicate/mismatched leaf validation
		pathSeen := map[string]bool{}
		bindingCommits := map[string]bool{}
		for _, b := range j.InputBindings {
			if b.Key == "" {
				c.violationDetail("job.input_bindings", node, nil,
					"input binding has an empty key", map[string]any{"field": "key"})
			}
			for _, pi := range b.Path {
				if pi < 0 {
					c.violationDetail("job.input_bindings", node, nil,
						"input binding path contains a negative index", map[string]any{"field": "path"})
					break
				}
			}
			pk := fmt.Sprint(b.Path)
			if pathSeen[pk] {
				c.violationDetail("job.input_bindings", node, nil,
					"duplicate input binding for the same input path", map[string]any{"field": "path"})
			}
			pathSeen[pk] = true
			if b.Commit != "" {
				if !store.IsCommitID(b.Commit) {
					c.violationDetail("job.input_bindings", node, nil,
						"input binding commit is not a valid 16-hex commit id", map[string]any{"field": "commit"})
					continue
				}
				bindingCommits[b.Commit] = true
				if b.Repo != "" {
					target := "commit:" + b.Repo + "/" + b.Commit
					c.addEdge(node, "job_input_binding", target)
					rec := c.getCommit(b.Repo, b.Commit)
					if rec == nil {
						c.violation("job.input_bindings", node, []string{target},
							"input binding commit does not exist in its repository")
					} else if !rec.Finished {
						c.violation("job.input_bindings", node, []string{target},
							"input binding commit is not finished")
					}
				} else {
					rec, repo, status := c.resolveUniqueCommit(b.Commit, node, nil)
					switch status {
					case "ok":
						target := "commit:" + repo + "/" + b.Commit
						c.addEdge(node, "job_input_binding", target)
						if !rec.Finished {
							c.violation("job.input_bindings", node, []string{target},
								"input binding commit is not finished")
						}
					case "ambiguous":
						// commit_id_ambiguous already emitted
					default:
						c.violation("job.input_bindings", node, nil,
							"input binding commit does not resolve to a unique commit record")
					}
				}
			}
		}
		if !equalStringSet(mapKeys(bindingCommits), normalizeSet(j.InputCommits)) {
			c.violation("job.input_bindings", node, nil,
				"input binding commit set does not agree with inputCommits")
		}
		// compare against the job's pipeline version input leaves when
		// available (never use a newer current pipeline definition for a
		// versioned job). Legacy version-0 jobs fall back to the pipeline
		// record's input snapshot.
		var input *client.Input
		haveInput := false
		if j.Version > 0 {
			if v := c.versions[j.Pipeline][j.Version]; v != nil {
				input = v.Pipeline.Input
				haveInput = true
			}
		} else if p := c.allPipelines[j.Pipeline]; p != nil {
			input = p.Pipeline.Input
			haveInput = true
		}
		if haveInput {
			bs := make([]execution.Binding, 0, len(j.InputBindings))
			for _, b := range j.InputBindings {
				bs = append(bs, b.execBinding())
			}
			if err := execution.ValidateBindings(input, bs); err != nil {
				c.violation("job.input_bindings", node, nil,
					"input bindings do not match the pipeline input declaration: "+err.Error())
			}
		}
	} else if j.InputBindingVersion == 0 {
		c.warning("job.bindings_legacy", node, nil,
			"legacy v0 job record has no explicit input bindings")
	}
	// input commits existence/finished
	for _, ic := range j.InputCommits {
		if ic == "" {
			c.violation("job.input_commits", node, nil,
				"job inputCommits contains an empty commit id")
			continue
		}
		if !store.IsCommitID(ic) {
			c.violation("job.input_commits", node, nil,
				"job inputCommits entry is not a valid 16-hex commit id")
			continue
		}
		rec, repo, status := c.resolveUniqueCommit(ic, node, nil)
		switch status {
		case "ok":
			target := "commit:" + repo + "/" + ic
			c.addEdge(node, "job_input_commit", target)
			if !rec.Finished {
				c.violation("job.input_commits", node, []string{target},
					"job input commit is not finished")
			}
		case "ambiguous":
			// emitted by resolver
		default:
			c.violation("job.input_commits", node, nil,
				"job input commit does not resolve to a unique existing commit")
		}
	}
}

func (c *checker) checkJobOutput(j *jobModel) {
	node := "job:" + j.ID
	if j.OutputCommit == "" {
		if j.State == "success" {
			c.violation("job.output_commit", node, nil, "succeeded job has no output commit")
		}
		return
	}
	if !store.IsCommitID(j.OutputCommit) {
		c.violation("job.output_commit", node, nil, "job outputCommit is not a valid 16-hex commit id")
		return
	}
	repo := j.Pipeline
	target := "commit:" + repo + "/" + j.OutputCommit
	c.addEdge(node, "job_output", target)
	rec := c.getCommit(repo, j.OutputCommit)
	if rec == nil {
		c.violation("job.output_commit", node, []string{target},
			"job output commit does not exist in the pipeline output repository")
		return
	}
	if rec.Repo != "" && rec.Repo != repo {
		c.violation("job.output_commit", node, []string{target},
			"job output commit belongs to a different repository")
	}
	if !rec.Finished {
		if isNonTerminalJob(j.State) {
			// running/queued job may reference an open output commit
			return
		}
		c.violation("job.output_commit", node, []string{target},
			"terminal job output commit is not finished")
	}
}

func (c *checker) checkJobState(j *jobModel) {
	node := "job:" + j.ID
	if !validJobState(j.State) {
		c.violationDetail("job.state_vocabulary", node, nil,
			"job state is not in the durable vocabulary", map[string]any{"field": "state"})
	}
	parse := func(field, val string) (time.Time, bool) {
		if val == "" {
			return time.Time{}, true
		}
		if t, err := time.Parse(time.RFC3339Nano, val); err == nil {
			return t, true
		}
		if t, err := time.Parse(time.RFC3339, val); err == nil {
			return t, true
		}
		c.violationDetail("job.state_vocabulary", node, nil,
			"job timestamp does not parse as RFC3339", map[string]any{"field": field})
		return time.Time{}, false
	}
	started, okS := parse("started", j.Started)
	execStarted, okE := parse("executionStarted", j.ExecutionStarted)
	finished, okF := parse("finished", j.Finished)
	if okS && okE && !execStarted.IsZero() && !started.IsZero() && execStarted.Before(started) {
		c.violationDetail("job.state_vocabulary", node, nil,
			"job executionStarted precedes started", map[string]any{"field": "executionStarted"})
	}
	if okF && !finished.IsZero() {
		if okS && !started.IsZero() && finished.Before(started) {
			c.violationDetail("job.state_vocabulary", node, nil,
				"job finished precedes started", map[string]any{"field": "finished"})
		}
		if okE && !execStarted.IsZero() && finished.Before(execStarted) {
			c.violationDetail("job.state_vocabulary", node, nil,
				"job finished precedes executionStarted", map[string]any{"field": "finished"})
		}
	}
}

func (c *checker) checkJobManifest(j *jobModel) {
	node := "job:" + j.ID
	terminal := isTerminalJob(j.State)
	if terminal {
		if j.Manifest == nil {
			c.violation("job.manifest_present", node, nil,
				"terminal job has no embedded reproducibility manifest")
		} else if j.Manifest.ID == "" {
			c.violation("job.manifest_present", node, nil,
				"terminal job manifest has an empty id")
		}
	} else if j.Manifest != nil {
		if j.Manifest.State != j.State {
			c.violation("job.manifest_present", node, nil,
				"non-terminal job carries a manifest whose state does not match its in-flight state")
		}
		if j.Manifest.ID == "" {
			c.violation("job.manifest_present", node, nil,
				"non-terminal job manifest has an empty id")
		}
	}
	if j.Manifest == nil {
		return
	}
	m := j.Manifest
	manifestNode := "manifest:" + j.ID
	c.addNode(manifestNode)
	c.addEdge(manifestNode, "manifest_job", node)
	if m.JobID != j.ID {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest jobId does not match the job record")
	}
	if m.Pipeline != j.Pipeline {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest pipeline does not match the job record")
	}
	if m.PipelineVersion != j.Version {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest pipelineVersion does not match the job record")
	}
	if m.State != j.State {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest state does not match the job record")
	}
	if m.OutputCommit != "" && j.OutputCommit != "" && m.OutputCommit != j.OutputCommit {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest outputCommit does not match job outputCommit")
	}
	if !equalStringSet(normalizeSet(m.InputCommits), normalizeSet(j.InputCommits)) {
		c.violation("job.manifest_identity", manifestNode, []string{node},
			"manifest input commits do not agree with job inputCommits")
	}
	if len(j.InputBindings) > 0 || j.InputBindingVersion >= 1 {
		want := canonicalBindingStrings(j.InputBindings)
		got := canonicalManifestInputStrings(m.Inputs)
		if !equalStringSlices(want, got) {
			c.violation("job.manifest_identity", manifestNode, []string{node},
				"manifest inputs do not agree with job input bindings")
		}
	}
	for _, dr := range m.DatumResults {
		if dr.OutputCommit != "" && dr.CarriedFromJob == "" && dr.CarriedFromOutputCommit == "" &&
			j.OutputCommit != "" && dr.OutputCommit != j.OutputCommit {
			c.violationDetail("job.manifest_identity", manifestNode, []string{node},
				"manifest datum result output commit does not match job outputCommit",
				map[string]any{"datumId": dr.DatumID, "field": "outputCommit"})
		}
	}
	// manifest input commits existence/finished
	for _, ic := range m.InputCommits {
		c.checkManifestInputCommit(manifestNode, ic, "", j)
	}
	for _, in := range m.Inputs {
		c.checkManifestInputCommit(manifestNode, in.Commit, in.Repo, j)
	}
	// deterministic content id
	if m.ID != "" {
		expected := manifestContentID(m)
		if expected != "" && expected != m.ID {
			if isLowerHex(m.ID, 64) {
				c.violationDetail("job.manifest_identity", manifestNode, []string{node},
					"manifest id does not match its deterministic content identity", map[string]any{"field": "id"})
			} else {
				c.warning("job.manifest_identity", manifestNode, []string{node},
					"manifest id is not a 64-hex content identity; only non-emptiness was verified")
			}
		}
	}
	// manifest datum blobs
	for _, dr := range m.DatumResults {
		c.checkDatumBlobRefs("manifest:"+j.ID, j.ID, dr.DatumID, "inputFiles", manifestFilesToRefs(dr.InputFiles))
		c.checkDatumBlobRefs("manifest:"+j.ID, j.ID, dr.DatumID, "outputFiles", manifestFilesToRefs(dr.OutputFiles))
	}
	// legacy datum result blobs
	ids := sortedDatumKeys(j.DatumResults)
	for _, id := range ids {
		st := j.DatumResults[id]
		c.checkDatumBlobRefs("job:"+j.ID, j.ID, id, "inputFiles", castFileRefs(st.InputFiles))
		c.checkDatumBlobRefs("job:"+j.ID, j.ID, id, "files", castFileRefs(st.Files))
	}
}

func (c *checker) checkManifestInputCommit(manifestNode, id, repo string, j *jobModel) {
	if id == "" {
		return
	}
	if !store.IsCommitID(id) {
		c.violationDetail("job.manifest_identity", manifestNode, []string{"job:" + j.ID},
			"manifest input commit id is not valid", map[string]any{"field": "inputs.commit"})
		return
	}
	var rec *commitRec
	if repo != "" {
		rec = c.getCommit(repo, id)
		if rec != nil {
			c.addEdge(manifestNode, "manifest_input", "commit:"+repo+"/"+id)
		}
		if rec == nil && !c.repoDirExists(repo) {
			c.allowed("job.manifest_identity", manifestNode, []string{"commit:" + repo + "/" + id},
				"manifest input references a removed repository", "explicit_repo_or_branch_deletion")
			return
		}
		if rec == nil {
			c.allowed("job.manifest_identity", manifestNode, []string{"commit:" + repo + "/" + id},
				"manifest input commit was removed by explicit deletion", "explicit_commit_deletion")
			return
		}
	} else {
		r, target, status := c.resolveUniqueCommit(id, manifestNode, nil)
		switch status {
		case "ok":
			rec = r
			c.addEdge(manifestNode, "manifest_input", "commit:"+target+"/"+id)
		case "ambiguous":
			return
		default:
			if isTerminalJob(j.State) {
				c.allowed("job.manifest_identity", manifestNode, nil,
					"manifest input commit was removed by explicit deletion", "explicit_commit_deletion")
			} else {
				c.violation("job.manifest_identity", manifestNode, []string{"job:" + j.ID},
					"manifest input commit does not resolve")
			}
			return
		}
	}
	if rec != nil && !rec.Finished {
		c.violation("job.manifest_identity", manifestNode, []string{"job:" + j.ID},
			"manifest input commit is not finished")
	}
}

func (c *checker) checkDatumBlobRefs(subject, jobID, datumID, field string, files []fileRefRec) {
	for _, f := range files {
		if f.Hash == "" {
			continue
		}
		if !isLowerHex(f.Hash, 64) {
			c.violationDetail("job.manifest_blobs", subject, nil,
				"datum file reference has an invalid blob hash",
				map[string]any{"datumId": datumID, "field": field, "path": f.Path})
			continue
		}
		blobNode := "blob:" + f.Hash
		exists, size := c.statBlob(f.Hash)
		if !exists {
			c.violationDetail("job.manifest_blobs", subject, []string{blobNode},
				"datum-referenced blob is missing from the object store",
				map[string]any{"datumId": datumID, "field": field, "path": f.Path})
			continue
		}
		c.addNode(blobNode)
		if uint64(size) != f.Size {
			c.violationDetail("job.manifest_blobs", subject, []string{blobNode},
				"datum-referenced blob size does not match recorded size",
				map[string]any{"datumId": datumID, "field": field, "path": f.Path, "recordedSize": f.Size, "actualSize": size})
		}
		if c.verifyBlobs {
			if bad, ok := c.verifyBlobDigest(f.Hash); ok && bad {
				c.violationDetail("job.manifest_blobs", subject, []string{blobNode},
					"datum-referenced blob content digest does not match its content address",
					map[string]any{"datumId": datumID, "field": field, "path": f.Path})
			}
		}
	}
}

func castFileRefs(in []fileRefRec) []fileRefRec { return in }

func manifestFilesToRefs(in []client.ManifestDatumFile) []fileRefRec {
	out := make([]fileRefRec, 0, len(in))
	for _, f := range in {
		out = append(out, fileRefRec{Path: f.Path, Hash: f.Hash, Size: f.Size})
	}
	return out
}

func manifestContentID(m *client.ReproducibilityManifest) string {
	cp := *m
	cp.ID = ""
	b, err := json.Marshal(&cp)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func canonicalBindingStrings(bs []bindingRec) []string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, fmt.Sprintf("%v|%s|%s|%s|%s|%s", b.Path, b.Key, b.Name, b.Repo, b.Branch, b.Commit))
	}
	sort.Strings(out)
	return out
}

func canonicalManifestInputStrings(ins []client.ManifestInput) []string {
	out := make([]string, 0, len(ins))
	for _, in := range ins {
		out = append(out, fmt.Sprintf("%v|%s|%s|%s|%s|%s", in.Path, in.Key, in.Name, in.Repo, in.Branch, in.Commit))
	}
	sort.Strings(out)
	return out
}

func normalizeSet(in []string) []string {
	seen := map[string]bool{}
	for _, s := range in {
		if s == "" {
			continue
		}
		seen[s] = true
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func equalStringSet(a, b []string) bool {
	as, bs := normalizeSet(a), normalizeSet(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if as[i] != bs[i] {
			return false
		}
	}
	return true
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mapKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedDatumKeys(m map[string]datumRec) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (c *checker) checkJobDatumLinks(j *jobModel) {
	node := "job:" + j.ID
	checkOne := func(subject, datumID, outputCommit, carriedJob, carriedCommit string) {
		if outputCommit != "" {
			if !store.IsCommitID(outputCommit) {
				c.violationDetail("job.datum_result_links", subject, nil,
					"datum result output commit is not a valid 16-hex commit id", map[string]any{"datumId": datumID})
			} else {
				target := "commit:" + j.Pipeline + "/" + outputCommit
				rec := c.getCommit(j.Pipeline, outputCommit)
				if rec == nil {
					if carriedJob != "" || carriedCommit != "" {
						c.allowed("job.datum_result_links", subject, []string{target},
							"carried datum result commit was removed by explicit deletion", "explicit_commit_deletion")
					} else if outputCommit == j.OutputCommit && isTerminalJob(j.State) {
						// job.output_commit reports the missing output target
					} else {
						c.violationDetail("job.datum_result_links", subject, []string{target},
							"datum result output commit does not exist", map[string]any{"datumId": datumID})
					}
				} else {
					c.addEdge(subject, "datum_output", target)
					if !rec.Finished {
						c.violationDetail("job.datum_result_links", subject, []string{target},
							"datum result output commit is not finished", map[string]any{"datumId": datumID})
					}
					if carriedJob == "" && carriedCommit == "" && j.OutputCommit != "" && outputCommit != j.OutputCommit {
						c.violationDetail("job.datum_result_links", subject, []string{node, target},
							"datum result output commit does not match the job output commit", map[string]any{"datumId": datumID})
					}
				}
			}
		}
		if carriedJob != "" {
			if c.loadJob(carriedJob, false) == nil {
				if c.jobPresent(carriedJob) {
					c.violationDetail("job.datum_result_links", subject, []string{"job:" + carriedJob},
						"carried source job record is unreadable", map[string]any{"datumId": datumID})
				} else {
					c.allowed("job.datum_result_links", subject, []string{"job:" + carriedJob},
						"carried source job was removed by explicit deletion", "explicit_job_deletion")
				}
			}
		}
		if carriedCommit != "" {
			if !store.IsCommitID(carriedCommit) {
				c.violationDetail("job.datum_result_links", subject, nil,
					"carried source output commit is not a valid 16-hex commit id", map[string]any{"datumId": datumID})
			} else {
				if r, amb, found := c.findCommitRepo(carriedCommit); len(amb) == 0 && found && r != "" {
					rec := c.getCommit(r, carriedCommit)
					if rec == nil {
						c.violationDetail("job.datum_result_links", subject, []string{"commit:" + r + "/" + carriedCommit},
							"carried source output commit is unreadable", map[string]any{"datumId": datumID})
					} else if !rec.Finished {
						c.violationDetail("job.datum_result_links", subject, []string{"commit:" + r + "/" + carriedCommit},
							"carried source output commit is not finished", map[string]any{"datumId": datumID})
					}
				} else if len(amb) > 1 {
					rel := make([]string, 0, len(amb))
					for _, r := range amb {
						rel = append(rel, "repo:"+r)
					}
					c.violation("commit_id_ambiguous", subject, rel,
						"carried source output commit id resolves to more than one repository")
				} else {
					c.allowed("job.datum_result_links", subject, nil,
						"carried source output commit was removed by explicit deletion", "explicit_commit_deletion")
				}
			}
		}
	}
	if j.Manifest != nil {
		for _, dr := range j.Manifest.DatumResults {
			checkOne("manifest:"+j.ID, dr.DatumID, dr.OutputCommit, dr.CarriedFromJob, dr.CarriedFromOutputCommit)
		}
	}
	for _, id := range sortedDatumKeys(j.DatumResults) {
		st := j.DatumResults[id]
		checkOne(node, id, st.OutputCommit, st.CarriedFromJob, st.CarriedFromOutputCommit)
	}
}

func (c *checker) checkJobReplay(j *jobModel) {
	node := "job:" + j.ID
	if j.ReplayOf == "" {
		if j.ReplayMode != "" {
			c.violation("job.replay_link", node, nil,
				"job records a replay mode without a replayOf link")
		}
		return
	}
	if j.ReplayMode != client.ReplayModeFull && j.ReplayMode != client.ReplayModeFailedOnly {
		c.violation("job.replay_link", node, nil,
			"job replay mode is not a valid replay mode")
	}
	orig := c.loadJob(j.ReplayOf, false)
	if orig == nil {
		if c.jobPresent(j.ReplayOf) {
			c.violation("job.replay_link", node, []string{"job:" + j.ReplayOf},
				"replayOf names a job record that is unreadable")
		} else {
			c.allowed("job.replay_link", node, []string{"job:" + j.ReplayOf},
				"replayOf names a job removed by explicit deletion", "explicit_job_deletion")
		}
		return
	}
	c.addEdge(node, "job_replay", "job:"+j.ReplayOf)
	if j.ReplayBranch != "" {
		origBranch := "master"
		if p := c.allPipelines[orig.Pipeline]; p != nil && p.Pipeline.OutputBranch != "" {
			origBranch = p.Pipeline.OutputBranch
		}
		if orig.OutputCommit != "" {
			if rec := c.getCommit(orig.Pipeline, orig.OutputCommit); rec != nil && rec.Branch != "" {
				origBranch = rec.Branch
			}
		}
		if j.ReplayBranch == origBranch {
			c.violation("job.replay_link", node, []string{"job:" + orig.ID},
				"replay output branch does not differ from the original output branch")
		}
	}
}

func (c *checker) checkJobDelivery(j *jobModel) {
	if j.Delivery == "" {
		return
	}
	node := "job:" + j.ID
	df := c.loadDeliveryByKey(j.Delivery, false)
	if df == nil {
		c.violation("job.delivery_link", node, nil,
			"job delivery reference does not resolve to a loadable delivery record")
		return
	}
	c.addEdge(node, "job_delivery", "delivery:"+df.FileKey)
}

func (c *checker) checkJobQuality(j *jobModel) {
	node := "job:" + j.ID
	declared := false
	if j.Version > 0 {
		if v := c.versions[j.Pipeline][j.Version]; v != nil {
			declared = rawQualityPresent(v.Pipeline.Quality)
		}
	} else if p := c.allPipelines[j.Pipeline]; p != nil {
		declared = rawQualityPresent(p.Pipeline.Quality)
	}
	qm := c.qualities[j.ID]
	terminal := isTerminalJob(j.State)
	if declared && terminal && qm == nil {
		subject := "qualityReport:" + j.ID
		if c.qualityExists[j.ID] {
			c.violation("quality.attachment", subject, []string{node},
				"terminal job quality report is unreadable")
		} else {
			c.violation("quality.attachment", subject, []string{node},
				"terminal job has no quality report for a pipeline version that declares quality")
		}
	}
	if j.Quality != nil && qm == nil && (!declared || !terminal) {
		c.violation("quality.attachment", "qualityReport:"+j.ID, []string{node},
			"job carries quality summary evidence without a quality report sidecar")
	}
	if j.Quality != nil {
		valid := false
		switch j.Quality.State {
		case client.QualityStatePassed, client.QualityStateFailed, client.QualityStateQuarantined,
			client.QualityStateQuarantineFailed, client.QualityStateUnavailable:
			valid = true
		}
		if !valid {
			c.violationDetail("quality.attachment", "qualityReport:"+j.ID, []string{node},
				"job quality summary state is not in the vocabulary", map[string]any{"field": "quality.state"})
		}
	}
	if qm == nil {
		return
	}
	rep := qm.Report
	subject := "qualityReport:" + j.ID
	c.addNode(subject)
	c.addEdge(subject, "quality_job", node)
	if rep.JobID != j.ID {
		c.violation("quality.attachment", subject, []string{node},
			"quality report jobId does not match the job record")
	}
	if rep.Pipeline != j.Pipeline {
		c.violation("quality.attachment", subject, []string{node},
			"quality report pipeline does not match the job record")
	}
	if rep.OutputCommit != "" && j.OutputCommit != "" && rep.OutputCommit != j.OutputCommit {
		c.violation("quality.attachment", subject, []string{node},
			"quality report outputCommit does not match the job outputCommit")
	}
	failedNames := map[string]bool{}
	for _, ck := range rep.Checks {
		failed := !ck.Passed || ck.Status == "failed"
		if failed {
			failedNames[ck.Name] = true
		}
		if (ck.Status == "failed" && ck.Passed) || (ck.Status == "passed" && !ck.Passed) {
			c.violationDetail("quality.attachment", subject, []string{node},
				"quality check status and passed flag disagree", map[string]any{"check": ck.Name})
		}
	}
	if rep.Passed != (len(failedNames) == 0) {
		c.violation("quality.attachment", subject, []string{node},
			"quality report passed flag does not match its check outcomes")
	}
	if rep.OutputCommit != "" {
		if !store.IsCommitID(rep.OutputCommit) {
			c.violation("quality.attachment", subject, []string{node},
				"quality report outputCommit is not a valid 16-hex commit id")
		} else {
			repo := rep.Pipeline
			if repo == "" {
				repo = j.Pipeline
			}
			target := "commit:" + repo + "/" + rep.OutputCommit
			c.addEdge(subject, "quality_output", target)
			rec := c.getCommit(repo, rep.OutputCommit)
			if rec == nil {
				c.violation("quality.attachment", subject, []string{target},
					"quality report output commit does not exist")
			} else if !rec.Finished {
				c.violation("quality.attachment", subject, []string{target},
					"quality report output commit is not finished")
			}
		}
	}
	// quarantine commit
	if rep.Quarantine != nil && rep.Quarantine.Commit != "" {
		repo := rep.Quarantine.Repository
		if repo == "" {
			repo = "quarantine"
		}
		branch := rep.Quarantine.Branch
		if !store.ValidName(repo) || repo == "spec" {
			c.violation("quality.quarantine", subject, nil,
				"quality quarantine repository reference is not valid")
		}
		if branch != "" && (branch == "." || branch == ".." || strings.ContainsAny(branch, `/\`)) {
			c.violation("quality.quarantine", subject, nil,
				"quality quarantine branch reference is not valid")
		}
		if !store.IsCommitID(rep.Quarantine.Commit) {
			c.violation("quality.quarantine", subject, nil,
				"quality quarantine commit is not a valid 16-hex commit id")
		} else {
			target := "commit:" + repo + "/" + rep.Quarantine.Commit
			c.addEdge(subject, "quality_quarantine", target)
			rec := c.getCommit(repo, rep.Quarantine.Commit)
			if rec == nil {
				c.violation("quality.quarantine", subject, []string{target},
					"quality quarantine commit does not exist")
			} else if !rec.Finished {
				c.violation("quality.quarantine", subject, []string{target},
					"quality quarantine commit is not finished")
			}
		}
	}
	// job.Quality summary consistency with report
	if j.Quality != nil {
		q := j.Quality
		if q.Passed != rep.Passed {
			c.violation("quality.attachment", subject, []string{node},
				"job quality summary passed flag disagrees with the quality report")
		}
		if q.Quarantined != rep.Quarantined {
			c.violation("quality.attachment", subject, []string{node},
				"job quality summary quarantined flag disagrees with the quality report")
		}
		summaryFailed := normalizeSet(q.FailedChecks)
		reportFailed := make([]string, 0, len(failedNames))
		for name := range failedNames {
			reportFailed = append(reportFailed, name)
		}
		sort.Strings(reportFailed)
		if !equalStringSet(summaryFailed, reportFailed) {
			c.violation("quality.attachment", subject, []string{node},
				"job quality summary failedChecks disagree with the quality report")
		}
	}
}

func rawQualityPresent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

func (c *checker) checkArtifacts() {
	// selected jobs with artifact manifests
	for _, j := range c.selectedJobList() {
		if c.checkDeadline() {
			break
		}
		am := c.artifacts[j.ID]
		if am == nil {
			if artifactDirExists(c.stateDir, j.ID) && !c.artifactExists[j.ID] {
				c.warning("artifact.orphan", "artifactManifest:"+j.ID, []string{"jobs/" + j.ID},
					"artifact directory has no artifact manifest")
			}
			continue
		}
		c.checkArtifactManifest(j, am)
	}
	// orphan artifact directories in full mode; selected jobs missing manifests in scoped modes handled above
	if c.mode == "full" {
		for _, dir := range c.artifactDirs {
			if _, selected := c.jobs[dir]; selected || c.allJobs[dir] != nil {
				continue
			}
			if c.jobPresent(dir) {
				continue
			}
			if c.artifactExists[dir] {
				c.warning("artifact.orphan", "artifactManifest:"+dir, []string{"artifacts/" + dir},
					"artifact manifest names a job that is not present")
			} else {
				c.warning("artifact.orphan", "artifactManifest:"+dir, []string{"artifacts/" + dir},
					"artifact directory has no matching job record or artifact manifest")
			}
		}
	}
}

func artifactDirExists(stateDir, jobID string) bool {
	info, err := os.Stat(filepath.Join(stateDir, "artifacts", jobID))
	return err == nil && info.IsDir()
}

func (c *checker) checkArtifactManifest(j *jobModel, am *artifactModel) {
	subject := "artifactManifest:" + j.ID
	node := "job:" + j.ID
	c.addNode(subject)
	c.addEdge(subject, "artifact_job", node)
	mf := am.Manifest
	if mf.JobID != j.ID {
		c.violation("artifact.manifest", subject, []string{am.Path},
			"artifact manifest jobId does not match its job directory")
		if mf.JobID != "" && !c.jobPresent(mf.JobID) {
			c.warning("artifact.orphan", subject, []string{"job:" + mf.JobID},
				"artifact manifest lists a job that is not present")
		}
	}
	if mf.OutputCommit != "" && j.OutputCommit != "" && mf.OutputCommit != j.OutputCommit {
		c.violation("artifact.manifest", subject, []string{node},
			"artifact manifest outputCommit does not match the job outputCommit")
	}
	for _, a := range mf.Artifacts {
		if !isStrictRelPath(a.Path) {
			c.violationDetail("artifact.manifest", subject, []string{am.Path},
				"artifact path is not a strict relative path", map[string]any{"path": a.Path})
		}
		if !isLowerHex(a.Digest, 64) {
			c.violationDetail("artifact.manifest", subject, []string{am.Path},
				"artifact digest is not a valid SHA-256 digest", map[string]any{"path": a.Path})
			continue
		}
		blobRel := "artifacts/" + j.ID + "/blobs/" + a.Digest[:2] + "/" + a.Digest
		blobNode := "artifactBlob:" + j.ID + "/" + a.Digest
		c.addEdge(subject, "artifact_blob", blobNode)
		info, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(blobRel)))
		if err != nil || info.IsDir() {
			c.violationDetail("artifact.manifest", subject, []string{blobNode},
				"artifact blob is missing from artifact storage", map[string]any{"path": a.Path})
			continue
		}
		c.addNode(blobNode)
		if info.Size() != a.Size {
			c.violationDetail("artifact.manifest", subject, []string{blobNode},
				"artifact blob size does not match the manifest size",
				map[string]any{"path": a.Path, "recordedSize": a.Size, "actualSize": info.Size()})
		}
		if c.verifyBlobs {
			if bad, ok := c.verifyArtifactBlob(blobRel, a.Digest); ok && bad {
				c.violationDetail("artifact.manifest", subject, []string{blobNode},
					"artifact blob content digest does not match the manifest digest", map[string]any{"path": a.Path})
			}
		}
	}
}

func (c *checker) verifyArtifactBlob(rel, digest string) (bad bool, checked bool) {
	key := "artifact:" + rel
	if c.blobHashChecked[key] {
		return c.blobHash[key] != "", true
	}
	if c.checkDeadline() {
		return false, false
	}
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
			break
		}
	}
	sum := hex.EncodeToString(h.Sum(nil))
	c.blobHashChecked[key] = true
	if sum != digest {
		c.blobHash[key] = "digest mismatch"
		return true, true
	}
	c.blobHash[key] = ""
	return false, true
}

func (c *checker) jobPresent(id string) bool {
	if id == "" || !validJobID(id) {
		return false
	}
	if c.jobs[id] != nil || c.allJobs[id] != nil || c.jobExists[id] {
		return true
	}
	if _, err := os.Stat(filepath.Join(c.stateDir, "jobs", id, "job.json")); err == nil {
		return true
	}
	return false
}
