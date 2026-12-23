package cli

// Shared JSON output conventions for the product commands (explain, doctor,
// storage/retention, replay/reproduce, artifacts/fetch, project
// validate/plan/apply/status, and backfill). See docs/reference/json-contracts.md for
// the documented contract: schemaVersion on every document, machine-readable
// error envelopes on stderr, exit codes, and secret redaction.
//
// Output conventions:
//   - Success documents go to stdout as a single indented JSON object.
//   - Errors in JSON mode go to stderr as a single JSON envelope; domain
//     reports already written to stdout (for example a failed validate
//     report or a failed replay result) are left intact.
//   - Human output renders from the same report value as JSON output.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"sandman/client"
	"sandman/internal/project"
)

const (
	// JSONErrorSchemaVersion is the schema version of the JSON error
	// envelope emitted on stderr for failures in JSON mode.
	JSONErrorSchemaVersion = 1

	// Per-family JSON document schema versions. Every product command
	// document carries schemaVersion; existing versioned documents
	// (health, backfill, reproduce, artifacts manifest, job compare) keep
	// their own constants in the client/backfill packages.
	ExplainSchemaVersion        = 1
	StorageSchemaVersion        = 1
	RetentionPlanSchemaVersion  = 1
	RetentionApplySchemaVersion = 1
	ReplayResultSchemaVersion   = 1
	FetchMetadataSchemaVersion  = 1
	ProjectReportSchemaVersion  = 1
	ProjectPlanSchemaVersion    = 1
	ProjectApplySchemaVersion   = 1
	ProjectStatusSchemaVersion  = 1
)

// Stable machine-readable error codes for the JSON error envelope.
const (
	ErrorCodeUsage        = "usage_error"
	ErrorCodeValidation   = "validation_failed"
	ErrorCodeAPI          = "api_error"
	ErrorCodeNotFound     = "not_found"
	ErrorCodeUnauthorized = "unauthorized"
	ErrorCodeUnreachable  = "daemon_unreachable"
	ErrorCodeOperation    = "operation_failed"
	ErrorCodeCritical     = "critical"
)

type jsonErrorEnvelope struct {
	SchemaVersion int           `json:"schemaVersion"`
	Error         jsonErrorBody `json:"error"`
}

type jsonErrorBody struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	ExitCode int    `json:"exitCode"`
	Status   int    `json:"status,omitempty"`
}

// productError carries the JSON error code and process exit code for a
// command failure, while still unwrapping to the underlying error so
// existing callers and errors.Is checks keep working.
type productError struct {
	code     string
	exitCode int
	status   int
	reported bool
	err      error
}

func (e *productError) Error() string {
	if e.err == nil {
		return e.code
	}
	return e.err.Error()
}

func (e *productError) Unwrap() error { return e.err }

// ExitCode returns the process exit code for err: 0 for nil, the carried
// code for a productError, and 1 for any other failure.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var pe *productError
	if errors.As(err, &pe) && pe.exitCode > 0 {
		return pe.exitCode
	}
	return 1
}

// classifyProductError maps an error to its stable JSON error code, exit
// code, and optional HTTP status.
func classifyProductError(err error) (code string, exitCode, status int) {
	var pe *productError
	if errors.As(err, &pe) {
		return pe.code, pe.exitCode, pe.status
	}
	if errors.Is(err, project.ErrInvalid) {
		return ErrorCodeValidation, 1, 0
	}
	var ce *client.Error
	if errors.As(err, &ce) {
		switch ce.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return ErrorCodeUnauthorized, 1, ce.Status
		case http.StatusNotFound:
			return ErrorCodeNotFound, 1, ce.Status
		default:
			return ErrorCodeAPI, 1, ce.Status
		}
	}
	if isConnErr(err.Error()) {
		return ErrorCodeUnreachable, 1, 0
	}
	return ErrorCodeOperation, 1, 0
}

// rawExecuteArgs are the process-level arguments installed by the binary
// before root.Execute. They let flag-error handling see a --json token that
// appears after an unknown flag, where pflag stops parsing before recording
// it. In-process command tests leave this empty.
var rawExecuteArgs []string

// SetRawArgs installs the raw process arguments for flag-error JSON
// detection in the real binary.
func SetRawArgs(args []string) {
	rawExecuteArgs = append([]string(nil), args...)
}

// jsonErrorRequested reports whether the raw command arguments ask for JSON
// output. `job reproduce` is JSON by contract even without --json.
func jsonErrorRequested(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" {
			return true
		}
		if strings.HasPrefix(a, "--json=") {
			v := strings.ToLower(strings.TrimPrefix(a, "--json="))
			if v != "false" && v != "0" {
				return true
			}
		}
	}
	for _, a := range args {
		if a == "reproduce" {
			return true
		}
	}
	return false
}

