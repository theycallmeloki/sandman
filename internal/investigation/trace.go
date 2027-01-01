package investigation

import (
	"sort"

	"sandman/client"
	datumplan "sandman/internal/datum"
)

// TraceWorkerInput carries the job-record worker facts projected into a
// dataset trace worker. It is a root-side adapter input so this package stays
// independent of job-record persistence types.
type TraceWorkerInput struct {
	Worker       string
	WorkerKind   string
	WorkerLabels []string
	Image        string
	ImageDigest  *string
	Manifest     *client.ReproducibilityManifest
}

// TraceWorkerFrom projects recorded job worker facts into the trace contract.
// The immutable reproducibility manifest, when present, is authoritative for
// worker identity/kind/labels/image digest and supplies the image when the
// job record did not record one. Labels are always emitted as a non-nil list.
func TraceWorkerFrom(in TraceWorkerInput) client.TraceWorker {
	w := client.TraceWorker{
		Identity: in.Worker,
		Kind:     in.WorkerKind,
		Labels:   append([]string{}, in.WorkerLabels...),
		Image:    in.Image,
	}
	if in.ImageDigest != nil {
		d := *in.ImageDigest
		w.ImageDigest = &d
	}
	if m := in.Manifest; m != nil {
		if m.Worker.Identity != "" {
			w.Identity = m.Worker.Identity
		}
		if m.Worker.Kind != "" {
			w.Kind = m.Worker.Kind
		}
		w.Labels = append([]string{}, m.Worker.Labels...)
		if m.ImageDigest != nil {
			d := *m.ImageDigest
			w.ImageDigest = &d
		}
		if w.Image == "" {
			w.Image = m.Transform.Image
		}
	}
	if w.Labels == nil {
		w.Labels = []string{}
	}
	return w
}

// TraceTransformFrom projects a pipeline transform into the redacted manifest
// transform contract: environment variables and secrets are represented by
// names only, never values, mounts, or binding details. A nil transform stays
// nil.
func TraceTransformFrom(tr *client.Transform) *client.ManifestTransform {
	if tr == nil {
		return nil
	}
	mt := &client.ManifestTransform{
		Hash:               datumplan.TransformHash(tr),
		Image:              tr.Image,
		Cmd:                append([]string{}, tr.Cmd...),
		Workdir:            tr.Workdir,
		User:               tr.User,
		AcceptReturnCode:   tr.AcceptReturnCode,
		DatumTries:         tr.DatumTries,
		DatumTimeout:       tr.DatumTimeout,
		JobTimeout:         tr.JobTimeout,
		QueueTimeout:       tr.QueueTimeout,
		PlacementTimeout:   tr.PlacementTimeout,
		PreparationTimeout: tr.PreparationTimeout,
		EvaluationTimeout:  tr.EvaluationTimeout,
		PublicationTimeout: tr.PublicationTimeout,
		TotalTimeout:       tr.TotalTimeout,
	}
	envSet := map[string]bool{}
	for k := range tr.Env {
		envSet[k] = true
	}
	// System-owned job environment variables are always included as names,
	// matching the pipeline reserved environment set.
	for _, k := range [...]string{"OUT", "JOB_ID", "OUTPUT_COMMIT"} {
		envSet[k] = true
	}
	mt.EnvNames = sortedTraceKeys(envSet)
	secretSet := map[string]bool{}
	secretEnvSet := map[string]bool{}
	for _, s := range tr.Secrets {
		if s.Name != "" {
			secretSet[s.Name] = true
		}
		if s.EnvVar != "" {
			secretEnvSet[s.EnvVar] = true
		}
	}
	mt.SecretNames = sortedTraceKeys(secretSet)
	mt.SecretEnvNames = sortedTraceKeys(secretEnvSet)
	return mt
}

func sortedTraceKeys(m map[string]bool) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
