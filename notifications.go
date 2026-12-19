package main

// Durable notification integrations: webhook, chat, and email targets with
// event filtering, templating, bounded retry/backoff, event deduplication,
// restart-safe deliveries, and secret redaction. Config and delivery state
// live under the notifications/ state root. Secret values are resolved from
// the secret store by name at delivery time and are never persisted; event
// fields and persisted errors are redacted before recording.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

const (
	notificationDirName     = "notifications"
	notificationConfigName  = "config.json"
	notificationStateName   = "state.json"
	notificationMaxAttempts = 5
	notificationMaxRetained = 2000
	notificationDefaultBase = "1s"
	notificationDefaultMax  = "5m"
)

var notificationSensitiveParamRE = regexp.MustCompile(`(?i)(token|secret|password|passwd|authorization|api[_-]?key|credential)=([^&\s"']+)`)

type notificationDeliveryRecord struct {
	client.NotificationDelivery
	Event client.NotificationEvent `json:"event"`
}

type notificationStateFile struct {
	SchemaVersion int                                    `json:"schemaVersion"`
	Deliveries    map[string]*notificationDeliveryRecord `json:"deliveries"`
}

type notificationManager struct {
	mu         sync.Mutex
	dir        string
	cfg        client.NotificationConfig
	deliveries map[string]*notificationDeliveryRecord
	processing map[string]bool
	waitCh     chan struct{}
	now        func() time.Time
	httpClient *http.Client
	emailSend  func(host string, port int, username, password, from string, to []string, msg []byte) error
}

func defaultNotificationConfig() client.NotificationConfig {
	return client.NotificationConfig{
		SchemaVersion:  client.NotificationSchemaVersion,
		MaxAttempts:    notificationMaxAttempts,
		RetryBaseDelay: notificationDefaultBase,
		RetryMaxDelay:  notificationDefaultMax,
		Integrations:   []client.NotificationIntegration{},
	}
}

func (m *notificationManager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func notificationStoreDir(state string) string {
	return filepath.Join(state, notificationDirName)
}

func (d *daemon) notificationManager() (*notificationManager, error) {
	if d.state == "" {
		return nil, nil
	}
	rt := d.runtime()
	rt.notifyInitMu.Lock()
	defer rt.notifyInitMu.Unlock()
	if rt.notifyMgr != nil {
		return rt.notifyMgr, nil
	}
	m := &notificationManager{
		dir:        notificationStoreDir(d.state),
		cfg:        defaultNotificationConfig(),
		deliveries: map[string]*notificationDeliveryRecord{},
		processing: map[string]bool{},
		waitCh:     make(chan struct{}),
		httpClient: &http.Client{Timeout: 10 * time.Second},
		emailSend:  sendNotificationEmail,
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, notificationConfigName)); err == nil {
		var cfg client.NotificationConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, fmt.Errorf("notifications config: %w", err)
		}
		if err := normalizeNotificationConfig(&cfg); err != nil {
			return nil, fmt.Errorf("notifications config: %w", err)
		}
		m.cfg = cfg
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("notifications config: %w", err)
	}
	if raw, err := os.ReadFile(filepath.Join(m.dir, notificationStateName)); err == nil {
		var st notificationStateFile
		if err := json.Unmarshal(raw, &st); err != nil {
			return nil, fmt.Errorf("notifications state: %w", err)
		}
		if st.SchemaVersion > client.NotificationSchemaVersion {
			return nil, fmt.Errorf("notifications state: unsupported schemaVersion %d", st.SchemaVersion)
		}
		for id, rec := range st.Deliveries {
			if rec == nil {
				continue
			}
			if rec.ID == "" {
				rec.ID = id
			}
			if rec.Status == "" {
				rec.Status = "pending"
			}
			if rec.Attempts < 0 {
				rec.Attempts = 0
			}
			if rec.MaxAttempts <= 0 {
				rec.MaxAttempts = m.cfg.MaxAttempts
			}
			m.deliveries[id] = rec
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("notifications state: %w", err)
	}
	rt.notifyMgr = m
	return m, nil
}

