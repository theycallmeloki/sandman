package cli

// `sandman job compare <job-a> <job-b>` (sandman-q9y.3.5): compare two jobs
// by their immutable reproducibility manifests and lineage. Comparison is
// read-only: it fetches both manifests through the existing client API and
// never mutates a job, manifest, or server state. Registration lives in
// registerJobCompareCommands so cli.go's newJobCmd() can attach the
// subcommand; tests construct a job command and call this helper directly
// until that call is wired.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
)

// JobCompareSchemaVersion is the stable schema version of the JSON report
// emitted by `sandman job compare --json`.
const JobCompareSchemaVersion = 1

const (
	jobCompareMaxInlineListItems = 6
	jobCompareMaxInlineListChars = 120
	jobCompareMaxReasonChars     = 200
	jobCompareMaxInputTextChars  = 160
	jobCompareMaxAttempts        = 20
)

// JobCompareReport is the versioned, deterministic comparison document. It
// contains summaries only — never raw large nested metadata (environment
// names, command arguments, worker labels, attempt lists, or long reasons
// are represented by bounded previews, counts, and content digests).
type JobCompareReport struct {
	SchemaVersion int                    `json:"schemaVersion"`
	Identical     bool                   `json:"identical"`
	Differences   []JobCompareDifference `json:"differences"`
	A             JobCompareSide         `json:"a"`
	B             JobCompareSide         `json:"b"`
}

// JobCompareDifference is one changed compared field. A and B are concise,
// deterministic display forms (summarized when the underlying value is
// large) so they stay safe for automation and terminal output.
type JobCompareDifference struct {
	Field string `json:"field"`
	A     string `json:"a"`
	B     string `json:"b"`
}

