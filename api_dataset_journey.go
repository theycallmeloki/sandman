package main

// Read-only dataset investigation journey aggregation. GET
// /api/v1/datasets/journey composes the existing overview, diff, lineage,
// quality, revision-comparison, promotion-plan, provenance, job/recovery,
// and explain derivations into one deterministic nine-stage document. It
// never mutates control-plane state, never fabricates a passing stage, and
// reports explicit closed statuses, counts, reasons, gaps, evidence
// targets, and console links. See docs/reference/dataset-page-api.md.

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"sandman/client"
)

const (
	journeyDefaultMaxFiles = 50
	journeyDefaultMaxRows  = 500
	journeyDefaultMaxBytes = 1048576
)

type journeyParams struct {
	repo              string
	ref               string
	base              string
	destination       string
	job               string
	pipeline          string
	jobsLimit         int
	evaluationsLimit  int
	maxFiles          int
	maxRows           int
	maxBytes          int
	snapshot          string
	destinationCommit string
	// connectionAddr is the effective control-plane address supplied by the
	// CLI/browser connection (request Host), never credentials.
	connectionAddr string
	// dashboardOrigin is the sanitized http(s) origin derived from the request
	// connection when known; it is used only to render absolute copyable
	// investigation links and never includes credentials.
	dashboardOrigin string
}

// journeyStageDefinition is the single stage identity/order model for the
// fixed nine-stage investigation. Historical marks the stages included in the
// immutable findings snapshot (dataset through comparison); promotion and
// recovery remain live observations. Summary marks the stage summaries joined
// into the concise whatHappened clause.
type journeyStageDefinition struct {
	Key        string
	Order      int
	Label      string
	Historical bool
	Summary    bool
}

var journeyStageDefinitions = []journeyStageDefinition{
	{Key: client.DatasetJourneyStageDataset, Order: 1, Label: "Dataset", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageRevision, Order: 2, Label: "Revision", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageJob, Order: 3, Label: "Producing job", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageInputs, Order: 4, Label: "Input revisions", Historical: true},
	{Key: client.DatasetJourneyStagePipeline, Order: 5, Label: "Pipeline definition", Historical: true},
	{Key: client.DatasetJourneyStageQuality, Order: 6, Label: "Quality assessment", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageComparison, Order: 7, Label: "Comparison", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStagePromotion, Order: 8, Label: "Promotion eligibility"},
	{Key: client.DatasetJourneyStageRecoveryRollback, Order: 9, Label: "Recovery and rollback"},
}

func journeyStageDefinitionFor(key string) (journeyStageDefinition, bool) {
	for _, def := range journeyStageDefinitions {
		if def.Key == key {
			return def, true
		}
	}
	return journeyStageDefinition{}, false
}

func journeyHistoricalStageDefinitions() []journeyStageDefinition {
	out := make([]journeyStageDefinition, 0, len(journeyStageDefinitions))
	for _, def := range journeyStageDefinitions {
		if def.Historical {
			out = append(out, def)
		}
	}
	return out
}

func journeySummaryStageDefinitions() []journeyStageDefinition {
	out := make([]journeyStageDefinition, 0, len(journeyStageDefinitions))
	for _, def := range journeyStageDefinitions {
		if def.Summary {
			out = append(out, def)
		}
	}
	return out
}

// journeyConnectionAddr sanitizes the connection address supplied by the
// caller (HTTP Host) into a credential-free --addr value. Any userinfo, path,
// query, fragment, or whitespace is rejected so credentials can never enter a
// generated CLI command.
// journeyDashboardOrigin derives the credential-free dashboard origin from the
// request when the Host is a safe address. The dashboard is served on the same
// port as the API, so the request scheme/host identify it; an unsafe or empty
// Host returns "" so the incident summary keeps the relative route and
// reproducible CLI command fallback.
func journeyDashboardOrigin(r *http.Request) string {
	if r == nil {
		return ""
	}
	addr := journeyConnectionAddr(r.Host)
	if addr == "" {
		return ""
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + addr
}

func journeyConnectionAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 255 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune(".-:[]_", r)) {
			return ""
		}
	}
	return s
}

func (d *daemon) registerJourneyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/journey", d.instrument("datasets.journey", hErr(d.datasetJourneyH)))
}

