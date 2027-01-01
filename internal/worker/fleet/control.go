package fleet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Control sends worker registrations and cache reports to the control plane.
// The binary supplies its configured credentials for each request.
type Control struct {
	URL       string
	Authorize func(*http.Request)
}

func (c Control) Register(reg Registration) error      { return c.post("/api/v1/hosts", reg) }
func (c Control) ReportCache(report CacheReport) error { return c.post("/api/v1/hosts/cache", report) }

func (c Control) post(path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(c.URL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Authorize != nil {
		c.Authorize(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

func (c Control) Deregister(name string) error {
	if strings.TrimSpace(c.URL) == "" {
		return nil
	}
	req, err := http.NewRequest(http.MethodDelete,
		strings.TrimRight(c.URL, "/")+"/api/v1/hosts/"+name, nil)
	if err != nil {
		return err
	}
	if c.Authorize != nil {
		c.Authorize(req)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(http.MaxBytesReader(nil, resp.Body, 512))
		return &DeregisterError{Status: resp.StatusCode, Body: strings.TrimSpace(buf.String())}
	}
	return nil
}

type DeregisterError struct {
	Status int
	Body   string
}

func (e *DeregisterError) Error() string {
	if e.Body == "" {
		return "host deregister failed"
	}
	return "host deregister failed: " + e.Body
}