// JobCompareInput is one normalized input binding from a manifest.
type JobCompareInput struct {
	Path   []int  `json:"path"`
	Key    string `json:"key"`
	Name   string `json:"name"`
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

// JobCompareWorker summarizes the worker that executed a job. Labels are
// represented by a count and a content digest rather than a full dump.
type JobCompareWorker struct {
	Identity     string `json:"identity"`
	Kind         string `json:"kind"`
	LabelCount   int    `json:"labelCount"`
	LabelsDigest string `json:"labelsDigest"`
}

// JobCompareTransform summarizes the redacted transform metadata. Command,
// environment-name, and secret-name lists are reduced to counts and content
// digests; environment values and secret material are never present.
type JobCompareTransform struct {
	Hash                 string `json:"hash"`
	Image                string `json:"image"`
	CmdCount             int    `json:"cmdCount"`
	CmdDigest            string `json:"cmdDigest"`
	Workdir              string `json:"workdir"`
	User                 string `json:"user"`
	AcceptReturnCode     int    `json:"acceptReturnCode"`
	EnvNameCount         int    `json:"envNameCount"`
	EnvNamesDigest       string `json:"envNamesDigest"`
	SecretNameCount      int    `json:"secretNameCount"`
	SecretNamesDigest    string `json:"secretNamesDigest"`
	SecretEnvNameCount   int    `json:"secretEnvNameCount"`
	SecretEnvNamesDigest string `json:"secretEnvNamesDigest"`
	DatumTries           int    `json:"datumTries"`
	DatumTimeout         string `json:"datumTimeout"`
	JobTimeout           string `json:"jobTimeout"`
}

// JobCompareAttempt is one bounded attempt summary. Reason is shortened
// when it is long and large attempt lists are capped by JobCompareSide.
type JobCompareAttempt struct {
	Number        int    `json:"number"`
	JobID         string `json:"jobId"`
	Started       string `json:"started"`
	Finished      string `json:"finished"`
	State         string `json:"state"`
	Reason        string `json:"reason"`
	RetriedDatums int    `json:"retriedDatums"`
}

// JobCompareTiming holds a job's lifecycle timestamps.
type JobCompareTiming struct {
	Queued           string `json:"queued"`
	ExecutionStarted string `json:"executionStarted"`
	Finished         string `json:"finished"`
	CreatedAt        string `json:"createdAt"`
}

// JobCompareDatums holds a job's datum outcome counts.
type JobCompareDatums struct {
	Count     int `json:"count"`
	Processed int `json:"processed"`
	Recovered int `json:"recovered"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
	Retried   int `json:"retried"`
	MaxTries  int `json:"maxTries"`
}

// JobCompareDatumFile is one immutable stored-blob output/input reference
// of a datum result: output-relative path, content-addressed blob hash,
// and size in bytes.
type JobCompareDatumFile struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size"`
}

// JobCompareDatumResult is one datum's immutable result evidence in a
// compared manifest: outcome, input hash and file refs, output blob refs,
// owning output commit, execution identity, carried-replay provenance, and
// retry evidence. Sorted by datum id.
type JobCompareDatumResult struct {
	DatumID                 string                   `json:"datumId"`
	Outcome                 string                   `json:"outcome"`
	InputHash               string                   `json:"inputHash"`
	InputFiles              []JobCompareDatumFile    `json:"inputFiles"`
	OutputFiles             []JobCompareDatumFile    `json:"outputFiles"`
	OutputCommit            string                   `json:"outputCommit"`
	CarriedFromJob          string                   `json:"carriedFromJob"`
	CarriedFromOutputCommit string                   `json:"carriedFromOutputCommit"`
	ExecutionIdentity       client.ExecutionIdentity `json:"executionIdentity"`
	Tries                   int                      `json:"tries"`
	Started                 string                   `json:"started"`
	Finished                string                   `json:"finished"`
	Reason                  string                   `json:"reason"`
}

// JobCompareSide is the stable summary of one compared job manifest.
type JobCompareSide struct {
	JobID               string                  `json:"jobId"`
	ManifestID          string                  `json:"manifestId"`
	Pipeline            string                  `json:"pipeline"`
	PipelineVersion     int                     `json:"pipelineVersion"`
	PipelineVersionRef  string                  `json:"pipelineVersionRef"`
	State               string                  `json:"state"`
	Reason              string                  `json:"reason"`
	InputBindingVersion int                     `json:"inputBindingVersion"`
	Inputs              []JobCompareInput       `json:"inputs"`
	InputCommits        []string                `json:"inputCommits"`
	Image               string                  `json:"image"`
	ImageDigest         *string                 `json:"imageDigest"`
	Worker              JobCompareWorker        `json:"worker"`
	Transform           JobCompareTransform     `json:"transform"`
	Attempts            []JobCompareAttempt     `json:"attempts"`
	AttemptCount        int                     `json:"attemptCount"`
	AttemptsDigest      string                  `json:"attemptsDigest"`
	AttemptsTruncated   bool                    `json:"attemptsTruncated"`
	Timing              JobCompareTiming        `json:"timing"`
	Datums              JobCompareDatums        `json:"datums"`
	DatumResults        []JobCompareDatumResult `json:"datumResults"`
	OutputCommit        string                  `json:"outputCommit"`
	ReplayOf            string                  `json:"replayOf"`
	ReplayMode          string                  `json:"replayMode"`
	ReplayBranch        string                  `json:"replayBranch"`
}

// registerJobCompareCommands attaches the compare subcommand to the job
// command.
func registerJobCompareCommands(cmd *cobra.Command) {
	cmd.AddCommand(newJobCompareCmd())
}

func newJobCompareCmd() *cobra.Command {
	var jsonMode bool
	cmd := &cobra.Command{
		Use:   "compare <job-a> <job-b>",
		Short: "compare two jobs' reproducibility manifests and lineage (read-only)",
		Args:  cobra.ExactArgs(2),
		Run: func(c *cobra.Command, args []string) {
			a, err := cliClient().GetJobManifest(args[0])
			if err != nil {
				dieErr("job compare", fmt.Errorf("job %s: %w", args[0], err), "")
			}
			b, err := cliClient().GetJobManifest(args[1])
			if err != nil {
				dieErr("job compare", fmt.Errorf("job %s: %w", args[1], err), "")
			}
			report := CompareJobManifests(a, b)
			out := c.OutOrStdout()
			if jsonMode {
				enc, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					die("job compare: encode JSON: "+err.Error(), 1)
				}
				_, _ = fmt.Fprintln(out, string(enc))
				return
			}
			writeJobCompareText(out, report)
		},
	}
	cmd.Flags().BoolVar(&jsonMode, "json", false, "emit the stable JSON comparison report")
	return cmd
}