func (d *daemon) datasetJourneyH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := datasetQueryLimit(q, "jobsLimit", datasetOverviewDefaultJobsLimit, datasetOverviewMaxJobsLimit)
	if err != nil {
		return err
	}
	evaluationsLimit, err := datasetQueryLimit(q, "evaluationsLimit", datasetOverviewDefaultEvaluationsLimit, datasetOverviewMaxEvaluationsLimit)
	if err != nil {
		return err
	}
	maxFiles, err := datasetQueryLimit(q, "maxFiles", journeyDefaultMaxFiles, profileMaxMaxFiles)
	if err != nil {
		return err
	}
	maxRows, err := datasetQueryLimit(q, "maxRows", journeyDefaultMaxRows, profileMaxMaxRows)
	if err != nil {
		return err
	}
	maxBytes, err := datasetQueryLimit(q, "maxBytes", journeyDefaultMaxBytes, profileMaxMaxBytes)
	if err != nil {
		return err
	}
	out, err := d.datasetJourney(journeyParams{
		repo:              repo,
		ref:               ref,
		base:              strings.TrimSpace(q.Get("base")),
		destination:       strings.TrimSpace(q.Get("destination")),
		job:               strings.TrimSpace(q.Get("job")),
		pipeline:          strings.TrimSpace(q.Get("pipeline")),
		jobsLimit:         jobsLimit,
		evaluationsLimit:  evaluationsLimit,
		maxFiles:          maxFiles,
		maxRows:           maxRows,
		maxBytes:          maxBytes,
		snapshot:          strings.TrimSpace(q.Get("snapshot")),
		destinationCommit: strings.TrimSpace(q.Get("destinationCommit")),
		connectionAddr:    journeyConnectionAddr(r.Host),
		dashboardOrigin:   journeyDashboardOrigin(r),
	})
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func journeyShortID(id string) string {
	if len(id) <= 10 {
		return id
	}
	return id[:4] + "…" + id[len(id)-4:]
}

func journeyDatasetHash(repo, ref, tab string, query url.Values) string {
	href := "#/datasets/" + url.PathEscape(repo) + "/" + url.PathEscape(ref) + "/" + tab
	if len(query) > 0 {
		href += "?" + query.Encode()
	}
	return href
}

func journeyJobHash(pipeline, jobID string, query url.Values) string {
	href := "#/pipelines/" + url.PathEscape(pipeline) + "/jobs/" + url.PathEscape(jobID)
	if len(query) > 0 {
		href += "?" + query.Encode()
	}
	return href
}

func journeyDatumHash(pipeline, jobID, datumID string) string {
	return "#/pipelines/" + url.PathEscape(pipeline) + "/jobs/" + url.PathEscape(jobID) + "/datums/" + url.PathEscape(datumID)
}

func journeyPipelineHash(name string) string {
	return "#/pipelines/" + url.PathEscape(name)
}