func (d *daemon) emitNotificationEvent(ev client.NotificationEvent) (int, error) {
	m, err := d.notificationManager()
	if err != nil {
		return 0, err
	}
	if m == nil {
		return 0, nil
	}
	return m.enqueue(d, ev)
}

// emitJobTerminalNotification best-effort enqueues one event per terminal
// job state; duplicates are deduplicated by deterministic event ID.
func (d *daemon) emitJobTerminalNotification(rec *jobRec) {
	if rec == nil || !terminalJobState(rec.State) || d.state == "" {
		return
	}
	_, _ = d.emitNotificationEvent(client.NotificationEvent{
		ID:       "job:" + rec.ID + ":" + rec.State,
		Type:     "job." + rec.State,
		Pipeline: rec.Pipeline,
		JobID:    rec.ID,
		State:    rec.State,
		Reason:   rec.Reason,
		Fields: map[string]string{
			"outputCommit": rec.OutputCommit,
			"worker":       rec.Worker,
			"workerKind":   rec.WorkerKind,
			"backfillId":   rec.BackfillID,
			"replayOf":     rec.ReplayOf,
			"manual":       strconv.FormatBool(rec.Manual),
		},
	})
}

func notificationSecretValue(d *daemon, ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", nil
	}
	rec, err := d.loadSecret(ref)
	if err != nil {
		return "", fmt.Errorf("secret %q is unavailable", ref)
	}
	for _, key := range []string{"token", "password", "secret", "value"} {
		if v, ok := rec.Data[key]; ok && v != "" {
			return v, nil
		}
	}
	keys := make([]string, 0, len(rec.Data))
	for k := range rec.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := rec.Data[k]; v != "" {
			return v, nil
		}
	}
	return "", fmt.Errorf("secret %q has no usable value", ref)
}

func notificationConfigSecretRefs(cfg client.NotificationConfig) []string {
	seen := map[string]bool{}
	var refs []string
	for _, integ := range cfg.Integrations {
		if integ.SecretRef != "" && !seen[integ.SecretRef] {
			seen[integ.SecretRef] = true
			refs = append(refs, integ.SecretRef)
		}
	}
	return refs
}

