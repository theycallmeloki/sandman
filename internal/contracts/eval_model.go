package contracts

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"sandman/client"
)

const (
	// EvaluatorVersion is part of the evaluation key identity.
	EvaluatorVersion = "sandman.dataset-contract-evaluator.v1"

	defaultMaxFiles   = 200
	defaultMaxBytes   = 8 << 20
	defaultMaxRecords = 100000
	maxDistinctTrack  = 10000
	maxFindings       = 4096
	maxGaps           = 256
)

// FileSource is one immutable dataset file the evaluator may read. Read is
// invoked lazily only for files selected by pathGlob and within the byte
// budget.
type FileSource struct {
	Path string
	Size int64
	Read func() ([]byte, error)
}

// BaselineRevision supplies a resolved revision baseline for drift checks.
type BaselineRevision struct {
	Revision   client.DatasetRevisionRef
	CommitTime time.Time
	Files      []FileSource
}

// Input is one contract evaluation request.
type Input struct {
	Contract    *client.DatasetContract
	ContractRef client.ContractRef
	Revision    client.DatasetRevisionRef
	PathGlob    string
	Files       []FileSource
	CommitTime  time.Time

	// EvaluationTime is the recorded request time when caller-supplied; zero
	// means "now". Explicit evaluationTime is part of the evaluation key
	// (freshness relativeTo evaluationTime must be deterministic).
	EvaluationTime time.Time

	// BaselineRevision is the resolved revision drift baseline, if any.
	BaselineRevision *BaselineRevision

	// BaselineContract is the resolved compatibility baseline contract, if
	// any. BaselineContractExplicit marks an explicit compatibility.baseline
	// that could not be resolved.
	BaselineContract         *client.DatasetContract
	BaselineContractRef      *client.ContractRef
	BaselineContractExplicit bool

	// MaxFiles, MaxBytes, MaxRecords bound evaluation work; zero uses the
	// evaluator defaults.
	MaxFiles   int
	MaxBytes   int
	MaxRecords int
}

// KeyInput is the canonical evaluation identity input.
type KeyInput struct {
	ContractHash   string
	RevisionCommit string
	PathGlob       string
	Baseline       string
	Options        string
}

// EvaluationKey computes the deterministic SHA-256 evaluation identity.
func EvaluationKey(k KeyInput) string {
	parts := []string{
		EvaluatorVersion,
		k.ContractHash,
		k.RevisionCommit,
		k.PathGlob,
		k.Baseline,
		k.Options,
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

type evaluator struct {
	in        Input
	now       time.Time
	findings  []client.ContractFinding
	findSeen  map[string]bool
	gaps      []client.ContractGap
	gapSeen   map[string]bool
	metrics   []client.ContractMetric
	truncated bool
}

func (e *evaluator) addGap(code, subject, msg string) {
	key := code + "\x00" + subject
	if e.gapSeen[key] || len(e.gaps) >= maxGaps {
		return
	}
	e.gapSeen[key] = true
	e.gaps = append(e.gaps, client.ContractGap{Code: code, Subject: subject, Message: msg})
}

func (e *evaluator) addFinding(code, kind, severity, subject, field, filePath, message string, expected, actual any, evidence *client.ContractFindingEvidence) {
	if len(e.findings) >= maxFindings {
		return
	}
	key := code + "\x00" + kind + "\x00" + subject + "\x00" + field + "\x00" + filePath + "\x00" + message
	if e.findSeen[key] {
		return
	}
	e.findSeen[key] = true
	e.findings = append(e.findings, client.ContractFinding{
		Code: code, Kind: kind, Severity: severity, Subject: subject,
		Field: field, Path: filePath, Message: message,
		Expected: expected, Actual: actual, Evidence: evidence,
	})
}

func (e *evaluator) addMetric(m client.ContractMetric) {
	if len(e.metrics) < maxFindings {
		e.metrics = append(e.metrics, m)
	}
}

func (e *evaluator) hasGap(code, subjectPrefix string) bool {
	for _, g := range e.gaps {
		if g.Code == code && (subjectPrefix == "" || strings.HasPrefix(g.Subject, subjectPrefix)) {
			return true
		}
	}
	return false
}

type rawRecord struct {
	File    string
	Index   int
	FromCSV bool
	Raw     map[string]any
	Order   []string
	Coerced map[string]any
}

type parsedFile struct {
	Path       string
	Size       int64
	Records    []rawRecord
	FieldOrder []string
}

// Evaluate runs all contract checks and returns the deterministic report.
