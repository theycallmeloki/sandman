package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
)

// storageScratchDirs are the disposable per-job scratch subtrees. Everything
// else under jobs/ (job.json, manifest data, etc.) is metadata.
var storageScratchDirs = map[string]bool{
	"in": true, "out": true, "view": true, "datum": true, "tmp": true,
}

type storageCommitSize struct {
	Ops []struct {
		Size uint64 `json:"size"`
	} `json:"ops"`
	Files []struct {
		Size uint64 `json:"size"`
	} `json:"files"`
}

// storageReport accounts for state bytes without scanning job history: job
// metadata is the durable index/control-plane files, while scratch is counted
// by walking the state tree once. Repository logical bytes come from commit
// records; unique blob bytes come from the content-addressed object tree.
func (d *daemon) storageReport(now time.Time) (client.StorageReport, error) {
	out := client.StorageReport{
		GeneratedAt: now.UTC().Format(time.RFC3339Nano),
	}

	// Logical repository data from commit ops (fallback to legacy files).
	reposDir := filepath.Join(d.state, "repos")
	if entries, err := os.ReadDir(reposDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			out.Repositories.Repos++
			commitsDir := filepath.Join(reposDir, e.Name(), "commits")
			commits, err := os.ReadDir(commitsDir)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return out, fmt.Errorf("storage: repo %s: %w", e.Name(), err)
			}
			for _, ce := range commits {
				if ce.IsDir() || !strings.HasSuffix(ce.Name(), ".json") {
					continue
				}
				b, err := os.ReadFile(filepath.Join(commitsDir, ce.Name()))
				if err != nil {
					return out, fmt.Errorf("storage: commit %s/%s: %w", e.Name(), ce.Name(), err)
				}
				var cs storageCommitSize
				if err := json.Unmarshal(b, &cs); err != nil {
					return out, fmt.Errorf("storage: commit %s/%s: %w", e.Name(), ce.Name(), err)
				}
				if len(cs.Ops) > 0 {
					for _, op := range cs.Ops {
						out.Repositories.LogicalBytes += int64(op.Size)
					}
				} else {
					for _, f := range cs.Files {
						out.Repositories.LogicalBytes += int64(f.Size)
					}
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return out, fmt.Errorf("storage: repos: %w", err)
	}

	pendingPaths := map[string]bool{}
	pendingCount := 0
	for _, rec := range d.unresolvedCommitDeliveries() {
		pendingCount++
		pendingPaths[filepath.Clean(d.runtime().deliveryStore.Path(rec.Key))] = true
	}
	if triggerRecs, err := d.allTriggerDeliveriesChecked(); err == nil {
		for _, rec := range triggerRecs {
			pendingCount++
			pendingPaths[filepath.Clean(d.triggerPendingPath(rec.Pipeline, rec.Position, rec.ID))] = true
		}
	}
	out.PendingDeliveries.Count = pendingCount

	// Single walk over the state tree: classify regular files into storage
	// categories. Paths are never returned; only totals leave this function.
	err := filepath.WalkDir(d.state, func(path string, de os.DirEntry, err error) error {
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
		switch {
		case strings.HasPrefix(rel, "repos/.objects/"):
			out.Repositories.UniqueBlobBytes += size
			if !strings.HasPrefix(de.Name(), ".") && !strings.HasSuffix(de.Name(), ".tmp") {
				out.Repositories.Blobs++
			}
		case strings.HasPrefix(rel, "logs/"):
			out.LogsBytes += size
		case strings.HasPrefix(rel, "jobs/"):
			parts := strings.Split(rel, "/")
			if len(parts) >= 3 && storageScratchDirs[parts[2]] {
				out.JobScratchBytes += size
			} else {
				out.MetadataBytes += size
			}
		case pendingPaths[filepath.Clean(path)]:
			out.PendingDeliveries.Bytes += size
		default:
			out.MetadataBytes += size
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return out, fmt.Errorf("storage: walk state: %w", err)
	}
	if out.Repositories.LogicalBytes > out.Repositories.UniqueBlobBytes {
		out.Repositories.DedupSavingsBytes = out.Repositories.LogicalBytes - out.Repositories.UniqueBlobBytes
	}

	var healthRep client.HealthReport
	ref, err := d.collectOpenCommitHealth(now, &healthRep)
	if err != nil {
		return out, err
	}
	reclaim := d.reclaimableStorage(ref)
	out.ReclaimableKnown = reclaim.Known
	out.ReclaimableBytes = reclaim.Bytes
	out.ReclaimableObjects = reclaim.Objects
	out.Capacity = client.StorageCapacity(d.storageHealth())
	return out, nil
}