func notificationSecretValues(d *daemon, cfg client.NotificationConfig, extra ...string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, ref := range notificationConfigSecretRefs(cfg) {
		if v, err := notificationSecretValue(d, ref); err == nil {
			add(v)
		}
	}
	for _, v := range extra {
		add(v)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func redactNotificationText(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	s = notificationSensitiveParamRE.ReplaceAllString(s, "$1=[REDACTED]")
	return s
}

func notificationSensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	for _, marker := range []string{"secret", "token", "password", "passwd", "authorization", "credential", "api_key", "apikey"} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

func sanitizeNotificationEvent(ev client.NotificationEvent, secrets []string) client.NotificationEvent {
	out := ev
	out.Pipeline = redactNotificationText(ev.Pipeline, secrets)
	out.JobID = redactNotificationText(ev.JobID, secrets)
	out.State = redactNotificationText(ev.State, secrets)
	out.Reason = redactNotificationText(ev.Reason, secrets)
	if len(ev.Fields) > 0 {
		out.Fields = make(map[string]string, len(ev.Fields))
		for k, v := range ev.Fields {
			if notificationSensitiveKey(k) {
				out.Fields[k] = "[REDACTED]"
				continue
			}
			out.Fields[k] = redactNotificationText(v, secrets)
		}
	}
	return out
}

func notificationEventMatches(patterns []string, eventType string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		switch {
		case p == "":
			continue
		case p == "*":
			return true
		case strings.HasSuffix(p, ".*"):
			if strings.HasPrefix(eventType, strings.TrimSuffix(p, "*")) {
				return true
			}
		case p == eventType:
			return true
		}
	}
	return false
}

func (m *notificationManager) persistStateLocked() error {
	st := notificationStateFile{
		SchemaVersion: client.NotificationSchemaVersion,
		Deliveries:    map[string]*notificationDeliveryRecord{},
	}
	for id, rec := range m.deliveries {
		st.Deliveries[id] = rec
	}
	return writeStateJSONAtomic(filepath.Join(m.dir, notificationStateName), st)
}

func (m *notificationManager) saveConfigLocked() error {
	return writeStateJSONAtomic(filepath.Join(m.dir, notificationConfigName), m.cfg)
}

func (m *notificationManager) broadcastLocked() {
	if m.waitCh == nil {
		m.waitCh = make(chan struct{})
		return
	}
	close(m.waitCh)
	m.waitCh = make(chan struct{})
}

func validNotificationIntegrationID(id string) bool {
	// Allow dots/hyphens for conventional integration ids while keeping
	// the key safe for JSON/state and logs.
	if id == "" || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func validateNotificationEmail(cfg *client.NotificationEmail) error {
	if cfg == nil {
		return fmt.Errorf("email config is required")
	}
	if strings.TrimSpace(cfg.Host) == "" || strings.ContainsAny(cfg.Host, "\r\n") {
		return fmt.Errorf("email.host must be non-empty")
	}
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("email.port must be 1..65535")
	}
	checkAddr := func(label, v string) error {
		v = strings.TrimSpace(v)
		if v == "" || strings.ContainsAny(v, "\r\n") || !strings.Contains(v, "@") {
			return fmt.Errorf("%s must be a valid email address", label)
		}
		return nil
	}
	if err := checkAddr("email.from", cfg.From); err != nil {
		return err
	}
	if len(cfg.To) == 0 {
		return fmt.Errorf("email.to must contain at least one address")
	}
	for i, to := range cfg.To {
		if err := checkAddr(fmt.Sprintf("email.to[%d]", i), to); err != nil {
			return err
		}
	}
	return nil
}

func normalizeNotificationConfig(cfg *client.NotificationConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.NotificationSchemaVersion
	}
	if cfg.SchemaVersion != client.NotificationSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.NotificationSchemaVersion)
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = notificationMaxAttempts
	}
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 20 {
		return fmt.Errorf("maxAttempts must be 1..20")
	}
	if cfg.RetryBaseDelay == "" {
		cfg.RetryBaseDelay = notificationDefaultBase
	}
	if cfg.RetryMaxDelay == "" {
		cfg.RetryMaxDelay = notificationDefaultMax
	}
	base, err := time.ParseDuration(cfg.RetryBaseDelay)
	if err != nil || base <= 0 {
		return fmt.Errorf("retryBaseDelay must be a positive duration")
	}
	maxDelay, err := time.ParseDuration(cfg.RetryMaxDelay)
	if err != nil || maxDelay <= 0 {
		return fmt.Errorf("retryMaxDelay must be a positive duration")
	}
	if maxDelay < base {
		return fmt.Errorf("retryMaxDelay must be >= retryBaseDelay")
	}
	if cfg.Integrations == nil {
		cfg.Integrations = []client.NotificationIntegration{}
	}
	seen := map[string]bool{}
	for i := range cfg.Integrations {
		integ := &cfg.Integrations[i]
		integ.ID = strings.TrimSpace(integ.ID)
		if !validNotificationIntegrationID(integ.ID) {
			return fmt.Errorf("integrations[%d].id %q is invalid", i, integ.ID)
		}
		if seen[integ.ID] {
			return fmt.Errorf("integrations[%d].id %q is duplicated", i, integ.ID)
		}
		seen[integ.ID] = true
		integ.Type = strings.ToLower(strings.TrimSpace(integ.Type))
		switch integ.Type {
		case "webhook", "chat", "email":
		default:
			return fmt.Errorf("integrations[%d].type must be webhook, chat, or email", i)
		}
		for _, pat := range integ.Events {
			if strings.TrimSpace(pat) == "" || strings.ContainsAny(pat, "\r\n") {
				return fmt.Errorf("integrations[%d].events contains an invalid filter", i)
			}
		}
		if integ.SecretRef != "" {
			if !store.ValidName(integ.SecretRef) || strings.ContainsAny(integ.SecretRef, " \t\r\n/\\") {
				return fmt.Errorf("integrations[%d].secretRef %q is invalid", i, integ.SecretRef)
			}
		}
		if integ.Template != "" {
			if _, err := template.New("notification").Parse(integ.Template); err != nil {
				return fmt.Errorf("integrations[%d].template: %w", i, err)
			}
		}
		switch integ.Type {
		case "webhook", "chat":
			u, err := url.Parse(strings.TrimSpace(integ.URL))
			if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				return fmt.Errorf("integrations[%d].url must be an http(s) URL", i)
			}
			if u.User != nil {
				return fmt.Errorf("integrations[%d].url must not embed credentials; use secretRef", i)
			}
			if integ.Type == "chat" {
				format := strings.ToLower(strings.TrimSpace(integ.ChatFormat))
				if format == "" {
					format = "generic"
				}
				switch format {
				case "slack", "discord", "generic":
				default:
					return fmt.Errorf("integrations[%d].chatFormat must be slack, discord, or generic", i)
				}
				integ.ChatFormat = format
			}
		case "email":
			if err := validateNotificationEmail(integ.Email); err != nil {
				return fmt.Errorf("integrations[%d]: %w", i, err)
			}
		}
	}
	return nil
}

