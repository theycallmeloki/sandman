package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Error is a non-2xx API response carrying the server's message and the
// stable machine-readable code when the server supplies one.
type Error struct {
	Status                int
	Code                  string
	Message               string
	RecoveryLink          string
	OldestAvailableSeq    int64
	OldestAvailableCursor string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s (%d)", e.Message, e.Status)
}

// ConflictError is a 409 API response — for a commit finish, the branch
// head moved after the commit was opened, so the commit stays open until
// the caller retargets it. Repo, Branch, Expected (the parent the commit
// was opened on) and Actual (the head now) let callers act without
// parsing Message. It unwraps to the *Error carrying the status and
// message, so errors.As(err, *Error) keeps working.
type ConflictError struct {
	Status   int
	Message  string
	Repo     string
	Branch   string
	Expected string
	Actual   string
	api      *Error
}

func (e *ConflictError) Error() string { return e.Message }
func (e *ConflictError) Unwrap() error { return e.api }

// setAuth adds the configured Basic credentials to req.
func (c *Client) setAuth(req *http.Request) {
	if c.authUser != "" && c.authPass != "" {
		req.SetBasicAuth(c.authUser, c.authPass)
		return
	}
	if c.authToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.authToken)
	}
}

// newRequest builds a request against the client's base URL and attaches
// the configured credentials. It does not set Content-Type; callers pick
// the body representation.
func (c *Client) newRequest(method, p string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequest(method, c.base+p, body)
	if err != nil {
		return nil, err
	}
	c.setAuth(req)
	return req, nil
}

// doRequest executes req with hc, converting a non-2xx response through
// decodeError and decoding a JSON body into out when out is non-nil.
func (c *Client) doRequest(hc *http.Client, req *http.Request, out any) error {
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return decodeError(resp.StatusCode, b)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

func (c *Client) do(method, p string, in, out any) error {
	return c.doClient(c.hc, method, p, in, out)
}

// doClient is do with a specific HTTP client (a long-poll needs a client
// timeout that outlives the server's own deadline).
func (c *Client) doClient(hc *http.Client, method, p string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := c.newRequest(method, p, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.doRequest(hc, req, out)
}

// decodeError converts a non-2xx response into an Error. Handler errors
// are {"error": msg} JSON; mux-generated 404/405 and any other non-JSON
// body fall back to the raw text so callers print a readable message
// instead of an empty one — the version-skew case (a new CLI hitting an
// old daemon's missing endpoint) depends on this. A 409 becomes a
// *ConflictError carrying the stale-head identities when the server
// supplies them.
func decodeError(status int, body []byte) error {
	var e struct {
		Error                 string `json:"error"`
		Code                  string `json:"code"`
		Repo                  string `json:"repo"`
		Branch                string `json:"branch"`
		Expected              string `json:"expected"`
		Actual                string `json:"actual"`
		RecoveryLink          string `json:"recoveryLink"`
		OldestAvailableSeq    int64  `json:"oldestAvailableSeq"`
		OldestAvailableCursor string `json:"oldestAvailableCursor"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		base := &Error{
			Status:                status,
			Code:                  e.Code,
			Message:               e.Error,
			RecoveryLink:          e.RecoveryLink,
			OldestAvailableSeq:    e.OldestAvailableSeq,
			OldestAvailableCursor: e.OldestAvailableCursor,
		}
		if status == http.StatusConflict {
			return &ConflictError{
				Status:   status,
				Message:  e.Error,
				Repo:     e.Repo,
				Branch:   e.Branch,
				Expected: e.Expected,
				Actual:   e.Actual,
				api:      base,
			}
		}
		return base
	}
	msg := strings.TrimSpace(string(body))
	if msg == "" {
		msg = http.StatusText(status)
	}
	base := &Error{Status: status, Message: msg}
	if status == http.StatusConflict {
		return &ConflictError{Status: status, Message: msg, api: base}
	}
	return base
}

// maxFetchBytes is the largest response body the client will read into
// memory (or stream) from a raw GET: the server's own file/tag cap is
// 1 GiB, so anything past it is a misbehaving peer, not a legitimate
// payload. Bounds GetFile/GetTag, whose buffered paths would otherwise
// allocate without limit.
const maxFetchBytes = 1 << 30

// doRaw is do with a raw byte body and raw byte response.
func (c *Client) doRaw(method, p string, body []byte) ([]byte, error) {
	req, err := c.newRequest(method, p, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := readCapped(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, decodeError(resp.StatusCode, b)
	}
	return b, nil
}

// readCapped drains r up to maxFetchBytes; a larger body is an error, not
// an allocation (the 1 GiB server cap is the client's ceiling too).
func readCapped(r io.Reader) ([]byte, error) { return readCappedLimit(r, maxFetchBytes) }

func readCappedLimit(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response exceeds the %d byte limit", limit)
	}
	return b, nil
}

// copyCapped streams r into w up to limit; a larger body is an error.
func copyCapped(w io.Writer, r io.Reader, limit int64) error {
	lr := &io.LimitedReader{R: r, N: limit + 1}
	if _, err := io.Copy(w, lr); err != nil {
		return err
	}
	if lr.N == 0 {
		return fmt.Errorf("file exceeds the %d byte limit", limit)
	}
	return nil
}
