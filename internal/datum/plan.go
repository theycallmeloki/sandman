// Package datum plans per-input work, cache reuse, and replay from frozen job evidence.
package datum

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/jobs/record"
	"sandman/internal/store"
)

// Datum is one unit of work: one input-side contribution per declared
// input side (a single-input job has one side), the files each side reads,
// and a stable identity.
type Datum struct {
	ID    string // identity key (single input: the matched path; cross: the joined side keys)
	Sides []Side // in declaration order
	Hash  string // content hash of all sides' files
}

// Side is one input side's contribution to a datum.
type Side struct {
	Name  string   // the input's environment variable name
	ID    string   // the matched path within this side's view
	Files []string // file paths in this side's view
	// Merge, when set, overrides Files' content for the listed paths: the
	// side's file at each path is the concatenation of the copies (a
	// union's branches merging by path).
	Merge map[string][]record.FileRef
}

// Inputs is the immutable input a job executes against: its
// normalized sides, frozen heads, resolved views, log datum set, and the
// enumerated datum set with content hashes.
type Inputs struct {
	Sides     []client.Input
	TopHeads  []client.Commit
	Views     map[string]map[string]store.ViewEntry
	Bindings  []execution.Binding
	LogDatums []store.DatumRef
	Datums    []Datum
}

// Prepare enumerates the frozen views for a job, then computes content identities.
func Prepare(s *store.Store, in *client.Input, mat *execution.Materialized, chunkSpec *client.ChunkSpec) *Inputs {
	out := &Inputs{
		Sides:     mat.Sides,
		TopHeads:  mat.TopHeads,
		Views:     mat.Views,
		Bindings:  mat.Bindings,
		LogDatums: mat.LogDatums,
	}
	sides := mat.Sides
	views := mat.Views

	var datums []Datum
	switch {
	case len(in.Union) > 0:
		datums = unionDatums(views, in)
	case len(in.Join) > 0:
		datums = joinDatums(views, sides, true)
	case len(in.Group) > 0:
		datums = groupDatums(views, sides)
	default:
		sideLists := make([][]Side, len(sides))
		for i, s := range sides {
			if len(s.Union) > 0 {
				// a union member of a cross contributes its own merged datums
				// even though it has no single head commit
				var us []Side
				for _, dt := range unionDatums(views, &s) {
					us = append(us, dt.Sides[0])
				}
				sideLists[i] = us
				continue
			}
			head := mat.TopHeads[i]
			if head.ID == "" {
				continue
			}
			view := views[s.Name]
			sd := Enumerate(view, s.Glob)
			sd = chunkSideDatums(sd, chunkSpec, view)
			for j := range sd {
				sd[j].Name = s.Name
			}
			sideLists[i] = sd
		}
		datums = Cross(sideLists)
	}
	for i := range datums {
		if len(datums[i].Sides) == 1 && datums[i].Sides[0].Merge != nil {
			continue // a union datum already carries its merged content hash
		}
		datums[i].Hash = datumHash(s, views, datums[i])
	}
	out.Datums = datums
	return out
}

// datumHash digests a datum's files across all sides: the sorted
// "side:path:hash" triples, so the hash changes exactly when the datum's
// content changes.
func datumHash(s *store.Store, views map[string]map[string]store.ViewEntry, dt Datum) string {
	h := sha256.New()
	for _, sd := range dt.Sides {
		if sd.Merge != nil {
			// a union side combined into a cross/join datum: the merged
			// copies carry the content (the branches' views live under
			// branch keys, not the union's name)
			paths := make([]string, 0, len(sd.Merge))
			for p := range sd.Merge {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				for _, r := range sd.Merge[p] {
					h.Write([]byte(sd.Name))
					h.Write([]byte{0})
					h.Write([]byte(p))
					h.Write([]byte{0})
					if len(r.Parts) > 0 {
						// a view-derived ref: its ordered contributions are
						// the content identity (stable across jobs)
						for _, part := range r.Parts {
							h.Write([]byte(part.SHA))
							h.Write([]byte{0})
						}
					} else {
						h.Write([]byte(r.Hash))
						h.Write([]byte{0})
					}
				}
			}
			continue
		}
		for _, f := range sd.Files {
			h.Write([]byte(sd.Name))
			h.Write([]byte{0})
			h.Write([]byte(f))
			h.Write([]byte{0})
			e := views[sd.Name][f]
			if hsh, err := e.Hash(s); err == nil {
				h.Write([]byte(hsh))
			}
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// InputFiles projects readable input files into per-datum execution evidence.
func (dt Datum) InputFiles(s *store.Store, views map[string]map[string]store.ViewEntry) []record.FileRef {
	var inputFiles []record.FileRef
	for _, sd := range dt.Sides {
		for _, f := range sd.Files {
			e := views[sd.Name][f]
			if h, err := e.Hash(s); err == nil {
				inputFiles = append(inputFiles, record.FileRef{Path: f, Hash: h, Size: e.Size()})
			}
		}
	}
	return inputFiles
}
