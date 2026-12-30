package datum

import (
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/store"
)

// globMatches reports whether a relative view path matches a glob.
// Patterns are root-anchored ("/dirA/*" matches "dirA/file"); "**"
// matches across directories, "*" within one.
func globMatches(pattern, path string) bool {
	pattern = strings.TrimPrefix(pattern, "/")
	if path == "" {
		// the root (whole-commit) datum: selected only by the whole-commit
		// globs "/" (trimmed to "") and "**"; "/*" must not catch it
		// (filepath.Match("*", "") would)
		return pattern == "" || pattern == "**"
	}
	if pattern == "**" {
		return true
	}
	ok, err := filepath.Match(pattern, path)
	return err == nil && ok
}

// Enumerate resolves one side's datum set from its view: every path
// the glob matches is a datum — a directory match is a datum of its whole
// subtree, and files swallowed by a directory datum are not separate
// datums. Datums are ordered by id (execution order is not contractual,
// but the output merge must be deterministic).
func Enumerate(view map[string]store.ViewEntry, glob string) []Side {
	// candidate paths: every file path and every ancestor directory; the
	// root "" is always a candidate, so glob "/" selects the whole commit
	// as one datum
	candSet := map[string]bool{"": true}
	for p := range view {
		dir := p
		for {
			candSet[dir] = true
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
		}
	}
	cands := make([]string, 0, len(candSet))
	for c := range candSet {
		cands = append(cands, c)
	}
	sort.Strings(cands) // directories sort before their contents
	var out []Side
	shadowed := map[string]bool{} // files consumed by a directory Datum
	for _, c := range cands {
		if shadowed[c] || !globMatches(glob, c) {
			continue
		}
		var files []string
		if _, isFile := view[c]; isFile {
			files = []string{c}
		} else {
			prefix := c
			if prefix != "" {
				prefix += "/"
			}
			for p := range view {
				if strings.HasPrefix(p, prefix) {
					files = append(files, p)
				}
			}
			sort.Strings(files)
			for _, f := range files {
				shadowed[f] = true
			}
		}
		out = append(out, Side{ID: c, Files: files})
	}
	return out
}

// Cross builds a job's datum set from its sides' datum lists: the
// exact cartesian product over the sides' glob matches — with n files per
// side there are n×m datums, never a union or the maximum — one
// contribution per side, each side's glob evaluated against the whole
// repository view at the job's input revision so a change confined to one
// directory is still reflected in the next job's datums. A side with no
// finished head contributes no datums, so the product is empty while only
// one branch has data; once every branch has revisions the sides combine
// into one output commit in input-declaration order. A single side keeps
// the plain matched paths as datum ids; a cross datum's id joins the side
// keys so identity stays stable across jobs.
func Cross(sideLists [][]Side) []Datum {
	if len(sideLists) == 1 {
		out := make([]Datum, 0, len(sideLists[0]))
		for _, sd := range sideLists[0] {
			out = append(out, Datum{ID: sd.ID, Sides: []Side{sd}})
		}
		return out
	}
	return product(sideLists)
}

// product retains side names even for a one-member join.
func product(sideLists [][]Side) []Datum {
	var out []Datum
	var rec func(int, []Side)
	rec = func(i int, acc []Side) {
		if i == len(sideLists) {
			out = append(out, combinedDatum(acc))
			return
		}
		for _, sd := range sideLists[i] {
			rec(i+1, append(append([]Side{}, acc...), sd))
		}
	}
	rec(0, nil)
	return out
}

// mergeSides combines same-name side datums into one (a chunk).
func mergeSides(sides []Side) Side {
	var out Side
	for _, s := range sides {
		out.Name = s.Name
		if out.ID != "" {
			out.ID += ","
		}
		out.ID += s.ID
		out.Files = append(out.Files, s.Files...)
	}
	return out
}

// sideSize sums a side datum's file sizes.
func sideSize(s Side, view map[string]store.ViewEntry) uint64 {
	var n uint64
	for _, f := range s.Files {
		n += view[f].Size()
	}
	return n
}

// chunkSideDatums groups a side's datums into chunks: a target datum
// count (number) or a target chunk size in bytes. Chunking is only an
// internal scheduling knob — files are never split, merged, dropped, or
// reordered out of existence, and whatever chunking is configured the job
// produces exactly one output commit containing every input file, each
// with identical content. The grouped datum's identity joins its members',
// so dedup keys stay stable across jobs with the same chunking.
func chunkSideDatums(sd []Side, spec *client.ChunkSpec, view map[string]store.ViewEntry) []Side {
	if spec == nil || (spec.Number <= 0 && spec.SizeBytes <= 0) {
		return sd
	}
	if spec.Number > 0 {
		per := (len(sd) + spec.Number - 1) / spec.Number
		if per < 1 {
			per = 1
		}
		var out []Side
		for i := 0; i < len(sd); i += per {
			end := i + per
			if end > len(sd) {
				end = len(sd)
			}
			out = append(out, mergeSides(sd[i:end]))
		}
		return out
	}
	var out []Side
	var cur []Side
	var curSize uint64
	for _, s := range sd {
		size := sideSize(s, view)
		if len(cur) > 0 && curSize+size > uint64(spec.SizeBytes) {
			out = append(out, mergeSides(cur))
			cur = nil
			curSize = 0
		}
		cur = append(cur, s)
		curSize += size
	}
	if len(cur) > 0 {
		out = append(out, mergeSides(cur))
	}
	return out
}

// combinedDatum preserves the persisted name=path+name=path identifier.
func combinedDatum(sides []Side) Datum {
	var id strings.Builder
	for i, side := range sides {
		if i > 0 {
			id.WriteByte('+')
		}
		id.WriteString(side.Name)
		id.WriteByte('=')
		id.WriteString(side.ID)
	}
	return Datum{ID: id.String(), Sides: sides}
}
