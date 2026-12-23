package client

import (
	"compress/gzip"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Backup streams the control plane's durable state as a tar.gz into w:
// repos, tags, pipelines, jobs, dedup, logs, spout markers, transactions,
// triggers — the state needed to restore the control plane. Secret
// material is deliberately excluded: neither the secret store nor the
// per-job mounted secret copies appear in the archive. The store part is
// captured under the store's write lock (the single-writer's buffer), so
// a restored state is a consistent point-in-time snapshot.
//
// The response is validated as a gzip stream: the server writes its
// gzip trailer only on the full success path (a mid-stream failure
// returns without closing the writers), so a missing trailer means a
// truncated archive. The raw bytes stream to w unchanged; a tee'd copy
// is inflated concurrently and must end at the trailer (checksummed) —
// otherwise Backup returns an error instead of silently landing a
// corrupt archive in w.
func (c *Client) Backup(w io.Writer) error {
	req, err := c.newRequest("GET", "/api/v1/backup", nil)
	if err != nil {
		return err
	}
	// The shared c.hc carries a 60s total-request timeout — right for
	// JSON verbs, fatal for an archive that grows with the logs: a
	// deadline mid-transfer aborts the stream. Dedicated client with a
	// bounded connect and an unbounded transfer (flush/wait use the
	// same per-call margin pattern; backup has no natural deadline).
	hc := &http.Client{Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return decodeError(resp.StatusCode, b)
	}
	pr, pw := io.Pipe()
	validated := make(chan error, 1)
	go func() {
		gz, err := gzip.NewReader(pr)
		if err == nil {
			_, err = io.Copy(io.Discard, gz)
		}
		validated <- err
	}()
	_, copyErr := io.Copy(io.MultiWriter(w, pw), resp.Body)
	if err := pw.Close(); err != nil {
		return fmt.Errorf("backup: close validation pipe: %w", err)
	}
	gzErr := <-validated
	if copyErr != nil {
		return fmt.Errorf("backup: %w", copyErr)
	}
	if gzErr != nil {
		return fmt.Errorf("backup: truncated archive: %w", gzErr)
	}
	return nil
}
