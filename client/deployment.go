package client

// Persistent deployment identity and outcome API.
//
// A project apply that changes control-plane state is identified by an
// idempotency key. The control plane persists the deployment request and its
// terminal outcome (finished, rejected, or aborted) independent of the open
// transaction list, so a retry after a lost response can discover the
// original transaction and result instead of duplicating or compensating it.
//
// The existing transaction methods (StartTransaction, FinishTransaction,
// ListTransactions, InspectTransaction, DeleteTransaction) keep their
// historical behavior; these methods expose the idempotency-keyed deployment
// surface additively.

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
)

// Deployment statuses persisted with a deployment outcome.
const (
	DeploymentStatusOpen     = "open"
	DeploymentStatusFinished = "finished"
	DeploymentStatusRejected = "rejected"
	DeploymentStatusAborted  = "aborted"
)

// DeploymentRequest is the request identity recorded when a deployment
// transaction is opened. Repos are the declared repositories the server
// creates inside the authoritative transaction; RequestHash fingerprints
// the client's desired request so reusing a key for a different request is
// refused rather than silently replaying the wrong deployment.
type DeploymentRequest struct {
	IdempotencyKey string   `json:"idempotencyKey,omitempty"`
	RequestHash    string   `json:"requestHash,omitempty"`
	Project        string   `json:"project,omitempty"`
	Repos          []string `json:"repos,omitempty"`
	// Workspace and Environment optionally bind the deployment's created
	// repositories and pipelines to an explicit workspace environment.
	Workspace   string `json:"workspace,omitempty"`
	Environment string `json:"environment,omitempty"`
}

// DeploymentOp is one applied operation in a deployment outcome.
type DeploymentOp struct {
	Kind     string `json:"kind"` // create | update
	Pipeline string `json:"pipeline"`
	Baseline int    `json:"baseline,omitempty"`
	Version  int    `json:"version,omitempty"`
}

// DeploymentOutcome is the durable record of a deployment operation keyed by
// transaction id and (when supplied) idempotency key. It remains readable
// after the open transaction directory is removed.
type DeploymentOutcome struct {
	ID             string         `json:"id"`
	TransactionID  string         `json:"transactionId,omitempty"`
	IdempotencyKey string         `json:"idempotencyKey,omitempty"`
	RequestHash    string         `json:"requestHash,omitempty"`
	Project        string         `json:"project,omitempty"`
	Workspace      string         `json:"workspace,omitempty"`
	Environment    string         `json:"environment,omitempty"`
	Status         string         `json:"status"`
	Repos          []string       `json:"repos,omitempty"`
	CreatedRepos   []string       `json:"createdRepos,omitempty"`
	Ops            []DeploymentOp `json:"ops,omitempty"`
	Error          string         `json:"error,omitempty"`
	CreatedAt      string         `json:"createdAt,omitempty"`
	UpdatedAt      string         `json:"updatedAt,omitempty"`
	// Idempotent is response-only: true when a duplicate request discovered
	// an existing deployment rather than creating a new one.
	Idempotent bool `json:"idempotent,omitempty"`
}

// OpID returns the deployment's transaction id, tolerating servers that only
// emit one of the two identity fields.
func (o DeploymentOutcome) OpID() string {
	if o.ID != "" {
		return o.ID
	}
	return o.TransactionID
}

// StartDeployment opens an idempotent deployment transaction. A duplicate
// request with the same idempotency key returns the existing deployment
// outcome (including a terminal finished/rejected/aborted status).
func (c *Client) StartDeployment(req DeploymentRequest) (DeploymentOutcome, error) {
	var out DeploymentOutcome
	if err := c.do("POST", "/api/v1/transactions", req, &out); err != nil {
		return DeploymentOutcome{}, err
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	return out, nil
}

// FinishDeployment finishes a deployment transaction and returns its durable
// outcome. Retrying finish on an already finished transaction returns the
// same outcome with Idempotent=true.
func (c *Client) FinishDeployment(tx string) (DeploymentOutcome, error) {
	var out DeploymentOutcome
	if err := c.do("POST", "/api/v1/transactions/"+url.PathEscape(tx)+"/finish", nil, &out); err != nil {
		return DeploymentOutcome{}, err
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	return out, nil
}

// GetDeployment retrieves a durable deployment outcome by idempotency key.
// A missing deployment is an *Error with status 404.
func (c *Client) GetDeployment(key string) (DeploymentOutcome, error) {
	var out DeploymentOutcome
	if err := c.do("GET", "/api/v1/deployments/"+url.PathEscape(key), nil, &out); err != nil {
		return DeploymentOutcome{}, err
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	return out, nil
}

// GetTransactionOutcome retrieves the durable outcome for a transaction id.
// It remains available after the transaction leaves the open transaction
// list. A missing outcome is an *Error with status 404.
func (c *Client) GetTransactionOutcome(tx string) (DeploymentOutcome, error) {
	var out DeploymentOutcome
	if err := c.do("GET", "/api/v1/transactions/"+url.PathEscape(tx)+"/outcome", nil, &out); err != nil {
		return DeploymentOutcome{}, err
	}
	if out.TransactionID == "" {
		out.TransactionID = out.ID
	}
	return out, nil
}

// IsDefiniteRejection reports whether err is a definitive HTTP refusal from
// the control plane: the server understood the request and did not apply it
// (a 4xx response). Callers may safely compensate state they created for the
// attempt. Connection failures, EOF, timeouts, and 5xx responses are not
// definite: the outcome is unknown and must be reconciled by outcome lookup
// or idempotency-key retry before any compensating deletion.
func IsDefiniteRejection(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Status >= 400 && apiErr.Status < 500
	}
	return false
}

// IsAmbiguousCompletion reports whether err leaves the server-side outcome
// unknown: connection loss/EOF/timeout, transport errors, or a 5xx response
// after which the request may still have committed.
func IsAmbiguousCompletion(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *Error
	if errors.As(err, &apiErr) {
		return apiErr.Status >= 500
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNABORTED) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"eof", "connection reset", "broken pipe", "connection refused",
		"connection aborted", "server closed", "timeout", "unexpected end of json",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// IsNotFound reports whether err is a control-plane 404 response.
func IsNotFound(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Status == 404
}
