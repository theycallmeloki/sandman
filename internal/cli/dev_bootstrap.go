package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/templates"
)

type devBootstrapMarker struct {
	SchemaVersion int                       `json:"schemaVersion"`
	Entries       []devBootstrapMarkerEntry `json:"entries"`
}

type devBootstrapMarkerEntry struct {
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Dir         string `json:"dir"`
	Commit      string `json:"commit"`
	FilesSHA256 string `json:"filesSha256"`
}

func devIsNotFound(err error) bool {
	var ce *client.Error
	return errors.As(err, &ce) && ce.Status == 404
}

func devReadSampleFiles(root, dir string) (map[string][]byte, error) {
	base := filepath.Join(root, filepath.FromSlash(dir))
	files := map[string][]byte{}
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
			return fmt.Errorf("sample file escapes directory: %s", p)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[rel] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func devFilesDigest(files map[string][]byte) string {
	names := make([]string, 0, len(files))
	for rel := range files {
		names = append(names, rel)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, rel := range names {
		fmt.Fprintf(h, "%s\x00%s\n", rel, templates.SHA256Hex(files[rel]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func devMarkerKey(repo, branch, dir string) string {
	return repo + "\x00" + branch + "\x00" + dir
}

func devLoadMarker(path string) (*devBootstrapMarker, map[string]devBootstrapMarkerEntry, error) {
	marker := &devBootstrapMarker{SchemaVersion: 1, Entries: []devBootstrapMarkerEntry{}}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return marker, map[string]devBootstrapMarkerEntry{}, nil
		}
		return nil, nil, err
	}
	if err := json.Unmarshal(b, marker); err != nil {
		return nil, nil, fmt.Errorf("parse bootstrap marker %s: %w", path, err)
	}
	if marker.SchemaVersion != 1 {
		return nil, nil, fmt.Errorf("unsupported bootstrap marker schemaVersion %d", marker.SchemaVersion)
	}
	byKey := map[string]devBootstrapMarkerEntry{}
	for _, e := range marker.Entries {
		byKey[devMarkerKey(e.Repo, e.Branch, e.Dir)] = e
	}
	return marker, byKey, nil
}

func devSaveMarker(pre *devPreflight, marker *devBootstrapMarker) error {
	entries := append([]devBootstrapMarkerEntry{}, marker.Entries...)
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		return a.Dir < b.Dir
	})
	marker.Entries = entries
	return devWriteJSONAtomic(pre.bootstrapPath, marker, 0o600)
}

// devBootstrap publishes the template sample files to their mapped
// repository branches without overwriting existing branch heads.
func devBootstrap(pre *devPreflight, c *client.Client) (DevBootstrapSummary, error) {
	summary := devEmptyBootstrap()
	if pre.manifest == nil || len(pre.manifest.SampleData) == 0 {
		return summary, nil
	}
	marker, byKey, err := devLoadMarker(pre.bootstrapPath)
	if err != nil {
		return summary, err
	}
	mappings := append([]templates.SampleData{}, pre.manifest.SampleData...)
	sort.Slice(mappings, func(i, j int) bool {
		a, b := mappings[i], mappings[j]
		if a.Repo != b.Repo {
			return a.Repo < b.Repo
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		return a.Dir < b.Dir
	})
	created := map[string]bool{}
	for _, sd := range mappings {
		files, err := devReadSampleFiles(pre.root, sd.Dir)
		if err != nil {
			return summary, fmt.Errorf("read sample data %s: %w", sd.Dir, err)
		}
		digest := devFilesDigest(files)
		key := devMarkerKey(sd.Repo, sd.Branch, sd.Dir)

		if _, err := c.InspectRepo(sd.Repo); err != nil {
			if !devIsNotFound(err) {
				return summary, fmt.Errorf("inspect repo %s: %w", sd.Repo, err)
			}
			if err := c.CreateRepo(sd.Repo); err != nil {
				return summary, fmt.Errorf("create bootstrap repo %s: %w", sd.Repo, err)
			}
			created[sd.Repo] = true
		}
		head, err := devBranchHead(c, sd.Repo, sd.Branch)
		if err != nil {
			return summary, err
		}
		if head != "" {
			reason := "branch already has commits"
			if recorded, ok := byKey[key]; ok && recorded.Commit == head {
				reason = "already bootstrapped"
			}
			summary.Skipped = append(summary.Skipped, DevBootstrapSkip{
				Repo: sd.Repo, Branch: sd.Branch, Dir: sd.Dir, Commit: head, Reason: reason,
			})
			continue
		}
		names := make([]string, 0, len(files))
		for rel := range files {
			names = append(names, rel)
		}
		sort.Strings(names)
		desc := fmt.Sprintf("bootstrap sample data (%s)", sd.Dir)
		cm, err := c.StartCommit(sd.Repo, sd.Branch, desc)
		if err != nil {
			return summary, fmt.Errorf("start bootstrap commit %s@%s: %w", sd.Repo, sd.Branch, err)
		}
		for _, rel := range names {
			if err := c.PutFile(cm.ID, rel, files[rel]); err != nil {
				return summary, fmt.Errorf("publish %s to %s@%s: %w", rel, sd.Repo, sd.Branch, err)
			}
		}
		fin, err := c.FinishCommit(cm.ID, desc, false)
		if err != nil {
			return summary, fmt.Errorf("finish bootstrap commit %s@%s: %w", sd.Repo, sd.Branch, err)
		}
		commitID := fin.ID
		if commitID == "" {
			commitID = cm.ID
		}
		entry := devBootstrapMarkerEntry{
			Repo: sd.Repo, Branch: sd.Branch, Dir: sd.Dir, Commit: commitID, FilesSHA256: digest,
		}
		if _, exists := byKey[key]; exists {
			for i := range marker.Entries {
				if devMarkerKey(marker.Entries[i].Repo, marker.Entries[i].Branch, marker.Entries[i].Dir) == key {
					marker.Entries[i] = entry
					break
				}
			}
		} else {
			marker.Entries = append(marker.Entries, entry)
		}
		byKey[key] = entry
		if err := devSaveMarker(pre, marker); err != nil {
			return summary, fmt.Errorf("write bootstrap marker: %w", err)
		}
		summary.Published = append(summary.Published, DevBootstrapEntry{
			Repo: sd.Repo, Branch: sd.Branch, Dir: sd.Dir, Commit: commitID, FilesSHA256: digest,
		})
	}
	summary.CreatedRepos = make([]string, 0, len(created))
	for name := range created {
		summary.CreatedRepos = append(summary.CreatedRepos, name)
	}
	sort.Strings(summary.CreatedRepos)
	return summary, nil
}

func devBranchHead(c *client.Client, repo, branch string) (string, error) {
	br, err := c.InspectBranch(repo, branch)
	if err != nil {
		if devIsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("inspect branch %s@%s: %w", repo, branch, err)
	}
	return br.Head, nil
}

type devPipelineRef struct {
	name  string
	input string
}

type devInputRef struct {
	repo    string
	branch  string
	glob    string
	complex bool
}

func devPrimaryInputHead(pre *devPreflight, c *client.Client) (string, bool, error) {
	var pl *devPipelineRef
	for i := range pre.project.Pipelines {
		if pre.project.Pipelines[i].Name == pre.primaryPipeline {
			pl = &devPipelineRef{name: pre.project.Pipelines[i].Name, input: pre.project.Pipelines[i].Input}
			break
		}
	}
	if pl == nil || pl.input == "" {
		return "", false, nil
	}
	var input *devInputRef
	for i := range pre.project.Inputs {
		in := pre.project.Inputs[i]
		if in.Name == pl.input {
			input = &devInputRef{
				repo:   in.Repo,
				branch: in.Branch,
				glob:   in.Glob,
				complex: len(in.Cross) > 0 || len(in.Join) > 0 || len(in.Group) > 0 ||
					len(in.Union) > 0 || in.Git != nil || in.Cron != "" || in.Trigger != nil,
			}
			break
		}
	}
	if input == nil || input.repo == "" || input.complex {
		return "", false, nil
	}
	branch := input.branch
	if branch == "" {
		branch = "master"
	}
	head, err := devBranchHead(c, input.repo, branch)
	if err != nil {
		return "", false, err
	}
	if head == "" {
		return "", false, nil
	}
	return head, true, nil
}

func devListPrimaryJobs(c *client.Client, pipeline string) ([]client.Job, error) {
	return c.ListJobsFiltered(client.JobFilter{Pipeline: pipeline, Full: true})
}

func devFindMatchingJob(jobs []client.Job, pipeline string, version int, head string, hasHead bool) *client.Job {
	var match *client.Job
	for i := range jobs {
		j := jobs[i]
		if j.Pipeline != pipeline {
			continue
		}
		if version > 0 && j.Version > 0 && j.Version != version {
			continue
		}
		if hasHead {
			found := false
			for _, ic := range j.InputCommits {
				if ic == head {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if match == nil || j.Started >= match.Started {
			copied := j
			match = &copied
		}
	}
	return match
}

// devEnsurePrimaryJob returns an existing job for the current primary
// pipeline version/input head, or starts one when absent.
func devEnsurePrimaryJob(pre *devPreflight, c *client.Client) (*client.Job, error) {
	name := pre.primaryPipeline
	info, err := c.InspectPipeline(name)
	if err != nil {
		return nil, fmt.Errorf("inspect pipeline %s: %w", name, err)
	}
	head, hasHead, err := devPrimaryInputHead(pre, c)
	if err != nil {
		return nil, err
	}
	find := func() (*client.Job, error) {
		jobs, err := devListPrimaryJobs(c, name)
		if err != nil {
			return nil, err
		}
		return devFindMatchingJob(jobs, name, info.Version, head, hasHead), nil
	}
	if match, err := find(); err != nil || match != nil {
		return match, err
	}
	// A finished sample commit trigger may create the job asynchronously.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		match, err := find()
		if err != nil {
			return nil, err
		}
		if match != nil {
			return match, nil
		}
	}
	job, err := c.RunPipeline(name, nil, "")
	if err != nil {
		return nil, fmt.Errorf("start pipeline %s: %w", name, err)
	}
	return &job, nil
}
