package project

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"sandman/client"
)

// deploymentApplyClient is the additive control-plane surface used when the
// daemon supports server-owned transaction repositories and durable
// deployment outcomes. *client.Client implements it; older test fakes that
// only implement ApplyClient keep the legacy path.
type deploymentApplyClient interface {
	ApplyClient
	StartDeployment(req client.DeploymentRequest) (client.DeploymentOutcome, error)
	FinishDeployment(tx string) (client.DeploymentOutcome, error)
	GetDeployment(key string) (client.DeploymentOutcome, error)
	GetTransactionOutcome(tx string) (client.DeploymentOutcome, error)
	InspectTransaction(tx string) (client.Transaction, error)
}

// DeploymentOutcomeError reports a deployment recorded by the control plane
// as rejected or aborted. It is a definite non-success outcome: retrying the
// same idempotency key returns the same result rather than re-applying.
type DeploymentOutcomeError struct {
	TransactionID  string
	IdempotencyKey string
	Status         string
	Detail         string
}

func (e *DeploymentOutcomeError) Error() string {
	detail := e.Detail
	if detail == "" {
		detail = "deployment did not complete"
	}
	id := e.TransactionID
	if id == "" {
		id = "(unknown)"
	}
	return fmt.Sprintf("deployment %s %s: %s", id, e.Status, detail)
}

func deploymentOutcomeError(out *client.DeploymentOutcome, key string) error {
	if out == nil {
		return fmt.Errorf("deployment %s did not complete", key)
	}
	k := out.IdempotencyKey
	if k == "" {
		k = key
	}
	return &DeploymentOutcomeError{
		TransactionID:  out.OpID(),
		IdempotencyKey: k,
		Status:         out.Status,
		Detail:         out.Error,
	}
}

func generateIdempotencyKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate idempotency key: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// deploymentRequestHash fingerprints the desired project request so the
// server can refuse to replay one idempotency key for a different definition.
// It hashes the full desired pipeline set and the project's declared
// repositories, not the live-derived NewRepos set: a retry after a
// successful apply sees NewRepos empty while it is still the same request.
func deploymentRequestHash(p *Project, specs []client.Pipeline, opts ApplyOptions) string {
	sortedSpecs := make([]client.Pipeline, len(specs))
	for i, spec := range specs {
		sortedSpecs[i] = normalizePipelineSpec(spec)
	}
	sort.Slice(sortedSpecs, func(i, j int) bool { return sortedSpecs[i].Name < sortedSpecs[j].Name })
	repos := make([]string, 0, len(p.Repos))
	for _, repo := range p.Repos {
		repos = append(repos, repo.Name)
	}
	sort.Strings(repos)
	payload := struct {
		Project     string            `json:"project"`
		Specs       []client.Pipeline `json:"specs"`
		Repos       []string          `json:"repos"`
		Workspace   string            `json:"workspace,omitempty"`
		Environment string            `json:"environment,omitempty"`
	}{Project: p.Name, Specs: sortedSpecs, Repos: repos, Workspace: opts.Workspace, Environment: opts.Environment}
	sum := sha256.Sum256([]byte(canonicalJSON(payload)))
	return hex.EncodeToString(sum[:])
}

func freshApplyResult(plan *Plan, p *Project, key, txID string, newRepos []string, changed []PipelineChange, replayed bool) *ApplyResult {
	res := &ApplyResult{
		File:             plan.File,
		Project:          p.Name,
		CreatedRepos:     append([]string{}, newRepos...),
		CreatedPipelines: []PipelineChange{},
		UpdatedPipelines: []PipelineChange{},
		TransactionID:    txID,
		IdempotencyKey:   key,
		Replayed:         replayed,
	}
	sort.Strings(res.CreatedRepos)
	for _, ch := range changed {
		if ch.Action == ActionCreate {
			res.CreatedPipelines = append(res.CreatedPipelines, ch)
		} else {
			res.UpdatedPipelines = append(res.UpdatedPipelines, ch)
		}
	}
	return res
}

