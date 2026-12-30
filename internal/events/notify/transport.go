package notify

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

func sendEmail(host string, port int, username, password, from string, to []string, msg []byte) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	var auth smtp.Auth
	if username != "" {
		auth = smtp.PlainAuth("", username, password, host)
	}
	return smtp.SendMail(addr, auth, from, to, msg)
}

func (m *Manager) deliverOne(integ client.NotificationIntegration, ev client.NotificationEvent, password string, secrets []string) (statusCode int, err error) {
	body, err := renderBody(integ, ev)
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
			return 0, fmt.Errorf("%s", redactError(err, secrets, integ.URL))
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			detail := strings.TrimSpace(redactText(string(respBody), secrets))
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
		msg := emailMessage(integ.Email.From, integ.Email.To, subject, body)
		send := m.emailSend
		if send == nil {
			send = sendEmail
		}
		if err := send(integ.Email.Host, integ.Email.Port, integ.Email.Username, password, integ.Email.From, integ.Email.To, msg); err != nil {
			return 0, fmt.Errorf("%s", redactError(err, secrets, ""))
		}
		return 0, nil
	default:
		return 0, fmt.Errorf("unsupported integration type %q", integ.Type)
	}
}