// commandFlagJSON reports whether the command's --json flag was enabled
// before a flag parse error, or whether the remaining unparsed arguments
// still request --json.
func commandFlagJSON(cmd *cobra.Command, jsonFlag *bool) bool {
	if jsonFlag != nil && *jsonFlag {
		return true
	}
	if cmd == nil {
		return false
	}
	if f := cmd.Flags().Lookup("json"); f != nil && f.Changed {
		if v, err := cmd.Flags().GetBool("json"); err == nil && v {
			return true
		}
	}
	if cmd.Flags().Parsed() {
		return jsonErrorRequested(cmd.Flags().Args())
	}
	return false
}

// writeJSONValue writes one indented JSON document followed by a newline,
// with configured credentials redacted from the serialized bytes.
func writeJSONValue(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = redactJSONBytes(b)
	_, err = fmt.Fprintln(w, string(b))
	return err
}

// writeVersionedJSON writes v as a JSON object, ensuring a schemaVersion
// field is present. An existing non-zero schemaVersion on v is preserved;
// otherwise fallbackVersion is injected (existing fields are unchanged).
func writeVersionedJSON(w io.Writer, fallbackVersion int, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return writeJSONValue(w, v)
	}
	if existing, ok := fields["schemaVersion"]; !ok || string(existing) == "0" || string(existing) == "null" {
		fields["schemaVersion"] = json.RawMessage(strconv.Itoa(fallbackVersion))
	}
	b, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return err
	}
	b = redactJSONBytes(b)
	_, err = fmt.Fprintln(w, string(b))
	return err
}

// writeJSONError writes one JSON error envelope to w.
func writeJSONError(w io.Writer, code, message string, exitCode, status int) {
	env := jsonErrorEnvelope{
		SchemaVersion: JSONErrorSchemaVersion,
		Error: jsonErrorBody{
			Code:     code,
			Message:  redactText(message),
			ExitCode: exitCode,
			Status:   status,
		},
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(w, string(b))
}

// failProduct renders an error to cmd's stderr (JSON envelope in JSON mode,
// `sandman: ...` in human mode unless humanAlready is true) and returns a
// productError marked as already reported.
func failProduct(cmd *cobra.Command, jsonMode bool, code string, exitCode, status int, err error, humanAlready bool) error {
	if err == nil {
		return nil
	}
	if jsonMode {
		writeJSONError(cmd.ErrOrStderr(), code, err.Error(), exitCode, status)
	} else if !humanAlready {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "sandman:", redactText(err.Error()))
	}
	return &productError{code: code, exitCode: exitCode, status: status, reported: true, err: err}
}

// runProduct runs fn and maps failures to the shared product error
// envelope. Commands that already produced a productError pass it through.
func runProduct(cmd *cobra.Command, jsonMode bool, fn func() error) error {
	err := fn()
	if err == nil {
		return nil
	}
	var pe *productError
	if errors.As(err, &pe) {
		return err
	}
	code, exitCode, status := classifyProductError(err)
	return failProduct(cmd, jsonMode, code, exitCode, status, err, false)
}

// abortProduct renders an error and exits with exitCode. It is the
// command-level equivalent of die used by commands whose Run path exits
// directly.
func abortProduct(cmd *cobra.Command, jsonMode bool, code string, exitCode, status int, msg string) {
	msg = redactText(msg)
	if jsonMode {
		writeJSONError(cmd.ErrOrStderr(), code, msg, exitCode, status)
	} else {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "sandman:", msg)
	}
	exitFunc(exitCode)
}

// abortProductErr renders an error with the same reachability/hint wording
// as dieErr and exits nonzero with the classified JSON error code.
func abortProductErr(cmd *cobra.Command, verb string, err error, hint string, jsonMode bool) {
	msg := err.Error()
	switch {
	case isConnErr(msg):
		msg = fmt.Sprintf("%s: %v (daemon not reachable at %s — is it running? start it with `sandman daemon`)", verb, err, addr)
	case hint != "":
		msg = fmt.Sprintf("%s: %v — %s", verb, err, hint)
	default:
		msg = fmt.Sprintf("%s: %v", verb, err)
	}
	code, exitCode, status := classifyProductError(err)
	abortProduct(cmd, jsonMode, code, exitCode, status, msg)
}

// jsonArgs wraps a Cobra positional-argument validator so JSON mode emits
// the structured error envelope and usage failures exit 2.
func jsonArgs(jsonFlag *bool, validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validate(cmd, args); err != nil {
			return failProduct(cmd, jsonFlag != nil && *jsonFlag, ErrorCodeUsage, 2, 0, err, false)
		}
		return nil
	}
}

