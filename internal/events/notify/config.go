package notify

import (
	"fmt"
	"net/url"
	"strings"
	"text/template"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

const (
	configName  = "config.json"
	stateName   = "state.json"
	maxAttempts = 5
	maxRetained = 2000
	defaultBase = "1s"
	defaultMax  = "5m"
)

func defaultConfig() client.NotificationConfig {
	return client.NotificationConfig{
		SchemaVersion:  client.NotificationSchemaVersion,
		MaxAttempts:    maxAttempts,
		RetryBaseDelay: defaultBase,
		RetryMaxDelay:  defaultMax,
		Integrations:   []client.NotificationIntegration{},
	}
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

func normalizeConfig(cfg *client.NotificationConfig) error {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.NotificationSchemaVersion
	}
	if cfg.SchemaVersion != client.NotificationSchemaVersion {
		return fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.NotificationSchemaVersion)
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = maxAttempts
	}
	if cfg.MaxAttempts < 1 || cfg.MaxAttempts > 20 {
		return fmt.Errorf("maxAttempts must be 1..20")
	}
	if cfg.RetryBaseDelay == "" {
		cfg.RetryBaseDelay = defaultBase
	}
	if cfg.RetryMaxDelay == "" {
		cfg.RetryMaxDelay = defaultMax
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

func cloneConfig(in client.NotificationConfig) client.NotificationConfig {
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