func notificationSummary(ev client.NotificationEvent) string {
	parts := []string{ev.Type}
	if ev.Pipeline != "" {
		parts = append(parts, "pipeline="+ev.Pipeline)
	}
	if ev.JobID != "" {
		parts = append(parts, "job="+ev.JobID)
	}
	if ev.State != "" {
		parts = append(parts, "state="+ev.State)
	}
	if ev.Reason != "" {
		parts = append(parts, "reason="+ev.Reason)
	}
	return strings.Join(parts, " ")
}

func renderNotificationBody(integ client.NotificationIntegration, ev client.NotificationEvent) ([]byte, error) {
	if integ.Template != "" {
		tmpl, err := template.New("notification").Parse(integ.Template)
		if err != nil {
			return nil, fmt.Errorf("template: %w", err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, ev); err != nil {
			return nil, fmt.Errorf("template execute: %w", err)
		}
		return buf.Bytes(), nil
	}
	summary := notificationSummary(ev)
	switch integ.Type {
	case "email":
		return []byte(summary + "\n"), nil
	case "chat":
		switch integ.ChatFormat {
		case "slack":
			return json.Marshal(map[string]string{"text": summary})
		case "discord":
			return json.Marshal(map[string]string{"content": summary})
		default:
			return json.Marshal(map[string]any{"text": summary, "event": ev})
		}
	default: // webhook
		return json.Marshal(ev)
	}
}

func notificationBackoff(cfg client.NotificationConfig, attempt int) time.Duration {
	base, err := time.ParseDuration(cfg.RetryBaseDelay)
	if err != nil || base <= 0 {
		base = time.Second
	}
	maxDelay, err := time.ParseDuration(cfg.RetryMaxDelay)
	if err != nil || maxDelay < base {
		maxDelay = 5 * time.Minute
	}
	d := base
	for i := 1; i < attempt; i++ {
		if d >= maxDelay/2 {
			d = maxDelay
			break
		}
		d *= 2
	}
	if d > maxDelay {
		d = maxDelay
	}
	return d
}

func (m *notificationManager) enqueue(d *daemon, ev client.NotificationEvent) (int, error) {
	if ev.Type == "" {
		return 0, fmt.Errorf("notification event type is required")
	}
	m.mu.Lock()
	if !m.cfg.Enabled || len(m.cfg.Integrations) == 0 {
		m.mu.Unlock()
		return 0, nil
	}
	cfg := m.cfg
	m.mu.Unlock()

	now := m.clock().UTC()
	if ev.Timestamp == "" {
		ev.Timestamp = now.Format(time.RFC3339Nano)
	}
	if ev.ID == "" {
		ev.ID = fmt.Sprintf("%s:%d", ev.Type, now.UnixNano())
	}
	secrets := notificationSecretValues(d, cfg)
	ev = sanitizeNotificationEvent(ev, secrets)

	m.mu.Lock()
	defer m.mu.Unlock()
	// Re-read config under lock in case it changed while loading secrets.
	cfg = m.cfg
	if !cfg.Enabled || len(cfg.Integrations) == 0 {
		return 0, nil
	}
	added := 0
	nowS := now.Format(time.RFC3339Nano)
	for _, integ := range cfg.Integrations {
		if !integ.Enabled || !notificationEventMatches(integ.Events, ev.Type) {
			continue
		}
		id := ev.ID + "|" + integ.ID
		if _, exists := m.deliveries[id]; exists {
			continue
		}
		m.deliveries[id] = &notificationDeliveryRecord{
			NotificationDelivery: client.NotificationDelivery{
				ID: id, EventID: ev.ID, EventType: ev.Type,
				IntegrationID: integ.ID, IntegrationType: integ.Type,
				Status: "pending", Attempts: 0, MaxAttempts: cfg.MaxAttempts,
				NextAttemptAt: nowS, CreatedAt: nowS, UpdatedAt: nowS,
			},
			Event: ev,
		}
		added++
	}
	if added > 0 {
		m.pruneDeliveriesLocked()
		if err := m.persistStateLocked(); err != nil {
			return added, err
		}
		m.broadcastLocked()
	}
	return added, nil
}

func (m *notificationManager) pruneDeliveriesLocked() {
	if len(m.deliveries) <= notificationMaxRetained {
		return
	}
	type item struct {
		id, created string
		prunable    bool
	}
	items := make([]item, 0, len(m.deliveries))
	for id, rec := range m.deliveries {
		if rec.Status == "delivered" || rec.Status == "dead" {
			items = append(items, item{id: id, created: rec.CreatedAt, prunable: true})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].created != items[j].created {
			return items[i].created < items[j].created
		}
		return items[i].id < items[j].id
	})
	excess := len(m.deliveries) - notificationMaxRetained
	for _, it := range items {
		if excess <= 0 {
			break
		}
		delete(m.deliveries, it.id)
		excess--
	}
}

