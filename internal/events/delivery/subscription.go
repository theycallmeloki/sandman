// Package delivery persists subscriptions and webhook delivery records,
// manages cursors and leases, and dispatches signed batches with retries.
package delivery

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/store"
)

const (
	eventDefaultMaxAttempts = 8
	eventDefaultInitialBack = "1s"
	eventDefaultMaxBackoff  = "5m"
	eventDefaultTimeout     = "10s"
	eventDefaultBatchSize   = 100
)

var (
	eventSecretRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	eventStatusRE    = regexp.MustCompile(`^(5[0-9][0-9]|408|429)$`)
)

type ReplayAudit struct {
	At         string `json:"at"`
	Actor      string `json:"actor,omitempty"`
	Reason     string `json:"reason,omitempty"`
	FromCursor string `json:"fromCursor,omitempty"`
	ToCursor   string `json:"toCursor,omitempty"`
	FromSeq    int64  `json:"fromSeq,omitempty"`
	ToSeq      int64  `json:"toSeq,omitempty"`
}

type Subscription struct {
	SchemaVersion      int                        `json:"schemaVersion"`
	ID                 string                     `json:"id"`
	Name               string                     `json:"name,omitempty"`
	Description        string                     `json:"description,omitempty"`
	Enabled            bool                       `json:"enabled"`
	Workspace          string                     `json:"workspace,omitempty"`
	Environment        string                     `json:"environment,omitempty"`
	Filter             client.EventFilter         `json:"filter"`
	Delivery           client.EventDeliveryConfig `json:"delivery"`
	Retry              client.EventRetryPolicy    `json:"retry"`
	RetentionProtect   bool                       `json:"retentionProtect"`
	AcknowledgedCursor string                     `json:"acknowledgedCursor,omitempty"`
	State              string                     `json:"state,omitempty"`
	Reason             string                     `json:"reason,omitempty"`
	IdempotencyKey     string                     `json:"idempotencyKey,omitempty"`
	RequestFingerprint string                     `json:"requestFingerprint,omitempty"`
	CreatedAt          string                     `json:"createdAt"`
	UpdatedAt          string                     `json:"updatedAt"`
	LastReplay         *ReplayAudit               `json:"lastReplay,omitempty"`
}

type Record struct {
	client.EventDelivery
	MaxAttempts int `json:"maxAttempts,omitempty"`
}

