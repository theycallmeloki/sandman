package datum

import (
	"slices"
	"testing"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/store"
)

func TestStableComposition(t *testing.T) {
	// Preserve declaration order even when names sort in the opposite order.
	members := []client.Input{{Name: "z", Glob: "/(*)-?", JoinOn: "$1", GroupBy: "$1", Outer: true}, {Name: "a", Glob: "/(*)-?", JoinOn: "$1", GroupBy: "$1"}}
	mat := &execution.Materialized{Sides: members, Views: map[string]map[string]store.ViewEntry{
		"z": {"x-2": {}, "x-1": {}, "b-1": {}, "c-1": {}},
		"a": {"x-3": {}},
	}}
	check := func(shape client.Input, want ...string) {
		t.Helper()
		for range 32 {
			got := Prepare(nil, &shape, mat, nil)
			var ids []string
			for _, dt := range got.Datums {
				ids = append(ids, dt.ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("got %v, want %v", ids, want)
			}
		}
	}
	check(client.Input{Join: members}, "z=x-1+a=x-3", "z=x-2+a=x-3", "z=b-1", "z=c-1")
	check(client.Input{Group: members}, "z=x-1+a=x-3+z=x-2+a=x-3")
	for i := range members {
		members[i].JoinOn = ""
	}
	check(client.Input{Group: members}, "z=b-1", "z=c-1", "z=x-1+z=x-2+a=x-3")
}

func TestUnionPreservesBranchOrder(t *testing.T) {
	shape := client.Input{Name: "merged", Union: []client.Input{{Name: "z", Glob: "/*"}, {Name: "a", Glob: "/*"}}}
	entry := func(hash string) store.ViewEntry { return store.NewViewEntry([]store.ViewPart{{SHA: hash}}) }
	mat := &execution.Materialized{Views: map[string]map[string]store.ViewEntry{
		"z": {"b": entry("first"), "a": entry("alone")}, "a": {"b": entry("second")},
	}}
	got := Prepare(nil, &shape, mat, nil).Datums
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("union order %v", got)
	}
	refs := got[1].Sides[0].Merge["b"]
	if len(refs) != 2 || refs[0].Parts[0].SHA != "first" || refs[1].Parts[0].SHA != "second" {
		t.Fatalf("branch order %v", refs)
	}
	slices.Reverse(shape.Union)
	reversed := Prepare(nil, &shape, mat, nil).Datums
	if got[1].Hash == reversed[1].Hash {
		t.Fatal("merge order missing from content hash")
	}
}

func TestChunkBeforeCross(t *testing.T) {
	members := []client.Input{{Name: "one", Glob: "/*"}, {Name: "two", Glob: "/*"}}
	shape := client.Input{Cross: members}
	mat := &execution.Materialized{Sides: members, TopHeads: []client.Commit{{ID: "1"}, {ID: "2"}}, Views: map[string]map[string]store.ViewEntry{
		"one": {"a": {}, "b": {}, "c": {}}, "two": {"d": {}, "e": {}},
	}}
	got := Prepare(nil, &shape, mat, &client.ChunkSpec{Number: 2}).Datums
	if len(got) != 4 || got[0].ID != "one=a,b+two=d" || got[3].ID != "one=c+two=e" {
		t.Fatalf("chunk product %v", got)
	}
	mat.TopHeads[1].ID = ""
	if got := Prepare(nil, &shape, mat, nil).Datums; len(got) != 0 {
		t.Fatalf("missing side produced %v", got)
	}
}
