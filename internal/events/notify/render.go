package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"

	"sandman/client"
)

func summary(ev client.NotificationEvent) string {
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

func renderBody(integ client.NotificationIntegration, ev client.NotificationEvent) ([]byte, error) {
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
	summary := summary(ev)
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

func emailMessage(from string, to []string, subject string, body []byte) []byte {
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