func Normalize(sub *client.EventSubscription, retain *Subscription, preserve map[string]bool) error {
	if sub.SchemaVersion == 0 {
		sub.SchemaVersion = events.SchemaVersion
	}
	if sub.SchemaVersion != events.SchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", sub.SchemaVersion, events.SchemaVersion)
	}
	if retain != nil {
		if !preserve["name"] {
			sub.Name = retain.Name
		}
		if !preserve["description"] {
			sub.Description = retain.Description
		}
		if !preserve["enabled"] {
			sub.Enabled = retain.Enabled
		}
		if !preserve["workspace"] {
			sub.Workspace = retain.Workspace
		}
		if !preserve["environment"] {
			sub.Environment = retain.Environment
		}
		if !preserve["filter"] {
			sub.Filter = retain.Filter
		}
		if !preserve["delivery"] {
			sub.Delivery = retain.Delivery
		}
		if !preserve["retry"] {
			sub.Retry = retain.Retry
		}
		if !preserve["retentionProtect"] {
			v := retain.RetentionProtect
			sub.RetentionProtect = &v
		}
	}
	if len(sub.Name) > 256 || strings.ContainsAny(sub.Name, "\r\n") {
		return fmt.Errorf("name exceeds 256 characters or contains a newline")
	}
	if len(sub.Description) > 1024 || strings.ContainsAny(sub.Description, "\r\n") {
		return fmt.Errorf("description exceeds 1024 characters or contains a newline")
	}
	if len(sub.Workspace) > 128 || strings.ContainsAny(sub.Workspace, "\r\n") {
		return fmt.Errorf("workspace exceeds 128 characters or contains a newline")
	}
	if len(sub.Environment) > 128 || strings.ContainsAny(sub.Environment, "\r\n") {
		return fmt.Errorf("environment exceeds 128 characters or contains a newline")
	}
	if err := events.ValidateFilter(&sub.Filter); err != nil {
		return errors.New(strings.TrimPrefix(err.Error(), "events: invalid event: "))
	}
	// Delivery.
	sub.Delivery.Mode = strings.ToLower(strings.TrimSpace(sub.Delivery.Mode))
	if sub.Delivery.Mode == "" {
		return fmt.Errorf("delivery.mode is required (webhook, pull, or notification)")
	}
	switch sub.Delivery.Mode {
	case "webhook", "pull", "notification":
	default:
		return fmt.Errorf("delivery.mode must be webhook, pull, or notification")
	}
	if strings.TrimSpace(sub.Delivery.Timeout) == "" {
		sub.Delivery.Timeout = eventDefaultTimeout
	}
	timeout, err := time.ParseDuration(sub.Delivery.Timeout)
	if err != nil || timeout < time.Millisecond || timeout > 5*time.Minute {
		return fmt.Errorf("delivery.timeout must be a positive duration up to 5m")
	}
	sub.Delivery.Ordering = strings.ToLower(strings.TrimSpace(sub.Delivery.Ordering))
	if sub.Delivery.Ordering == "" {
		sub.Delivery.Ordering = "ordered"
	}
	switch sub.Delivery.Ordering {
	case "ordered", "unordered":
	default:
		return fmt.Errorf("delivery.ordering must be ordered or unordered")
	}
	if sub.Delivery.Ordering == "ordered" && sub.Delivery.MaxParallelism > 1 {
		return fmt.Errorf("delivery.maxParallelism is only valid with ordering=unordered")
	}
	if sub.Delivery.MaxParallelism == 0 {
		sub.Delivery.MaxParallelism = 1
	}
	if sub.Delivery.MaxParallelism < 1 || sub.Delivery.MaxParallelism > 64 {
		return fmt.Errorf("delivery.maxParallelism must be 1..64")
	}
	if sub.Delivery.BatchSize == 0 {
		sub.Delivery.BatchSize = eventDefaultBatchSize
	}
	if sub.Delivery.BatchSize < 1 || sub.Delivery.BatchSize > 1000 {
		return fmt.Errorf("delivery.batchSize must be 1..1000")
	}
	sub.Delivery.URL = strings.TrimSpace(sub.Delivery.URL)
	sub.Delivery.SecretRef = strings.TrimSpace(sub.Delivery.SecretRef)
	if sub.Delivery.SecretRef != "" {
		if !eventSecretRefRE.MatchString(sub.Delivery.SecretRef) || !store.ValidName(sub.Delivery.SecretRef) ||
			strings.ContainsAny(sub.Delivery.SecretRef, " \t\r\n/\\") {
			return fmt.Errorf("delivery.secretRef %q is invalid", sub.Delivery.SecretRef)
		}
	}
	switch sub.Delivery.Mode {
	case "webhook":
		if sub.Delivery.URL == "" {
			return fmt.Errorf("delivery.url is required for webhook mode")
		}
		u, perr := url.Parse(sub.Delivery.URL)
		if perr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return fmt.Errorf("delivery.url must be an http(s) URL")
		}
		if u.User != nil {
			return fmt.Errorf("delivery.url must not embed credentials; use secretRef")
		}
		if len(sub.Delivery.URL) > 2048 {
			return fmt.Errorf("delivery.url exceeds 2048 characters")
		}
	default:
		if sub.Delivery.URL != "" {
			return fmt.Errorf("delivery.url must be omitted for %s mode", sub.Delivery.Mode)
		}
		if sub.Delivery.Mode == "pull" && sub.Delivery.SecretRef != "" {
			return fmt.Errorf("delivery.secretRef is only valid for webhook mode")
		}
	}
	// Retry.
	if sub.Retry.MaxAttempts == 0 {
		sub.Retry.MaxAttempts = eventDefaultMaxAttempts
	}
	if sub.Retry.MaxAttempts < 1 || sub.Retry.MaxAttempts > 20 {
		return fmt.Errorf("retry.maxAttempts must be 1..20")
	}
	if strings.TrimSpace(sub.Retry.InitialBackoff) == "" {
		sub.Retry.InitialBackoff = eventDefaultInitialBack
	}
	if strings.TrimSpace(sub.Retry.MaxBackoff) == "" {
		sub.Retry.MaxBackoff = eventDefaultMaxBackoff
	}
	initial, err := time.ParseDuration(sub.Retry.InitialBackoff)
	if err != nil || initial <= 0 {
		return fmt.Errorf("retry.initialBackoff must be a positive duration")
	}
	maxBack, err := time.ParseDuration(sub.Retry.MaxBackoff)
	if err != nil || maxBack <= 0 {
		return fmt.Errorf("retry.maxBackoff must be a positive duration")
	}
	if maxBack < initial {
		return fmt.Errorf("retry.maxBackoff must be >= retry.initialBackoff")
	}
	if len(sub.Retry.RetryOnStatus) > 64 {
		return fmt.Errorf("retry.retryOnStatus exceeds 64 entries")
	}
	seenStatus := map[string]bool{}
	normalizedStatus := make([]string, 0, len(sub.Retry.RetryOnStatus))
	for _, raw := range sub.Retry.RetryOnStatus {
		s := strings.TrimSpace(raw)
		if !eventStatusRE.MatchString(s) {
			return fmt.Errorf("retry.retryOnStatus entry %q must be 408, 429, or 5xx", raw)
		}
		if seenStatus[s] {
			continue
		}
		seenStatus[s] = true
		normalizedStatus = append(normalizedStatus, s)
	}
	sub.Retry.RetryOnStatus = normalizedStatus
	if sub.RetentionProtect == nil {
		truth := true
		sub.RetentionProtect = &truth
	}
	return nil
}