// CompareJobManifests compares two manifests and returns a deterministic
// report. Job IDs and manifest IDs identify the two sides but are not
// differences: two manifests whose compared execution fields all match are
// reported identical.
func CompareJobManifests(a, b client.JobManifest) JobCompareReport {
	sideA := buildJobCompareSide(a)
	sideB := buildJobCompareSide(b)
	var fields []compareField
	add := func(name string, av, bv compareValue) {
		fields = append(fields, compareField{name: name, a: av, b: bv})
	}

	add("pipeline", stringValue(a.Pipeline), stringValue(b.Pipeline))
	add("pipelineVersion", intValue(a.PipelineVersion), intValue(b.PipelineVersion))
	add("pipelineVersionRef", stringValue(a.PipelineVersionRef), stringValue(b.PipelineVersionRef))
	add("state", stringValue(a.State), stringValue(b.State))
	add("reason", textValue(a.Reason, jobCompareMaxReasonChars), textValue(b.Reason, jobCompareMaxReasonChars))
	add("inputBindingVersion", intValue(a.InputBindingVersion), intValue(b.InputBindingVersion))

	add("inputs.count", intValue(len(sideA.Inputs)), intValue(len(sideB.Inputs)))
	maxInputs := len(sideA.Inputs)
	if len(sideB.Inputs) > maxInputs {
		maxInputs = len(sideB.Inputs)
	}
	for i := range maxInputs {
		ai, aok := inputAt(sideA.Inputs, i)
		bi, bok := inputAt(sideB.Inputs, i)
		prefix := fmt.Sprintf("inputs[%d]", i)
		addInputValue := func(prop string, av, bv compareValue) {
			if !aok {
				av = missingValue()
			}
			if !bok {
				bv = missingValue()
			}
			add(prefix+"."+prop, av, bv)
		}
		av := inputCompareValues{ai}
		bv := inputCompareValues{bi}
		addInputValue("path", av.path(), bv.path())
		addInputValue("key", av.key(), bv.key())
		addInputValue("name", av.name(), bv.name())
		addInputValue("repo", av.repo(), bv.repo())
		addInputValue("branch", av.branch(), bv.branch())
		addInputValue("commit", av.commit(), bv.commit())
	}
	add("inputCommits", listValue(a.InputCommits), listValue(b.InputCommits))

	add("image", stringValue(a.Image), stringValue(b.Image))
	add("imageDigest", digestValue(a.ImageDigest), digestValue(b.ImageDigest))

	add("worker.identity", stringValue(a.Worker.Identity), stringValue(b.Worker.Identity))
	add("worker.kind", stringValue(a.Worker.Kind), stringValue(b.Worker.Kind))
	add("worker.labels", listValue(a.Worker.Labels), listValue(b.Worker.Labels))

	add("transform.hash", stringValue(a.Transform.Hash), stringValue(b.Transform.Hash))
	add("transform.image", stringValue(a.Transform.Image), stringValue(b.Transform.Image))
	add("transform.cmd", listValue(a.Transform.Cmd), listValue(b.Transform.Cmd))
	add("transform.workdir", textValue(a.Transform.Workdir, jobCompareMaxInputTextChars), textValue(b.Transform.Workdir, jobCompareMaxInputTextChars))
	add("transform.user", stringValue(a.Transform.User), stringValue(b.Transform.User))
	add("transform.acceptReturnCode", intValue(a.Transform.AcceptReturnCode), intValue(b.Transform.AcceptReturnCode))
	add("transform.envNames", listValue(a.Transform.EnvNames), listValue(b.Transform.EnvNames))
	add("transform.secretNames", listValue(a.Transform.SecretNames), listValue(b.Transform.SecretNames))
	add("transform.secretEnvNames", listValue(a.Transform.SecretEnvNames), listValue(b.Transform.SecretEnvNames))
	add("transform.datumTries", intValue(a.Transform.DatumTries), intValue(b.Transform.DatumTries))
	add("transform.datumTimeout", stringValue(a.Transform.DatumTimeout), stringValue(b.Transform.DatumTimeout))
	add("transform.jobTimeout", stringValue(a.Transform.JobTimeout), stringValue(b.Transform.JobTimeout))

	attemptsA := normalizedAttempts(a.Attempts)
	attemptsB := normalizedAttempts(b.Attempts)
	add("attempts.count", intValue(len(attemptsA)), intValue(len(attemptsB)))
	maxAttempts := len(attemptsA)
	if len(attemptsB) > maxAttempts {
		maxAttempts = len(attemptsB)
	}
	for i := range maxAttempts {
		aat, aok := attemptAt(attemptsA, i)
		bat, bok := attemptAt(attemptsB, i)
		prefix := fmt.Sprintf("attempts[%d]", i)
		addAttemptValue := func(prop string, av, bv compareValue) {
			if !aok {
				av = missingValue()
			}
			if !bok {
				bv = missingValue()
			}
			add(prefix+"."+prop, av, bv)
		}
		av := attemptCompareValues{aat}
		bv := attemptCompareValues{bat}
		addAttemptValue("number", av.number(), bv.number())
		addAttemptValue("jobId", av.jobID(), bv.jobID())
		addAttemptValue("started", av.started(), bv.started())
		addAttemptValue("finished", av.finished(), bv.finished())
		addAttemptValue("state", av.state(), bv.state())
		addAttemptValue("reason", av.reason(), bv.reason())
		addAttemptValue("retriedDatums", av.retriedDatums(), bv.retriedDatums())
	}

	add("timestamps.queued", stringValue(a.Timestamps.Queued), stringValue(b.Timestamps.Queued))
	add("timestamps.executionStarted", stringValue(a.Timestamps.ExecutionStarted), stringValue(b.Timestamps.ExecutionStarted))
	add("timestamps.finished", stringValue(a.Timestamps.Finished), stringValue(b.Timestamps.Finished))
	add("createdAt", stringValue(a.CreatedAt), stringValue(b.CreatedAt))
	add("datums", datumsValue(a.Datums), datumsValue(b.Datums))

	datumResultsA := normalizedDatumResults(a.DatumResults)
	datumResultsB := normalizedDatumResults(b.DatumResults)
	add("datumResults.count", intValue(len(datumResultsA)), intValue(len(datumResultsB)))
	datumIDSet := map[string]bool{}
	for _, dr := range datumResultsA {
		datumIDSet[dr.DatumID] = true
	}
	for _, dr := range datumResultsB {
		datumIDSet[dr.DatumID] = true
	}
	datumIDs := make([]string, 0, len(datumIDSet))
	for id := range datumIDSet {
		datumIDs = append(datumIDs, id)
	}
	sort.Strings(datumIDs)
	for i, id := range datumIDs {
		da, aok := datumResultAt(datumResultsA, id)
		db, bok := datumResultAt(datumResultsB, id)
		prefix := fmt.Sprintf("datumResults[%d]", i)
		addDatumValue := func(prop string, av, bv compareValue) {
			if !aok {
				av = missingValue()
			}
			if !bok {
				bv = missingValue()
			}
			add(prefix+"."+prop, av, bv)
		}
		av := datumResultCompareValues{da}
		bv := datumResultCompareValues{db}
		addDatumValue("datumId", av.datumID(), bv.datumID())
		addDatumValue("outcome", av.outcome(), bv.outcome())
		addDatumValue("inputHash", av.inputHash(), bv.inputHash())
		addDatumValue("inputFiles", av.inputFiles(), bv.inputFiles())
		addDatumValue("outputFiles", av.outputFiles(), bv.outputFiles())
		addDatumValue("outputCommit", av.outputCommit(), bv.outputCommit())
		addDatumValue("carriedFromJob", av.carriedFromJob(), bv.carriedFromJob())
		addDatumValue("carriedFromOutputCommit", av.carriedFromOutputCommit(), bv.carriedFromOutputCommit())
		addDatumValue("executionIdentity", av.executionIdentity(), bv.executionIdentity())
		addDatumValue("tries", av.tries(), bv.tries())
		addDatumValue("started", av.started(), bv.started())
		addDatumValue("finished", av.finished(), bv.finished())
		addDatumValue("reason", av.reason(), bv.reason())
	}

	add("outputCommit", stringValue(a.OutputCommit), stringValue(b.OutputCommit))
	add("replayOf", stringValue(a.ReplayOf), stringValue(b.ReplayOf))
	add("replayMode", stringValue(a.ReplayMode), stringValue(b.ReplayMode))
	add("replayBranch", stringValue(a.ReplayBranch), stringValue(b.ReplayBranch))

	diffs := make([]JobCompareDifference, 0)
	for _, f := range fields {
		if f.changed() {
			diffs = append(diffs, JobCompareDifference{
				Field: f.name,
				A:     f.a.display(),
				B:     f.b.display(),
			})
		}
	}
	return JobCompareReport{
		SchemaVersion: JobCompareSchemaVersion,
		Identical:     len(diffs) == 0,
		Differences:   diffs,
		A:             sideA,
		B:             sideB,
	}
}

