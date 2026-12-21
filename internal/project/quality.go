package project

import (
	"fmt"
	"math"
	pathpkg "path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Quality schema limits and defaults. Limits bound diagnostics and resource
// use; defaults are the effective values when a field is omitted.
const (
	MaxQualityFileCount       = 1_000_000
	MaxQualityDatumCount      = 1_000_000
	MaxQualityRequiredPaths   = 256
	MaxQualityPathLength      = 512
	MaxQualityChecks          = 64
	MaxQualityCheckNameLength = 64
	MaxQualityCommandArgs     = 128
	MaxQualityCommandBytes    = 16 << 10
	MaxQualityCheckTimeout    = 24 * time.Hour
	MaxQualityExtensions      = 64
	MaxQualityExtensionLength = 32
	MaxQuarantineBranchLength = 255

	QualityDefaultCheckTimeout         = 60 * time.Second
	QualityDefaultExpectedExitCode     = 0
	QualityDefaultMaxReductionRatio    = 0.5
	QualityDefaultMinRetainedRatio     = 0.8
	QualityDefaultSchemaPattern        = "*"
	QualityDefaultQuarantineEnabled    = true
	QualityDefaultQuarantinePathPrefix = ".quarantine"
)

// Built-in quality check kinds accepted by QualityCheck.Builtin.
const (
	QualityBuiltinNonEmpty           = "nonempty"
	QualityBuiltinMinFiles           = "minFiles"
	QualityBuiltinMinDatums          = "minDatums"
	QualityBuiltinMaxFailureRatio    = "maxFailureRatio"
	QualityBuiltinRequiredPaths      = "requiredPaths"
	QualityBuiltinExpectedExtensions = "expectedExtensions"
	QualityBuiltinSchema             = "schema"
	QualityBuiltinMaxSizeReduction   = "maxSizeReduction"
	QualityBuiltinPreviousOutput     = "previousOutput"
)

// Quarantine onFailure policies.
const (
	QualityOnFailureQuarantine = "quarantine"
	QualityOnFailureFail       = "fail"
)

// Partial-output publication policies.
const (
	QualityPartialOutputPublish    = "publish"
	QualityPartialOutputRetain     = "retain"
	QualityPartialOutputQuarantine = "quarantine"

	QualityDefaultPartialOutput = QualityPartialOutputRetain
)

var (
	qualityCheckNameRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)
	qualitySchemeRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
	qualityExtensionRE = regexp.MustCompile(`^\.[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	qualityContractRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}(@([0-9]+|[0-9a-f]{64}))?$`)
)

func qualityBuiltinNames() []string {
	return []string{
		QualityBuiltinExpectedExtensions,
		QualityBuiltinMaxFailureRatio,
		QualityBuiltinMaxSizeReduction,
		QualityBuiltinMinDatums,
		QualityBuiltinMinFiles,
		QualityBuiltinNonEmpty,
		QualityBuiltinPreviousOutput,
		QualityBuiltinRequiredPaths,
		QualityBuiltinSchema,
	}
}

func isQualityBuiltin(name string) bool {
	for _, b := range qualityBuiltinNames() {
		if b == name {
			return true
		}
	}
	return false
}

func qualityHasContent(q *Quality) bool {
	return q.MinFiles != nil || q.MinDatums != nil || q.MaxFailureRatio != nil ||
		len(q.RequiredPaths) > 0 || len(q.Checks) > 0 || q.Contract != "" ||
		q.Quarantine != nil || q.PartialOutput != nil
}

// ResolvePartialOutputPolicy returns the effective partial-output
// publication policy for a declared quality block. A nil quality block means
// no quality gate was declared (legacy partial publication behavior is
// outside this policy). A declared quality block with no explicit policy
// resolves conservatively to "retain".
func ResolvePartialOutputPolicy(q *Quality) string {
	if q == nil {
		return ""
	}
	if q.PartialOutput != nil && q.PartialOutput.OnFailure != "" {
		return q.PartialOutput.OnFailure
	}
	return QualityDefaultPartialOutput
}

