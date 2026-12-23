package client

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"time"
)

type FileInfo struct {
	Path string `json:"path"`
	Size uint64 `json:"size"`
	// Hash is the hex sha256 of the file content (the datum identifier for
	// log filters).
	Hash string `json:"hash,omitempty"`
}

// PutFile writes a file into an open commit replacing any content at the
// path: a plain PUT is an idempotent replace, so uploading the same path
// again overwrites it (it never accumulates). Appending to accumulated
// content is explicit — see PutFileAppend.
func (c *Client) PutFile(commitID, p string, data []byte) error {
	_, err := c.doRaw("PUT", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p), data)
	return err
}

// PutFileAppend writes a file into an open commit as an explicit append:
// content already at the path — in this commit or its ancestry — grows
// by the new bytes. This is the opt-in for log-style accumulation; the
// plain PutFile replaces.
func (c *Client) PutFileAppend(commitID, p string, data []byte) error {
	_, err := c.doRaw("PUT", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p)+"?append=1", data)
	return err
}

// PutFileStream uploads a file's content from r without buffering it
// client-side: the request body streams (chunked), so a large local file
// never sits in memory twice. A streamed upload replaces content at the
// path exactly like a plain PutFile — it never appends. See
// PutFileAppendStream for accumulation.
func (c *Client) PutFileStream(commitID, p string, r io.Reader) error {
	u := "/api/v1/commits/" + url.PathEscape(commitID) + "/files/" + url.PathEscape(p)
	req, err := c.newRequest("PUT", u, r)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return decodeError(resp.StatusCode, b)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

// PutFileSplit uploads data split into records at delimiter: each record
// is stored at p/<index>. With header, the first chunk is the
// header and is replicated into every record's file — appending records
// under the same header leaves earlier records' identity unchanged, so
// the dedup skips them; a changed header re-identifies every record.
func (c *Client) PutFileSplit(commitID, p string, data []byte, delimiter string, header bool) error {
	q := "?split=1&delimiter=" + url.QueryEscape(delimiter)
	if header {
		q += "&header=1"
	}
	_, err := c.doRaw("PUT", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p)+q, data)
	return err
}

// PutFileURL fetches a file from an HTTP URL and stores it in the commit,
// replacing any content already at the path.
func (c *Client) PutFileURL(commitID, p, u string) error {
	return c.do("PUT", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p)+"?fetch="+url.QueryEscape(u), nil, nil)
}

// PutFileAppendStream uploads bytes from r appending them to content
// accumulated at the path (the explicit-append streaming form).
func (c *Client) PutFileAppendStream(commitID, p string, r io.Reader) error {
	u := "/api/v1/commits/" + url.PathEscape(commitID) + "/files/" + url.PathEscape(p) + "?append=1"
	req, err := c.newRequest("PUT", u, r)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return decodeError(resp.StatusCode, b)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

// DeleteFile tombstones a path in an open commit: the path is removed from
// the branch's view at this revision.
func (c *Client) DeleteFile(commitID, p string) error {
	return c.do("DELETE", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p), nil, nil)
}

func (c *Client) GetFile(commitID, p string) ([]byte, error) {
	return c.doRaw("GET", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p), nil)
}

// ServiceInfo is a service pipeline's running record. A service pipeline
// runs one long-lived process that stays up and serves the materialized
// input over HTTP: the external port is bound on the control plane and
// proxied to the process's internal port, the control-plane API exposes a
// per-pipeline proxy route returning the same content as the direct
// endpoint, user annotations are preserved alongside the system's
// pipelineName annotation, and new input revisions are re-served through
// the same endpoint without restarting the process; reachability
// converges as the process comes up. The record carries the declared
// ports and the endpoint's annotations — the user's own plus the system's
// identifying pipelineName annotation.
type ServiceInfo struct {
	Pipeline    string            `json:"pipeline"`
	Internal    int               `json:"internalPort"`
	External    int               `json:"externalPort"`
	Annotations map[string]string `json:"annotations"`
}

// InspectService returns a service pipeline's running record.
func (c *Client) InspectService(pipeline string) (ServiceInfo, error) {
	var out ServiceInfo
	return out, c.do("GET", "/api/v1/services/"+url.PathEscape(pipeline), nil, &out)
}

