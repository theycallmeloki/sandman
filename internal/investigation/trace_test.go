package investigation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	datumplan "sandman/internal/datum"
)

func TestTraceWorkerFromMissingAndFieldParity(t *testing.T) {
	// Missing inputs: zero-value record still emits non-nil empty labels.
	w := TraceWorkerFrom(TraceWorkerInput{})
	if w.Identity != "" || w.Kind != "" || w.Image != "" || w.ImageDigest != nil {
		t.Fatalf("zero worker = %+v, want empty optional fields", w)
	}
	if w.Labels == nil || len(w.Labels) != 0 {
		t.Fatalf("zero worker labels = %#v, want non-nil empty", w.Labels)
	}

	recDigest := "sha256:record"
	manifestDigest := "sha256:manifest"
	in := TraceWorkerInput{
		Worker: "rec-worker", WorkerKind: "rec-kind", WorkerLabels: []string{"b", "a"},
		Image: "record-image", ImageDigest: &recDigest,
	}
	w = TraceWorkerFrom(in)
	if w.Identity != "rec-worker" || w.Kind != "rec-kind" || !reflect.DeepEqual(w.Labels, []string{"b", "a"}) ||
		w.Image != "record-image" || w.ImageDigest == nil || *w.ImageDigest != recDigest {
		t.Fatalf("record worker = %+v", w)
	}
	// Copying the digest must not alias the input pointer.
	*w.ImageDigest = "changed"
	if recDigest != "sha256:record" {
		t.Fatalf("worker digest aliased input: %q", recDigest)
	}

	in.Manifest = &client.ReproducibilityManifest{
		Worker:      client.ManifestWorker{Identity: "manifest-worker", Kind: "manifest-kind", Labels: []string{"c", "a"}},
		Transform:   client.ManifestTransform{Image: "manifest-image"},
		ImageDigest: &manifestDigest,
	}
	w = TraceWorkerFrom(in)
	if w.Identity != "manifest-worker" || w.Kind != "manifest-kind" ||
		!reflect.DeepEqual(w.Labels, []string{"c", "a"}) ||
		w.Image != "record-image" || w.ImageDigest == nil || *w.ImageDigest != manifestDigest {
		t.Fatalf("manifest worker = %+v", w)
	}

	// Missing record image falls back to the manifest transform image;
	// empty manifest worker fields keep the record values.
	in.Image = ""
	in.ImageDigest = nil
	in.Manifest.Worker = client.ManifestWorker{}
	in.Manifest.ImageDigest = nil
	w = TraceWorkerFrom(in)
	if w.Identity != "rec-worker" || w.Kind != "rec-kind" || w.Image != "manifest-image" ||
		w.ImageDigest != nil || w.Labels == nil || len(w.Labels) != 0 {
		t.Fatalf("manifest fallback worker = %+v", w)
	}
}

func TestTraceTransformFromMissingFieldParityAndRedaction(t *testing.T) {
	if got := TraceTransformFrom(nil); got != nil {
		t.Fatalf("nil transform = %+v, want nil", got)
	}

	tr := &client.Transform{
		Image: "alpine", Cmd: []string{"sh", "-c", "run"},
		Workdir: "/work", User: "1000",
		AcceptReturnCode: 2, DatumTries: 3,
		DatumTimeout: "1s", JobTimeout: "2s", QueueTimeout: "3s",
		PlacementTimeout: "4s", PreparationTimeout: "5s",
		EvaluationTimeout: "6s", PublicationTimeout: "7s", TotalTimeout: "8s",
		Env: map[string]string{"SECRET_TOKEN": "env-secret-value", "B_VAR": "b-secret-value", "A_VAR": "a-secret-value"},
		Secrets: []client.SecretMount{
			{Name: "z-secret", Key: "secret-key-value", MountPath: "/var/run/secret-path", EnvVar: "Z_SECRET_ENV"},
			{Name: "a-secret", Key: "other-key-value", MountPath: "/var/run/other-path", EnvVar: "A_SECRET_ENV"},
			{Name: "a-secret", EnvVar: "A_SECRET_ENV"},
			{Name: "", Key: "empty-name-key"},
			{EnvVar: ""},
		},
	}
	mt := TraceTransformFrom(tr)
	if mt == nil {
		t.Fatal("transform = nil")
	}
	if mt.Hash != datumplan.TransformHash(tr) || mt.Hash == "" {
		t.Fatalf("transform hash = %q, want %q", mt.Hash, datumplan.TransformHash(tr))
	}
	if mt.Image != "alpine" || !reflect.DeepEqual(mt.Cmd, []string{"sh", "-c", "run"}) ||
		mt.Workdir != "/work" || mt.User != "1000" ||
		mt.AcceptReturnCode != 2 || mt.DatumTries != 3 ||
		mt.DatumTimeout != "1s" || mt.JobTimeout != "2s" || mt.QueueTimeout != "3s" ||
		mt.PlacementTimeout != "4s" || mt.PreparationTimeout != "5s" ||
		mt.EvaluationTimeout != "6s" || mt.PublicationTimeout != "7s" || mt.TotalTimeout != "8s" {
		t.Fatalf("transform fields = %+v", mt)
	}
	if want := []string{"A_VAR", "B_VAR", "JOB_ID", "OUT", "OUTPUT_COMMIT", "SECRET_TOKEN"}; !reflect.DeepEqual(mt.EnvNames, want) {
		t.Fatalf("env names = %v, want %v", mt.EnvNames, want)
	}
	if want := []string{"a-secret", "z-secret"}; !reflect.DeepEqual(mt.SecretNames, want) {
		t.Fatalf("secret names = %v, want %v", mt.SecretNames, want)
	}
	if want := []string{"A_SECRET_ENV", "Z_SECRET_ENV"}; !reflect.DeepEqual(mt.SecretEnvNames, want) {
		t.Fatalf("secret env names = %v, want %v", mt.SecretEnvNames, want)
	}
	raw, err := json.Marshal(mt)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{
		"env-secret-value", "b-secret-value", "a-secret-value",
		"secret-key-value", "other-key-value", "empty-name-key",
		"/var/run/secret-path", "/var/run/other-path",
	} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("transform projection leaked %q: %s", secret, raw)
		}
	}

	// Empty transform still yields the reserved env names and empty secret lists.
	empty := TraceTransformFrom(&client.Transform{})
	if empty == nil || len(empty.EnvNames) != 3 || len(empty.SecretNames) != 0 || len(empty.SecretEnvNames) != 0 {
		t.Fatalf("empty transform = %+v", empty)
	}
	if !reflect.DeepEqual(empty.EnvNames, []string{"JOB_ID", "OUT", "OUTPUT_COMMIT"}) {
		t.Fatalf("empty env names = %v", empty.EnvNames)
	}
}
