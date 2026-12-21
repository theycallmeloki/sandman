// Package project defines Sandman's declarative project definition format
// (sandman.yaml) and validates it strictly, without a running daemon.
//
// A project file declares the repositories, reusable inputs, container
// images, resource profiles, named secret references, and pipelines that
// make up one project. It never contains secret values: secret declarations
// carry only a name (and an optional description), and pipelines bind those
// names through explicit secret references.
//
// The validation rules mirror the control plane's pipeline/input/transform
// contracts (see pipeline.go in the repository root) so a project that
// validates here is accepted by the daemon's pipeline creation rules, with
// the additional declarative checks (references resolve inside the file,
// resource quantities are well formed, and secret values are rejected).
package project

import "errors"

// APIVersion is the only supported project schema version.
const APIVersion = "sandman/v1"

// Kind is the required document kind of a project definition.
const Kind = "Project"

// MaxDiagnostics bounds the number of diagnostics a validation report
// carries. Validation still inspects the whole document; excess findings are
// summarized by a final truncation diagnostic.
const MaxDiagnostics = 50

// ErrInvalid is returned by ClientPipelines when the project does not
// validate.
var ErrInvalid = errors.New("invalid project definition")

// Project is the root of a declarative project definition.
type Project struct {
	APIVersion  string     `yaml:"apiVersion"`
	Kind        string     `yaml:"kind"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description,omitempty"`
	Repos       []Repo     `yaml:"repos,omitempty"`
	Inputs      []Input    `yaml:"inputs,omitempty"`
	Images      []Image    `yaml:"images,omitempty"`
	Resources   []Resource `yaml:"resources,omitempty"`
	Secrets     []Secret   `yaml:"secrets,omitempty"`
	Pipelines   []Pipeline `yaml:"pipelines,omitempty"`
}

// Repo declares a repository the project's inputs consume.
type Repo struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
}

// Image declares a named container image. Pipelines reference it by Name;
// Ref is the container image reference passed to the execution backend.
type Image struct {
	Name string `yaml:"name"`
	Ref  string `yaml:"image"`
}

// Resource declares a named resource profile. Requests and Limits are
// independent; a profile must declare at least one of them. GPU is only
// meaningful in Requests (the daemon's resource limits carry CPU and memory
// only).
type Resource struct {
	Name     string            `yaml:"name"`
	Requests *ResourceRequests `yaml:"requests,omitempty"`
	Limits   *ResourceLimits   `yaml:"limits,omitempty"`
}

// ResourceRequests is the requested execution environment. CPU is a
// fractional core count; Memory and Disk are size strings ("512M", "2G");
// GPU is a non-negative integer device count.
type ResourceRequests struct {
	CPU    *float64 `yaml:"cpu,omitempty"`
	Memory *string  `yaml:"memory,omitempty"`
	Disk   *string  `yaml:"disk,omitempty"`
	GPU    *int     `yaml:"gpu,omitempty"`
}

// ResourceLimits is the hard execution environment limit.
type ResourceLimits struct {
	CPU    *float64 `yaml:"cpu,omitempty"`
	Memory *string  `yaml:"memory,omitempty"`
}

// Secret declares a named secret reference. It deliberately has no value
// fields: values live outside the project file in the control plane's secret
// store, and a declaration only makes the name available to pipelines.
type Secret struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
}

// Input is a named input declaration and also the recursive input-tree node
// (cross, join, group, union) matching the control plane's client.Input.
type Input struct {
	Name      string    `yaml:"name,omitempty"`
	Repo      string    `yaml:"repo,omitempty"`
	Glob      string    `yaml:"glob,omitempty"`
	Branch    string    `yaml:"branch,omitempty"`
	Cross     []Input   `yaml:"cross,omitempty"`
	Join      []Input   `yaml:"join,omitempty"`
	JoinOn    string    `yaml:"joinOn,omitempty"`
	Outer     bool      `yaml:"outer,omitempty"`
	Group     []Input   `yaml:"group,omitempty"`
	GroupBy   string    `yaml:"groupBy,omitempty"`
	Union     []Input   `yaml:"union,omitempty"`
	Cron      string    `yaml:"cron,omitempty"`
	Overwrite bool      `yaml:"overwrite,omitempty"`
	Git       *GitInput `yaml:"git,omitempty"`
	Trigger   *Trigger  `yaml:"trigger,omitempty"`
	Lazy      bool      `yaml:"lazy,omitempty"`
}

// GitInput declares an external git repository mapped into the fabric.
type GitInput struct {
	URL    string `yaml:"url"`
	Branch string `yaml:"branch,omitempty"`
}

// Trigger declares a size-based commit trigger.
type Trigger struct {
	SizeBytes int64  `yaml:"sizeBytes,omitempty"`
	Branch    string `yaml:"branch,omitempty"`
}