func journeyTarget(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func journeyEvidence(kind, id, target string) client.DatasetJourneyEvidence {
	return client.DatasetJourneyEvidence{Kind: kind, ID: id, Target: target}
}

func journeyLink(rel, label, href string) client.DatasetJourneyLink {
	return client.DatasetJourneyLink{Rel: rel, Label: label, Href: href}
}

// journeySnapshotLabel marks a revision-specific navigation action as pinned
// to the immutable resolved commit so it is visibly distinct from live-branch
// navigation.
func journeySnapshotLabel(label, commit string) string {
	return label + " (commit " + journeyShortID(commit) + ")"
}

// journeyLiveLabel marks an explicitly live mutable-branch navigation action.
func journeyLiveLabel(label, repo, ref string) string {
	if repo == "" {
		return label + " (live)"
	}
	return label + " (live " + repo + "@" + ref + ")"
}

// journeySnapshotLink builds a commit-pinned console link.
func journeySnapshotLink(rel, label, repo, commit, tab string, query url.Values) client.DatasetJourneyLink {
	return client.DatasetJourneyLink{
		Rel:    rel,
		Label:  journeySnapshotLabel(label, commit),
		Href:   journeyDatasetHash(repo, commit, tab, query),
		Mode:   client.DatasetJourneyLinkModeSnapshot,
		Commit: commit,
	}
}

// journeyLiveLink builds an explicitly labelled live-branch console link.
func journeyLiveLink(rel, label, repo, ref, tab string, query url.Values) client.DatasetJourneyLink {
	return client.DatasetJourneyLink{
		Rel:   rel,
		Label: journeyLiveLabel(label, repo, ref),
		Href:  journeyDatasetHash(repo, ref, tab, query),
		Mode:  client.DatasetJourneyLinkModeLive,
	}
}

func newJourneyStage(key string) client.DatasetJourneyStage {
	def, ok := journeyStageDefinitionFor(key)
	if !ok {
		panic("unknown journey stage: " + key)
	}
	return client.DatasetJourneyStage{
		Key:      def.Key,
		Order:    def.Order,
		Label:    def.Label,
		Counts:   map[string]int64{},
		Reasons:  []client.DatasetJourneyReason{},
		Gaps:     []client.DatasetGap{},
		Evidence: []client.DatasetJourneyEvidence{},
		Links:    []client.DatasetJourneyLink{},
	}
}

// journeyStageByKey returns the finalized stage with key from out.
func journeyStageByKey(view *client.DatasetJourney, key string) *client.DatasetJourneyStage {
	if view == nil {
		return nil
	}
	for i := range view.Stages {
		if view.Stages[i].Key == key {
			return &view.Stages[i]
		}
	}
	return nil
}

func journeyAddReason(stage *client.DatasetJourneyStage, code string, blocking bool, message string) {
	stage.Reasons = append(stage.Reasons, client.DatasetJourneyReason{Code: code, Blocking: blocking, Message: message})
}

func journeyAddGap(stage *client.DatasetJourneyStage, code, subject, message string) {
	stage.Gaps = append(stage.Gaps, client.DatasetGap{Code: code, Subject: subject, Message: message})
}

func journeySortDedupeEvidence(in []client.DatasetJourneyEvidence) []client.DatasetJourneyEvidence {
	seen := map[string]bool{}
	out := make([]client.DatasetJourneyEvidence, 0, len(in))
	for _, e := range in {
		k := e.Kind + "\x00" + e.ID + "\x00" + e.Target
		if e.Kind == "" || e.ID == "" || e.Target == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func journeyFinalizeStage(stage *client.DatasetJourneyStage, declared string) client.DatasetJourneyStage {
	if stage.Counts == nil {
		stage.Counts = map[string]int64{}
	}
	if stage.Reasons == nil {
		stage.Reasons = []client.DatasetJourneyReason{}
	}
	sort.SliceStable(stage.Reasons, func(i, j int) bool {
		if stage.Reasons[i].Code != stage.Reasons[j].Code {
			return stage.Reasons[i].Code < stage.Reasons[j].Code
		}
		if stage.Reasons[i].Blocking != stage.Reasons[j].Blocking {
			return stage.Reasons[i].Blocking
		}
		return stage.Reasons[i].Message < stage.Reasons[j].Message
	})
	gaps := make([]client.DatasetGap, 0, len(stage.Gaps))
	seenGaps := map[string]bool{}
	for _, g := range stage.Gaps {
		k := g.Code + "\x00" + g.Subject + "\x00" + g.Message
		if g.Code == "" || seenGaps[k] {
			continue
		}
		seenGaps[k] = true
		gaps = append(gaps, g)
	}
	stage.Gaps = datasetPageNormalizeGaps(gaps)
	stage.Evidence = journeySortDedupeEvidence(stage.Evidence)
	if stage.Links == nil {
		stage.Links = []client.DatasetJourneyLink{}
	}
	sort.SliceStable(stage.Links, func(i, j int) bool {
		if stage.Links[i].Rel != stage.Links[j].Rel {
			return stage.Links[i].Rel < stage.Links[j].Rel
		}
		if stage.Links[i].Href != stage.Links[j].Href {
			return stage.Links[i].Href < stage.Links[j].Href
		}
		return stage.Links[i].Label < stage.Links[j].Label
	})
	hasBlocking := false
	hasAttention := false
	for _, r := range stage.Reasons {
		if r.Blocking {
			hasBlocking = true
		} else {
			hasAttention = true
		}
	}
	status := declared
	switch {
	case declared == client.DatasetJourneyStatusBlocked || hasBlocking:
		status = client.DatasetJourneyStatusBlocked
	case len(stage.Gaps) > 0 || stage.Truncated:
		status = client.DatasetJourneyStatusUnknown
	case declared == client.DatasetJourneyStatusNotApplicable:
		status = client.DatasetJourneyStatusNotApplicable
	case declared == client.DatasetJourneyStatusUnknown:
		status = client.DatasetJourneyStatusUnknown
	case hasAttention || declared == client.DatasetJourneyStatusAttention:
		status = client.DatasetJourneyStatusAttention
	default:
		status = client.DatasetJourneyStatusOK
	}
	stage.Status = status
	return *stage
}

type journeyProducer struct {
	job  *client.PromotionProducerJob
	rec  *jobRec
	load bool
}

func (d *daemon) datasetJourney(p journeyParams) (client.DatasetJourney, error) {
	ctx, err := d.resolveJourneyContext(p)
	if err != nil {
		return client.DatasetJourney{}, err
	}
	state, err := d.buildJourneyState(ctx, p)
	if err != nil {
		return client.DatasetJourney{}, err
	}

	out := client.DatasetJourney{
		SchemaVersion: client.DatasetJourneySchemaVersion,
		Requested: &client.DatasetJourneyRequest{
			Repo:        ctx.Requested.Repo,
			Ref:         ctx.Requested.Ref,
			Base:        ctx.Requested.Base,
			Destination: ctx.Requested.Destination,
			Job:         ctx.Requested.Job,
			Pipeline:    ctx.Requested.Pipeline,
		},
		Subject: state.resolved.Ref,
		Focus:   state.focus,
		Stages:  make([]client.DatasetJourneyStage, 0, 9),
		Gaps:    []client.DatasetGap{},
	}
	if ctx.Base != nil {
		baseCopy := ctx.Base.Ref
		out.Base = &baseCopy
	}
	out.BaseRelationship = journeyBaseRelationshipFor(ctx)
	if state.dest.Raw != "" {
		dest := &client.DatasetJourneyDestination{
			Repo: state.dest.Repo,
			Ref:  state.dest.Raw,
		}
		if state.dest.Plan != nil {
			dest.Ref = state.dest.Plan.Ref
			dest.Commit = state.dest.Plan.ExpectedDestinationHead
		}
		out.Destination = dest
	}

	out.Stages = append(out.Stages,
		state.datasetStage(),
		state.revisionStage(),
		state.jobStage(),
		state.inputsStage(),
		state.pipelineStage(),
		state.qualityStage(),
		state.comparisonStage(),
		state.promotionStage(),
		state.recoveryStage(),
	)

	pinnedSnapshot := journeyFindingsSnapshot(&out, state.limits)
	state.observeJourneyHeads(&out)
	out.Navigation = journeyNavigationIdentity(ctx, state, &out)
	finalizeJourneyRollup(&out)
	qualityOutcome := ""
	if state.qerr == nil {
		qualityOutcome = state.qualityDoc.Outcome
	}
	summary := journeySummaryFor(&out, qualityOutcome, journeySummaryFactsForCompare(state.compare))
	out.Summary = &summary
	out.Reproducible = journeyReproducibleFor(ctx, state, &out, pinnedSnapshot, p.snapshot, p.destinationCommit)
	out.IncidentSummary = journeyIncidentSummaryFor(&out, p.dashboardOrigin)
	return out, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func failedProducerContains(list []journeyProducer, jobID string) bool {
	for _, pr := range list {
		if pr.job != nil && pr.job.JobID == jobID {
			return true
		}
	}
	return false
}

// journeyNavigationIdentity projects the immutable resolved snapshot and the
// separate live head observations into the explicit navigation identity
// model. Snapshot links use SubjectCommit/ComparisonBaseCommit; live links and
// observations use CurrentHead/PromotionDestinationHead.
func journeyNavigationIdentity(ctx journeyResolvedContext, state *journeyState, out *client.DatasetJourney) *client.DatasetJourneyNavigation {
	if state == nil {
		return nil
	}
	resolved := state.resolved
	nav := &client.DatasetJourneyNavigation{
		RequestedRepo:        ctx.Requested.Repo,
		RequestedRef:         ctx.Requested.Ref,
		RequestedBase:        ctx.Requested.Base,
		RequestedDestination: ctx.Requested.Destination,
		SubjectRef:           resolved.Ref.Ref,
		SubjectCommit:        resolved.Ref.Commit,
	}
	if resolved.Ref.Kind == "branch" {
		nav.CurrentBranch = datasetEffectiveBranch(resolved.Ref.Branch)
	}
	if out != nil && out.Observed != nil && out.Observed.SubjectHead != nil {
		head := out.Observed.SubjectHead
		nav.CurrentHeadAvailable = head.Available
		if head.Available {
			nav.CurrentHead = head.Commit
		}
	}
	if ctx.Base != nil {
		nav.ComparisonBaseRef = ctx.Base.Ref.Ref
		nav.ComparisonBaseCommit = ctx.Base.Ref.Commit
	}
	if state.dest.Raw != "" {
		nav.PromotionDestination = state.dest.Raw
		if state.dest.Plan != nil {
			nav.PromotionDestinationCommit = state.dest.Plan.ExpectedDestinationHead
		}
	}
	if out != nil && out.Observed != nil && out.Observed.DestinationHead != nil {
		head := out.Observed.DestinationHead
		nav.PromotionDestinationHeadAvailable = head.Available
		if head.Available {
			nav.PromotionDestinationHead = head.Commit
		}
	}
	return nav
}
