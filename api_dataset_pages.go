package main

// Read-only dataset page backend endpoints: revision overview, paginated
// browse files, changed files, quality summary, and consumers. Every handler
// is a GET that derives its document from existing control-plane evidence and
// writes nothing. See docs/reference/dataset-page-api.md for the wire contract.
//
import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/contracts"
	"sandman/internal/dataset"
	"sandman/internal/promotion"
	"sandman/internal/quality"
	"sandman/internal/revision"
	"sandman/internal/store"
)

const (
	datasetOverviewDefaultJobsLimit        = 100
	datasetOverviewMaxJobsLimit            = 1000
	datasetOverviewDefaultEvaluationsLimit = 20
	datasetOverviewMaxEvaluationsLimit     = 100

	datasetFilesDefaultLimit = 200
	datasetFilesMaxLimit     = 1000
	datasetFilesDefaultSort  = "path"

	datasetChangedDefaultLimit = 200
	datasetChangedMaxLimit     = 1000

	datasetQualityDefaultJobsLimit        = 50
	datasetQualityMaxJobsLimit            = 200
	datasetQualityDefaultEvaluationsLimit = 20
	datasetQualityMaxEvaluationsLimit     = 100

	datasetConsumersDefaultJobsLimit = 100
	datasetConsumersMaxJobsLimit     = 1000

	datasetHistoryDefaultLimit = 50
	datasetHistoryMaxLimit     = 200
	datasetHistoryMaxAncestors = 10000
)

// registerDatasetPageRoutes wires the read-only dataset page endpoints. The
// parent must call this once from apiHandler after registerDatasetRoutes.
func (d *daemon) registerDatasetPageRoutes(mux *http.ServeMux) {
	reader := d.datasets()
	mux.HandleFunc("GET /api/v1/datasets/file", d.instrument("datasets.file", hErr(datasetQuery(reader.Preview))))
	mux.HandleFunc("GET /api/v1/datasets/profile", d.instrument("datasets.profile", hErr(d.datasetProfileH)))
	mux.HandleFunc("GET /api/v1/datasets/overview", d.instrument("datasets.overview", hErr(d.datasetOverviewH)))
	mux.HandleFunc("GET /api/v1/datasets/files", d.instrument("datasets.files", hErr(d.datasetFilesH)))
	mux.HandleFunc("GET /api/v1/datasets/changed-files", d.instrument("datasets.changedFiles", hErr(d.datasetChangedFilesH)))
	mux.HandleFunc("GET /api/v1/datasets/quality", d.instrument("datasets.quality", hErr(d.datasetQualityH)))
	mux.HandleFunc("GET /api/v1/datasets/consumers", d.instrument("datasets.consumers", hErr(d.datasetConsumersH)))
	mux.HandleFunc("GET /api/v1/datasets/history", d.instrument("datasets.history", hErr(d.datasetHistoryH)))
	d.registerRevisionCompareRoutes(mux)
	d.registerJourneyRoutes(mux)
}

func datasetPageNormalizeGaps(gaps []client.DatasetGap) []client.DatasetGap {
	return revision.NormalizeGaps(gaps)
}

// datasetProfileH serves the bounded dataset profile and, when an active
// contract binding matches a profiled table path, attaches the bound
// contract's field-level semantic metadata to matching columns. Metadata is
// supplementary untrusted display/agent context; it never changes profiling
// semantics, gaps, or completeness.
func (d *daemon) datasetProfileH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.datasets().Profile(r.URL.Query())
	if err != nil {
		return err
	}
	d.attachProfileContractSemantics(&out)
	writeJSON(w, out)
	return nil
}

// datasetContractStore is the narrow contract-store surface used by dataset
// profile and journey semantics: repo/branch binding lookup and exact
// contract resolution.
type datasetContractStore interface {
	BindingsFor(repo, branch, glob string) ([]client.ContractBinding, error)
	Resolve(ref string) (client.ContractRecord, error)
}

func (d *daemon) attachProfileContractSemantics(prof *client.DatasetProfile) {
	if prof == nil || len(prof.Tables) == 0 {
		return
	}
	store := d.contractStore()
	if store == nil {
		return
	}
	attachProfileContractSemanticsWith(prof, store)
}

// attachProfileContractSemanticsWith lists the profile's repo/branch bindings
// once, then applies shared contract enrichment.
func attachProfileContractSemanticsWith(prof *client.DatasetProfile, store datasetContractStore) {
	if prof == nil || len(prof.Tables) == 0 {
		return
	}
	bindings, err := store.BindingsFor(prof.Revision.Repo, dataset.EffectiveBranch(prof.Revision.Branch), "")
	if err != nil {
		return
	}
	applyProfileContractSemantics(prof, bindings, store)
}

type resolvedProfileContract struct {
	rec client.ContractRecord
	doc *client.DatasetContract
	ok  bool
}