func redactNotificationError(err error, secrets []string, rawURL string) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if rawURL != "" {
		s = strings.ReplaceAll(s, rawURL, "[REDACTED_URL]")
	}
	return redactNotificationText(s, secrets)
}

func sendNotificationEmail(host string, port int, username, password, from string, to []string, msg []byte) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var auth smtp.Auth
	if username != "" {
		auth = smtp.PlainAuth("", username, password, host)
	}
	return smtp.SendMail(addr, auth, from, to, msg)
}

func buildNotificationEmailMessage(from string, to []string, subject string, body []byte) []byte {
	subject = strings.NewReplacer("\r", " ", "\n", " ").Replace(subject)
	var buf bytes.Buffer
	_, _ = fmt.Fprintf(&buf, "From: %s\r\n", from)
	_, _ = fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(to, ", "))
	_, _ = fmt.Fprintf(&buf, "Subject: %s\r\n", subject)
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	buf.WriteString("\r\n")
	buf.Write(body)
	return buf.Bytes()
}

func (m *notificationManager) deliverOne(d *daemon, id string, integ client.NotificationIntegration, ev client.NotificationEvent, password string, secrets []string) (statusCode int, err error) {
	body, err := renderNotificationBody(integ, ev)
	if err != nil {
		return 0, err
	}
	switch integ.Type {
	case "webhook", "chat":
		req, err := http.NewRequest(http.MethodPost, integ.URL, bytes.NewReader(body))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "sandman-notifications/1")
		if password != "" {
			req.Header.Set("Authorization", "Bearer "+password)
		}
		client := m.httpClient
		if client == nil {
			client = &http.Client{Timeout: 10 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, fmt.Errorf("%s", redactNotificationError(err, secrets, integ.URL))
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			detail := strings.TrimSpace(redactNotificationText(string(respBody), secrets))
			if len(detail) > 300 {
				detail = detail[:300] + "..."
			}
			return resp.StatusCode, fmt.Errorf("http status %d: %s", resp.StatusCode, detail)
		}
		return resp.StatusCode, nil
	case "email":
		if integ.Email == nil {
			return 0, fmt.Errorf("email config missing")
		}
		subject := "Sandman " + ev.Type
		msg := buildNotificationEmailMessage(integ.Email.From, integ.Email.To, subject, body)
		send := m.emailSend
		if send == nil {
			send = sendNotificationEmail
		}
		if err := send(integ.Email.Host, integ.Email.Port, integ.Email.Username, password, integ.Email.From, integ.Email.To, msg); err != nil {
			return 0, fmt.Errorf("%s", redactNotificationError(err, secrets, ""))
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("unsupported integration type %q", integ.Type)
	}
}

func (m *notificationManager) processDue(d *daemon, now time.Time) int {
	m.mu.Lock()
	ids := make([]string, 0)
	for id, rec := range m.deliveries {
		if rec.Status != "pending" || m.processing[id] {
			continue
		}
		due := true
		if rec.NextAttemptAt != "" {
			if t, err := time.Parse(time.RFC3339Nano, rec.NextAttemptAt); err == nil && t.After(now) {
				due = false
			}
		}
		if !due {
			continue
		}
		m.processing[id] = true
		ids = append(ids, id)
	}
	m.mu.Unlock()
	sort.Strings(ids)
	attempted := 0
	for _, id := range ids {
		m.attemptDelivery(d, id, now)
		attempted++
	}
	return attempted
}

func (m *notificationManager) attemptDelivery(d *daemon, id string, now time.Time) {
	m.mu.Lock()
	rec := m.deliveries[id]
	if rec == nil || rec.Status != "pending" {
		delete(m.processing, id)
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	var integ *client.NotificationIntegration
	for i := range cfg.Integrations {
		if cfg.Integrations[i].ID == rec.IntegrationID {
			cp := cfg.Integrations[i]
			integ = &cp
			break
		}
	}
	ev := rec.Event
	m.mu.Unlock()

	var statusCode int
	var attemptErr error
	secrets := notificationSecretValues(d, cfg)
	if integ == nil || !integ.Enabled {
		attemptErr = fmt.Errorf("integration %q is removed or disabled", rec.IntegrationID)
	} else {
		password := ""
		if integ.SecretRef != "" {
			pw, serr := notificationSecretValue(d, integ.SecretRef)
			if serr != nil {
				attemptErr = serr
			} else {
				password = pw
				secrets = append(secrets, pw)
				sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
				// Never persist a secret-bearing event: re-sanitize with the
				// resolved value before any delivery attempt.
				ev = sanitizeNotificationEvent(ev, secrets)
				statusCode, attemptErr = m.deliverOne(d, id, *integ, ev, password, secrets)
			}
		} else {
			statusCode, attemptErr = m.deliverOne(d, id, *integ, ev, "", secrets)
		}
		if attemptErr != nil {
			attemptErr = fmt.Errorf("%s", redactNotificationText(attemptErr.Error(), secrets))
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.processing, id)
	rec = m.deliveries[id]
	if rec == nil {
		return
	}
	rec.Event = ev
	rec.Attempts++
	rec.LastAttemptAt = now.UTC().Format(time.RFC3339Nano)
	rec.UpdatedAt = rec.LastAttemptAt
	rec.LastStatusCode = statusCode
	if attemptErr == nil {
		rec.Status = "delivered"
		rec.DeliveredAt = rec.LastAttemptAt
		rec.NextAttemptAt = ""
		rec.LastError = ""
	} else {
		rec.LastError = redactNotificationText(attemptErr.Error(), secrets)
		if rec.Attempts >= rec.MaxAttempts {
			rec.Status = "dead"
			rec.NextAttemptAt = ""
		} else {
			rec.Status = "pending"
			rec.NextAttemptAt = now.UTC().Add(notificationBackoff(cfg, rec.Attempts)).Format(time.RFC3339Nano)
		}
	}
	if err := m.persistStateLocked(); err != nil {
		// The delivery outcome is retained in memory; a later state write
		// will persist it. Log only the persistence error (no payload).
		log.Printf("notifications: persist delivery state: %v", err)
	}
	m.broadcastLocked()
}

func (d *daemon) dispatchNotificationDue(now time.Time) int {
	m, err := d.notificationManager()
	if err != nil || m == nil {
		return 0
	}
	return m.processDue(d, now)
}

func (d *daemon) startNotificationDispatcher() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.notifyInitMu.Lock()
	if rt.notifyStarted {
		rt.notifyInitMu.Unlock()
		return
	}
	rt.notifyStarted = true
	rt.notifyInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for now := range ticker.C {
			d.dispatchNotificationDue(now)
		}
	})
}

