package provenance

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

// CorruptProducer is the minimal job identity extracted from an unreadable
// producer job record.
type CorruptProducer struct {
	ID       string
	Pipeline string
}

// ReadCorruptProducerHint extracts the output commit and job identity from
// a job record that failed full decoding. It succeeds only when the file
// is readable JSON naming an output commit, so a corrupt unrelated record
// is never attributed to a commit.
func ReadCorruptProducerHint(jobDir, dirID string) (string, CorruptProducer, bool) {
	b, err := os.ReadFile(filepath.Join(jobDir, "job.json"))
	if err != nil {
		return "", CorruptProducer{}, false
	}
	var minimal struct {
		ID           string `json:"id"`
		Pipeline     string `json:"pipeline"`
		OutputCommit string `json:"outputCommit"`
	}
	if err := json.Unmarshal(b, &minimal); err != nil || minimal.OutputCommit == "" {
		return "", CorruptProducer{}, false
	}
	id := minimal.ID
	if id == "" {
		id = dirID
	}
	return minimal.OutputCommit, CorruptProducer{ID: id, Pipeline: minimal.Pipeline}, true
}
