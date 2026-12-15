package main

// HTTP routes for per-job reproducibility manifests and explicit
// artifacts. Route registration lives in registerManifestArtifactRoutes so
// api.go's route table can call it from the daemon's mux; tests exercise
// the same function directly until that call is wired.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"sandman/client"
)

// registerManifestArtifactRoutes registers the manifest and artifact
// endpoints on mux.
func (d *daemon) registerManifestArtifactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/jobs/{id}/manifest", d.instrument("jobs.manifest", hErr(d.jobManifestH)))
	mux.HandleFunc("GET /api/v1/commits/{id}/manifest", d.instrument("commits.manifest", hErr(d.commitManifestH)))
	mux.HandleFunc("GET /api/v1/jobs/{id}/artifacts", d.instrument("jobs.artifacts.list", hErr(d.listJobArtifactsH)))
	mux.HandleFunc("POST /api/v1/jobs/{id}/artifacts", d.instrument("jobs.artifacts.declare", hErr(d.declareJobArtifactsH)))
	mux.HandleFunc("GET /api/v1/jobs/{id}/artifacts/{path...}", d.instrument("jobs.artifacts.get", hErr(d.getJobArtifactH)))
}

func (d *daemon) manifestForJob(rec *jobRec) (*client.ReproducibilityManifest, error) {
	if !terminalJobState(rec.State) {
		return nil, fmt.Errorf("job %s is %s; its reproducibility manifest is available after it becomes terminal", rec.ID, rec.State)
	}
	if rec.Manifest == nil {
		rec.Manifest = d.buildJobManifest(rec)
		if err := d.saveJob(rec); err != nil {
			return nil, internal("persist manifest for job %s failed", rec.ID)
		}
	}
	if rec.Manifest.SchemaVersion == 0 {
		rec.Manifest.SchemaVersion = client.ManifestSchemaVersion
	}
	if rec.Manifest.ID == "" {
		rec.Manifest.ID = manifestDigest(rec.Manifest)
	}
	return rec.Manifest, nil
}

func (d *daemon) jobManifestH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	m, err := d.manifestForJob(rec)
	if err != nil {
		return err
	}
	writeJSON(w, m)
	return nil
}

func (d *daemon) commitManifestH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	m, err := d.manifestForJob(rec)
	if err != nil {
		return err
	}
	writeJSON(w, m)
	return nil
}

func (d *daemon) listJobArtifactsH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	m, err := d.jobArtifacts(rec)
	if err != nil {
		return err
	}
	writeJSON(w, m)
	return nil
}

func (d *daemon) declareJobArtifactsH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	defer r.Body.Close()
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("artifact declaration: %v", err)
	}
	var decl client.ArtifactDeclaration
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &decl); err != nil {
			return fmt.Errorf("invalid artifact declaration: body is not valid JSON")
		}
	}
	m, err := d.declareJobArtifacts(rec, decl)
	if err != nil {
		return err
	}
	writeJSON(w, m)
	return nil
}

func (d *daemon) getJobArtifactH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.resolveJobRec(r.PathValue("id"))
	if err != nil {
		return err
	}
	art, blobPath, err := d.artifactFilePath(rec, r.PathValue("path"))
	if err != nil {
		return err
	}
	f, err := os.Open(blobPath)
	if err != nil {
		if os.IsNotExist(err) {
			return notFound("artifact %q content is no longer available", art.Path)
		}
		return internal("artifact %q could not be read", art.Path)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return internal("artifact %q could not be read", art.Path)
	}
	ct := art.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", sanitizeHeaderValue(ct))
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	w.Header().Set("X-Sandman-Artifact-Digest", art.Digest)
	if r.URL.Query().Get("download") == "true" {
		base := strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(pathBase(art.Path))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, base))
	}
	_, _ = io.Copy(w, f)
	return nil
}

func sanitizeHeaderValue(v string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(v)
}

func pathBase(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}