func buildJobCompareSide(m client.JobManifest) JobCompareSide {
	inputs := normalizedInputs(m.Inputs)
	commits := normalizedStrings(m.InputCommits)
	attempts := normalizedAttempts(m.Attempts)
	shownAttempts := make([]JobCompareAttempt, 0, min(len(attempts), jobCompareMaxAttempts))
	for i, at := range attempts {
		if i >= jobCompareMaxAttempts {
			break
		}
		shownAttempts = append(shownAttempts, JobCompareAttempt{
			Number:        at.Number,
			JobID:         at.JobID,
			Started:       at.Started,
			Finished:      at.Finished,
			State:         at.State,
			Reason:        summarizeText(at.Reason, jobCompareMaxReasonChars),
			RetriedDatums: at.RetriedDatums,
		})
	}
	attemptsDigest := ""
	if len(attempts) > 0 {
		attemptsDigest = "sha256:" + digestBytes([]byte(canonicalJSON(attempts)))
	}
	return JobCompareSide{
		JobID:               m.JobID,
		ManifestID:          m.ID,
		Pipeline:            m.Pipeline,
		PipelineVersion:     m.PipelineVersion,
		PipelineVersionRef:  m.PipelineVersionRef,
		State:               m.State,
		Reason:              summarizeText(m.Reason, jobCompareMaxReasonChars),
		InputBindingVersion: m.InputBindingVersion,
		Inputs:              inputs,
		InputCommits:        commits,
		Image:               m.Image,
		ImageDigest:         cloneStringPtr(m.ImageDigest),
		Worker: JobCompareWorker{
			Identity:     m.Worker.Identity,
			Kind:         m.Worker.Kind,
			LabelCount:   len(m.Worker.Labels),
			LabelsDigest: digestStrings(m.Worker.Labels),
		},
		Transform: JobCompareTransform{
			Hash:                 m.Transform.Hash,
			Image:                m.Transform.Image,
			CmdCount:             len(m.Transform.Cmd),
			CmdDigest:            digestStrings(m.Transform.Cmd),
			Workdir:              m.Transform.Workdir,
			User:                 m.Transform.User,
			AcceptReturnCode:     m.Transform.AcceptReturnCode,
			EnvNameCount:         len(m.Transform.EnvNames),
			EnvNamesDigest:       digestStrings(m.Transform.EnvNames),
			SecretNameCount:      len(m.Transform.SecretNames),
			SecretNamesDigest:    digestStrings(m.Transform.SecretNames),
			SecretEnvNameCount:   len(m.Transform.SecretEnvNames),
			SecretEnvNamesDigest: digestStrings(m.Transform.SecretEnvNames),
			DatumTries:           m.Transform.DatumTries,
			DatumTimeout:         m.Transform.DatumTimeout,
			JobTimeout:           m.Transform.JobTimeout,
		},
		Attempts:          shownAttempts,
		AttemptCount:      len(attempts),
		AttemptsDigest:    attemptsDigest,
		AttemptsTruncated: len(attempts) > jobCompareMaxAttempts,
		Timing: JobCompareTiming{
			Queued:           m.Timestamps.Queued,
			ExecutionStarted: m.Timestamps.ExecutionStarted,
			Finished:         m.Timestamps.Finished,
			CreatedAt:        m.CreatedAt,
		},
		Datums: JobCompareDatums{
			Count:     m.Datums.Count,
			Processed: m.Datums.Processed,
			Recovered: m.Datums.Recovered,
			Failed:    m.Datums.Failed,
			Skipped:   m.Datums.Skipped,
			Retried:   m.Datums.Retried,
			MaxTries:  m.Datums.MaxTries,
		},
		DatumResults: normalizedDatumResults(m.DatumResults),
		OutputCommit: m.OutputCommit,
		ReplayOf:     m.ReplayOf,
		ReplayMode:   m.ReplayMode,
		ReplayBranch: m.ReplayBranch,
	}
}