// validateQuality checks the pipeline's optional quality block. It runs
// after the structural pass, so YAML types and unknown fields are already
// validated and zero values never masquerade as missing declarations.
func validateQuality(pl *Pipeline, path string, repos map[string]bool, c *collector) {
	q := pl.Quality
	if q == nil {
		return
	}
	if !qualityHasContent(q) {
		c.add("invalid_quality", path, 0,
			fmt.Sprintf("pipeline %q quality block must declare at least one expectation (minFiles, minDatums, maxFailureRatio, requiredPaths, checks, contract, quarantine, or partialOutput)", pl.Name))
		return
	}

	usedBuiltins := map[string]string{}

	if q.Contract != "" {
		invalid := !qualityContractRE.MatchString(q.Contract) || strings.Contains(q.Contract, "..")
		if !invalid {
			if at := strings.IndexByte(q.Contract, '@'); at >= 0 {
				spec := q.Contract[at+1:]
				if len(spec) != 64 {
					if v, err := strconv.Atoi(spec); err != nil || v < 1 {
						invalid = true
					}
				}
			}
		}
		if invalid {
			c.add("invalid_quality", path+".contract", 0,
				fmt.Sprintf("invalid dataset contract reference %q: use name, name@version, or name@<64-hex hash>", q.Contract))
		}
	}

	if q.MinFiles != nil {
		usedBuiltins[QualityBuiltinMinFiles] = path + ".minFiles"
		if *q.MinFiles < 0 || *q.MinFiles > MaxQualityFileCount {
			c.add("invalid_quality", path+".minFiles", 0,
				fmt.Sprintf("minFiles %d is invalid; use an integer between 0 and %d (0 disables the minimum)", *q.MinFiles, MaxQualityFileCount))
		}
	}
	if q.MinDatums != nil {
		usedBuiltins[QualityBuiltinMinDatums] = path + ".minDatums"
		if *q.MinDatums < 0 || *q.MinDatums > MaxQualityDatumCount {
			c.add("invalid_quality", path+".minDatums", 0,
				fmt.Sprintf("minDatums %d is invalid; use an integer between 0 and %d (0 disables the minimum)", *q.MinDatums, MaxQualityDatumCount))
		}
	}
	if q.MaxFailureRatio != nil {
		usedBuiltins[QualityBuiltinMaxFailureRatio] = path + ".maxFailureRatio"
		validateQualityRatio(path+".maxFailureRatio", "maxFailureRatio", *q.MaxFailureRatio, true, c)
	}
	if len(q.RequiredPaths) > 0 {
		usedBuiltins[QualityBuiltinRequiredPaths] = path + ".requiredPaths"
		validateQualityPaths(path+".requiredPaths", "requiredPaths", q.RequiredPaths, c)
	}

	if len(q.Checks) > MaxQualityChecks {
		c.add("invalid_quality", path+".checks", 0,
			fmt.Sprintf("quality declares %d checks; the limit is %d", len(q.Checks), MaxQualityChecks))
	}
	checkNames := map[string]int{}
	for i := range q.Checks {
		ch := &q.Checks[i]
		checkPath := fmt.Sprintf("%s.checks[%d]", path, i)
		validateQualityCheck(ch, i, checkPath, checkNames, usedBuiltins, c)
	}

	if q.Quarantine != nil {
		validateQualityQuarantine(q.Quarantine, pl.Name, path+".quarantine", repos, c)
	}
	if q.PartialOutput != nil {
		validateQualityPartialOutput(q.PartialOutput, path+".partialOutput", c)
	}
}

func validateQualityPartialOutput(p *QualityPartialOutput, path string, c *collector) {
	switch p.OnFailure {
	case "", QualityPartialOutputPublish, QualityPartialOutputRetain, QualityPartialOutputQuarantine:
	default:
		c.add("invalid_quality", path+".onFailure", 0,
			fmt.Sprintf("partialOutput onFailure %q is unsupported; use %q, %q, or %q (omitted defaults to %q)",
				p.OnFailure, QualityPartialOutputPublish, QualityPartialOutputRetain, QualityPartialOutputQuarantine, QualityDefaultPartialOutput))
	}
}