// applyProfileContractSemantics enriches prof tables from already-listed
// repo/branch bindings: each table selects its binding with the pure
// internal/dataset helper, each distinct contract ref resolves at most once,
// and field metadata is projected onto matching columns. Shared by dataset
// profile and journey field semantics.
func applyProfileContractSemantics(prof *client.DatasetProfile, bindings []client.ContractBinding, store datasetContractStore) {
	if prof == nil || len(prof.Tables) == 0 || len(bindings) == 0 || store == nil {
		return
	}
	resolved := make(map[string]resolvedProfileContract)
	resolve := func(ref string) resolvedProfileContract {
		if got, seen := resolved[ref]; seen {
			return got
		}
		got := resolvedProfileContract{}
		if rec, rerr := store.Resolve(ref); rerr == nil {
			if doc, derr := decodeContractRecordDoc(rec); derr == nil && doc.Schema != nil {
				got = resolvedProfileContract{rec: rec, doc: doc, ok: true}
			}
		}
		resolved[ref] = got
		return got
	}
	for i := range prof.Tables {
		table := &prof.Tables[i]
		if table.Path == "" {
			continue
		}
		chosen := dataset.ProfileContractBinding(bindings, table.Path)
		if chosen == nil {
			continue
		}
		got := resolve(chosen.Contract)
		if !got.ok {
			continue
		}
		dataset.ApplyProfileContractSemantics(table, got.rec, got.doc)
	}
}

func datasetEffectiveLifecycle(rec *store.CommitRec) string {
	if rec == nil {
		return ""
	}
	if rec.Lifecycle != "" {
		return rec.Lifecycle
	}
	if rec.Finished {
		return "finished"
	}
	return "open"
}

func datasetOverviewCommitFrom(rec *store.CommitRec) client.DatasetOverviewCommit {
	out := client.DatasetOverviewCommit{
		ID:              rec.ID,
		Repo:            rec.Repo,
		Branch:          rec.Branch,
		Description:     rec.Description,
		Started:         rec.Started,
		CreatedAt:       rec.CreatedAt,
		Finished:        rec.Finished,
		Empty:           rec.Empty,
		ParentID:        rec.ParentID,
		Provenance:      append([]string{}, rec.Provenance...),
		Lifecycle:       datasetEffectiveLifecycle(rec),
		LifecycleReason: rec.LifecycleReason,
		LifecycleAt:     rec.LifecycleAt,
		ManagedJobID:    rec.ManagedJobID,
		ManagedPipeline: rec.ManagedPipeline,
	}
	if out.Provenance == nil {
		out.Provenance = []string{}
	}
	return out
}

// normalizeDatasetPrefix validates a literal prefix filter: relative path
// spelling only, no NUL/backslash, no empty interior segments, and no "."/".."
// segments. A single trailing slash is allowed because it is a directory
// prefix.
func normalizeDatasetPrefix(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, "\x00\\") {
		return "", fmt.Errorf("invalid prefix %q: contains an unsupported character", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("invalid prefix %q: prefix must be relative", raw)
	}
	check := strings.TrimSuffix(raw, "/")
	if check == "" {
		return "", fmt.Errorf("invalid prefix %q: empty path segment", raw)
	}
	for _, seg := range strings.Split(check, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid prefix %q: %q segment is not allowed", raw, seg)
		}
	}
	return raw, nil
}

// ---- overview ----

func (d *daemon) datasetOverviewH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := dataset.QueryLimit(q, "jobsLimit", datasetOverviewDefaultJobsLimit, datasetOverviewMaxJobsLimit)
	if err != nil {
		return err
	}
	evaluationsLimit, err := dataset.QueryLimit(q, "evaluationsLimit", datasetOverviewDefaultEvaluationsLimit, datasetOverviewMaxEvaluationsLimit)
	if err != nil {
		return err
	}
	out, err := d.datasetOverview(repo, ref, strings.TrimSpace(q.Get("base")), jobsLimit, evaluationsLimit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetOverview(repo, ref, baseRaw string, jobsLimit, evaluationsLimit int) (client.DatasetOverview, error) {
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return client.DatasetOverview{}, err
	}
	baseRef, hasBase, _, _, berr := d.datasetResolveBase(resolved, baseRaw)
	if berr != nil {
		return client.DatasetOverview{}, berr
	}
	var base *revision.ResolvedRevision
	if hasBase {
		rec, lerr := d.store.LoadCommit(resolved.Ref.Repo, baseRef.Commit)
		if lerr != nil {
			return client.DatasetOverview{}, internal("base commit %q could not be read: %v", baseRef.Commit, lerr)
		}
		base = &revision.ResolvedRevision{Ref: baseRef, Rec: rec}
	}
	return d.datasetOverviewForResolved(resolved, base, jobsLimit, evaluationsLimit)
}

// datasetOverviewForResolved builds the overview from an already resolved
// subject and base snapshot. It never re-resolves a branch ref, so branch
// advancement during one request cannot mix file/diff/quality revisions.
func (d *daemon) datasetOverviewForResolved(resolved revision.ResolvedRevision, base *revision.ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetOverview, error) {
	qdoc, producerTotal, qerr := d.datasetQualityForResolved(resolved, jobsLimit, evaluationsLimit)
	return d.datasetOverviewWithResolvedQuality(resolved, base, qdoc, producerTotal, qerr)
}

