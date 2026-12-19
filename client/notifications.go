package client

// Notification wire contract: durable webhook/chat/email integrations with
// event filters, templating, bounded retry/backoff, deduplication, and
// secret redaction. Shared by GET/PUT /api/v1/notifications,
// GET /api/v1/notifications/status, POST /api/v1/notifications/test, and the
// `sandman notifications` CLI verbs.
const NotificationSchemaVersion = 1

// NotificationEmail is the SMTP transport configuration for an email
// integration. Secret material is referenced by SecretRef, never embedded.
type NotificationEmail struct {
	Host     string   `json:"host"`
	Port     int      `json:"port,omitempty"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	Username string   `json:"username,omitempty"`
}

// NotificationIntegration is one configured delivery target. Events is a
// filter list supporting exact types, "*"wildcard, and "prefix.*" patterns;
// empty matches all events. SecretRef names a secret store entry whose value
// is used as the webhook/chat Authorization bearer token or SMTP password
// and is never persisted in notification config/state.
type NotificationIntegration struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"` // webhook | chat | email
	Enabled    bool               `json:"enabled"`
	Events     []string           `json:"events,omitempty"`
	URL        string             `json:"url,omitempty"`
	ChatFormat string             `json:"chatFormat,omitempty"` // slack | discord | generic
	SecretRef  string             `json:"secretRef,omitempty"`
	Template   string             `json:"template,omitempty"`
	Email      *NotificationEmail `json:"email,omitempty"`
}

// NotificationConfig is the durable notification configuration.
type NotificationConfig struct {
	SchemaVersion  int                       `json:"schemaVersion"`
	Enabled        bool                      `json:"enabled"`
	MaxAttempts    int                       `json:"maxAttempts,omitempty"`
	RetryBaseDelay string                    `json:"retryBaseDelay,omitempty"`
	RetryMaxDelay  string                    `json:"retryMaxDelay,omitempty"`
	Integrations   []NotificationIntegration `json:"integrations"`
}

// NotificationEvent is the sanitized event delivered to matching
// integrations. Fields are flat string values for templating; sensitive
// keys and secret values are redacted before persistence/delivery.
type NotificationEvent struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Timestamp string            `json:"timestamp"`
	Pipeline  string            `json:"pipeline,omitempty"`
	JobID     string            `json:"jobId,omitempty"`
	State     string            `json:"state,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

// NotificationDelivery is one durable delivery attempt chain.
type NotificationDelivery struct {
	ID              string `json:"id"`
	EventID         string `json:"eventId"`
	EventType       string `json:"eventType"`
	IntegrationID   string `json:"integrationId"`
	IntegrationType string `json:"integrationType"`
	Status          string `json:"status"` // pending | delivered | dead
	Attempts        int    `json:"attempts"`
	MaxAttempts     int    `json:"maxAttempts"`
	NextAttemptAt   string `json:"nextAttemptAt,omitempty"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	LastAttemptAt   string `json:"lastAttemptAt,omitempty"`
	DeliveredAt     string `json:"deliveredAt,omitempty"`
	LastStatusCode  int    `json:"lastStatusCode,omitempty"`
	LastError       string `json:"lastError,omitempty"`
}

// NotificationStatus is returned by notification status/config endpoints.
type NotificationStatus struct {
	SchemaVersion int                    `json:"schemaVersion"`
	GeneratedAt   string                 `json:"generatedAt"`
	Enabled       bool                   `json:"enabled"`
	Config        NotificationConfig     `json:"config"`
	Pending       int                    `json:"pending"`
	Delivered     int                    `json:"delivered"`
	Dead          int                    `json:"dead"`
	Deliveries    []NotificationDelivery `json:"deliveries"`
}

// Notifications fetches notification config/status and durable delivery
// state.
func (c *Client) Notifications() (NotificationStatus, error) {
	var out NotificationStatus
	err := c.do("GET", "/api/v1/notifications/status", nil, &out)
	return out, err
}

// NotificationStatus fetches the notification status document.
func (c *Client) NotificationStatus() (NotificationStatus, error) {
	return c.Notifications()
}

// SetNotifications replaces the notification config after server-side
// validation and returns the updated status.
func (c *Client) SetNotifications(cfg NotificationConfig) (NotificationStatus, error) {
	var out NotificationStatus
	err := c.do("PUT", "/api/v1/notifications", cfg, &out)
	return out, err
}

// TestNotification enqueues a test event (idempotent by event ID) and
// returns the resulting status.
func (c *Client) TestNotification(eventType, reason string) (NotificationStatus, error) {
	body := map[string]string{"eventType": eventType, "reason": reason}
	var out NotificationStatus
	err := c.do("POST", "/api/v1/notifications/test", body, &out)
	return out, err
}