func applyResultFromOutcome(out *client.DeploymentOutcome, p *Project, plan *Plan, key string, replayed bool) *ApplyResult {
	projectName := out.Project
	if projectName == "" {
		projectName = p.Name
	}
	outKey := out.IdempotencyKey
	if outKey == "" {
		outKey = key
	}
	res := &ApplyResult{
		File:             plan.File,
		Project:          projectName,
		CreatedRepos:     append([]string{}, out.CreatedRepos...),
		CreatedPipelines: []PipelineChange{},
		UpdatedPipelines: []PipelineChange{},
		TransactionID:    out.OpID(),
		IdempotencyKey:   outKey,
		Replayed:         replayed,
	}
	for _, op := range out.Ops {
		switch op.Kind {
		case "create":
			v := op.Version
			if v == 0 {
				v = 1
			}
			res.CreatedPipelines = append(res.CreatedPipelines, PipelineChange{Name: op.Pipeline, Action: ActionCreate, Version: v})
		case "update":
			v := op.Version
			if v == 0 {
				v = op.Baseline + 1
			}
			res.UpdatedPipelines = append(res.UpdatedPipelines, PipelineChange{
				Name:           op.Pipeline,
				Action:         ActionUpdate,
				CurrentVersion: op.Baseline,
				Version:        v,
			})
		}
	}
	return res
}

func reconcileDeploymentOutcome(c deploymentApplyClient, key, txID string) (*client.DeploymentOutcome, error) {
	out, err := c.GetTransactionOutcome(txID)
	if err == nil {
		return &out, nil
	}
	if key != "" {
		out2, err2 := c.GetDeployment(key)
		if err2 == nil {
			return &out2, nil
		}
		if !client.IsNotFound(err2) {
			return nil, err2
		}
	}
	return nil, err
}