// datasetOverviewWithResolvedQuality builds the overview from an already
// resolved subject/base snapshot and a quality document resolved once by the
// caller, so investigation aggregation does not re-resolve provenance or
// quality evidence.
func (d *daemon) datasetOverviewWithResolvedQuality(resolved revision.ResolvedRevision, base *revision.ResolvedRevision, qdoc client.DatasetQuality, producerTotal int, qerr error) (client.DatasetOverview, error) {
	out := client.DatasetOverview{
		SchemaVersion: client.DatasetPageSchemaVersion,
		Revision:      resolved.Ref,
		Commit:        datasetOverviewCommitFrom(resolved.Rec),
		Quality: client.DatasetOverviewQuality{
			Contracts: []client.DatasetOverviewContract{},
			Gaps:      []client.DatasetGap{},
		},
		Promotion: client.DatasetOverviewPromotion{
			Destination: resolved.Ref.Repo + "@" + dataset.EffectiveBranch(resolved.Ref.Branch),
		},
		Gaps: []client.DatasetGap{},
	}
	var gaps []client.DatasetGap
	addGap := func(code, subject, message string) {
		gaps = append(gaps, client.DatasetGap{Code: code, Subject: subject, Message: message})
	}

	// Files summary from the resolved view (no paths, no blob reads).
	view, verr := d.store.ResolveViewByID(resolved.Ref.Commit)
	if verr != nil {
		out.Files.Truncated = true
		addGap("view_unreadable", resolved.Ref.Commit,
			fmt.Sprintf("resolved file view for commit %s is unreadable: %v", resolved.Ref.Commit, verr))
	} else {
		out.Files.Count = len(view)
		for _, entry := range view {
			out.Files.TotalBytes += entry.Size()
		}
	}

	// Changed-files summary over the full resolved base/parent diff. Both
	// endpoints are pinned commit ids, so neither side re-resolves a branch.
	out.ChangedFiles.HasBase = base != nil
	out.ChangedFiles.Base = nil
	if base != nil {
		baseRef := base.Ref
		out.ChangedFiles.Base = &baseRef
		diff, derr := d.datasets().DiffPage(resolved.Ref.Repo, base.Ref.Commit, resolved.Ref.Repo, resolved.Ref.Commit, 1, 0)
		if derr != nil {
			addGap("changed_files_unavailable", resolved.Ref.Commit,
				fmt.Sprintf("changed-files summary is unavailable: %v", derr))
		} else {
			out.ChangedFiles.Summary = diff.Summary
		}
	}

	// Quality compact summary.
	if qerr != nil {
		addGap("quality_unavailable", resolved.Ref.Commit, fmt.Sprintf("quality evidence is unavailable: %v", qerr))
		out.Quality.State = "unavailable"
	} else {
		out.Quality = datasetOverviewQualityFrom(qdoc, producerTotal)
		for _, g := range out.Quality.Gaps {
			addGap(g.Code, g.Subject, g.Message)
		}
		if out.Quality.State == "unavailable" {
			addGap("quality_unavailable", resolved.Ref.Commit, "quality evidence is unavailable")
		}
		if qdoc.Truncated {
			out.Truncated = true
		}
	}

	// Consumers compact summary from the shared impact derivation over the
	// pinned subject snapshot (never by re-resolving the requested ref).
	impact, ierr := d.datasetImpactForResolved(resolved, datasetConsumersDefaultJobsLimit)
	if ierr != nil {
		addGap("consumers_unavailable", resolved.Ref.Commit, fmt.Sprintf("consumer summary is unavailable: %v", ierr))
	} else {
		out.Consumers = client.DatasetOverviewConsumers{
			Direct:       impact.Summary.Direct,
			Downstream:   impact.Summary.Downstream,
			Total:        impact.Summary.Total,
			Stopped:      impact.Summary.Stopped,
			Blocked:      impact.Summary.Blocked,
			AffectedJobs: impact.Summary.AffectedJobs,
		}
		for _, p := range impact.AffectedPipelines {
			if p.JobsTruncated {
				addGap("consumer_scan_truncated", resolved.Ref.Commit,
					fmt.Sprintf("consumer job listing for pipeline %s was truncated", p.Pipeline))
				out.Truncated = true
			}
		}
	}

	// Promotion observation for the inferred destination branch.
	promo, pgaps, perr := d.datasetOverviewPromotion(resolved.Ref)
	out.Promotion = promo
	if perr != nil {
		addGap("promotion_unavailable", out.Promotion.Destination, fmt.Sprintf("promotion state is unavailable: %v", perr))
	}
	for _, g := range pgaps {
		addGap(g.Code, g.Subject, g.Message)
	}

	out.Gaps = datasetPageNormalizeGaps(gaps)
	return out, nil
}