// ServiceProxy fetches a path through the control plane's per-pipeline
// service proxy: the request is forwarded to the service's own endpoint,
// so the response is identical to the direct one.
func (c *Client) ServiceProxy(pipeline, p string) ([]byte, error) {
	return c.doRaw("GET", "/api/v1/services/"+url.PathEscape(pipeline)+"/"+url.PathEscape(p), nil)
}

func (c *Client) ListFiles(commitID string) ([]FileInfo, error) {
	var out []FileInfo
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(commitID)+"/files", nil, &out)
}

// ListFilesGlob lists a commit's files whose paths start with the given
// prefix ("1*" lists the paths beginning with "1"). The
// server applies the filter; only prefix patterns are supported.
func (c *Client) ListFilesGlob(commitID, glob string) ([]FileInfo, error) {
	var out []FileInfo
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(commitID)+"/files?glob="+url.QueryEscape(glob), nil, &out)
}

// ListFileHistory lists the revisions of a path across the commit's
// ancestry: one FileInfo per ancestor revision where the path resolves,
// newest first, capped at a limit (a negative limit returns every
// revision). It must not fail on outputs produced from multi-commit
// cross inputs — a cross's multi-commit provenance is just more ancestry
// to walk.
func (c *Client) ListFileHistory(commitID, p string, limit int) ([]FileInfo, error) {
	var out []FileInfo
	return out, c.do("GET", "/api/v1/commits/"+url.PathEscape(commitID)+"/files/"+url.PathEscape(p)+
		fmt.Sprintf("?history=1&limit=%d", limit), nil, &out)
}

// CopyFile copies a file (or a directory subtree) from one commit into an
// open commit at dstPath. The destination must not already exist in the
// destination commit's view unless overwrite is set, which replaces its
// accumulated content.
func (c *Client) CopyFile(dstCommit, dstPath, srcCommit, srcPath string, overwrite bool) error {
	q := ""
	if overwrite {
		q = "?overwrite=1"
	}
	return c.do("POST", "/api/v1/commits/"+url.PathEscape(dstCommit)+"/files/"+url.PathEscape(dstPath)+q,
		map[string]string{"srcCommit": srcCommit, "srcPath": srcPath}, nil)
}

// FileFetch is the response of a raw file GET.
type FileFetch struct {
	Data            []byte
	ContentType     string
	ContentDisp     string // "" unless download=true
	ContentEncoding string
}

// FetchFile GETs a file's raw bytes with response headers. With download
// true the server attaches an attachment Content-Disposition. The body is
// buffered and bounded at the server's 1 GiB cap; a streaming variant
// with a per-call timeout is FetchFileTo.
func (c *Client) FetchFile(commitID, p string, download bool) (FileFetch, error) {
	var buf bytes.Buffer
	f, err := c.FetchFileTo(&buf, commitID, p, download, 0)
	f.Data = buf.Bytes()
	return f, err
}

// FetchFileTo streams a file GET's body into w, returning the response
// headers without buffering the payload (a multi-hundred-MB file never
// lives in client memory). The stream is bounded at the server's 1 GiB
// cap. timeout overrides the client's default 60s deadline per call —
// a slow large transfer aborts mid-read under the shared cap; 0 keeps
// the client default.
func (c *Client) FetchFileTo(w io.Writer, commitID, p string, download bool, timeout time.Duration) (FileFetch, error) {
	u := "/api/v1/commits/" + url.PathEscape(commitID) + "/files/" + url.PathEscape(p)
	if download {
		u += "?download=true"
	}
	hc := c.hc
	if timeout > 0 {
		cp := *c.hc
		cp.Timeout = timeout
		hc = &cp
	}
	req, err := c.newRequest("GET", u, nil)
	if err != nil {
		return FileFetch{}, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return FileFetch{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return FileFetch{}, decodeError(resp.StatusCode, b)
	}
	if err := copyCapped(w, resp.Body, maxFetchBytes); err != nil {
		return FileFetch{}, err
	}
	return FileFetch{
		ContentType:     resp.Header.Get("Content-Type"),
		ContentDisp:     resp.Header.Get("Content-Disposition"),
		ContentEncoding: resp.Header.Get("Content-Encoding"),
	}, nil
}
