package capacity

import (
	"encoding/json"
	"fmt"
	"time"

	"sandman/client"
)

// Error carries a stable capacity error code for API adapters.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return e.Message }

// Sample serializes collection while allowing concurrent reads during capture.
func (m *Manager) Sample(now time.Time, trigger string, capture func(time.Time, client.CapacityConfig) (client.CapacitySample, error)) (client.CapacitySampleResult, error) {
	m.mu.Lock()
	cfg := cloneCapacityConfig(m.cfg)
	parsed := m.parsed
	due := m.nextDue
	if !cfg.History.Enabled {
		m.mu.Unlock()
		if trigger == "manual" {
			return client.CapacitySampleResult{}, &Error{Code: "capacity_history_disabled", Message: "capacity history collection is disabled"}
		}
		return client.CapacitySampleResult{}, nil
	}
	if m.sampling {
		if trigger == "manual" {
			m.mu.Unlock()
			return client.CapacitySampleResult{}, &Error{Code: "capacity_history_sample_in_progress", Message: "capacity history sample is already in progress"}
		}
		m.state.DroppedSamples++
		m.state.LastErrorCode = "capacity_history_sample_in_progress"
		_ = m.saveStateLocked()
		m.mu.Unlock()
		return client.CapacitySampleResult{}, nil
	}
	m.sampling = true
	m.state.LastAttemptAt = now.UTC().Format(time.RFC3339Nano)
	m.mu.Unlock()

	recordFailure := func(errCode string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.sampling = false
		m.state.ConsecutiveFailures++
		m.state.DroppedSamples++
		m.state.LastErrorCode = errCode
		_ = m.saveStateLocked()
	}

	sample, err := capture(now, cfg)
	if err != nil {
		recordFailure("capacity_history_snapshot_failed")
		return client.CapacitySampleResult{}, &Error{Code: "capacity_history_snapshot_failed", Message: fmt.Sprintf("capacity snapshot failed: %v", err)}
	}
	line, err := json.Marshal(sample)
	if err != nil {
		recordFailure("capacity_history_encode_failed")
		return client.CapacitySampleResult{}, &Error{Code: "capacity_history_persistence_failed", Message: fmt.Sprintf("encode capacity sample: %v", err)}
	}
	line = append(line, '\n')
	if m.dir == "" {
		recordFailure("capacity_history_write_failed")
		return client.CapacitySampleResult{}, &Error{Code: "capacity_history_persistence_failed", Message: "persist capacity sample: daemon has no state directory"}
	}
	seq, _, err := writeCapacitySampleLine(m.segmentsDir(), line, parsed.SegmentBytes, now)
	if err != nil {
		recordFailure("capacity_history_write_failed")
		return client.CapacitySampleResult{}, &Error{Code: "capacity_history_persistence_failed", Message: fmt.Sprintf("persist capacity sample: %v", err)}
	}
	warning, pruneErr := pruneCapacitySegments(m.segmentsDir(), parsed.MaxAge, parsed.MaxBytes, now)
	if pruneErr != nil {
		warning = "history retention prune failed: " + pruneErr.Error()
	}
	result := client.CapacitySampleResult{
		SchemaVersion: client.CapacityHistorySchemaVersion,
		CollectedAt:   sample.CollectedAt,
		Trigger:       trigger,
		Measurement:   client.CapacityMeasurementMeasured,
		SizeBytes:     int64(len(line)),
		Segment:       seq,
		Missing:       append([]string(nil), sample.Missing...),
		Truncated:     sample.Truncated,
	}
	if result.Missing == nil {
		result.Missing = []string{}
	}
	m.mu.Lock()
	m.state.SchemaVersion = client.CapacityHistorySchemaVersion
	m.state.LastSuccessAt = sample.CollectedAt
	m.state.SamplesTotal++
	m.state.LastSampleBytes = int64(len(line))
	m.state.Truncated = sample.Truncated
	m.state.RetentionWarning = warning
	// A config change during capture may have rescheduled or disabled collection.
	if trigger == "scheduled" && m.nextDue.Equal(due) && m.cfg.History.Enabled {
		m.nextDue = now.Add(parsed.SampleInterval)
	}
	m.sampling = false
	m.state.ConsecutiveFailures = 0
	m.state.LastErrorCode = ""
	err = m.saveStateLocked()
	m.mu.Unlock()
	if err != nil {
		return client.CapacitySampleResult{}, &Error{Code: "capacity_history_persistence_failed", Message: fmt.Sprintf("persist capacity history state: %v", err)}
	}
	return result, nil
}