func datasetOverviewQualityFrom(qdoc client.DatasetQuality, producerTotal int) client.DatasetOverviewQuality {
	out := client.DatasetOverviewQuality{
		State:        qdoc.Outcome,
		ProducerJobs: producerTotal,
		Contracts:    []client.DatasetOverviewContract{},
		Gaps:         append([]client.DatasetGap{}, qdoc.Gaps...),
	}
	if out.Gaps == nil {
		out.Gaps = []client.DatasetGap{}
	}
	for _, pj := range qdoc.ProducerJobs {
		if pj.Quality.ReportAvailable {
			out.QualityReports++
		}
		if pj.Quality.Quarantined {
			out.Quarantined = true
		}
	}
	for _, ev := range qdoc.ContractEvaluations {
		baseline := ""
		if ev.Baseline != nil && ev.Baseline.Revision != nil {
			r := ev.Baseline.Revision
			if r.Repo != "" && r.Ref != "" {
				baseline = r.Repo + "@" + r.Ref
			} else if r.Commit != "" {
				baseline = r.Commit
			}
		}
		out.Contracts = append(out.Contracts, client.DatasetOverviewContract{
			Contract: ev.Contract,
			Outcome:  ev.Outcome,
			Findings: ev.Findings,
			Baseline: baseline,
		})
	}
	return out
}

// datasetResolveBase resolves the explicit same-repo base or the resolved
// commit's parent. baseForDiff is the ref string passed to the shared diff
// derivation (the resolved commit id for a parent-derived base).
func (d *daemon) datasetResolveBase(resolved revision.ResolvedRevision, baseRaw string) (client.DatasetRevisionRef, bool, string, string, error) {
	baseRaw = strings.TrimSpace(baseRaw)
	if baseRaw != "" {
		repo := resolved.Ref.Repo
		ref := baseRaw
		if strings.Contains(baseRaw, "@") {
			if strings.Count(baseRaw, "@") != 1 {
				return client.DatasetRevisionRef{}, false, "", "", fmt.Errorf("invalid_base_ref: malformed base revision %q", baseRaw)
			}
			parts := strings.SplitN(baseRaw, "@", 2)
			if parts[0] == "" || parts[1] == "" {
				return client.DatasetRevisionRef{}, false, "", "", fmt.Errorf("invalid_base_ref: malformed base revision %q", baseRaw)
			}
			if parts[0] != repo {
				return client.DatasetRevisionRef{}, false, "", "", fmt.Errorf("invalid_base_ref: base revision %q belongs to repository %q, not %q", baseRaw, parts[0], repo)
			}
			ref = parts[1]
		}
		baseRes, err := d.datasets().ResolveRevision(repo, ref)
		if err != nil {
			return client.DatasetRevisionRef{}, false, "", "", err
		}
		return baseRes.Ref, true, "explicit", baseRes.Ref.Ref, nil
	}
	parentID := resolved.Rec.ParentID
	if parentID == "" {
		return client.DatasetRevisionRef{}, false, "parent", "", nil
	}
	parentRec, err := d.store.LoadCommit(resolved.Ref.Repo, parentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || os.IsNotExist(err) {
			return client.DatasetRevisionRef{}, false, "", "", notFound("parent commit %q not found in repo %q", parentID, resolved.Ref.Repo)
		}
		return client.DatasetRevisionRef{}, false, "", "", internal("parent commit %q could not be read: %v", parentID, err)
	}
	base := client.DatasetRevisionRef{
		Repo:   resolved.Ref.Repo,
		Ref:    parentID,
		Kind:   "commit",
		Commit: parentID,
		Branch: dataset.EffectiveBranch(parentRec.Branch),
	}
	return base, true, "parent", parentID, nil
}

func (d *daemon) datasetOverviewPromotion(ref client.DatasetRevisionRef) (client.DatasetOverviewPromotion, []client.DatasetGap, error) {
	branch := dataset.EffectiveBranch(ref.Branch)
	dest := ref.Repo + "@" + branch
	out := client.DatasetOverviewPromotion{Destination: dest}
	recs, err := promotion.List(d.state)
	if err != nil {
		return out, nil, err
	}
	var matching []client.PromotionRecord
	for _, rec := range recs {
		if rec.Destination.Ref == dest {
			matching = append(matching, rec)
		}
	}
	sort.SliceStable(matching, func(i, j int) bool {
		ti, tj := promotionTime(matching[i].CreatedAt), promotionTime(matching[j].CreatedAt)
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return matching[i].ID < matching[j].ID
	})
	if len(matching) > 0 {
		out.LatestRecordID = matching[0].ID
		out.LatestStatus = matching[0].Status
	}
	for _, rec := range matching {
		if rec.Status == promotion.StatusOpen || rec.Status == promotion.StatusApplied {
			out.ActivePromotionID = rec.ID
			break
		}
	}
	head := d.store.HeadCommit(ref.Repo, branch)
	if _, selErr := promotion.SelectRollbackPromotion(recs, dest, "", head); selErr == nil {
		out.RollbackAvailable = true
	}
	return out, nil, nil
}

// ---- files ----

