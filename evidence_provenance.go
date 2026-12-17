package main

// Explicit provenance gap detection for unreadable producer job records.
// Lineage and trace never fabricate job evidence: when a job record exists
// but cannot be decoded, the report carries unreadable_producer_job with
// the job id instead of silently treating an output commit as a source
// revision or dropping the derivation.

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type lineageCorruptProducer struct {
	ID       string
	Pipeline string
}

// readCorruptProducerHint extracts the output commit and job identity from
// a job record that failed full decoding. It succeeds only when the file
// is readable JSON naming an output commit, so a corrupt unrelated record
// is never attributed to a commit.
func readCorruptProducerHint(jobDir, dirID string) (string, lineageCorruptProducer, bool) {
	b, err := os.ReadFile(filepath.Join(jobDir, "job.json"))
	if err != nil {
		return "", lineageCorruptProducer{}, false
	}
	var minimal struct {
		ID           string `json:"id"`
		Pipeline     string `json:"pipeline"`
		OutputCommit string `json:"outputCommit"`
	}
	if err := json.Unmarshal(b, &minimal); err != nil || minimal.OutputCommit == "" {
		return "", lineageCorruptProducer{}, false
	}
	id := minimal.ID
	if id == "" {
		id = dirID
	}
	return minimal.OutputCommit, lineageCorruptProducer{ID: id, Pipeline: minimal.Pipeline}, true
}