func validateQualityCheck(ch *QualityCheck, index int, path string, names map[string]int, usedBuiltins map[string]string, c *collector) {
	name := ch.Name
	if strings.TrimSpace(name) == "" {
		c.add("missing_required", path+".name", 0, "quality check must declare a name")
	} else if len(name) > MaxQualityCheckNameLength || !qualityCheckNameRE.MatchString(name) {
		c.add("invalid_quality", path+".name", 0,
			fmt.Sprintf("invalid check name %q: use 1-%d letters, digits, '-' or '_' starting with a letter", name, MaxQualityCheckNameLength))
	} else if isQualityBuiltin(name) {
		c.add("invalid_quality", path+".name", 0,
			fmt.Sprintf("check name %q conflicts with a built-in quality check name; choose a distinct name", name))
	} else if first, dup := names[name]; dup {
		c.add("duplicate_name", path+".name", 0,
			fmt.Sprintf("duplicate quality check name %q (first declared at checks[%d])", name, first))
	} else {
		names[name] = index
	}

	hasBuiltin := ch.Builtin != ""
	hasCommand := ch.Command != nil
	switch {
	case hasBuiltin && hasCommand:
		c.add("invalid_quality", path, 0,
			fmt.Sprintf("check %q cannot set both builtin and command; choose one check kind", name))
		return
	case !hasBuiltin && !hasCommand:
		c.add("invalid_quality", path, 0,
			fmt.Sprintf("check %q must set either builtin (one of: %s) or command (a non-empty argv list)", name, strings.Join(qualityBuiltinNames(), ", ")))
		return
	}

	if hasBuiltin {
		validateBuiltinQualityCheck(ch, path, usedBuiltins, c)
		return
	}
	validateCommandQualityCheck(ch, path, c)
}

type qualityFieldPresence struct {
	name   string
	set    bool
	custom bool
}

func qualityCheckFields(ch *QualityCheck) []qualityFieldPresence {
	return []qualityFieldPresence{
		{"minFiles", ch.MinFiles != nil, false},
		{"minDatums", ch.MinDatums != nil, false},
		{"maxFailureRatio", ch.MaxFailureRatio != nil, false},
		{"paths", ch.Paths != nil, false},
		{"extensions", ch.Extensions != nil, false},
		{"pattern", ch.Pattern != "", false},
		{"schemaPath", ch.SchemaPath != "", false},
		{"maxReductionRatio", ch.MaxReductionRatio != nil, false},
		{"minRetainedRatio", ch.MinRetainedRatio != nil, false},
		{"timeout", ch.Timeout != "", true},
		{"expectedExitCode", ch.ExpectedExitCode != nil, true},
		{"artifact", ch.Artifact != "", true},
	}
}