func applyPlanDeployment(c deploymentApplyClient, p *Project, plan *Plan, opts ApplyOptions) (*ApplyResult, error) {
	specs, err := p.ClientPipelines()
	if err != nil {
		return nil, err
	}
	desired := make(map[string]client.Pipeline, len(specs))
	for _, spec := range specs {
		desired[spec.Name] = spec
	}
	newRepos := append([]string(nil), plan.NewRepos...)
	sort.Strings(newRepos)

	key := opts.IdempotencyKey
	explicitKey := key != ""
	if key == "" {
		key, err = generateIdempotencyKey()
		if err != nil {
			return nil, fmt.Errorf("apply: %w", err)
		}
	}
	requestHash := deploymentRequestHash(p, specs, opts)

	// A retry with an explicit idempotency key discovers a terminal outcome
	// before any live-state drift/secret checks: the deployment already
	// completed, so reporting the original result must not be blocked by
	// state that moved after it.
	if explicitKey {
		out, gerr := c.GetDeployment(key)
		if gerr == nil {
			if out.Project != "" && out.Project != p.Name {
				return nil, fmt.Errorf("apply: idempotency key %q was already used for project %q, not %q", key, out.Project, p.Name)
			}
			if out.RequestHash != "" && out.RequestHash != requestHash {
				return nil, fmt.Errorf("apply: idempotency key %q was already used for a different deployment request", key)
			}
			switch out.Status {
			case client.DeploymentStatusFinished:
				return applyResultFromOutcome(&out, p, plan, key, true), nil
			case client.DeploymentStatusRejected, client.DeploymentStatusAborted:
				return nil, deploymentOutcomeError(&out, key)
			case client.DeploymentStatusOpen, "":
				// An open deployment is resumed through StartDeployment below.
			default:
				return nil, fmt.Errorf("apply: deployment %s has unknown status %q", out.OpID(), out.Status)
			}
		} else if !client.IsNotFound(gerr) {
			return nil, fmt.Errorf("apply: lookup deployment %s: %w", key, gerr)
		}
	}

	st, err := fetchState(c)
	if err != nil {
		return nil, fmt.Errorf("apply: %w", err)
	}
	if err := verifyPreconditions(p, plan, st); err != nil {
		return nil, err
	}

	result := &ApplyResult{
		File:             plan.File,
		Project:          p.Name,
		CreatedRepos:     []string{},
		CreatedPipelines: []PipelineChange{},
		UpdatedPipelines: []PipelineChange{},
		IdempotencyKey:   key,
	}

	var changed []PipelineChange
	for _, ch := range plan.Pipelines {
		if ch.Action == ActionCreate || ch.Action == ActionUpdate {
			changed = append(changed, ch)
		}
	}
	if len(changed) == 0 && len(newRepos) == 0 {
		result.NoChanges = true
		result.IdempotencyKey = ""
		return result, nil
	}

	startOut, err := c.StartDeployment(client.DeploymentRequest{
		IdempotencyKey: key,
		RequestHash:    requestHash,
		Project:        p.Name,
		Repos:          newRepos,
		Workspace:      opts.Workspace,
		Environment:    opts.Environment,
	})
	if err != nil {
		if client.IsDefiniteRejection(err) {
			return nil, fmt.Errorf("apply: start deployment %s: %w", key, err)
		}
		// The start response may have been lost after the server recorded
		// the deployment: reconcile by idempotency key before deciding.
		out2, lerr := c.GetDeployment(key)
		if lerr != nil {
			if client.IsNotFound(lerr) {
				return nil, fmt.Errorf("apply: start deployment %s: %w (no deployment outcome found; retry with the same idempotency key)", key, err)
			}
			return nil, fmt.Errorf("apply: start deployment %s: %w (outcome lookup: %v; retry with the same idempotency key)", key, err, lerr)
		}
		startOut = out2
	}
	if startOut.Project != "" && startOut.Project != p.Name {
		return nil, fmt.Errorf("apply: idempotency key %q was already used for project %q, not %q", key, startOut.Project, p.Name)
	}
	if startOut.RequestHash != "" && startOut.RequestHash != requestHash {
		return nil, fmt.Errorf("apply: idempotency key %q was already used for a different deployment request", key)
	}
	switch startOut.Status {
	case client.DeploymentStatusFinished:
		return applyResultFromOutcome(&startOut, p, plan, key, true), nil
	case client.DeploymentStatusRejected, client.DeploymentStatusAborted:
		return nil, deploymentOutcomeError(&startOut, key)
	case client.DeploymentStatusOpen, "":
	default:
		return nil, fmt.Errorf("apply: deployment %s has unknown status %q", startOut.OpID(), startOut.Status)
	}
	txID := startOut.OpID()
	if txID == "" {
		return nil, fmt.Errorf("apply: control plane returned a deployment without a transaction id")
	}
	existingOpen := startOut.Idempotent

	// A duplicate request may find its own still-open transaction: verify
	// its staged operations match this desired definition and stage only
	// the missing ones, so a lost staging response is recoverable without
	// duplicating an operation.
	staged := map[string]bool{}
	if existingOpen {
		tx, ierr := c.InspectTransaction(txID)
		if ierr != nil {
			if out2, rerr := reconcileDeploymentOutcome(c, key, txID); rerr == nil {
				switch out2.Status {
				case client.DeploymentStatusFinished:
					return applyResultFromOutcome(out2, p, plan, key, true), nil
				case client.DeploymentStatusRejected, client.DeploymentStatusAborted:
					return nil, deploymentOutcomeError(out2, key)
				}
			}
			return nil, fmt.Errorf("apply: inspect open deployment transaction %s: %w", txID, ierr)
		}
		desiredKind := make(map[string]string, len(changed))
		for _, ch := range changed {
			kind := "create"
			if ch.Action == ActionUpdate {
				kind = "update"
			}
			desiredKind[ch.Name] = kind
		}
		for _, op := range tx.Ops {
			kind, ok := desiredKind[op.Pipeline]
			if !ok || kind != op.Kind || staged[op.Pipeline] {
				return nil, fmt.Errorf("apply: idempotency key %q is already attached to open transaction %s with different staged operations", key, txID)
			}
			staged[op.Pipeline] = true
		}
	}

	stageFail := func(stageErr error, name string) error {
		aerr := abortTransaction(c, txID)
		if aerr != nil {
			return fmt.Errorf("apply: stage pipeline %q: %w (abort transaction %s: %v)", name, stageErr, txID, aerr)
		}
		return fmt.Errorf("apply: stage pipeline %q: %w", name, stageErr)
	}
	for _, ch := range changed {
		if staged[ch.Name] {
			continue
		}
		spec, ok := desired[ch.Name]
		if !ok {
			rbErr := abortTransaction(c, txID)
			if rbErr != nil {
				return nil, fmt.Errorf("apply: resolved pipeline %q missing (rollback: %v)", ch.Name, rbErr)
			}
			return nil, fmt.Errorf("apply: resolved pipeline %q missing", ch.Name)
		}
		spec.Update = ch.Action == ActionUpdate
		if err := c.CreatePipelineTx(spec, txID); err != nil {
			// An ambiguous staging response may have been staged server-side.
			// Leave the open deployment for a same-key retry to inspect and
			// complete instead of aborting it on an unknown outcome.
			if client.IsAmbiguousCompletion(err) || client.IsNotFound(err) {
				return nil, fmt.Errorf("apply: stage pipeline %q: %w (staging outcome unknown; no repositories were created — retry with the same idempotency key %q)", ch.Name, err, key)
			}
			return nil, stageFail(err, ch.Name)
		}
	}

	// Re-check preconditions after staging. A concurrent change before an
	// update was staged would have been captured as the server's baseline,
	// so it must be detected here; changes after staging are caught by the
	// server's transaction baseline at finish.
	stAfter, err := fetchState(c)
	if err != nil {
		if client.IsAmbiguousCompletion(err) || client.IsNotFound(err) {
			return nil, fmt.Errorf("apply: re-read state after staging: %w (outcome unknown; no repositories were created — retry with the same idempotency key %q)", err, key)
		}
		rbErr := abortTransaction(c, txID)
		if rbErr != nil {
			return nil, fmt.Errorf("apply: re-read state after staging: %w (recovery: %v)", err, rbErr)
		}
		return nil, fmt.Errorf("apply: re-read state after staging: %w", err)
	}
	if err := verifyPreconditions(p, plan, stAfter); err != nil {
		rbErr := abortTransaction(c, txID)
		if rbErr != nil {
			return nil, fmt.Errorf("apply: %w (recovery: %v)", err, rbErr)
		}
		return nil, err
	}

	out, err := c.FinishDeployment(txID)
	if err == nil {
		if out.ID == "" {
			out.ID = txID
		}
		if out.TransactionID == "" {
			out.TransactionID = txID
		}
		if out.Status == "" {
			out.Status = client.DeploymentStatusFinished
		}
		switch out.Status {
		case client.DeploymentStatusFinished:
			return freshApplyResult(plan, p, key, out.OpID(), newRepos, changed, out.Idempotent || existingOpen), nil
		case client.DeploymentStatusRejected, client.DeploymentStatusAborted:
			return nil, deploymentOutcomeError(&out, key)
		default:
			return nil, fmt.Errorf("apply: finish deployment %s: unexpected status %q", txID, out.Status)
		}
	}

	// Definite rejection (4xx or a non-transport refusal): the server did not
	// apply the transaction and its rollback already removed server-created
	// repositories. Abort the retained open transaction and surface the
	// refusal. A 404 is not treated as definite here because a repeated
	// finish of a completed transaction can return it on older servers; it
	// goes through outcome reconciliation below.
	if !client.IsNotFound(err) && !client.IsAmbiguousCompletion(err) {
		aerr := abortTransaction(c, txID)
		if aerr != nil {
			return nil, fmt.Errorf("apply: finish deployment %s: %w (abort transaction: %v)", txID, err, aerr)
		}
		return nil, fmt.Errorf("apply: finish deployment %s: %w", txID, err)
	}

	// Unknown completion (EOF, connection loss, timeout, 5xx, or 404):
	// reconcile by transaction id / idempotency key before any compensation.
	// Repositories are never deleted on an ambiguous outcome.
	rout, rerr := reconcileDeploymentOutcome(c, key, txID)
	if rerr == nil {
		switch rout.Status {
		case client.DeploymentStatusFinished:
			return applyResultFromOutcome(rout, p, plan, key, true), nil
		case client.DeploymentStatusRejected, client.DeploymentStatusAborted:
			// The server recorded a definite rejection and rolled back its
			// own repository creates; clean up the retained open
			// transaction without deleting repositories.
			_ = abortTransaction(c, txID)
			return nil, deploymentOutcomeError(rout, key)
		case client.DeploymentStatusOpen, "":
			return nil, fmt.Errorf("apply: finish deployment %s: %w (deployment %s is still open; retry with the same idempotency key; no repositories were deleted)", txID, err, key)
		default:
			return nil, fmt.Errorf("apply: finish deployment %s: %w (deployment %s has unknown status %q; retry with the same idempotency key)", txID, err, key, rout.Status)
		}
	}
	if client.IsNotFound(rerr) {
		return nil, fmt.Errorf("apply: finish deployment %s: %w (deployment outcome not found for transaction %s or idempotency key %q; no repositories were deleted — retry with the same idempotency key)", txID, err, txID, key)
	}
	return nil, fmt.Errorf("apply: finish deployment %s: %w (outcome lookup failed: %v; no repositories were deleted — retry with the same idempotency key %q)", txID, err, rerr, key)
}