func (d *daemon) datasetFilesH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	prefix, err := normalizeDatasetPrefix(q.Get("prefix"))
	if err != nil {
		return err
	}
	sortBy := strings.TrimSpace(q.Get("sort"))
	if sortBy == "" {
		sortBy = datasetFilesDefaultSort
	}
	if sortBy != "path" && sortBy != "size" {
		return fmt.Errorf("sort must be %q or %q", "path", "size")
	}
	limit, err := dataset.QueryLimit(q, "limit", datasetFilesDefaultLimit, datasetFilesMaxLimit)
	if err != nil {
		return err
	}
	offset, err := dataset.QueryOffset(q, "offset")
	if err != nil {
		return err
	}
	out, err := d.datasetFiles(repo, ref, prefix, sortBy, limit, offset)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetFiles(repo, ref, prefix, sortBy string, limit, offset int) (client.DatasetFiles, error) {
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return client.DatasetFiles{}, err
	}
	files, err := d.store.ListFiles(resolved.Ref.Commit)
	if err != nil {
		return client.DatasetFiles{}, internal("view_unavailable: revision %s file view could not be resolved: %v", resolved.Ref.Commit, err)
	}
	matched := make([]client.FileInfo, 0, len(files))
	for _, f := range files {
		if prefix == "" || strings.HasPrefix(f.Path, prefix) {
			matched = append(matched, f)
		}
	}
	if sortBy == "size" {
		sort.Slice(matched, func(i, j int) bool {
			if matched[i].Size != matched[j].Size {
				return matched[i].Size < matched[j].Size
			}
			return matched[i].Path < matched[j].Path
		})
	} else {
		sort.Slice(matched, func(i, j int) bool { return matched[i].Path < matched[j].Path })
	}
	total := len(matched)
	page := []client.FileInfo{}
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = append(page, matched[offset:end]...)
	}
	out := client.DatasetFiles{
		SchemaVersion: client.DatasetPageSchemaVersion,
		Revision:      resolved.Ref,
		Prefix:        prefix,
		Sort:          sortBy,
		Files:         page,
		Total:         total,
		Limit:         limit,
		Offset:        offset,
		Gaps:          []client.DatasetGap{},
		Complete:      true,
		Truncated:     false,
	}
	if offset+len(page) < total {
		out.HasMore = true
		next := offset + len(page)
		out.NextOffset = &next
	}
	return out, nil
}

// ---- changed files ----

func (d *daemon) datasetChangedFilesH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	limit, err := dataset.QueryLimit(q, "limit", datasetChangedDefaultLimit, datasetChangedMaxLimit)
	if err != nil {
		return err
	}
	offset, err := dataset.QueryOffset(q, "offset")
	if err != nil {
		return err
	}
	out, err := d.datasetChangedFiles(repo, ref, strings.TrimSpace(q.Get("base")), limit, offset)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetChangedFiles(repo, ref, baseRaw string, limit, offset int) (client.DatasetChangedFiles, error) {
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return client.DatasetChangedFiles{}, err
	}
	baseRef, hasBase, baseSource, baseForDiff, err := d.datasetResolveBase(resolved, baseRaw)
	if err != nil {
		return client.DatasetChangedFiles{}, err
	}
	out := client.DatasetChangedFiles{
		SchemaVersion:   client.DatasetPageSchemaVersion,
		Revision:        resolved.Ref,
		HasBase:         hasBase,
		BaseSource:      baseSource,
		RenameDetection: "none",
		Changes:         []client.DatasetDiffChange{},
		Limit:           limit,
		Offset:          offset,
	}
	if !hasBase {
		return out, nil
	}
	out.Base = &baseRef
	diff, err := d.datasets().DiffPage(resolved.Ref.Repo, baseForDiff, resolved.Ref.Repo, resolved.Ref.Ref, limit, offset)
	if err != nil {
		return client.DatasetChangedFiles{}, internal("view_unavailable: changed-files diff could not be resolved: %v", err)
	}
	out.Revision = diff.To
	out.Base = &diff.From
	out.RenameDetection = diff.RenameDetection
	out.Summary = diff.Summary
	out.Changes = diff.Changes
	out.Total = diff.Total
	out.Limit = diff.Limit
	out.Offset = diff.Offset
	out.HasMore = diff.HasMore
	out.NextOffset = diff.NextOffset
	if out.BaseSource == "" {
		out.BaseSource = baseSource
	}
	return out, nil
}

// ---- quality ----