func Fingerprint(sub client.EventSubscription) string {
	cp := sub
	cp.ID = ""
	cp.CreatedAt = ""
	cp.UpdatedAt = ""
	cp.AcknowledgedCursor = ""
	cp.State = ""
	cp.Reason = ""
	cp.DeliveryCounts = nil
	cp.From = ""
	cp.Cursor = ""
	cp.IdempotencyKey = ""
	b, _ := json.Marshal(cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

func eventSubscriptionSlug(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			lastDash = false
		} else {
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 40 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func NewID(name string) string {
	if strings.TrimSpace(name) != "" {
		slug := eventSubscriptionSlug(name)
		if slug == "" {
			slug = "subscription"
		}
		sum := sha256.Sum256([]byte(name))
		return "sub-" + slug + "-" + hex.EncodeToString(sum[:4])
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "sub-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return "sub-" + hex.EncodeToString(b)
}

func (rec *Subscription) Response() client.EventSubscription {
	out := client.EventSubscription{
		SchemaVersion:      rec.SchemaVersion,
		ID:                 rec.ID,
		Name:               rec.Name,
		Description:        rec.Description,
		Enabled:            rec.Enabled,
		Workspace:          rec.Workspace,
		Environment:        rec.Environment,
		Filter:             rec.Filter,
		Delivery:           rec.Delivery,
		Retry:              rec.Retry,
		AcknowledgedCursor: rec.AcknowledgedCursor,
		State:              rec.State,
		Reason:             rec.Reason,
		CreatedAt:          rec.CreatedAt,
		UpdatedAt:          rec.UpdatedAt,
	}
	rp := rec.RetentionProtect
	out.RetentionProtect = &rp
	if out.State == "" {
		out.State = "active"
	}

	return out
}

// Update validates a partial definition and keeps the cursor at the same
// sequence when its filter binding changes.
func (s *Store) Update(current *Subscription, sub client.EventSubscription, preserve map[string]bool, logMeta events.Meta, at time.Time) error {
	rec := *current
	if preserve["id"] && sub.ID != "" && sub.ID != rec.ID {
		return fmt.Errorf("id is server-owned and cannot be changed")
	}
	if preserve["acknowledgedCursor"] && sub.AcknowledgedCursor != "" && sub.AcknowledgedCursor != rec.AcknowledgedCursor {
		return fmt.Errorf("acknowledgedCursor is server-owned; use the ack or replay endpoint")
	}
	if preserve["createdAt"] && sub.CreatedAt != "" && sub.CreatedAt != rec.CreatedAt {
		return fmt.Errorf("createdAt is server-owned and cannot be changed")
	}
	if preserve["updatedAt"] && sub.UpdatedAt != "" && sub.UpdatedAt != rec.UpdatedAt {
		return fmt.Errorf("updatedAt is server-owned and cannot be changed")
	}
	if preserve["state"] && sub.State != "" && sub.State != rec.State {
		return fmt.Errorf("state is server-owned and cannot be changed")
	}
	if err := Normalize(&sub, &rec, preserve); err != nil {
		return err
	}
	oldFilterHash := events.FilterHash(rec.Filter, rec.Workspace, rec.Environment)
	newFilterHash := events.FilterHash(sub.Filter, sub.Workspace, sub.Environment)
	rp := rec.RetentionProtect
	if sub.RetentionProtect != nil {
		rp = *sub.RetentionProtect
	}
	rec.Name = sub.Name
	rec.Description = sub.Description
	rec.Enabled = sub.Enabled
	rec.Workspace = sub.Workspace
	rec.Environment = sub.Environment
	rec.Filter = sub.Filter
	rec.Delivery = sub.Delivery
	rec.Retry = sub.Retry
	rec.RetentionProtect = rp
	// Rebind the cursor to the updated filter/scope while preserving its
	// position; otherwise a cursor minted under the old filter would be
	// rejected by reads/acks using the new configuration.
	if oldFilterHash != newFilterHash && rec.AcknowledgedCursor != "" && logMeta.LogID != "" {
		if claims, derr := events.DecodeCursor(rec.AcknowledgedCursor, logMeta); derr == nil {
			rec.AcknowledgedCursor = events.EncodeCursor(logMeta, claims.Seq, newFilterHash)
		}
	}
	rec.UpdatedAt = at.Format(time.RFC3339Nano)
	rec.State = "active"
	rec.Reason = ""
	rec.RequestFingerprint = Fingerprint(client.EventSubscription{
		SchemaVersion: events.SchemaVersion, Name: rec.Name, Description: rec.Description,
		Enabled: rec.Enabled, Workspace: rec.Workspace, Environment: rec.Environment,
		Filter: rec.Filter, Delivery: rec.Delivery, Retry: rec.Retry,
		RetentionProtect: &rp,
	})

	return s.SaveSubscription(&rec)
}
