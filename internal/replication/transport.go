package replication

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"sandman/client"
)

// SourceTransport is the destination-initiated pull transport contract.
// Implementations are deterministic local/fake transports (tests, offline)
// or HTTPS pull (production path). The source never calls the destination.
type SourceTransport interface {
	Descriptor(ctx context.Context) ([]byte, error)
	Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error)
	Manifest(ctx context.Context, exportID string) ([]byte, error)
	Blob(ctx context.Context, sha string, offset int64) (io.ReadCloser, error)
	Evidence(ctx context.Context, kind, id string) ([]byte, error)
	RenewPin(ctx context.Context, pinID string) (client.ReplicationPinLease, error)
}

// LocalTransport drives a source Service directly with a scoped token and
// destination installation id. It performs no network I/O.
type LocalTransport struct {
	Source             *Service
	Token              string
	DestinationInstall string
	// Fault, when set, can inject deterministic transport failures for
	// resume tests. step names: "descriptor", "export", "manifest",
	// "blob", "evidence", "renew-pin".
	Fault func(step string, sha string) error
}

func (t *LocalTransport) fault(step, sha string) error {
	if t.Fault != nil {
		return t.Fault(step, sha)
	}
	return nil
}

func (t *LocalTransport) Descriptor(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.fault("descriptor", ""); err != nil {
		return nil, err
	}
	return t.Source.DescriptorFor(t.Token, t.DestinationInstall)
}

func (t *LocalTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.fault("export", ""); err != nil {
		return nil, err
	}
	return t.Source.CreateExportFor(t.Token, t.DestinationInstall, req)
}

func (t *LocalTransport) Manifest(ctx context.Context, exportID string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.fault("manifest", exportID); err != nil {
		return nil, err
	}
	return t.Source.ManifestFor(t.Token, t.DestinationInstall, exportID)
}

func (t *LocalTransport) Blob(ctx context.Context, sha string, offset int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.fault("blob", sha); err != nil {
		return nil, err
	}
	path, size, err := t.Source.AuthorizeBlob(t.Token, t.DestinationInstall, sha)
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset > size {
		return nil, &Error{Code: CodeSizeMismatch, Message: "requested resume offset is outside object bounds", Status: http.StatusConflict}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &Error{Code: CodePinExpired, Message: "source object is unavailable", Status: http.StatusNotFound}
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, &Error{Code: CodeSourceUnreachable, Message: "source object seek failed", Status: http.StatusBadGateway}
		}
	}
	return &ctxReadCloser{ctx: ctx, f: f}, nil
}

func (t *LocalTransport) Evidence(ctx context.Context, kind, id string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := t.fault("evidence", kind+"/"+id); err != nil {
		return nil, err
	}
	return t.Source.EvidenceFor(t.Token, t.DestinationInstall, kind, id)
}

func (t *LocalTransport) RenewPin(ctx context.Context, pinID string) (client.ReplicationPinLease, error) {
	if err := ctx.Err(); err != nil {
		return client.ReplicationPinLease{}, err
	}
	if err := t.fault("renew-pin", pinID); err != nil {
		return client.ReplicationPinLease{}, err
	}
	return t.Source.RenewPinFor(t.Token, t.DestinationInstall, pinID)
}

type ctxReadCloser struct {
	ctx context.Context
	f   *os.File
}

func (r *ctxReadCloser) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.f.Read(p)
}

func (r *ctxReadCloser) Close() error { return r.f.Close() }

// HTTPTransport performs destination-initiated HTTPS pull against a source
// daemon. Credentials travel only in Authorization headers to the configured
// source origin; redirects are refused so credentials are never forwarded.
type HTTPTransport struct {
	Base               string
	Token              string
	DestinationInstall string
	Client             *http.Client
}