func writeJobCompareText(w io.Writer, report JobCompareReport) {
	fmt.Fprintf(w, "job compare: %s (%s) vs %s (%s)\n",
		displayText(report.A.JobID), displayText(report.A.ManifestID),
		displayText(report.B.JobID), displayText(report.B.ManifestID))
	if report.Identical {
		fmt.Fprintf(w, "result: executions are identical (all compared fields match)\n")
	} else {
		fmt.Fprintf(w, "result: executions differ in %d field(s)\n", len(report.Differences))
		for _, d := range report.Differences {
			fmt.Fprintf(w, "  changed %s: %s -> %s\n", d.Field, d.A, d.B)
		}
	}
	fmt.Fprintf(w, "a:\n")
	writeJobCompareSideText(w, report.A)
	fmt.Fprintf(w, "b:\n")
	writeJobCompareSideText(w, report.B)
}

func writeJobCompareSideText(w io.Writer, s JobCompareSide) {
	fmt.Fprintf(w, "  job=%s manifest=%s pipeline=%s@%d",
		displayText(s.JobID), displayText(s.ManifestID), displayText(s.Pipeline), s.PipelineVersion)
	if s.PipelineVersionRef != "" {
		fmt.Fprintf(w, " ref=%s", s.PipelineVersionRef)
	}
	fmt.Fprintf(w, " state=%s", displayText(s.State))
	if s.Reason != "" {
		fmt.Fprintf(w, " reason=%s", s.Reason)
	}
	_, _ = fmt.Fprintln(w)
	fmt.Fprintf(w, "  inputs: %d binding(s), commits=%s\n", len(s.Inputs), summarizeList(s.InputCommits))
	fmt.Fprintf(w, "  image: %s digest=%s\n", displayText(s.Image), digestText(s.ImageDigest))
	fmt.Fprintf(w, "  worker: identity=%s kind=%s labels=%d digest=%s\n",
		displayText(s.Worker.Identity), displayText(s.Worker.Kind),
		s.Worker.LabelCount, orNone(s.Worker.LabelsDigest))
	fmt.Fprintf(w, "  transform: hash=%s image=%s cmd=%d envNames=%d secretNames=%d secretEnvNames=%d workdir=%s user=%s\n",
		displayText(s.Transform.Hash), displayText(s.Transform.Image),
		s.Transform.CmdCount, s.Transform.EnvNameCount, s.Transform.SecretNameCount,
		s.Transform.SecretEnvNameCount, displayText(s.Transform.Workdir), displayText(s.Transform.User))
	fmt.Fprintf(w, "  attempts: %d", s.AttemptCount)
	if s.AttemptsTruncated {
		fmt.Fprintf(w, " (showing %d)", len(s.Attempts))
	}
	fmt.Fprintf(w, " datums: count=%d processed=%d recovered=%d failed=%d skipped=%d\n",
		s.Datums.Count, s.Datums.Processed, s.Datums.Recovered, s.Datums.Failed, s.Datums.Skipped)
	fmt.Fprintf(w, "  datum results: %d\n", len(s.DatumResults))
	for _, dr := range s.DatumResults {
		fmt.Fprintf(w, "    - %s outcome=%s outputCommit=%s outputs=%d",
			dr.DatumID, displayText(dr.Outcome), displayText(dr.OutputCommit), len(dr.OutputFiles))
		if dr.CarriedFromJob != "" {
			fmt.Fprintf(w, " carriedFrom=%s@%s", dr.CarriedFromJob, displayText(dr.CarriedFromOutputCommit))
		}
		_, _ = fmt.Fprintln(w)
		for _, f := range dr.OutputFiles {
			fmt.Fprintf(w, "        %s hash=%s size=%d\n", f.Path, f.Hash, f.Size)
		}
	}
	fmt.Fprintf(w, "  output: commit=%s replayOf=%s replayMode=%s replayBranch=%s\n",
		displayText(s.OutputCommit), displayText(s.ReplayOf), displayText(s.ReplayMode), displayText(s.ReplayBranch))
	fmt.Fprintf(w, "  timing: queued=%s executionStarted=%s finished=%s createdAt=%s\n",
		displayText(s.Timing.Queued), displayText(s.Timing.ExecutionStarted),
		displayText(s.Timing.Finished), displayText(s.Timing.CreatedAt))
}

