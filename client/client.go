// Package client is the black-box interface to Sandman's HTTP API.
//
// It is the executable contract of the behaviour specification: the
// conformance tests drive the system through this client, and the sandman
// CLI will wrap the same surface. Nothing here assumes an implementation.
//
// Execution-environment conventions (stated as contracts, used by tests):
//
//   - For each pipeline input, the job receives an environment variable named
//     after the input (its name, defaulting to the repository name) whose
//     value is the absolute path to that input's data directory.
//     The name must be a valid shell identifier ([A-Za-z_][A-Za-z0-9_]*),
//     because it is used verbatim as an environment variable name.
//   - The job receives <NAME>_COMMIT = id of the input revision, OUT = path
//     to the output directory, JOB_ID = job id, OUTPUT_COMMIT = output
//     commit id. These four names are reserved: a custom
//     environment variable may not shadow them. The output directory name
//     "out" is reserved and cannot be used as an input name.
//   - A pipeline with no command and no stdin runs a default entry point
//     that copies every input file to the output unchanged. A
//     pipeline with no command but with stdin is accepted at creation and
//     transitions to the failure state.
//   - An input's glob is required at creation and selects
//     which files of the input revision the job sees.
//   - A commit finished with the empty flag is explicitly empty: parent
//     content is not readable through it, even at the branch head.
//   - A pipeline created after its input history exists processes the
//     branch head once, in one output commit; it does not
//     replay older history. A stopped pipeline ignores new commits; on
//     start it processes the backlog of commits finished while stopped.
//   - Writing a file into an open commit at a path already written in that
//     same commit is rejected. Copying into a path that already
//     exists in the commit's view (including ancestors) is rejected. Jobs
//     are exempt: they upload into fresh output commits.
//   - Job inspection accepts a job id or an output commit id.
//     Job listing filters by pipeline, by produced output commit, and by an
//     inclusive set of states; a full listing additionally carries each
//     job's transform and input spec.
//   - Tags are durable global names bound to file content: put, get, and
//     list round-trip bytes exactly.
package client

import (
	"net/http"
	"time"
)

// Client speaks Sandman's HTTP API.
type Client struct {
	base string
	hc   *http.Client

	// authUser/authPass are sent as HTTP Basic Auth on every request when
	// configured (see WithBasicAuth). authToken is sent as a Bearer token
	// (see WithBearerToken). The zero value sends no header.
	authUser  string
	authPass  string
	authToken string
}

// Option configures a Client at construction.
type Option func(*Client)

// WithBasicAuth attaches HTTP Basic Auth credentials to every request.
// A server with auth disabled ignores the header, so this is safe to set
// unconditionally; both values must be non-empty to send anything.
func WithBasicAuth(user, pass string) Option {
	return func(c *Client) {
		c.authUser = user
		c.authPass = pass
	}
}

// WithBearerToken attaches an opaque service/session Bearer token to every
// request. It is ignored when empty. Basic and Bearer are mutually
// exclusive; Basic takes precedence when both are configured.
func WithBearerToken(token string) Option {
	return func(c *Client) {
		c.authToken = token
	}
}

// New returns a client for addr (host:port or a full http:// URL passed
// without the scheme, as before). Options are optional: New(addr) keeps
// its historical shape and sends no credentials.
func New(addr string, opts ...Option) *Client {
	c := &Client{base: "http://" + addr, hc: &http.Client{Timeout: 60 * time.Second}}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Base returns the server URL (http://host:port).
func (c *Client) Base() string { return c.base }