func (d *daemon) setNotificationConfig(cfg client.NotificationConfig) (client.NotificationStatus, error) {
	if err := normalizeNotificationConfig(&cfg); err != nil {
		return client.NotificationStatus{}, err
	}
	m, err := d.notificationManager()
	if err != nil {
		return client.NotificationStatus{}, err
	}
	m.mu.Lock()
	old := m.cfg
	m.cfg = cfg
	if err := m.saveConfigLocked(); err != nil {
		m.cfg = old
		m.mu.Unlock()
		return client.NotificationStatus{}, err
	}
	m.broadcastLocked()
	m.mu.Unlock()
	return d.notificationStatus()
}

func cloneNotificationConfig(in client.NotificationConfig) client.NotificationConfig {
	out := in
	out.Integrations = make([]client.NotificationIntegration, len(in.Integrations))
	for i, integ := range in.Integrations {
		out.Integrations[i] = integ
		out.Integrations[i].Events = append([]string(nil), integ.Events...)
		if integ.Email != nil {
			em := *integ.Email
			em.To = append([]string(nil), integ.Email.To...)
			out.Integrations[i].Email = &em
		}
	}
	return out
}

func (d *daemon) notificationStatus() (client.NotificationStatus, error) {
	m, err := d.notificationManager()
	if err != nil {
		return client.NotificationStatus{}, err
	}
	if m == nil {
		cfg := defaultNotificationConfig()
		return client.NotificationStatus{
			SchemaVersion: client.NotificationSchemaVersion,
			GeneratedAt:   time.Now().UTC().Format(time.RFC3339Nano),
			Enabled:       false,
			Config:        cfg,
			Deliveries:    []client.NotificationDelivery{},
		}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := client.NotificationStatus{
		SchemaVersion: client.NotificationSchemaVersion,
		GeneratedAt:   m.clock().UTC().Format(time.RFC3339Nano),
		Enabled:       m.cfg.Enabled,
		Config:        cloneNotificationConfig(m.cfg),
		Deliveries:    []client.NotificationDelivery{},
	}
	for _, rec := range m.deliveries {
		switch rec.Status {
		case "pending":
			st.Pending++
		case "delivered":
			st.Delivered++
		case "dead":
			st.Dead++
		}
		st.Deliveries = append(st.Deliveries, rec.NotificationDelivery)
	}
	sort.Slice(st.Deliveries, func(i, j int) bool {
		if st.Deliveries[i].CreatedAt != st.Deliveries[j].CreatedAt {
			return st.Deliveries[i].CreatedAt < st.Deliveries[j].CreatedAt
		}
		return st.Deliveries[i].ID < st.Deliveries[j].ID
	})
	return st, nil
}