type compareValue struct {
	set  bool
	raw  string
	text string
}

func (v compareValue) display() string {
	if !v.set {
		return "(missing)"
	}
	return v.text
}

type compareField struct {
	name string
	a, b compareValue
}

func (f compareField) changed() bool {
	if f.a.set != f.b.set {
		return true
	}
	return f.a.set && f.a.raw != f.b.raw
}

func missingValue() compareValue { return compareValue{} }

func displayValue(raw, text string) compareValue {
	return compareValue{set: true, raw: raw, text: text}
}

func stringValue(s string) compareValue {
	return displayValue(s, displayText(s))
}

func textValue(s string, max int) compareValue {
	return displayValue(s, displayText(summarizeText(s, max)))
}

func intValue(n int) compareValue {
	v := strconv.Itoa(n)
	return displayValue(v, v)
}

func pathValue(path []int) compareValue {
	norm := normalizedInts(path)
	raw := canonicalJSON(norm)
	if len(norm) == 0 {
		return displayValue(raw, "(none)")
	}
	return displayValue(raw, raw)
}

func digestValue(p *string) compareValue {
	if p == nil || *p == "" {
		return displayValue("", "(none)")
	}
	return displayValue(*p, *p)
}

func listValue(values []string) compareValue {
	norm := normalizedStrings(values)
	return displayValue(canonicalJSON(norm), summarizeList(norm))
}