// productFlagErrors routes Cobra flag-parse errors through the shared
// envelope when JSON was requested, and exit code 2.
func productFlagErrors(cmd *cobra.Command, jsonFlag *bool) {
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error {
		// Re-read the flag from the command if pflag parsed it before the
		// error; fall back to scanning the unparsed args.
		if jsonFlag != nil && c.Flags().Lookup("json") != nil {
			if v, gerr := c.Flags().GetBool("json"); gerr == nil && v {
				return failProduct(c, true, ErrorCodeUsage, 2, 0, err, false)
			}
		}
		jsonMode := commandFlagJSON(c, jsonFlag) || jsonErrorRequested(rawExecuteArgs)
		return failProduct(c, jsonMode, ErrorCodeUsage, 2, 0, err, false)
	})
}

// isCobraValidationError reports whether err is a Cobra flag/argument
// validation error (as opposed to a command or API failure).
func isCobraValidationError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, prefix := range []string{
		"unknown flag:", "unknown shorthand flag:", "flag needs an argument:",
		"required flag(s)", "accepts ", "requires at least", "requires at most",
		"unknown command ", "invalid argument ",
	} {
		if strings.HasPrefix(msg, prefix) || strings.Contains(msg, prefix) {
			return true
		}
	}
	return false
}

// NormalizeExecuteError classifies Cobra flag/argument validation errors
// that escaped command-level hooks when JSON output was requested, so they
// still produce a usage_error envelope and exit code 2.
func NormalizeExecuteError(args []string, err error) error {
	if err == nil {
		return nil
	}
	var pe *productError
	if errors.As(err, &pe) {
		return err
	}
	if jsonErrorRequested(args) && isCobraValidationError(err) {
		return &productError{code: ErrorCodeUsage, exitCode: 2, reported: false, err: err}
	}
	return err
}

// ReportExecuteError renders an error that escaped Cobra to stderr. The
// real binary calls this after root.Execute; root.SilenceErrors is set so
// errors are rendered exactly once. Already-reported product errors are
// skipped.
func ReportExecuteError(args []string, err error) {
	if err == nil {
		return
	}
	var pe *productError
	if errors.As(err, &pe) && pe.reported {
		return
	}
	if jsonErrorRequested(args) {
		code, exitCode, status := classifyProductError(err)
		writeJSONError(os.Stderr, code, err.Error(), exitCode, status)
		return
	}
	_, _ = fmt.Fprintln(os.Stderr, "sandman:", redactText(err.Error()))
}

// ---- secret redaction ----

var secretAssignmentRE = regexp.MustCompile(`(?i)((?:password|passwd|secret(?:[_ -]?value)?|token|access[_ -]?token|refresh[_ -]?token|id[_ -]?token|invite[_ -]?secret|client[_ -]?secret|api[_ -]?key|authorization|cookie|set-cookie|x-sandman-csrf|x-sandman-worker-token|csrf(?:[_ -]?token)?|code[_ -]?verifier)["']?\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;}]+)`)

var opaqueCredentialRE = regexp.MustCompile(`\b(?:ssn|smn|inv)_[A-Za-z0-9_]{6,}\b`)

var bearerCredentialRE = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`)

// knownSecrets returns the credential material configured for this CLI
// invocation. The auth password and its Basic-Auth token are always
// redacted from product JSON output and error envelopes.
func knownSecrets() []string {
	var out []string
	add := func(s string) {
		if s == "" {
			return
		}
		for _, existing := range out {
			if existing == s {
				return
			}
		}
		out = append(out, s)
	}
	add(authPass)
	add(authToken)
	add(os.Getenv("SANDMAN_AUTH_PASSWORD"))
	add(os.Getenv("SANDMAN_AUTH_TOKEN"))
	for _, s := range rememberedKnownSecrets() {
		add(s)
	}
	if authUser != "" && authPass != "" {
		add(base64.StdEncoding.EncodeToString([]byte(authUser + ":" + authPass)))
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// redactText removes configured credentials and common secret key/value
// assignments from human-readable error text.
func redactText(s string) string {
	for _, secret := range knownSecrets() {
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
	}
	s = opaqueCredentialRE.ReplaceAllString(s, "[REDACTED]")
	s = bearerCredentialRE.ReplaceAllString(s, "${1} [REDACTED]")
	return secretAssignmentRE.ReplaceAllString(s, "${1}[REDACTED]")
}

// redactJSONBytes removes configured credentials from serialized JSON in
// both raw and JSON-escaped forms. The replacement is JSON-string safe.
func redactJSONBytes(b []byte) []byte {
	s := string(b)
	for _, secret := range knownSecrets() {
		if esc, err := json.Marshal(secret); err == nil && len(esc) >= 2 {
			s = strings.ReplaceAll(s, string(esc[1:len(esc)-1]), "[REDACTED]")
		}
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
	}
	return []byte(s)
}
