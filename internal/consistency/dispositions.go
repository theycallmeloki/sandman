package consistency

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/internal/disposition"
)

// dispositionFile is one discoverable entry under the dispositions root.
type dispositionFile struct {
	commitDir string
	fileName  string
	rel       string
}

func (c *checker) discoverDispositionFiles() []dispositionFile {
	root := filepath.Join(c.stateDir, "dispositions")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := make([]dispositionFile, 0)
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !e.IsDir() {
			// A stray regular file at the root of the dispositions root is
			// placed under an empty commit segment so the checker reports it
			// as an orphan/mismatched record rather than ignoring it.
			if strings.HasSuffix(name, ".tmp") {
				continue
			}
			out = append(out, dispositionFile{fileName: name, rel: "dispositions/" + name})
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, name))
		if err != nil {
			out = append(out, dispositionFile{commitDir: name, rel: "dispositions/" + name})
			continue
		}
		for _, fe := range files {
			fname := fe.Name()
			if fe.IsDir() || strings.HasPrefix(fname, ".") || strings.HasSuffix(fname, ".tmp") {
				continue
			}
			out = append(out, dispositionFile{
				commitDir: name,
				fileName:  fname,
				rel:       "dispositions/" + name + "/" + fname,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
	return out
}

func dispositionPathMismatch(commitDir, fileName string, rec *disposition.Record) string {
	if commitDir == "" {
		return "disposition record is not inside an output-commit directory"
	}
	if !validJobID(commitDir) {
		return "disposition commit directory is not a safe output-commit segment"
	}
	if fileName == "" {
		return "disposition record filename is missing"
	}
	if rec.OutputCommit != commitDir {
		return "disposition outputCommit does not match its directory"
	}
	if rec.FileName() != fileName {
		return "disposition producer filename does not match the record identity"
	}
	return ""
}

func (c *checker) loadDispositionEntry(entry dispositionFile, selected bool) *dispositionModel {
	if c.dispositionLoaded[entry.rel] {
		m := c.dispositions[entry.rel]
		if m != nil && selected && !m.Selected {
			m.Selected = true
			c.selectedPaths[entry.rel] = true
			c.addNode("disposition:" + entry.commitDir + "/" + entry.fileName)
			if entry.commitDir != "" {
				c.dispositionCommitIDs[entry.commitDir] = true
			}
		}
		return m
	}
	c.dispositionLoaded[entry.rel] = true
	m := &dispositionModel{
		Rel:      entry.rel,
		CommitID: entry.commitDir,
		FileName: entry.fileName,
		Selected: selected,
	}
	c.dispositions[entry.rel] = m
	if selected {
		c.selectedPaths[entry.rel] = true
		c.addNode("disposition:" + entry.commitDir + "/" + entry.fileName)
		if entry.commitDir != "" {
			c.dispositionCommitIDs[entry.commitDir] = true
		}
	}
	info, err := os.Stat(filepath.Join(c.stateDir, filepath.FromSlash(entry.rel)))
	if err == nil && info.IsDir() {
		m.ParseCode = "producer_disposition_unreadable"
		m.ParseMessage = "disposition path is a directory"
		return m
	}
	if err == nil {
		m.Present = true
	}
	b, rerr := c.readRel(entry.rel)
	if rerr != nil {
		if os.IsNotExist(rerr) {
			m.Present = false
			return m
		}
		m.ParseCode = "producer_disposition_unreadable"
		m.ParseMessage = "disposition record is unreadable"
		return m
	}
	m.Present = true
	if !strings.HasSuffix(entry.fileName, ".json") {
		m.ParseCode = "producer_disposition_mismatch"
		m.ParseMessage = "disposition record filename does not have a .json suffix"
		return m
	}
	if entry.commitDir == "" || !validJobID(entry.commitDir) {
		m.ParseCode = "producer_disposition_mismatch"
		m.ParseMessage = "disposition record is not inside a safe output-commit directory"
		return m
	}
	rec, derr := disposition.Decode(b)
	if derr != nil {
		m.ParseCode = "producer_disposition_unreadable"
		if strings.Contains(derr.Error(), "unsupported schemaVersion") || strings.Contains(derr.Error(), "unsupported format") {
			m.ParseCode = "producer_disposition_schema_unsupported"
		}
		m.ParseMessage = assessmentBoundedCheck(derr.Error(), 256)
		return m
	}
	m.Rec = rec
	m.PathMismatch = dispositionPathMismatch(entry.commitDir, entry.fileName, rec)
	return m
}

func assessmentBoundedCheck(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (c *checker) loadAllDispositions() {
	for _, entry := range c.discoverDispositionFiles() {
		if c.checkDeadline() {
			return
		}
		c.loadDispositionEntry(entry, true)
	}
}

func (c *checker) selectDispositionsForRepo(repo string) {
	commitIDs := map[string]bool{}
	for id := range c.commits[repo] {
		commitIDs[id] = true
	}
	for _, entry := range c.discoverDispositionFiles() {
		if c.checkDeadline() {
			return
		}
		if entry.commitDir != "" && commitIDs[entry.commitDir] {
			c.loadDispositionEntry(entry, true)
			continue
		}
		m := c.loadDispositionEntry(entry, false)
		if m != nil && m.Rec != nil && m.Rec.Repo == repo {
			c.selectDispositionModel(m)
		}
	}
}

func (c *checker) selectDispositionsForJobs(jobIDs, outputCommits map[string]bool) {
	for _, entry := range c.discoverDispositionFiles() {
		if c.checkDeadline() {
			return
		}
		m := c.loadDispositionEntry(entry, false)
		if m == nil {
			continue
		}
		match := entry.commitDir != "" && outputCommits[entry.commitDir]
		if !match && m.Rec != nil {
			if outputCommits[m.Rec.OutputCommit] {
				match = true
			}
			if !match && (m.Rec.Producer.Kind == disposition.ProducerJob || m.Rec.Producer.Kind == disposition.ProducerManualRun) &&
				jobIDs[m.Rec.Producer.JobID] {
				match = true
			}
		}
		if match {
			c.selectDispositionModel(m)
		}
	}
}

func (c *checker) selectDispositionModel(m *dispositionModel) {
	if m == nil || m.Selected {
		return
	}
	m.Selected = true
	c.selectedPaths[m.Rel] = true
	c.addNode("disposition:" + m.CommitID + "/" + m.FileName)
	if m.CommitID != "" {
		c.dispositionCommitIDs[m.CommitID] = true
	}
}

func dispositionCommitManaged(cm *commitRec) bool {
	if cm == nil {
		return false
	}
	return cm.ManagedJobID != "" || cm.ManagedPipeline != "" || cm.Lifecycle != ""
}

func effectiveCommitLifecycle(cm *commitRec) string {
	if cm == nil {
		return disposition.LifecycleUnknown
	}
	if cm.Lifecycle != "" {
		return cm.Lifecycle
	}
	if cm.Finished {
		return disposition.LifecycleFinished
	}
	return disposition.LifecycleOpen
}

func dispositionLifecycleMismatch(rec *disposition.Record, cm *commitRec) string {
	if rec == nil || cm == nil {
		return ""
	}
	effective := effectiveCommitLifecycle(cm)
	lifecycle := rec.Publication.OutputCommitLifecycle
	if lifecycle != "" && lifecycle != disposition.LifecycleUnknown && lifecycle != effective {
		return "disposition outputCommitLifecycle does not match the commit record lifecycle"
	}
	switch rec.Publication.Outcome {
	case disposition.PubPublished:
		if effective != disposition.LifecycleFinished {
			return "published disposition disagrees with the output commit lifecycle"
		}
	case disposition.PubRetained, disposition.PubQuarantined, disposition.PubSuppressed:
		if effective == disposition.LifecycleFinished {
			return "non-published disposition disagrees with a finished output commit"
		}
	}
	if rec.Completeness == disposition.CompletenessComplete && effective != disposition.LifecycleFinished {
		return "complete disposition disagrees with the output commit lifecycle"
	}
	return ""
}

func (c *checker) checkDispositions() {
	if c.checkDeadline() {
		return
	}
	rels := make([]string, 0, len(c.dispositions))
	for rel := range c.dispositions {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	fileSeen := map[string]bool{}
	seenProducer := map[string]string{}
	for _, rel := range rels {
		m := c.dispositions[rel]
		if m == nil || !m.Selected {
			continue
		}
		node := "disposition:" + m.CommitID + "/" + m.FileName
		c.addNode(node)
		if m.Present && m.CommitID != "" {
			fileSeen[m.CommitID] = true
		}
		if m.ParseCode != "" {
			msg := m.ParseMessage
			if msg == "" {
				msg = "disposition record is invalid"
			}
			c.violation(m.ParseCode, node, []string{rel}, msg)
			continue
		}
		rec := m.Rec
		if rec == nil {
			continue
		}
		commitNode := "commit:" + rec.Repo + "/" + rec.OutputCommit
		c.addEdge(node, "disposition_output_commit", commitNode)
		if m.PathMismatch != "" {
			c.violation("producer_disposition_mismatch", node, []string{rel}, m.PathMismatch)
		}
		cm := c.getCommit(rec.Repo, rec.OutputCommit)
		if cm == nil {
			c.violation("producer_disposition_mismatch", node, []string{commitNode},
				"disposition output commit does not resolve to a durable commit record")
		} else {
			if cm.Repo != "" && cm.Repo != rec.Repo {
				c.violation("producer_disposition_conflict", node, []string{commitNode},
					"disposition repository does not match its output commit record")
			}
			if msg := dispositionLifecycleMismatch(rec, cm); msg != "" {
				c.violation("producer_disposition_mismatch", node, []string{commitNode}, msg)
			}
		}
		if rec.Completeness == disposition.CompletenessUnknown {
			c.warning("producer_disposition_unknown", node, []string{commitNode},
				"producer disposition is an explicit fail-closed unknown requiring review or backfill")
		}
		if (rec.Producer.Kind == disposition.ProducerJob || rec.Producer.Kind == disposition.ProducerManualRun) &&
			rec.Producer.JobID != "" {
			if j := c.jobs[rec.Producer.JobID]; j != nil {
				if j.OutputCommit != "" && j.OutputCommit != rec.OutputCommit {
					c.violation("producer_disposition_conflict", node, []string{"job:" + j.ID},
						"disposition output commit does not match the producing job record")
				}
				if (j.DispositionID != "" && j.DispositionID != rec.ID) ||
					(j.DispositionHash != "" && j.DispositionHash != rec.RecordHash) {
					c.violation("producer_disposition_conflict", node, []string{"job:" + j.ID},
						"job disposition anchors do not match the sealed disposition record")
				}
			}
		}
		pid := disposition.ProducerID(rec.Producer.Kind, rec.Producer.JobID, rec.OutputCommit)
		key := m.CommitID + "\x00" + pid
		if prev, ok := seenProducer[key]; ok && prev != rec.RecordHash {
			c.violation("producer_disposition_conflict", node, []string{rel},
				"conflicting duplicate producer disposition records exist for the same output revision and producer")
		} else {
			seenProducer[key] = rec.RecordHash
		}
	}
	for _, cm := range c.selectedCommitList() {
		if c.checkDeadline() {
			break
		}
		if !dispositionCommitManaged(cm) {
			continue
		}
		// An in-flight open managed commit legitimately has no disposition
		// until settlement writes it before the revision becomes visible.
		if !cm.Finished && (cm.Lifecycle == "" || cm.Lifecycle == disposition.LifecycleOpen) {
			continue
		}
		if fileSeen[cm.ID] {
			continue
		}
		repo := owningRepo(cm)
		node := "commit:" + repo + "/" + cm.ID
		c.violation("missing_producer_disposition", node, []string{"disposition:" + cm.ID},
			"managed output commit has no durable producer disposition; promotion stays fail-closed until backfill or restore")
	}
}