// Parallelism declares constant worker count or a datum-count coefficient;
// the two are mutually exclusive.
type Parallelism struct {
	Constant    int     `yaml:"constant,omitempty"`
	Coefficient float64 `yaml:"coefficient,omitempty"`
}

// ChunkSpec configures how a side's matches are grouped into datums.
type ChunkSpec struct {
	Number    int `yaml:"number,omitempty"`
	SizeBytes int `yaml:"sizeBytes,omitempty"`
}

// SecretBinding binds one declared secret's key into a pipeline's execution
// environment, at MountPath/<key> and/or as the named environment variable.
type SecretBinding struct {
	Name      string `yaml:"name"`
	Key       string `yaml:"key,omitempty"`
	MountPath string `yaml:"mountPath,omitempty"`
	EnvVar    string `yaml:"envVar,omitempty"`
}

// Spout configures a spout pipeline (no input; background cycles).
type Spout struct {
	Overwrite bool   `yaml:"overwrite,omitempty"`
	Marker    string `yaml:"marker,omitempty"`
}

// Service configures a service pipeline (one long-lived process).
type Service struct {
	InternalPort int               `yaml:"internalPort"`
	ExternalPort int               `yaml:"externalPort"`
	Annotations  map[string]string `yaml:"annotations,omitempty"`
}

// Egress configures an external output destination (file://<dir>).
type Egress struct {
	URL string `yaml:"url"`
}

// Requires declares a context-pack dispatch precondition.
type Requires struct {
	Pack    string `yaml:"pack"`
	Path    string `yaml:"path,omitempty"`
	Subject string `yaml:"subject"`
}

// Quality declares the output-quality expectations enforced for one
// pipeline. An omitted block disables quality gating for the pipeline, so
// existing project files remain valid. Shorthand fields cover the common
// built-in expectations; Checks adds named built-in checks and custom
// command checks; Quarantine controls what happens to failing outputs.
type Quality struct {
	MinFiles        *int               `yaml:"minFiles,omitempty" json:"minFiles,omitempty"`
	MinDatums       *int               `yaml:"minDatums,omitempty" json:"minDatums,omitempty"`
	MaxFailureRatio *float64           `yaml:"maxFailureRatio,omitempty" json:"maxFailureRatio,omitempty"`
	RequiredPaths   []string           `yaml:"requiredPaths,omitempty" json:"requiredPaths,omitempty"`
	Checks          []QualityCheck     `yaml:"checks,omitempty" json:"checks,omitempty"`
	Contract        string             `yaml:"contract,omitempty" json:"contract,omitempty"`
	Quarantine      *QualityQuarantine `yaml:"quarantine,omitempty" json:"quarantine,omitempty"`
	// PartialOutput controls publication of a partial output when some
	// datums failed but the declared quality contract passed. Pipelines with
	// an explicit quality block default conservatively to "retain": the
	// partial revision is retained as a managed unpublished commit and the
	// production output branch does not advance. "publish" explicitly opts
	// into historical partial-output publication on the normal branch;
	// "quarantine" copies the partial output to the quarantine destination.
	PartialOutput *QualityPartialOutput `yaml:"partialOutput,omitempty" json:"partialOutput,omitempty"`
}

// QualityPartialOutput declares the partial-output publication policy.
// OnFailure defaults to "retain" when a quality block is declared.
type QualityPartialOutput struct {
	OnFailure string `yaml:"onFailure,omitempty" json:"onFailure,omitempty"`
}

// QualityCheck declares one named quality check. A check is either a
// built-in kind (Builtin, with the parameters that kind accepts) or a
// custom command (Command and its execution settings); the two are mutually
// exclusive.
type QualityCheck struct {
	Name              string   `yaml:"name" json:"name"`
	Builtin           string   `yaml:"builtin,omitempty" json:"builtin,omitempty"`
	Command           []string `yaml:"command,omitempty" json:"command,omitempty"`
	Timeout           string   `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	ExpectedExitCode  *int     `yaml:"expectedExitCode,omitempty" json:"expectedExitCode,omitempty"`
	Artifact          string   `yaml:"artifact,omitempty" json:"artifact,omitempty"`
	MinFiles          *int     `yaml:"minFiles,omitempty" json:"minFiles,omitempty"`
	MinDatums         *int     `yaml:"minDatums,omitempty" json:"minDatums,omitempty"`
	MaxFailureRatio   *float64 `yaml:"maxFailureRatio,omitempty" json:"maxFailureRatio,omitempty"`
	Paths             []string `yaml:"paths,omitempty" json:"paths,omitempty"`
	Extensions        []string `yaml:"extensions,omitempty" json:"extensions,omitempty"`
	Pattern           string   `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	SchemaPath        string   `yaml:"schemaPath,omitempty" json:"schemaPath,omitempty"`
	MaxReductionRatio *float64 `yaml:"maxReductionRatio,omitempty" json:"maxReductionRatio,omitempty"`
	MinRetainedRatio  *float64 `yaml:"minRetainedRatio,omitempty" json:"minRetainedRatio,omitempty"`
}

