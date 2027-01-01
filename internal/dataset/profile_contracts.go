package dataset

// Pure dataset profile contract-semantics projection. Binding selection and
// field metadata attachment are deterministic derivations over a profile plus
// already-loaded contract bindings and decoded contract documents; the daemon
// keeps contract store lookups and document decoding.

import (
	"sandman/client"
	"sandman/internal/contracts"
)

// ProfileContractBinding returns the first binding in list order whose
// selector path glob matches path, or nil when none matches. An empty path
// never binds. Callers supply the repo/branch bindings in deterministic
// store order.
func ProfileContractBinding(bindings []client.ContractBinding, path string) *client.ContractBinding {
	if path == "" {
		return nil
	}
	for i := range bindings {
		if contracts.MatchPathGlob(bindings[i].Selector.PathGlob, path) {
			return &bindings[i]
		}
	}
	return nil
}

// ApplyProfileContractSemantics projects a resolved contract record and
// decoded document onto one profiled table: the table gains the contract
// reference and each column matching a declared field with ai_context or
// extended_metadata gains those semantics. Columns absent from the contract,
// and fields carrying neither metadata field, are untouched. Metadata never
// alters profiling counts, types, gaps, or completeness.
func ApplyProfileContractSemantics(table *client.DatasetProfileTable, rec client.ContractRecord, doc *client.DatasetContract) {
	if table == nil || doc == nil || doc.Schema == nil {
		return
	}
	fields := make(map[string]client.ContractField, len(doc.Schema.Fields))
	for _, f := range doc.Schema.Fields {
		fields[f.Name] = f
	}
	table.Contract = &client.ContractRef{Name: rec.Name, Version: rec.Version, Hash: rec.Hash}
	for k := range table.Columns {
		f, ok := fields[table.Columns[k].Name]
		if !ok || (f.AIContext == nil && f.ExtendedMetadata == nil) {
			continue
		}
		table.Columns[k].Semantics = &client.DatasetProfileColumnSemantics{
			AIContext:        f.AIContext,
			ExtendedMetadata: f.ExtendedMetadata,
		}
	}
}