func validateBuiltinQualityCheck(ch *QualityCheck, path string, usedBuiltins map[string]string, c *collector) {
	builtin := ch.Builtin
	allowed := map[string]bool{}
	switch builtin {
	case QualityBuiltinNonEmpty:
	case QualityBuiltinMinFiles:
		allowed["minFiles"] = true
	case QualityBuiltinMinDatums:
		allowed["minDatums"] = true
	case QualityBuiltinMaxFailureRatio:
		allowed["maxFailureRatio"] = true
	case QualityBuiltinRequiredPaths:
		allowed["paths"] = true
	case QualityBuiltinExpectedExtensions:
		allowed["extensions"] = true
	case QualityBuiltinSchema:
		allowed["schemaPath"] = true
		allowed["pattern"] = true
	case QualityBuiltinMaxSizeReduction:
		allowed["maxReductionRatio"] = true
	case QualityBuiltinPreviousOutput:
		allowed["minRetainedRatio"] = true
	default:
		c.add("invalid_quality", path+".builtin", 0,
			fmt.Sprintf("unknown builtin check %q; use one of: %s", builtin, strings.Join(qualityBuiltinNames(), ", ")))
		return
	}

	for _, f := range qualityCheckFields(ch) {
		if !f.set || allowed[f.name] {
			continue
		}
		if f.custom {
			c.add("invalid_quality", path+"."+f.name, 0,
				fmt.Sprintf("check %q: field %q is only valid for a custom command check", ch.Name, f.name))
		} else {
			c.add("invalid_quality", path+"."+f.name, 0,
				fmt.Sprintf("check %q: field %q is not valid for builtin %q", ch.Name, f.name, builtin))
		}
	}

	if source, dup := usedBuiltins[builtin]; dup {
		c.add("invalid_quality", path+".builtin", 0,
			fmt.Sprintf("check %q: builtin %q conflicts with %s; configure each built-in expectation once", ch.Name, builtin, source))
	} else {
		usedBuiltins[builtin] = path + ".builtin"
	}

	switch builtin {
	case QualityBuiltinNonEmpty:
		return
	case QualityBuiltinMinFiles:
		if ch.MinFiles != nil && (*ch.MinFiles < 1 || *ch.MinFiles > MaxQualityFileCount) {
			c.add("invalid_quality", path+".minFiles", 0,
				fmt.Sprintf("check %q: minFiles %d is invalid; use an integer between 1 and %d (omit it for the default 1)", ch.Name, *ch.MinFiles, MaxQualityFileCount))
		}
	case QualityBuiltinMinDatums:
		if ch.MinDatums != nil && (*ch.MinDatums < 1 || *ch.MinDatums > MaxQualityDatumCount) {
			c.add("invalid_quality", path+".minDatums", 0,
				fmt.Sprintf("check %q: minDatums %d is invalid; use an integer between 1 and %d (omit it for the default 1)", ch.Name, *ch.MinDatums, MaxQualityDatumCount))
		}
	case QualityBuiltinMaxFailureRatio:
		if ch.MaxFailureRatio != nil {
			validateQualityRatio(path+".maxFailureRatio", "maxFailureRatio", *ch.MaxFailureRatio, true, c)
		}
	case QualityBuiltinRequiredPaths:
		if len(ch.Paths) == 0 {
			c.add("missing_required", path+".paths", 0,
				fmt.Sprintf("check %q (builtin requiredPaths) must declare at least one path under paths", ch.Name))
		} else {
			validateQualityPaths(path+".paths", "paths", ch.Paths, c)
		}
	case QualityBuiltinExpectedExtensions:
		validateQualityExtensions(path+".extensions", ch.Name, ch.Extensions, c)
	case QualityBuiltinSchema:
		if ch.SchemaPath == "" {
			c.add("missing_required", path+".schemaPath", 0,
				fmt.Sprintf("check %q (builtin schema) must declare schemaPath", ch.Name))
		} else if reason := qualityPathProblem(ch.SchemaPath, false); reason != "" {
			c.add("invalid_quality", path+".schemaPath", 0,
				fmt.Sprintf("check %q: schemaPath %q %s", ch.Name, ch.SchemaPath, reason))
		}
		if ch.Pattern != "" {
			if reason := qualityPathProblem(ch.Pattern, true); reason != "" {
				c.add("invalid_quality", path+".pattern", 0,
					fmt.Sprintf("check %q: pattern %q %s", ch.Name, ch.Pattern, reason))
			}
		}
	case QualityBuiltinMaxSizeReduction:
		if ch.MaxReductionRatio != nil {
			validateQualityRatio(path+".maxReductionRatio", "maxReductionRatio", *ch.MaxReductionRatio, false, c)
		}
	case QualityBuiltinPreviousOutput:
		if ch.MinRetainedRatio != nil {
			validateQualityRatio(path+".minRetainedRatio", "minRetainedRatio", *ch.MinRetainedRatio, false, c)
		}
	}
}

