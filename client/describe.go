package client

import "fmt"

func (c *Client) DescribeRepo(name string) (string, error) {
	r, err := c.InspectRepo(name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Repository: %s\nSizeBytes: %d\nBranches: %v\n", r.Name, r.SizeBytes, r.Branches), nil
}

func (c *Client) DescribeCommit(id string) (string, error) {
	cm, err := c.InspectCommit(id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Commit: %s\nRepo: %s\nBranch: %s\nDescription: %s\nStarted: %v Finished: %v Empty: %v Parent: %s\n",
		cm.ID, cm.Repo, cm.Branch, cm.Description, cm.Started, cm.Finished, cm.Empty, cm.ParentID), nil
}

func (c *Client) DescribeFile(commitID, p string) (string, error) {
	data, err := c.GetFile(commitID, p)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("File: %s\nSizeBytes: %d\n", p, len(data)), nil
}

func (c *Client) DescribePipeline(name string) (string, error) {
	p, err := c.InspectPipeline(name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Pipeline: %s\nState: %s\nStopped: %v\nDescription: %s\nVersion: %d\n",
		p.Name, p.State, p.Stopped, p.Description, p.Version), nil
}

// DescribeJob renders a job's metadata in detailed human-readable form.
// The client renders every metadata object — repositories, output
// commits, files, pipelines, and jobs — through the Describe* helpers
// (DescribeRepo/DescribeCommit/DescribeFile/DescribePipeline/
// DescribeJob); each render completes without error over metadata
// produced by a real end-to-end run (a finished commit and a completed
// job) and returns a non-empty string. The contract is error-free
// rendering, not any particular rendered content.
func (c *Client) DescribeJob(id string) (string, error) {
	j, err := c.InspectJob(id)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Job: %s\nPipeline: %s\nState: %s\nOutputCommit: %s\nInputCommits: %v\n",
		j.ID, j.Pipeline, j.State, j.OutputCommit, j.InputCommits), nil
}
