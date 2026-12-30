package evidence

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/store"
)

type file struct {
	hash string
	size uint64
}

func (d Reader) ancestryGaps(rec *store.CommitRec) []client.PromotionGap {
	gaps := []client.PromotionGap{}
	seen := map[string]bool{rec.ID: true}
	for cur := rec; cur != nil; {
		if cur.Empty {
			break
		}
		parentID := cur.ParentID
		if parentID == "" {
			break
		}
		if seen[parentID] {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "commit ancestry contains a cycle"})
			break
		}
		parent, err := d.Store.LoadCommit(cur.Repo, parentID)
		if err != nil {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not readable"})
			break
		}
		if parent.Repo != "" && cur.Repo != "" && parent.Repo != cur.Repo {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit belongs to another repository"})
			break
		}
		if !parent.Finished {
			gaps = append(gaps, client.PromotionGap{Item: "ancestor_commit", ID: parentID, Reason: "view ancestor commit is not finished"})
		}
		seen[parentID] = true
		cur = parent
	}
	return gaps
}

// viewFiles resolves rec's view and verifies every referenced blob
// (readable, size-matching, content-addressed) while computing cached
// content hashes used by the diff. role prefixes gap items ("source_blob"
// or "base_blob").
func (d Reader) viewFiles(rec *store.CommitRec, role string) (map[string]file, []client.PromotionGap) {
	out := map[string]file{}
	view, err := d.Store.ResolveViewByID(rec.ID)
	if err != nil {
		return out, []client.PromotionGap{{
			Item:   role + "_view",
			ID:     rec.ID,
			Reason: "resolved view is unavailable",
		}}
	}
	gaps := []client.PromotionGap{}
	for path, entry := range view {
		h := sha256.New()
		var total uint64
		broken := false
		for _, part := range entry.Parts() {
			if part.Overwrite {
				h = sha256.New()
				total = 0
			}
			b, err := d.Store.ReadBlob(part.SHA)
			if err != nil {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob is not readable",
				})
				broken = true
				continue
			}
			if uint64(len(b)) != part.Size {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob size does not match the content-addressed record",
				})
				broken = true
				continue
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != part.SHA {
				gaps = append(gaps, client.PromotionGap{
					Item:   role + "_blob",
					ID:     part.SHA,
					Reason: "blob content does not match its content address",
				})
				broken = true
				continue
			}
			_, _ = h.Write(b)
			total += part.Size
		}
		if broken {
			continue
		}
		out[path] = file{hash: hex.EncodeToString(h.Sum(nil)), size: total}
	}
	return out, promotion.NormalizeGaps(gaps)
}

func buildDiff(base, head map[string]file, baseRevision, headRevision string, maxFiles int) client.PromotionDiff {
	diff := client.PromotionDiff{
		BaseRevision: baseRevision,
		HeadRevision: headRevision,
		Files:        []client.PromotionDiffFile{},
	}
	for _, f := range base {
		diff.BaseBytes += f.size
	}
	for _, f := range head {
		diff.HeadBytes += f.size
	}
	diff.DeltaBytes = int64(diff.HeadBytes) - int64(diff.BaseBytes)

	pathSet := make(map[string]struct{}, len(base)+len(head))
	for p := range base {
		pathSet[p] = struct{}{}
	}
	for p := range head {
		pathSet[p] = struct{}{}
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		b, bok := base[p]
		h, hok := head[p]
		var entry client.PromotionDiffFile
		switch {
		case bok && hok:
			if b.hash == h.hash && b.size == h.size {
				continue
			}
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "modified",
				BaseHash:   b.hash,
				NewHash:    h.hash,
				BaseSize:   b.size,
				NewSize:    h.size,
				DeltaBytes: int64(h.size) - int64(b.size),
			}
			diff.Counts.Modified++
		case hok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "added",
				NewHash:    h.hash,
				BaseSize:   0,
				NewSize:    h.size,
				DeltaBytes: int64(h.size),
			}
			diff.Counts.Added++
		case bok:
			entry = client.PromotionDiffFile{
				Path:       p,
				Change:     "deleted",
				BaseHash:   b.hash,
				BaseSize:   b.size,
				NewSize:    0,
				DeltaBytes: -int64(b.size),
			}
			diff.Counts.Deleted++
		}
		diff.TotalChanges++
		if len(diff.Files) < maxFiles {
			diff.Files = append(diff.Files, entry)
		}
	}
	diff.Truncated = diff.TotalChanges > len(diff.Files)
	return diff
}

func (d Reader) openCommits(repo, branch string) ([]string, *Error) {
	out := []string{}
	dir := filepath.Join(d.Store.RepoDir(repo), "commits")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, failure(500, "internal_error", "list destination commits: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.Store.LoadCommit(repo, id)
		if err != nil {
			continue
		}
		if rec.Branch == branch && rec.Started && !rec.Finished {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, nil
}

// managedCommits is the read-only destination-repository
// scoped lifecycle count adapter for managed output commits.
func (d Reader) managedCommits(repo string) *client.PromotionManagedCommitDiagnostics {
	if d.Store == nil {
		return nil
	}
	sum := d.Store.ManagedCommitSummaryForRepo(repo)
	if sum.Total == 0 {
		return nil
	}
	return &client.PromotionManagedCommitDiagnostics{
		Total:     sum.Total,
		Open:      sum.Open,
		Abandoned: sum.Abandoned,
		Retained:  sum.Retained,
		Discarded: sum.Discarded,
	}
}

// Plan includes the verified content diff and destination lifecycle diagnostics.
type Plan struct {
	Diff           client.PromotionDiff
	OpenCommits    []string
	ManagedCommits *client.PromotionManagedCommitDiagnostics
}

// Inspect verifies the proposed revision before reading the destination.
// A no-op reuses the verified source view and still checks its ancestry.
func (d Reader) Inspect(source *store.CommitRec, dest Destination, action string, maxFiles int) (Plan, *Error) {
	head, gaps := d.verifiedView(source, "source")
	if len(gaps) > 0 {
		label := "source"
		if action == promotion.ActionRollback {
			label = "rollback"
		}
		return Plan{}, unavailable(label, gaps)
	}
	base := head
	if source.ID != dest.Head.ID {
		base, gaps = d.viewFiles(dest.Head, "base")
		if len(gaps) > 0 {
			return Plan{}, unavailable("destination base", gaps)
		}
	}
	open, err := d.openCommits(dest.Repo, dest.Branch)
	if err != nil {
		return Plan{}, err
	}
	return Plan{Diff: buildDiff(base, head, dest.Head.ID, source.ID, maxFiles), OpenCommits: open, ManagedCommits: d.managedCommits(dest.Repo)}, nil
}

func unavailable(label string, gaps []client.PromotionGap) *Error {
	return &Error{Status: 409, Code: "source_evidence_unavailable", Message: label + " revision evidence is unavailable: " + gaps[0].Item + " " + gaps[0].ID, Details: gaps}
}

func (d Reader) verifiedView(rec *store.CommitRec, role string) (map[string]file, []client.PromotionGap) {
	files, gaps := d.viewFiles(rec, role)
	return files, promotion.NormalizeGaps(append(d.ancestryGaps(rec), gaps...))
}

// RestoreGaps checks both historical and recorded rollback targets.
func (d Reader) RestoreGaps(rec *store.CommitRec) []client.PromotionGap {
	_, gaps := d.verifiedView(rec, "restore")
	return gaps
}