func validateCommandQualityCheck(ch *QualityCheck, path string, c *collector) {
	for _, f := range qualityCheckFields(ch) {
		if f.set && !f.custom {
			c.add("invalid_quality", path+"."+f.name, 0,
				fmt.Sprintf("check %q: field %q is only valid for a builtin check", ch.Name, f.name))
		}
	}

	if len(ch.Command) == 0 {
		c.add("missing_required", path+".command", 0,
			fmt.Sprintf("check %q command must not be empty", ch.Name))
	} else {
		if len(ch.Command) > MaxQualityCommandArgs {
			c.add("invalid_quality", path+".command", 0,
				fmt.Sprintf("check %q command has %d arguments; the limit is %d", ch.Name, len(ch.Command), MaxQualityCommandArgs))
		}
		total := 0
		for i, arg := range ch.Command {
			total += len(arg)
			if strings.ContainsAny(arg, "\x00\r\n") {
				c.add("invalid_quality", fmt.Sprintf("%s.command[%d]", path, i), 0,
					fmt.Sprintf("check %q command argument %d must not contain NUL or newline characters", ch.Name, i))
			}
		}
		if total > MaxQualityCommandBytes {
			c.add("invalid_quality", path+".command", 0,
				fmt.Sprintf("check %q command is %d bytes; the limit is %d bytes", ch.Name, total, MaxQualityCommandBytes))
		}
		if strings.TrimSpace(ch.Command[0]) == "" {
			c.add("invalid_quality", path+".command[0]", 0,
				fmt.Sprintf("check %q command executable must not be empty", ch.Name))
		}
	}

	if ch.Timeout != "" {
		d, err := time.ParseDuration(ch.Timeout)
		if err != nil || d <= 0 || d > MaxQualityCheckTimeout {
			c.add("invalid_quality", path+".timeout", 0,
				fmt.Sprintf("check %q timeout %q is not a positive duration no greater than %s (examples: 30s, 5m)", ch.Name, ch.Timeout, MaxQualityCheckTimeout))
		}
	}
	if ch.ExpectedExitCode != nil && (*ch.ExpectedExitCode < 0 || *ch.ExpectedExitCode > 255) {
		c.add("invalid_quality", path+".expectedExitCode", 0,
			fmt.Sprintf("check %q expectedExitCode %d is invalid; use an integer between 0 and 255", ch.Name, *ch.ExpectedExitCode))
	}
	if ch.Artifact != "" {
		if reason := qualityPathProblem(ch.Artifact, false); reason != "" {
			c.add("invalid_quality", path+".artifact", 0,
				fmt.Sprintf("check %q: artifact %q %s", ch.Name, ch.Artifact, reason))
		}
	}
}

func validateQualityPaths(fieldPath, fieldName string, paths []string, c *collector) {
	if len(paths) > MaxQualityRequiredPaths {
		c.add("invalid_quality", fieldPath, 0,
			fmt.Sprintf("%s declares %d paths; the limit is %d", fieldName, len(paths), MaxQualityRequiredPaths))
	}
	seen := map[string]bool{}
	for i, raw := range paths {
		itemPath := fmt.Sprintf("%s[%d]", fieldPath, i)
		if reason := qualityPathProblem(raw, true); reason != "" {
			c.add("invalid_quality", itemPath, 0,
				fmt.Sprintf("%s[%d] %q %s", fieldName, i, raw, reason))
		}
		if seen[raw] {
			c.add("duplicate_name", itemPath, 0,
				fmt.Sprintf("duplicate %s path %q", fieldName, raw))
		}
		seen[raw] = true
	}
}

func validateQualityExtensions(fieldPath, checkName string, extensions []string, c *collector) {
	if len(extensions) == 0 {
		c.add("missing_required", fieldPath, 0,
			fmt.Sprintf("check %q (builtin expectedExtensions) must declare at least one extension", checkName))
		return
	}
	if len(extensions) > MaxQualityExtensions {
		c.add("invalid_quality", fieldPath, 0,
			fmt.Sprintf("check %q declares %d extensions; the limit is %d", checkName, len(extensions), MaxQualityExtensions))
	}
	seen := map[string]bool{}
	for i, ext := range extensions {
		itemPath := fmt.Sprintf("%s[%d]", fieldPath, i)
		if len(ext) > MaxQualityExtensionLength || !qualityExtensionRE.MatchString(ext) {
			c.add("invalid_quality", itemPath, 0,
				fmt.Sprintf("check %q extension %q is invalid; use a dot-prefixed extension such as \".parquet\" or \".json\"", checkName, ext))
			continue
		}
		key := strings.ToLower(ext)
		if seen[key] {
			c.add("duplicate_name", itemPath, 0,
				fmt.Sprintf("check %q declares duplicate extension %q", checkName, ext))
			continue
		}
		seen[key] = true
	}
}