func datumsValue(d client.ManifestDatumSummary) compareValue {
	s := summarizeDatums(d)
	return displayValue(s, s)
}

func summarizeDatums(d client.ManifestDatumSummary) string {
	return fmt.Sprintf("count=%d processed=%d recovered=%d failed=%d skipped=%d retried=%d maxTries=%d",
		d.Count, d.Processed, d.Recovered, d.Failed, d.Skipped, d.Retried, d.MaxTries)
}

func normalizedDatumFiles(in []client.ManifestDatumFile) []JobCompareDatumFile {
	out := make([]JobCompareDatumFile, 0, len(in))
	for _, f := range in {
		out = append(out, JobCompareDatumFile{Path: f.Path, Hash: f.Hash, Size: f.Size})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		if out[i].Hash != out[j].Hash {
			return out[i].Hash < out[j].Hash
		}
		return out[i].Size < out[j].Size
	})
	return out
}

func normalizedDatumResults(in []client.ManifestDatumResult) []JobCompareDatumResult {
	out := make([]JobCompareDatumResult, 0, len(in))
	for _, r := range in {
		dr := JobCompareDatumResult{
			DatumID:                 r.DatumID,
			Outcome:                 r.Outcome,
			InputHash:               r.InputHash,
			InputFiles:              normalizedDatumFiles(r.InputFiles),
			OutputFiles:             normalizedDatumFiles(r.OutputFiles),
			OutputCommit:            r.OutputCommit,
			CarriedFromJob:          r.CarriedFromJob,
			CarriedFromOutputCommit: r.CarriedFromOutputCommit,
			Tries:                   r.Tries,
			Started:                 r.Started,
			Finished:                r.Finished,
			Reason:                  r.Reason,
		}
		if r.ExecutionIdentity != nil {
			dr.ExecutionIdentity = *r.ExecutionIdentity
		}
		out = append(out, dr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DatumID < out[j].DatumID })
	return out
}

func datumResultAt(results []JobCompareDatumResult, id string) (JobCompareDatumResult, bool) {
	for _, dr := range results {
		if dr.DatumID == id {
			return dr, true
		}
	}
	return JobCompareDatumResult{}, false
}

func datumFilesValue(files []JobCompareDatumFile) compareValue {
	raw := canonicalJSON(files)
	if len(files) == 0 {
		return displayValue(raw, "(none)")
	}
	parts := make([]string, 0, len(files))
	for _, f := range files {
		parts = append(parts, fmt.Sprintf("%s@%s(%d)", f.Path, f.Hash, f.Size))
	}
	text := strings.Join(parts, ", ")
	if len(files) > jobCompareMaxInlineListItems || len(text) > jobCompareMaxInputTextChars {
		text = summarizeText(text, jobCompareMaxInputTextChars)
	}
	return displayValue(raw, text)
}

func identityCompareValue(id client.ExecutionIdentity) compareValue {
	raw := canonicalJSON(id)
	if id.PipelineVersion == 0 && id.SpecCommit == "" && id.TransformHash == "" &&
		id.ImageDigest == "" && id.ExecutionConfigHash == "" {
		return displayValue(raw, "(none)")
	}
	return displayValue(raw, raw)
}

type datumResultCompareValues struct {
	dr JobCompareDatumResult
}