// NewHTTPTransport builds a bounded HTTPS/loopback transport for a pinned
// peer. TLS pinning mode verifies the leaf certificate SHA-256; system-ca
// uses the platform trust store.
func NewHTTPTransport(peer client.ReplicationPeer, token, destInstall string, timeout time.Duration, hc *http.Client) (*HTTPTransport, error) {
	if err := validateEndpoint(peer.Endpoint); err != nil {
		return nil, err
	}
	base := strings.TrimRight(peer.Endpoint, "/")
	if hc == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		if peer.TLS.Mode == "pinned-cert" {
			want, err := hex.DecodeString(strings.ToLower(peer.TLS.PinnedCertSHA256))
			if err != nil || len(want) != 32 {
				return nil, errInvalid("invalid pinned certificate fingerprint")
			}
			tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true} // verified by pinned hash below
			tlsCfg.VerifyPeerCertificate = func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				if len(rawCerts) == 0 {
					return fmt.Errorf("source presented no certificate")
				}
				sum := sha256Sum(rawCerts[0])
				if !bytes.Equal(sum, want) {
					return fmt.Errorf("source certificate fingerprint mismatch")
				}
				return nil
			}
			tr.TLSClientConfig = tlsCfg
		}
		if peer.TLS.CAFile != "" {
			pem, err := os.ReadFile(peer.TLS.CAFile)
			if err != nil {
				return nil, errInvalid("cannot read CA file")
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errInvalid("CA file contains no certificates")
			}
			if tr.TLSClientConfig == nil {
				tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			tr.TLSClientConfig.RootCAs = pool
		}
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		hc = &http.Client{
			Timeout:   timeout,
			Transport: tr,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &HTTPTransport{Base: base, Token: token, DestinationInstall: destInstall, Client: hc}, nil
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

func (t *HTTPTransport) do(ctx context.Context, method, p string, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, t.Base+p, bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Code: CodeInvalidRequest, Message: "cannot build source request"}
	}
	req.Header.Set("Authorization", "Bearer "+t.Token)
	req.Header.Set("X-Sandman-Installation-Id", t.DestinationInstall)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := t.Client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &Error{Code: CodeSourceTimeout, Message: "source request timed out", Status: http.StatusBadGateway}
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, &Error{Code: CodeSourceTimeout, Message: "source request timed out", Status: http.StatusBadGateway}
		}
		return nil, &Error{Code: CodeSourceUnreachable, Message: "source is unreachable", Status: http.StatusBadGateway}
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		return nil, decodeSourceHTTPError(resp.StatusCode, resp.Body)
	}
	return resp, nil
}

func decodeSourceHTTPError(status int, r io.Reader) error {
	b, _ := io.ReadAll(io.LimitReader(r, 8192))
	var body struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	code := ""
	msg := ""
	if json.Unmarshal(b, &body) == nil {
		code = body.Code
		msg = body.Error
	}
	if code == "" {
		switch status {
		case http.StatusUnauthorized:
			code = CodeUnauthenticated
		case http.StatusForbidden:
			code = CodeForbidden
		case http.StatusNotFound:
			code = CodeNotFound
		case http.StatusTooManyRequests:
			code = CodeRateLimited
		default:
			code = CodeSourceUnreachable
		}
	}
	if len(msg) > 512 {
		msg = msg[:512]
	}
	if msg == "" {
		msg = "source returned an error"
	}
	return &Error{Code: code, Message: msg, Status: status}
}

func (t *HTTPTransport) Descriptor(ctx context.Context) ([]byte, error) {
	resp, err := t.do(ctx, http.MethodGet, "/api/v1/replication/v1/descriptor", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func (t *HTTPTransport) Export(ctx context.Context, req client.ReplicationExportRequest) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	resp, err := t.do(ctx, http.MethodPost, "/api/v1/replication/v1/exports", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func (t *HTTPTransport) Manifest(ctx context.Context, exportID string) ([]byte, error) {
	resp, err := t.do(ctx, http.MethodGet, "/api/v1/replication/v1/manifests/"+url.PathEscape(exportID), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}

func (t *HTTPTransport) Blob(ctx context.Context, sha string, offset int64) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.Base+"/api/v1/replication/v1/blobs/"+url.PathEscape(sha), nil)
	if err != nil {
		return nil, &Error{Code: CodeInvalidRequest, Message: "cannot build blob request"}
	}
	req.Header.Set("Authorization", "Bearer "+t.Token)
	req.Header.Set("X-Sandman-Installation-Id", t.DestinationInstall)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := t.Client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, &Error{Code: CodeSourceTimeout, Message: "blob request timed out", Status: http.StatusBadGateway}
		}
		return nil, &Error{Code: CodeSourceUnreachable, Message: "source is unreachable", Status: http.StatusBadGateway}
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		return nil, decodeSourceHTTPError(resp.StatusCode, resp.Body)
	}
	if offset > 0 && resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, &Error{Code: CodeSourceUnreachable, Message: "source did not honor range resume", Status: http.StatusBadGateway}
	}
	return resp.Body, nil
}

func (t *HTTPTransport) Evidence(ctx context.Context, kind, id string) ([]byte, error) {
	resp, err := t.do(ctx, http.MethodGet, "/api/v1/replication/v1/evidence/"+url.PathEscape(kind)+"/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, (64<<20)+1))
	if err != nil {
		return nil, &Error{Code: CodeSourceUnreachable, Message: "evidence read failed", Status: http.StatusBadGateway}
	}
	if len(b) > 64<<20 {
		return nil, &Error{Code: CodeBoundsExceeded, Message: "evidence exceeds transport bound"}
	}
	return b, nil
}

func (t *HTTPTransport) RenewPin(ctx context.Context, pinID string) (client.ReplicationPinLease, error) {
	resp, err := t.do(ctx, http.MethodPost, "/api/v1/replication/v1/pins/"+url.PathEscape(pinID)+"/renew", nil)
	if err != nil {
		return client.ReplicationPinLease{}, err
	}
	defer resp.Body.Close()
	var out client.ReplicationPinLease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return out, &Error{Code: CodeSourceUnreachable, Message: "pin renewal response is invalid", Status: http.StatusBadGateway}
	}
	return out, nil
}