func validateQualityRatio(fieldPath, fieldName string, value float64, failureRatio bool, c *collector) {
	if !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 1 {
		return
	}
	msg := fmt.Sprintf("%s %g is invalid; use a finite number between 0 and 1", fieldName, value)
	if failureRatio {
		msg += " (for example 0.05 allows at most 5% failed datums)"
	}
	c.add("invalid_quality", fieldPath, 0, msg)
}

func validateQualityQuarantine(q *QualityQuarantine, pipelineName, path string, repos map[string]bool, c *collector) {
	if q.OnFailure != "" && q.OnFailure != QualityOnFailureQuarantine && q.OnFailure != QualityOnFailureFail {
		c.add("invalid_quality", path+".onFailure", 0,
			fmt.Sprintf("quarantine onFailure %q is unsupported; use %q or %q", q.OnFailure, QualityOnFailureQuarantine, QualityOnFailureFail))
	}
	if q.Repository != "" {
		switch {
		case !isValidName(q.Repository):
			c.add("invalid_quality", path+".repository", 0,
				fmt.Sprintf("invalid quarantine repository name %q: use a safe name without path separators or a leading dot", q.Repository))
		case q.Repository == pipelineName:
			c.add("invalid_quality", path+".repository", 0,
				fmt.Sprintf("quarantine repository %q cannot be the pipeline's own output repository; declare a separate repository under repos", q.Repository))
		case !repos[q.Repository]:
			c.add("missing_reference", path+".repository", 0,
				fmt.Sprintf("quarantine repository %q is not declared under repos", q.Repository))
		}
	}
	if q.Branch != "" {
		if reason := qualityBranchProblem(q.Branch); reason != "" {
			c.add("invalid_quality", path+".branch", 0,
				fmt.Sprintf("quarantine branch %q %s", q.Branch, reason))
		}
	}
	if q.PathPrefix != "" {
		if reason := qualityPathProblem(q.PathPrefix, false); reason != "" {
			c.add("invalid_quality", path+".pathPrefix", 0,
				fmt.Sprintf("quarantine pathPrefix %q %s", q.PathPrefix, reason))
		}
	}
}

// qualityPathProblem returns "" for a valid relative output path or glob, or
// a diagnostic reason phrase. Paths are slash-separated, relative to the
// pipeline output, and must never escape it or carry a URL scheme.
func qualityPathProblem(raw string, allowGlob bool) string {
	if raw == "" {
		return "must not be empty"
	}
	if len(raw) > MaxQualityPathLength {
		return fmt.Sprintf("is too long (maximum %d characters)", MaxQualityPathLength)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "must not contain control characters or newlines"
		}
	}
	if strings.Contains(raw, `\`) {
		return "must use forward slashes, not backslashes"
	}
	if m := qualitySchemeRE.FindString(raw); m != "" {
		return fmt.Sprintf("must be a relative output path without a URL scheme (found %q)", strings.TrimSuffix(m, ":"))
	}
	if strings.HasPrefix(raw, "/") {
		return "must be a relative output path, not an absolute path"
	}
	for _, comp := range strings.Split(raw, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return "must not contain empty, '.', or '..' path components"
		}
		if allowGlob {
			if _, err := pathpkg.Match(comp, ""); err != nil {
				return fmt.Sprintf("has an invalid glob pattern (%v)", err)
			}
		} else if strings.ContainsAny(comp, "*?[]") {
			return "must be a literal path without glob metacharacters"
		}
	}
	return ""
}

func qualityBranchProblem(branch string) string {
	if len(branch) > MaxQuarantineBranchLength {
		return fmt.Sprintf("is too long (maximum %d characters)", MaxQuarantineBranchLength)
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f {
			return "must not contain control characters or newlines"
		}
	}
	if branch == "." || branch == ".." {
		return "is not a valid branch name"
	}
	if strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasPrefix(branch, "-") {
		return "must not start with '-' or slash, or end with a slash or dot"
	}
	if strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") || strings.ContainsAny(branch, ` ~^:?*[\`) {
		return "contains characters or sequences a branch name cannot use"
	}
	return ""
}
