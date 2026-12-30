package evidence

import (
	"testing"

	"sandman/client"
)

func TestDiffOrderingAndTotals(t *testing.T) {
	// Diff: sorted paths, exact byte totals, counts, and truncation.
	base := map[string]file{
		"keep.txt": {hash: "h-keep", size: 4},
		"mod.txt":  {hash: "h-old", size: 3},
		"del.txt":  {hash: "h-del", size: 5},
	}
	head := map[string]file{
		"keep.txt":   {hash: "h-keep", size: 4},
		"mod.txt":    {hash: "h-new", size: 7},
		"add.txt":    {hash: "h-add", size: 6},
		"append.txt": {hash: "h-app", size: 2},
	}
	diff := buildDiff(base, head, "base-rev", "head-rev", 3)
	if diff.BaseRevision != "base-rev" || diff.HeadRevision != "head-rev" ||
		diff.BaseBytes != 12 || diff.HeadBytes != 19 || diff.DeltaBytes != 7 ||
		diff.Counts != (client.PromotionDiffCounts{Added: 2, Modified: 1, Deleted: 1}) ||
		diff.TotalChanges != 4 || !diff.Truncated || len(diff.Files) != 3 {
		t.Fatalf("diff = %+v", diff)
	}
	if diff.Files[0].Path != "add.txt" || diff.Files[1].Path != "append.txt" || diff.Files[2].Path != "del.txt" {
		t.Fatalf("diff file order = %+v", diff.Files)
	}
}
