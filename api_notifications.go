package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"sandman/client"
)

func (d *daemon) registerNotificationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/notifications", d.instrument("notifications.get", hErr(d.notificationsGetH)))
	mux.HandleFunc("GET /api/v1/notifications/status", d.instrument("notifications.status", hErr(d.notificationsStatusH)))
	mux.HandleFunc("PUT /api/v1/notifications", d.instrument("notifications.put", hErr(d.notificationsPutH)))
	mux.HandleFunc("POST /api/v1/notifications/test", d.instrument("notifications.test", hErr(d.notificationsTestH)))
}

func (d *daemon) notificationsGetH(w http.ResponseWriter, r *http.Request) error {
	return d.notificationsStatusH(w, r)
}

func (d *daemon) notificationsStatusH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.notificationStatus()
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) notificationsPutH(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read notification config: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("notification config body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var cfg client.NotificationConfig
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("invalid notification config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid notification config: unexpected trailing data")
	}
	st, err := d.setNotificationConfig(cfg)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) notificationsTestH(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		EventID   string            `json:"eventId,omitempty"`
		EventType string            `json:"eventType,omitempty"`
		Pipeline  string            `json:"pipeline,omitempty"`
		JobID     string            `json:"jobId,omitempty"`
		State     string            `json:"state,omitempty"`
		Reason    string            `json:"reason,omitempty"`
		Fields    map[string]string `json:"fields,omitempty"`
	}
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read test request: %w", err)
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			return fmt.Errorf("invalid test request: %w", err)
		}
	}
	evType := strings.TrimSpace(body.EventType)
	if evType == "" {
		evType = "notification.test"
	}
	evID := strings.TrimSpace(body.EventID)
	if evID == "" {
		evID = fmt.Sprintf("test:%d", time.Now().UTC().UnixNano())
	}
	if _, err := d.emitNotificationEvent(client.NotificationEvent{
		ID: evID, Type: evType, Pipeline: body.Pipeline, JobID: body.JobID,
		State: body.State, Reason: body.Reason, Fields: body.Fields,
	}); err != nil {
		return err
	}
	st, err := d.notificationStatus()
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) setNotificationConfig(cfg client.NotificationConfig) (client.NotificationStatus, error) {
	m, err := d.notificationManager()
	if err != nil {
		return client.NotificationStatus{}, err
	}
	if m == nil {
		return client.NotificationStatus{}, fmt.Errorf("notification state directory is unavailable")
	}
	return m.SetConfig(cfg)
}

func (d *daemon) notificationStatus() (client.NotificationStatus, error) {
	m, err := d.notificationManager()
	if err != nil {
		return client.NotificationStatus{}, err
	}
	return m.Status(), nil
}