// QualityQuarantine declares the policy applied to outputs that fail a
// quality gate. Enabled defaults to true; OnFailure defaults to
// "quarantine" and may be "fail" to reject the output without preserving
// it; Repository optionally names a declared repository to receive
// quarantined outputs; Branch and PathPrefix choose its location.
type QualityQuarantine struct {
	Enabled    *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	OnFailure  string `yaml:"onFailure,omitempty" json:"onFailure,omitempty"`
	Repository string `yaml:"repository,omitempty" json:"repository,omitempty"`
	Branch     string `yaml:"branch,omitempty" json:"branch,omitempty"`
	PathPrefix string `yaml:"pathPrefix,omitempty" json:"pathPrefix,omitempty"`
}

// Pipeline declares one pipeline. Image is the name of a declared Image,
// Input is the name of a declared Input (unless the pipeline is a spout),
// Resources is the name of a declared Resource profile, Secrets are bindings
// to declared Secret names, and Quality declares optional output-quality
// expectations.
type Pipeline struct {
	Name               string            `yaml:"name"`
	Description        string            `yaml:"description,omitempty"`
	Image              string            `yaml:"image"`
	Cmd                []string          `yaml:"cmd,omitempty"`
	Stdin              []string          `yaml:"stdin,omitempty"`
	ErrCmd             []string          `yaml:"errCmd,omitempty"`
	ErrStdin           []string          `yaml:"errStdin,omitempty"`
	Env                map[string]string `yaml:"env,omitempty"`
	User               string            `yaml:"user,omitempty"`
	Workdir            string            `yaml:"workdir,omitempty"`
	AcceptReturnCode   int               `yaml:"acceptReturnCode,omitempty"`
	DatumTries         int               `yaml:"datumTries,omitempty"`
	DatumTimeout       string            `yaml:"datumTimeout,omitempty"`
	JobTimeout         string            `yaml:"jobTimeout,omitempty"`
	QueueTimeout       string            `yaml:"queueTimeout,omitempty"`
	PlacementTimeout   string            `yaml:"placementTimeout,omitempty"`
	PreparationTimeout string            `yaml:"preparationTimeout,omitempty"`
	EvaluationTimeout  string            `yaml:"evaluationTimeout,omitempty"`
	PublicationTimeout string            `yaml:"publicationTimeout,omitempty"`
	TotalTimeout       string            `yaml:"totalTimeout,omitempty"`
	PodSpec            string            `yaml:"podSpec,omitempty"`
	PodPatch           string            `yaml:"podPatch,omitempty"`
	Input              string            `yaml:"input,omitempty"`
	Parallelism        *Parallelism      `yaml:"parallelism,omitempty"`
	ChunkSpec          *ChunkSpec        `yaml:"chunkSpec,omitempty"`
	MaxQueueSize       int               `yaml:"maxQueueSize,omitempty"`
	Autoscaling        bool              `yaml:"autoscaling,omitempty"`
	Standby            bool              `yaml:"standby,omitempty"`
	OutputBranch       string            `yaml:"outputBranch,omitempty"`
	Reprocess          bool              `yaml:"reprocess,omitempty"`
	EnableStats        bool              `yaml:"enableStats,omitempty"`
	Placement          string            `yaml:"placement,omitempty"`
	Resources          string            `yaml:"resources,omitempty"`
	Secrets            []SecretBinding   `yaml:"secrets,omitempty"`
	Spout              *Spout            `yaml:"spout,omitempty"`
	Service            *Service          `yaml:"service,omitempty"`
	Egress             *Egress           `yaml:"egress,omitempty"`
	Requires           *Requires         `yaml:"requires,omitempty"`
	Quality            *Quality          `yaml:"quality,omitempty" json:"quality,omitempty"`
}

// Diagnostic is one deterministic, bounded validation finding.
type Diagnostic struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// Summary reports the declarations counted in the project file.
type Summary struct {
	Repos     int `json:"repos"`
	Inputs    int `json:"inputs"`
	Images    int `json:"images"`
	Resources int `json:"resources"`
	Secrets   int `json:"secrets"`
	Pipelines int `json:"pipelines"`
}

// Report is the stable result of validating a project definition.
type Report struct {
	File        string       `json:"file,omitempty"`
	APIVersion  string       `json:"apiVersion,omitempty"`
	ProjectName string       `json:"project,omitempty"`
	Valid       bool         `json:"valid"`
	Summary     Summary      `json:"summary"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}