func (d *daemon) datasetQualityH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := dataset.QueryLimit(q, "jobsLimit", datasetQualityDefaultJobsLimit, datasetQualityMaxJobsLimit)
	if err != nil {
		return err
	}
	evaluationsLimit, err := dataset.QueryLimit(q, "evaluationsLimit", datasetQualityDefaultEvaluationsLimit, datasetQualityMaxEvaluationsLimit)
	if err != nil {
		return err
	}
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return err
	}
	out, _, err := d.datasetQualityForResolved(resolved, jobsLimit, evaluationsLimit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

type datasetQualityCheckInfo struct {
	status string
	state  string
	reason string
}

func (d *daemon) datasetQualityForResolved(resolved revision.ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetQuality, int, error) {
	prov, apiErr := d.promotionProvenance(resolved.Rec)
	if apiErr != nil {
		return client.DatasetQuality{}, 0, internal("quality provenance could not be resolved: %s", apiErr.message)
	}
	return d.datasetQualityWithProvenance(resolved, prov, jobsLimit, evaluationsLimit)
}

// datasetQualityWithProvenance builds the quality document from provenance
// already resolved by the caller, so investigation aggregation shares one
// provenance read across its stages.
func (d *daemon) datasetQualityWithProvenance(resolved revision.ResolvedRevision, prov client.PromotionProvenance, jobsLimit, evaluationsLimit int) (client.DatasetQuality, int, error) {
	out := client.DatasetQuality{
		SchemaVersion:       client.DatasetPageSchemaVersion,
		Revision:            resolved.Ref,
		ProducerJobs:        []client.DatasetQualityProducerJob{},
		ContractBindings:    []client.DatasetQualityContractBinding{},
		ContractEvaluations: []client.DatasetQualityContractEvaluation{},
		Gaps:                []client.DatasetGap{},
	}
	totalProducers := len(prov.ProducerJobs)
	if totalProducers > jobsLimit {
		prov.ProducerJobs = prov.ProducerJobs[:jobsLimit]
		out.JobsTruncated = true
	}
	checks := d.promotionValidationChecks(resolved.Rec, prov)
	checkInfo := map[string]datasetQualityCheckInfo{}
	for _, ch := range checks {
		if ch.Kind != "quality" {
			continue
		}
		key := ch.Evidence.JobID + "\x00" + ch.Pipeline
		info := checkInfo[key]
		// Prefer an unavailable classification over a passing check when a
		// producer has both identity checks and evidence checks.
		if info.status == "" || ch.Status == promotion.OutcomeUnavailable {
			info.status = ch.Status
			info.reason = ch.Reason
		}
		if ch.Evidence.QualityState != "" {
			info.state = ch.Evidence.QualityState
		}
		checkInfo[key] = info
	}
	var gaps []client.DatasetGap
	for _, pj := range prov.ProducerJobs {
		rec, _ := d.loadJobRec(pj.JobID)
		var recQ *client.JobQuality
		if rec != nil && rec.Quality != nil {
			recQ = rec.Quality
		}
		report, reportErr := quality.LoadReport(d.jobDir(pj.JobID))
		reportAvailable := reportErr == nil
		reportHash := ""
		checksCounts := client.DatasetQualityCheckCounts{}
		reportQuarantined := false
		if reportAvailable {
			if h, herr := quality.ReportHash(report); herr == nil {
				reportHash = h
			}
			reportQuarantined = report.Quarantined
			for _, c := range report.Checks {
				switch {
				case c.Status == "skipped":
					checksCounts.Skipped++
				case c.Status == "passed" || (c.Status == "" && c.Passed):
					checksCounts.Passed++
				default:
					checksCounts.Failed++
				}
			}
		}
		state := pj.QualityState
		pageState := state
		gapCode := ""
		switch state {
		case quality.OutcomePassed:
			pageState = "passed"
		case quality.OutcomeFailed:
			pageState = "failed"
			if recQ != nil && (recQ.State == client.QualityStateQuarantined || recQ.State == client.QualityStateQuarantineFailed) {
				pageState = recQ.State
			}
		case quality.OutcomeUnavailable:
			pageState = "unavailable"
			gapCode = "quality_evidence_unavailable"
		case quality.OutcomeWrongRevision:
			pageState = "unavailable"
			gapCode = "quality_evidence_wrong_revision"
		case quality.OutcomeMismatchedHash:
			pageState = "unavailable"
			gapCode = "quality_evidence_mismatched_hash"
		case quality.OutcomeAbsentPolicy:
			pageState = "absent_policy"
		case "":
			pageState = "absent"
		}
		info := checkInfo[pj.JobID+"\x00"+pj.Pipeline]
		if gapCode != "" {
			msg := info.reason
			if msg == "" {
				if len(pj.BlockingReasons) > 0 {
					msg = strings.Join(pj.BlockingReasons, ", ")
				} else {
					msg = fmt.Sprintf("quality evidence for producer job %s is %s", pj.JobID, state)
				}
			}
			gaps = append(gaps, client.DatasetGap{Code: gapCode, Subject: pj.JobID, Message: msg})
		}
		policyHash := ""
		contractOutcome := ""
		if pj.QualityContract != nil {
			policyHash = pj.QualityContract.PolicyHash
			contractOutcome = pj.QualityContract.Outcome
		}
		if reportAvailable && report.Contract != nil {
			if policyHash == "" {
				policyHash = report.Contract.PolicyHash
			}
			if contractOutcome == "" {
				contractOutcome = report.Contract.Outcome
			}
		}
		quarantined := reportQuarantined
		if recQ != nil && recQ.Quarantined {
			quarantined = true
		}
		out.ProducerJobs = append(out.ProducerJobs, client.DatasetQualityProducerJob{
			JobID:           pj.JobID,
			Pipeline:        pj.Pipeline,
			PipelineVersion: pj.PipelineVersion,
			State:           pj.State,
			OutputCommit:    pj.OutputCommit,
			Quality: client.DatasetQualityJobSummary{
				State:           pageState,
				ReportAvailable: reportAvailable,
				ReportHash:      reportHash,
				PolicyHash:      policyHash,
				ContractOutcome: contractOutcome,
				Quarantined:     quarantined,
				Checks:          checksCounts,
			},
		})
	}
	if out.JobsTruncated {
		out.Truncated = true
		gaps = append(gaps, client.DatasetGap{
			Code:    "quality_jobs_truncated",
			Subject: resolved.Ref.Commit,
			Message: fmt.Sprintf("producer jobs truncated at %d of %d", jobsLimit, totalProducers),
		})
	}
	// ADR 0011 contract bindings and stored evaluation records for this
	// revision. Missing evaluation evidence is explicit; nothing is
	// synthesized as a passing evaluation.
	if store := d.contractStore(); store != nil {
		branch := dataset.EffectiveBranch(resolved.Ref.Branch)
		if bindings, berr := store.BindingsFor(resolved.Ref.Repo, branch, ""); berr == nil {
			for _, b := range bindings {
				ref := client.DatasetContractRef{}
				if b.Resolved != nil {
					ref = client.DatasetContractRef{Name: b.Resolved.Name, Version: b.Resolved.Version, Hash: b.Resolved.Hash}
				} else if bn, bv, bh, perr := contracts.ParseContractRef(b.Contract); perr == nil {
					if rec, rerr := store.Resolve(b.Contract); rerr == nil {
						ref = client.DatasetContractRef{Name: rec.Name, Version: rec.Version, Hash: rec.Hash}
					} else {
						ref = client.DatasetContractRef{Name: bn, Version: bv, Hash: bh}
					}
				}
				out.ContractBindings = append(out.ContractBindings, client.DatasetQualityContractBinding{
					Contract: ref, PathGlob: b.Selector.PathGlob,
					Enforcement: b.Enforcement, BindingSource: "binding", Baseline: b.BaselineRef,
				})
			}
		}
		if evals, eerr := store.ListEvaluations(); eerr == nil {
			for _, ev := range evals {
				if ev.Revision.Repo != resolved.Ref.Repo || ev.Revision.Commit != resolved.Ref.Commit {
					continue
				}
				if len(out.ContractEvaluations) >= evaluationsLimit {
					out.Truncated = true
					break
				}
				var counts client.DatasetQualityFindingCounts
				for _, f := range ev.Report.Findings {
					switch f.Severity {
					case "breaking":
						counts.Breaking++
					case "warning":
						counts.Warning++
					case "info":
						counts.Info++
					}
				}
				var baseline *client.DatasetQualityBaseline
				if ev.Baseline != nil {
					baseline = &client.DatasetQualityBaseline{Kind: ev.Baseline.Kind, Revision: ev.Baseline.Revision}
				}
				out.ContractEvaluations = append(out.ContractEvaluations, client.DatasetQualityContractEvaluation{
					EvaluationID: ev.EvaluationID,
					Contract:     client.DatasetContractRef{Name: ev.Contract.Name, Version: ev.Contract.Version, Hash: ev.Contract.Hash},
					PathGlob:     ev.PathGlob,
					Outcome:      ev.Outcome,
					Baseline:     baseline,
					EvaluatedAt:  ev.EvaluatedAt,
					Findings:     counts,
					Complete:     ev.Report.Complete,
					Truncated:    ev.Report.Truncated,
					ReportHash:   ev.ReportHash,
				})
			}
		}
	}
	out.Gaps = datasetPageNormalizeGaps(gaps)
	out.Outcome = datasetQualityOutcome(out.ProducerJobs, out.ContractEvaluations, out.Gaps, out.Truncated)
	out.Complete = len(out.Gaps) == 0 && !out.Truncated
	return out, totalProducers, nil
}

func datasetQualityOutcome(jobs []client.DatasetQualityProducerJob, evals []client.DatasetQualityContractEvaluation, gaps []client.DatasetGap, truncated bool) string {
	if truncated || len(gaps) > 0 {
		return "unavailable"
	}
	hasFailed := false
	hasUnavailable := false
	hasWarned := false
	hasPassed := false
	for _, j := range jobs {
		switch j.Quality.State {
		case "passed":
			hasPassed = true
		case "failed", "quarantined", "quarantine_failed":
			hasFailed = true
		case "unavailable":
			hasUnavailable = true
		}
	}
	for _, ev := range evals {
		switch ev.Outcome {
		case promotion.OutcomeFailed:
			hasFailed = true
		case promotion.OutcomeUnavailable:
			hasUnavailable = true
		case promotion.OutcomePassed, "pass":
			hasPassed = true
		}
		if ev.Findings.Breaking > 0 {
			hasFailed = true
		}
		if ev.Findings.Warning > 0 {
			hasWarned = true
		}
		if ev.State == quality.OutcomeUnavailable {
			hasUnavailable = true
		}
	}
	switch {
	case hasUnavailable:
		return "unavailable"
	case hasFailed:
		return "failed"
	case hasWarned:
		return "warned"
	case hasPassed:
		return "passed"
	default:
		return "absent"
	}
}

// ---- consumers ----

func (d *daemon) datasetConsumersH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := dataset.QueryLimit(q, "jobsLimit", datasetConsumersDefaultJobsLimit, datasetConsumersMaxJobsLimit)
	if err != nil {
		return err
	}
	impact, err := d.datasetImpact(repo, ref, jobsLimit)
	if err != nil {
		return err
	}
	out := client.DatasetConsumers{
		SchemaVersion:     client.DatasetPageSchemaVersion,
		Revision:          impact.Revision,
		AffectedPipelines: impact.AffectedPipelines,
		AffectedBranches:  impact.AffectedBranches,
		Summary:           impact.Summary,
		Warnings:          impact.Warnings,
	}
	if out.AffectedPipelines == nil {
		out.AffectedPipelines = []client.ImpactPipeline{}
	}
	if out.AffectedBranches == nil {
		out.AffectedBranches = []string{}
	}
	if out.Warnings == nil {
		out.Warnings = []string{}
	}
	writeJSON(w, out)
	return nil
}

