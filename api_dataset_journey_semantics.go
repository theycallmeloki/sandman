package main

// Additive bound-contract field semantics for the dataset journey. The
// journey profiles the immutable resolved subject commit with the journey's
// effective bounds and projects field-level ai_context/extended_metadata for
// columns matching a bound contract, mirroring GET /api/v1/datasets/profile
// and internal/dataset. Metadata is supplementary untrusted display/agent
// context: it never alters stages, statuses, gaps, completeness, findings
// snapshot, evaluation, or coverage, and absent bindings omit the field.

import (
	"net/url"
	"strconv"

	"sandman/client"
	"sandman/internal/dataset"
)

// journeyFieldSemantics returns the matching bound contract field semantics
// for the resolved subject commit, or nil when no binding/column matches or
// the bounded profile cannot be derived. It is deterministic over unchanged
// durable state and never fails the journey.
func (d *daemon) journeyFieldSemantics(ctx journeyResolvedContext) []client.DatasetJourneyFieldSemantics {
	store := d.contractStore()
	if store == nil {
		return nil
	}
	resolved := ctx.Subject
	if resolved.Ref.Repo == "" || resolved.Ref.Commit == "" {
		return nil
	}
	bindings, err := store.BindingsFor(resolved.Ref.Repo, dataset.EffectiveBranch(resolved.Ref.Branch), "")
	if err != nil || len(bindings) == 0 {
		return nil
	}
	q := url.Values{}
	q.Set("repo", resolved.Ref.Repo)
	// Profile the pinned immutable commit, never the mutable branch ref.
	q.Set("ref", resolved.Ref.Commit)
	q.Set("maxFiles", strconv.Itoa(ctx.Limits.MaxFiles))
	q.Set("maxRows", strconv.Itoa(ctx.Limits.MaxRows))
	q.Set("maxBytes", strconv.Itoa(ctx.Limits.MaxBytes))
	prof, err := d.datasets().Profile(q)
	if err != nil || len(prof.Tables) == 0 {
		return nil
	}

	applyProfileContractSemantics(&prof, bindings, store)

	var out []client.DatasetJourneyFieldSemantics
	for _, table := range prof.Tables {
		if table.Contract == nil {
			continue
		}
		for _, col := range table.Columns {
			if col.Semantics == nil {
				continue
			}
			out = append(out, client.DatasetJourneyFieldSemantics{
				Path:      table.Path,
				Column:    col.Name,
				Contract:  table.Contract,
				Semantics: col.Semantics,
			})
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