func (v datumResultCompareValues) datumID() compareValue    { return stringValue(v.dr.DatumID) }
func (v datumResultCompareValues) outcome() compareValue    { return stringValue(v.dr.Outcome) }
func (v datumResultCompareValues) inputHash() compareValue  { return stringValue(v.dr.InputHash) }
func (v datumResultCompareValues) inputFiles() compareValue { return datumFilesValue(v.dr.InputFiles) }
func (v datumResultCompareValues) outputFiles() compareValue {
	return datumFilesValue(v.dr.OutputFiles)
}
func (v datumResultCompareValues) outputCommit() compareValue { return stringValue(v.dr.OutputCommit) }
func (v datumResultCompareValues) carriedFromJob() compareValue {
	return stringValue(v.dr.CarriedFromJob)
}
func (v datumResultCompareValues) carriedFromOutputCommit() compareValue {
	return stringValue(v.dr.CarriedFromOutputCommit)
}
func (v datumResultCompareValues) executionIdentity() compareValue {
	return identityCompareValue(v.dr.ExecutionIdentity)
}
func (v datumResultCompareValues) tries() compareValue { return intValue(v.dr.Tries) }
func (v datumResultCompareValues) started() compareValue {
	return stringValue(v.dr.Started)
}
func (v datumResultCompareValues) finished() compareValue {
	return stringValue(v.dr.Finished)
}
func (v datumResultCompareValues) reason() compareValue {
	return textValue(v.dr.Reason, jobCompareMaxReasonChars)
}

type inputCompareValues struct {
	in JobCompareInput
}

func (v inputCompareValues) path() compareValue   { return pathValue(v.in.Path) }
func (v inputCompareValues) key() compareValue    { return stringValue(v.in.Key) }
func (v inputCompareValues) name() compareValue   { return stringValue(v.in.Name) }
func (v inputCompareValues) repo() compareValue   { return stringValue(v.in.Repo) }
func (v inputCompareValues) branch() compareValue { return stringValue(v.in.Branch) }
func (v inputCompareValues) commit() compareValue { return stringValue(v.in.Commit) }

type attemptCompareValues struct {
	at client.ManifestAttempt
}

func (v attemptCompareValues) number() compareValue { return intValue(v.at.Number) }
func (v attemptCompareValues) jobID() compareValue  { return stringValue(v.at.JobID) }
func (v attemptCompareValues) started() compareValue {
	return stringValue(v.at.Started)
}
func (v attemptCompareValues) finished() compareValue {
	return stringValue(v.at.Finished)
}
func (v attemptCompareValues) state() compareValue { return stringValue(v.at.State) }
func (v attemptCompareValues) reason() compareValue {
	return textValue(v.at.Reason, jobCompareMaxReasonChars)
}
func (v attemptCompareValues) retriedDatums() compareValue {
	return intValue(v.at.RetriedDatums)
}

func inputAt(inputs []JobCompareInput, i int) (JobCompareInput, bool) {
	if i < 0 || i >= len(inputs) {
		return JobCompareInput{}, false
	}
	return inputs[i], true
}

func attemptAt(attempts []client.ManifestAttempt, i int) (client.ManifestAttempt, bool) {
	if i < 0 || i >= len(attempts) {
		return client.ManifestAttempt{}, false
	}
	return attempts[i], true
}

func normalizedInputs(inputs []client.ManifestInput) []JobCompareInput {
	out := make([]JobCompareInput, 0, len(inputs))
	for _, in := range inputs {
		path := normalizedInts(in.Path)
		out = append(out, JobCompareInput{
			Path:   path,
			Key:    in.Key,
			Name:   in.Name,
			Repo:   in.Repo,
			Branch: in.Branch,
			Commit: in.Commit,
		})
	}
	return out
}

func normalizedAttempts(attempts []client.ManifestAttempt) []client.ManifestAttempt {
	if attempts == nil {
		return []client.ManifestAttempt{}
	}
	return append([]client.ManifestAttempt(nil), attempts...)
}

func normalizedStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return append([]string(nil), values...)
}

func normalizedInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return append([]int(nil), values...)
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func canonicalJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func digestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func digestStrings(values []string) string {
	if len(values) == 0 {
		return ""
	}
	h := sha256.New()
	for _, v := range values {
		fmt.Fprintf(h, "%d:%s\n", len(v), v)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func summarizeList(values []string) string {
	values = normalizedStrings(values)
	if len(values) == 0 {
		return "(none)"
	}
	total := 0
	for _, v := range values {
		total += len(v)
	}
	if len(values) <= jobCompareMaxInlineListItems && total <= jobCompareMaxInlineListChars {
		return canonicalJSON(values)
	}
	return fmt.Sprintf("%d items (sha256:%s)", len(values), shortDigest(digestStrings(values)))
}

func summarizeText(s string, max int) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	digest := digestStrings([]string{s})
	return fmt.Sprintf("%s... (%d chars, sha256:%s)", string(runes[:max]), len(runes), shortDigest(digest))
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		d = d[:12]
	}
	return d
}

func displayText(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func digestText(p *string) string {
	if p == nil || *p == "" {
		return "(none)"
	}
	return *p
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}