// ---- history ----

func (d *daemon) datasetHistoryH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	limit, err := dataset.QueryLimit(q, "limit", datasetHistoryDefaultLimit, datasetHistoryMaxLimit)
	if err != nil {
		return err
	}
	offset, err := dataset.QueryOffset(q, "offset")
	if err != nil {
		return err
	}
	out, err := d.datasetHistory(repo, ref, limit, offset)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

// datasetHistory walks the resolved commit's parent chain newest-first with a
// cycle guard and a hard ancestor cap. The page is bounded; total is explicit
// null when the full chain could not be counted within the cap.
func (d *daemon) datasetHistory(repo, ref string, limit, offset int) (client.DatasetHistory, error) {
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return client.DatasetHistory{}, err
	}
	all := make([]client.DatasetHistoryCommit, 0)
	seen := map[string]bool{}
	var gaps []client.DatasetGap
	truncated := false
	totalKnown := true
	cur := resolved.Rec
	for cur != nil {
		if seen[cur.ID] {
			gaps = append(gaps, client.DatasetGap{
				Code: "history_cycle", Subject: cur.ID,
				Message: fmt.Sprintf("commit parent chain contains a cycle at %s", cur.ID),
			})
			truncated = true
			totalKnown = false
			break
		}
		if len(all) >= datasetHistoryMaxAncestors {
			gaps = append(gaps, client.DatasetGap{
				Code: "history_truncated", Subject: resolved.Ref.Commit,
				Message: fmt.Sprintf("commit parent chain stopped after %d commits", datasetHistoryMaxAncestors),
			})
			truncated = true
			totalKnown = false
			break
		}
		seen[cur.ID] = true
		all = append(all, datasetOverviewCommitFrom(cur))
		if cur.ParentID == "" {
			break
		}
		if seen[cur.ParentID] {
			gaps = append(gaps, client.DatasetGap{
				Code: "history_cycle", Subject: cur.ParentID,
				Message: fmt.Sprintf("commit parent chain contains a cycle at %s", cur.ParentID),
			})
			truncated = true
			totalKnown = false
			break
		}
		parent, perr := d.store.LoadCommit(resolved.Ref.Repo, cur.ParentID)
		if perr != nil {
			code := "history_unavailable"
			msg := fmt.Sprintf("parent commit %q could not be read", cur.ParentID)
			if errors.Is(perr, store.ErrNotFound) || os.IsNotExist(perr) {
				code = "missing_revision"
				msg = fmt.Sprintf("parent commit %q is not present in repo %q", cur.ParentID, resolved.Ref.Repo)
			}
			gaps = append(gaps, client.DatasetGap{Code: code, Subject: cur.ParentID, Message: msg})
			truncated = true
			totalKnown = false
			break
		}
		cur = parent
	}
	page := []client.DatasetHistoryCommit{}
	if offset < len(all) {
		end := offset + limit
		if end > len(all) {
			end = len(all)
		}
		page = append(page, all[offset:end]...)
	}
	out := client.DatasetHistory{
		SchemaVersion: client.DatasetPageSchemaVersion,
		Repo:          resolved.Ref.Repo,
		Branch:        dataset.EffectiveBranch(resolved.Ref.Branch),
		Head:          resolved.Ref.Commit,
		Commits:       page,
		Limit:         limit,
		Offset:        offset,
		Truncated:     truncated,
		Gaps:          datasetPageNormalizeGaps(gaps),
	}
	if totalKnown {
		total := len(all)
		out.Total = &total
	}
	if offset+len(page) < len(all) || (truncated && len(page) > 0 && offset+len(page) >= len(all)) {
		out.HasMore = true
	}
	return out, nil
}
