package datum

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/store"
)

// globRegex converts a glob pattern with capture groups into an anchored
// regexp: ? matches one character, * any run, (...) is a capture group,
// and literal dots are escaped. The captured groups feed join-on and
// group-by selectors.
func globRegex(glob string) *regexp.Regexp {
	p := strings.TrimPrefix(glob, "/")
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '(':
			b.WriteString("(")
		case ')':
			b.WriteString(")")
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '.':
			b.WriteString(`\.`)
		default:
			b.WriteByte(p[i])
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// captureKey extracts a path's join/group key: the glob's captured groups
// selected by the selector ("$1", "$1$3", ...), concatenated in selector
// order. ok is false when the path does not match the glob or the
// selector names a missing group.
func captureKey(pattern *regexp.Regexp, selector, path string) (string, bool) {
	m := pattern.FindStringSubmatch(path)
	if m == nil {
		return "", false
	}
	var b strings.Builder
	for _, tok := range strings.Split(selector, "$") {
		if tok == "" {
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 || n >= len(m) {
			return "", false
		}
		b.WriteString(m[n])
	}
	return b.String(), true
}

// joinDatums builds a join input's datum set: each member's files are
// bucketed by the full captured join key (the value of JoinOn's capture
// group, space/padding significant); a key present in every member yields
// the cross product of the members' file lists for that key, and a key
// missing from any member produces no datum (inner-join semantics) — each
// resulting datum contains exactly one file per input. An outer member's
// unmatched keys each form their own datum carrying only that member's
// file; unmatched files of inner (non-outer) members are dropped entirely,
// so the absent members' directories are never exposed in the datum's
// environment.
func joinDatums(views map[string]map[string]store.ViewEntry, members []client.Input, includeOuter bool) []Datum {
	buckets := make([]map[string][]Side, len(members))
	keySet := map[string]bool{}
	for i, m := range members {
		buckets[i] = map[string][]Side{}
		pattern := globRegex(m.Glob)
		for _, p := range slices.Sorted(maps.Keys(views[m.Name])) {
			if key, ok := captureKey(pattern, m.JoinOn, p); ok {
				buckets[i][key] = append(buckets[i][key], Side{ID: p, Files: []string{p}, Name: m.Name})
				keySet[key] = true
			}
		}
	}
	// inner keys: present in every member
	inner := map[string]bool{}
	for k := range keySet {
		all := true
		for _, b := range buckets {
			if len(b[k]) == 0 {
				all = false
				break
			}
		}
		if all {
			inner[k] = true
		}
	}
	var out []Datum
	for _, k := range slices.Sorted(maps.Keys(inner)) {
		lists := make([][]Side, len(buckets))
		for i, bucket := range buckets {
			lists[i] = bucket[k]
		}
		out = append(out, product(lists)...)
	}
	// outer members' unmatched keys each form their own datum
	for i, m := range members {
		if !includeOuter || !m.Outer {
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(buckets[i])) {
			files := buckets[i][k]
			if inner[k] {
				continue
			}
			for _, sd := range files {
				out = append(out, combinedDatum([]Side{sd}))
			}
		}
	}
	return out
}

// groupDatums builds a group input's datum set: files across all members
// are collected by their group-by capture value — a key present in any
// member forms a group containing every file with that key from every
// member (union, never a cross product). A member with a join-on joins
// first: its files pair with the other join members by their join keys,
// and the whole pairs are then grouped. Group keys are the full captured
// strings (leading spaces significant). Member declaration order and sorted
// paths keep group IDs stable across executions.
func groupDatums(views map[string]map[string]store.ViewEntry, members []client.Input) []Datum {
	// group of join: pair first, then bucket the whole pairs
	joined := false
	for _, m := range members {
		if m.JoinOn != "" {
			joined = true
			break
		}
	}
	if joined {
		units := joinDatums(views, members, false)
		return groupUnits(units, members)
	}
	// plain group: bucket each member's files by its group key
	groups := map[string][]Side{}
	for _, m := range members {
		pattern := globRegex(m.Glob)
		for _, p := range slices.Sorted(maps.Keys(views[m.Name])) {
			if key, ok := captureKey(pattern, m.GroupBy, p); ok {
				groups[key] = append(groups[key], Side{ID: p, Files: []string{p}, Name: m.Name})
			}
		}
	}
	return groupedDatums(groups)
}

func groupedDatums(groups map[string][]Side) []Datum {
	var out []Datum
	for _, k := range slices.Sorted(maps.Keys(groups)) {
		out = append(out, combinedDatum(groups[k]))
	}
	return out
}

// groupUnits buckets joined units by their group-by values; a unit's key
// is its members' (agreeing) captured group values.
func groupUnits(units []Datum, members []client.Input) []Datum {
	groups := map[string][]Side{}

	patterns := make([]*regexp.Regexp, len(members))
	for i, m := range members {
		patterns[i] = globRegex(m.Glob)
	}
	for _, joined := range units {
		unit := joined.Sides
		key := ""
		ok := true
		for i, sd := range unit {
			k, matched := captureKey(patterns[i], members[i].GroupBy, sd.ID)
			if !matched {
				ok = false
				break
			}
			if i == 0 {
				key = k
			} else if k != key {
				ok = false // the pair's sides disagree: split
				break
			}
		}
		if !ok {
			continue
		}
		groups[key] = append(groups[key], unit...)
	}
	return groupedDatums(groups)
}
