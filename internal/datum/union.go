package datum

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"sort"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs/record"
	"sandman/internal/store"
)

// unionDatums builds a union input's datum set: each branch contributes
// its files at their namespaced paths (a plain repo at its file paths, a
// cross at memberName/file, a nested union under its name), and files at
// the same path merge by concatenation in branch order — one datum per
// distinct path. The merged content hash is computed from the copies, so
// dedup tracks the union's merged state. Because each occurrence of a
// file is tracked individually and merged (present or missing per branch),
// a file removed from every branch is detected as a removal in the next
// job rather than hidden by identical content hashes, so the job
// re-processes and reflects the removal instead of reproducing the
// parent's output tree.
func unionDatums(views map[string]map[string]store.ViewEntry, union *client.Input) []Datum {
	merged := map[string][]record.FileRef{}
	for _, branch := range union.Union {
		for path, refs := range unionBranchPaths(views, branch) {
			merged[path] = append(merged[path], refs...)
		}
	}
	var out []Datum
	for _, path := range slices.Sorted(maps.Keys(merged)) {
		refs := merged[path]
		sum := sha256.New()
		for _, r := range refs {
			// the ref's content identity: its ordered parts (view-derived
			// refs) or its stored blob hash — stable across jobs
			if len(r.Parts) > 0 {
				for _, part := range r.Parts {
					sum.Write([]byte(part.SHA))
					sum.Write([]byte{0})
				}
			} else {
				sum.Write([]byte(r.Hash))
				sum.Write([]byte{0})
			}
		}
		out = append(out, Datum{
			ID: path,
			Sides: []Side{{
				Name:  union.Name,
				ID:    path,
				Files: []string{path},
				Merge: map[string][]record.FileRef{path: refs},
			}},
			Hash: hex.EncodeToString(sum.Sum(nil)),
		})
	}
	return out
}

// unionBranchPaths exposes one union branch's files at their namespaced
// paths, one copy per contributing datum combination.
func unionBranchPaths(views map[string]map[string]store.ViewEntry, branch client.Input) map[string][]record.FileRef {
	out := map[string][]record.FileRef{}
	switch {
	case len(branch.Cross) > 0:
		// the cross's combinations: each combination contributes every
		// member's file at memberName/file, once per combination
		var memberFiles [][]string
		for _, m := range branch.Cross {
			var fs []string
			for p := range views[m.Name] {
				if globMatches(m.Glob, p) {
					fs = append(fs, p)
				}
			}
			sort.Strings(fs)
			memberFiles = append(memberFiles, fs)
		}
		// cartesian product of the members' file lists
		var combos [][]string
		combos = [][]string{{}}
		for _, fs := range memberFiles {
			var next [][]string
			for _, combo := range combos {
				for _, f := range fs {
					next = append(next, append(append([]string{}, combo...), f))
				}
			}
			combos = next
		}
		for _, combo := range combos {
			for j, f := range combo {
				m := branch.Cross[j]
				path := m.Name + "/" + f
				e := views[m.Name][f]
				out[path] = append(out[path], record.FileRef{Path: path, Size: e.Size(), Parts: e.Parts()})
			}
		}
	case len(branch.Union) > 0:
		// nested union: its merged files exposed under the branch's name
		for _, dt := range unionDatums(views, &branch) {
			for path, refs := range dt.Sides[0].Merge {
				ns := branch.Name + "/" + path
				out[ns] = append(out[ns], refs...)
			}
		}
	default:
		v, ok := views[execution.UnionBranchKey(branch)]
		if !ok {
			v = views[branch.Name]
		}
		for p := range v {
			if globMatches(branch.Glob, p) {
				e := v[p]
				out[p] = append(out[p], record.FileRef{Path: p, Size: e.Size(), Parts: e.Parts()})
			}
		}
	}
	return out
}
