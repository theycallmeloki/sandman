package main

// Explicit job artifacts (sandman-q9y.3.6). A job declares its artifact set
// through POST /api/v1/jobs/{id}/artifacts (declared relative output paths
// or an artifact directory); the daemon captures those files into durable,
// content-addressed storage under <state>/artifacts/<job>/, records a
// manifest with relative path, size, SHA-256 digest, content type and
// producer, and serves them by job ID. Artifact storage is independent of
// job scratch retention: pruning a job's in/out/view/datum/tmp trees leaves
// captured artifacts fetchable. Host paths are never stored in or returned
// from manifests, and relative path validation rejects traversal.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
)

func (d *daemon) artifactRoot() string { return filepath.Join(d.state, "artifacts") }

func (d *daemon) artifactJobDir(jobID string) string {
	return filepath.Join(d.artifactRoot(), jobID)
}

func (d *daemon) artifactManifestPath(jobID string) string {
	return filepath.Join(d.artifactJobDir(jobID), "manifest.json")
}

func (d *daemon) artifactBlobPath(jobID, digest string) string {
	return filepath.Join(d.artifactJobDir(jobID), "blobs", digest[:2], digest)
}

func (d *daemon) deleteJobArtifacts(jobID string) {
	if !storeValidJobID(jobID) {
		return
	}
	if err := os.RemoveAll(d.artifactJobDir(jobID)); err != nil {
		log.Printf("job %s: remove artifacts: %v", jobID, err)
	}
}

// loadArtifactManifest reads a job's durable artifact manifest. A missing
// manifest is (nil, nil); a corrupt manifest is an error.
func (d *daemon) loadArtifactManifest(jobID string) (*client.JobArtifacts, error) {
	if !storeValidJobID(jobID) {
		return nil, notFound("job %q not found", jobID)
	}
	b, err := os.ReadFile(d.artifactManifestPath(jobID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var m client.JobArtifacts
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("artifact manifest for job %s is not valid JSON", jobID)
	}
	if m.SchemaVersion == 0 {
		m.SchemaVersion = client.ArtifactSchemaVersion
	}
	if m.Artifacts == nil {
		m.Artifacts = []client.JobArtifact{}
	}
	if m.JobID == "" {
		m.JobID = jobID
	}
	return &m, nil
}

// saveArtifactManifest atomically persists a job's artifact manifest.
func (d *daemon) saveArtifactManifest(jobID string, m *client.JobArtifacts) error {
	if !storeValidJobID(jobID) {
		return fmt.Errorf("invalid job id for artifact manifest")
	}
	if m.Artifacts == nil {
		m.Artifacts = []client.JobArtifact{}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := d.artifactJobDir(jobID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "manifest.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, d.artifactManifestPath(jobID)); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// validateArtifactRelPath accepts only a strict relative slash path: no
// leading/trailing slash, no empty, ".", or ".." segments, no backslash or
// NUL. This rejects every traversal spelling before any filesystem access.
func validateArtifactRelPath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("artifact path is empty")
	}
	if strings.ContainsRune(p, '\x00') || strings.Contains(p, "\\") {
		return "", fmt.Errorf("invalid artifact path %q", p)
	}
	if p == "." || p == ".." || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return "", fmt.Errorf("artifact path %q must be a relative path without traversal", p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("artifact path %q must be a relative path without traversal", p)
		}
	}
	return p, nil
}

func normalizeArtifactSource(source string) (string, error) {
	switch source {
	case "", "out":
		return "out", nil
	case "artifacts":
		return "artifacts", nil
	default:
		return "", fmt.Errorf("artifact source %q must be \"out\" or \"artifacts\"", source)
	}
}

// normalizeArtifactDeclaration validates a declaration and returns its
// canonical form (submitted paths keep declaration order; traversal is
// rejected).
func normalizeArtifactDeclaration(decl client.ArtifactDeclaration) (client.ArtifactDeclaration, error) {
	src, err := normalizeArtifactSource(decl.Source)
	if err != nil {
		return client.ArtifactDeclaration{}, err
	}
	out := client.ArtifactDeclaration{Source: src}
	if decl.Directory != "" {
		dir, err := validateArtifactRelPath(decl.Directory)
		if err != nil {
			return client.ArtifactDeclaration{}, err
		}
		out.Directory = dir
	}
	for _, p := range decl.Paths {
		rel, err := validateArtifactRelPath(p)
		if err != nil {
			return client.ArtifactDeclaration{}, err
		}
		out.Paths = append(out.Paths, rel)
	}
	return out, nil
}

func artifactDeclarationsEqual(a, b []client.ArtifactDeclaration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Directory != b[i].Directory || a[i].Source != b[i].Source || len(a[i].Paths) != len(b[i].Paths) {
			return false
		}
		for j := range a[i].Paths {
			if a[i].Paths[j] != b[i].Paths[j] {
				return false
			}
		}
	}
	return true
}

func (d *daemon) artifactSourceDir(jobID, source string) string {
	if source == "artifacts" {
		return filepath.Join(d.jobDir(jobID), "artifacts")
	}
	return filepath.Join(d.jobDir(jobID), "out")
}

func emptyJobArtifacts(rec *jobRec) *client.JobArtifacts {
	return &client.JobArtifacts{
		SchemaVersion: client.ArtifactSchemaVersion,
		JobID:         rec.ID,
		Pipeline:      rec.Pipeline,
		OutputCommit:  rec.OutputCommit,
		Declarations:  append([]client.ArtifactDeclaration(nil), rec.ArtifactDeclarations...),
		Artifacts:     []client.JobArtifact{},
	}
}

// jobArtifacts returns the durable artifact manifest for a job. When
// declarations exist on a terminal job whose manifest has not been written
// yet (a restart or a declaration that raced settlement), it captures them
// on demand; an empty artifact set is an empty array, never an error.
func (d *daemon) jobArtifacts(rec *jobRec) (*client.JobArtifacts, error) {
	m, err := d.loadArtifactManifest(rec.ID)
	if err != nil {
		log.Printf("job %s: load artifact manifest: %v", rec.ID, err)
		return nil, internal("artifact manifest for job %s is unreadable", rec.ID)
	}
	if m != nil && (len(rec.ArtifactDeclarations) == 0 || artifactDeclarationsEqual(m.Declarations, rec.ArtifactDeclarations)) {
		return m, nil
	}
	if len(rec.ArtifactDeclarations) > 0 && terminalJobState(rec.State) {
		return d.ensureJobArtifacts(rec)
	}
	if m != nil {
		return m, nil
	}
	return emptyJobArtifacts(rec), nil
}

// ensureJobArtifacts captures declared artifacts into durable storage and
// writes the artifact manifest. It is idempotent: an existing manifest
// whose declarations still match is returned unchanged.
func (d *daemon) ensureJobArtifacts(rec *jobRec) (*client.JobArtifacts, error) {
	d.artifactMu.Lock()
	defer d.artifactMu.Unlock()
	if !storeValidJobID(rec.ID) {
		return nil, notFound("job %q not found", rec.ID)
	}
	existing, err := d.loadArtifactManifest(rec.ID)
	if err != nil {
		return nil, internal("artifact manifest for job %s is unreadable", rec.ID)
	}
	if existing != nil && artifactDeclarationsEqual(existing.Declarations, rec.ArtifactDeclarations) {
		return existing, nil
	}
	return d.captureJobArtifactsLocked(rec, existing)
}

func (d *daemon) captureJobArtifactsLocked(rec *jobRec, existing *client.JobArtifacts) (*client.JobArtifacts, error) {
	m := emptyJobArtifacts(rec)
	if existing != nil {
		m.CapturedAt = existing.CapturedAt
	}
	if len(rec.ArtifactDeclarations) == 0 {
		return m, nil
	}
	existingByPath := map[string]client.JobArtifact{}
	if existing != nil {
		for _, a := range existing.Artifacts {
			existingByPath[a.Path] = a
		}
	}
	collected := map[string]client.JobArtifact{}
	declared := make([]client.ArtifactDeclaration, 0, len(rec.ArtifactDeclarations))
	for _, raw := range rec.ArtifactDeclarations {
		decl, err := normalizeArtifactDeclaration(raw)
		if err != nil {
			return nil, err
		}
		declared = append(declared, decl)
		targets := make([]string, 0, len(decl.Paths)+1)
		if decl.Directory != "" {
			targets = append(targets, decl.Directory)
		}
		targets = append(targets, decl.Paths...)
		base := d.artifactSourceDir(rec.ID, decl.Source)
		for _, rel := range targets {
			files, err := d.collectArtifactSourceFiles(rec, base, decl.Source, rel)
			if err != nil {
				if errors.Is(err, errNotFound) {
					// Preserve already-captured entries if the source
					// scratch was removed after an earlier capture.
					preserved := false
					for p, a := range existingByPath {
						if p == rel || strings.HasPrefix(p, rel+"/") {
							collected[p] = a
							preserved = true
						}
					}
					if preserved {
						continue
					}
					return nil, notFound("artifact %q not found", rel)
				}
				return nil, err
			}
			for _, f := range files {
				art, err := d.captureArtifactFile(rec, base, decl.Source, f)
				if err != nil {
					if errors.Is(err, errNotFound) {
						if a, ok := existingByPath[f]; ok {
							collected[f] = a
							continue
						}
					}
					return nil, err
				}
				collected[f] = art
			}
		}
	}
	m.Declarations = declared
	paths := make([]string, 0, len(collected))
	for p := range collected {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		m.Artifacts = append(m.Artifacts, collected[p])
	}
	m.CapturedAt = now()
	if err := d.saveArtifactManifest(rec.ID, m); err != nil {
		log.Printf("job %s: save artifact manifest: %v", rec.ID, err)
		return nil, internal("save artifact manifest for job %s failed", rec.ID)
	}
	if rec.OutputCommit != "" {
		d.observeProvenanceKey(rec.Pipeline, rec.OutputCommit)
	}
	return m, nil
}

// safeArtifactPath resolves rel under base and rejects any symlink target
// that escapes base. Errors never include the host path.
func safeArtifactPath(base, rel string) (string, error) {
	if _, err := validateArtifactRelPath(rel); err != nil {
		return "", err
	}
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		if os.IsNotExist(err) {
			return "", notFound("artifact %q not found", rel)
		}
		return "", internal("artifact %q could not be read", rel)
	}
	target := filepath.Join(resolvedBase, filepath.FromSlash(rel))
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		if os.IsNotExist(err) {
			return "", notFound("artifact %q not found", rel)
		}
		return "", internal("artifact %q could not be read", rel)
	}
	r, err := filepath.Rel(resolvedBase, resolved)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) || filepath.IsAbs(r) {
		return "", fmt.Errorf("artifact path %q escapes the job root", rel)
	}
	return resolved, nil
}

// collectArtifactSourceFiles returns the relative file paths selected by
// rel from the filesystem source, falling back to the job's output commit
// when the scratch tree has been removed. A regular file yields itself; a
// directory yields every regular file beneath it in sorted order.
func (d *daemon) collectArtifactSourceFiles(rec *jobRec, base, source, rel string) ([]string, error) {
	resolved, err := safeArtifactPath(base, rel)
	if err != nil {
		if errors.Is(err, errNotFound) && source == "out" {
			return d.collectArtifactViewPaths(rec, rel)
		}
		return nil, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if os.IsNotExist(err) {
			if source == "out" {
				return d.collectArtifactViewPaths(rec, rel)
			}
			return nil, notFound("artifact %q not found", rel)
		}
		return nil, internal("artifact %q could not be read", rel)
	}
	if !info.IsDir() {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("artifact path %q is not a regular file", rel)
		}
		return []string{rel}, nil
	}
	var out []string
	var walk func(logical, phys string, depth int) error
	walk = func(logical, phys string, depth int) error {
		if depth > 64 {
			return fmt.Errorf("artifact directory %q is too deep", logical)
		}
		entries, err := os.ReadDir(phys)
		if err != nil {
			return internal("artifact directory %q could not be read", logical)
		}
		for _, e := range entries {
			lrel := logical + "/" + e.Name()
			rp, err := safeArtifactPath(base, lrel)
			if err != nil {
				return err
			}
			st, err := os.Stat(rp)
			if err != nil {
				return internal("artifact %q could not be read", lrel)
			}
			if st.IsDir() {
				if err := walk(lrel, rp, depth+1); err != nil {
					return err
				}
				continue
			}
			if !st.Mode().IsRegular() {
				return fmt.Errorf("artifact directory contains special file %q", lrel)
			}
			out = append(out, lrel)
		}
		return nil
	}
	if err := walk(rel, resolved, 0); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// collectArtifactViewPaths selects declared paths from the job's output
// commit when job scratch is gone (retention/prune).
func (d *daemon) collectArtifactViewPaths(rec *jobRec, rel string) ([]string, error) {
	if d.store == nil || rec.OutputCommit == "" {
		return nil, notFound("artifact %q not found", rel)
	}
	view, err := d.store.ResolveViewByID(rec.OutputCommit)
	if err != nil {
		return nil, notFound("artifact %q not found", rel)
	}
	if _, ok := view[rel]; ok {
		return []string{rel}, nil
	}
	prefix := rel + "/"
	var out []string
	for p := range view {
		if strings.HasPrefix(p, prefix) {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, notFound("artifact %q not found", rel)
	}
	sort.Strings(out)
	return out, nil
}

// captureArtifactFile stages one artifact's content under its content
// digest and returns its manifest entry. The source is streamed (a large
// artifact is never buffered whole), falling back to the output commit for
// an out-source artifact whose scratch file is gone.
func (d *daemon) captureArtifactFile(rec *jobRec, base, source, rel string) (client.JobArtifact, error) {
	resolved, err := safeArtifactPath(base, rel)
	if err == nil {
		info, statErr := os.Stat(resolved)
		if statErr == nil && info.Mode().IsRegular() {
			return d.storeArtifactFromFile(rec.ID, rel, resolved)
		}
		if statErr != nil && !os.IsNotExist(statErr) {
			return client.JobArtifact{}, internal("artifact %q could not be read", rel)
		}
	}
	if source == "out" && rec.OutputCommit != "" && d.store != nil {
		return d.storeArtifactFromCommit(rec.ID, rec.OutputCommit, rel)
	}
	return client.JobArtifact{}, notFound("artifact %q not found", rel)
}

func (d *daemon) storeArtifactFromFile(jobID, rel, srcPath string) (client.JobArtifact, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return client.JobArtifact{}, notFound("artifact %q not found", rel)
		}
		return client.JobArtifact{}, internal("artifact %q could not be read", rel)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return client.JobArtifact{}, fmt.Errorf("artifact %q is not a regular file", rel)
	}
	digest, size, prefix, err := d.storeArtifactStream(jobID, f)
	if err != nil {
		return client.JobArtifact{}, internal("store artifact %q failed", rel)
	}
	return client.JobArtifact{
		Path:        rel,
		Size:        size,
		Digest:      digest,
		ContentType: detectArtifactContentType(rel, prefix),
		Producer:    jobID,
	}, nil
}

func (d *daemon) storeArtifactFromCommit(jobID, commitID, rel string) (client.JobArtifact, error) {
	view, err := d.store.ResolveViewByID(commitID)
	if err != nil {
		return client.JobArtifact{}, notFound("artifact %q not found", rel)
	}
	entry, ok := view[rel]
	if !ok {
		return client.JobArtifact{}, notFound("artifact %q not found", rel)
	}
	data, err := entry.Bytes(d.store)
	if err != nil {
		return client.JobArtifact{}, internal("artifact %q could not be read", rel)
	}
	digest, size, prefix, err := d.storeArtifactStream(jobID, bytes.NewReader(data))
	if err != nil {
		return client.JobArtifact{}, internal("store artifact %q failed", rel)
	}
	return client.JobArtifact{
		Path:        rel,
		Size:        size,
		Digest:      digest,
		ContentType: detectArtifactContentType(rel, prefix),
		Producer:    jobID,
	}, nil
}

// storeArtifactStream copies r into the job's blob store while hashing it.
// The first 512 bytes are returned for content-type detection.
func (d *daemon) storeArtifactStream(jobID string, r io.Reader) (digest string, size int64, prefix []byte, err error) {
	dir := filepath.Join(d.artifactJobDir(jobID), "blobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, nil, err
	}
	tmp, err := os.CreateTemp(dir, ".artifact-*.tmp")
	if err != nil {
		return "", 0, nil, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpName)
		}
	}()
	h := sha256.New()
	buf := make([]byte, 32*1024)
	var pre bytes.Buffer
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if pre.Len() < 512 {
				need := 512 - pre.Len()
				if need > len(chunk) {
					need = len(chunk)
				}
				pre.Write(chunk[:need])
			}
			if _, werr := tmp.Write(chunk); werr != nil {
				tmp.Close()
				return "", 0, nil, werr
			}
			h.Write(chunk)
			size += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			tmp.Close()
			return "", 0, nil, rerr
		}
	}
	if err := tmp.Close(); err != nil {
		return "", 0, nil, err
	}
	digest = hex.EncodeToString(h.Sum(nil))
	blobDir := filepath.Join(dir, digest[:2])
	if err := os.MkdirAll(blobDir, 0o755); err != nil {
		return "", 0, nil, err
	}
	blobPath := filepath.Join(blobDir, digest)
	if _, statErr := os.Stat(blobPath); statErr == nil {
		os.Remove(tmpName)
		cleanup = false
		return digest, size, pre.Bytes(), nil
	}
	if err := os.Rename(tmpName, blobPath); err != nil {
		return "", 0, nil, err
	}
	cleanup = false
	return digest, size, pre.Bytes(), nil
}

func detectArtifactContentType(rel string, prefix []byte) string {
	if ct := mime.TypeByExtension(strings.ToLower(path.Ext(rel))); ct != "" {
		return ct
	}
	if len(prefix) > 0 {
		return http.DetectContentType(prefix)
	}
	return "application/octet-stream"
}

// declareJobArtifacts records a declaration on the job record and captures
// it when the job is terminal.
func (d *daemon) declareJobArtifacts(rec *jobRec, decl client.ArtifactDeclaration) (*client.JobArtifacts, error) {
	normalized, err := normalizeArtifactDeclaration(decl)
	if err != nil {
		return nil, err
	}
	// Merge new declaration paths without duplicating an identical one.
	merged := false
	for _, existing := range rec.ArtifactDeclarations {
		if existing.Source == normalized.Source && existing.Directory == normalized.Directory &&
			len(existing.Paths) == len(normalized.Paths) {
			same := true
			for i := range existing.Paths {
				if existing.Paths[i] != normalized.Paths[i] {
					same = false
					break
				}
			}
			if same {
				merged = true
				break
			}
		}
	}
	if !merged {
		rec.ArtifactDeclarations = append(rec.ArtifactDeclarations, normalized)
	}
	// A failed declaration on a terminal job must not poison the job's
	// artifact set: capture the candidate declaration set first and only
	// persist the declaration when capture succeeds.
	if terminalJobState(rec.State) && len(rec.ArtifactDeclarations) > 0 {
		d.artifactMu.Lock()
		existing, err := d.loadArtifactManifest(rec.ID)
		if err != nil {
			d.artifactMu.Unlock()
			return nil, internal("artifact manifest for job %s is unreadable", rec.ID)
		}
		if existing != nil && artifactDeclarationsEqual(existing.Declarations, rec.ArtifactDeclarations) {
			d.artifactMu.Unlock()
		} else {
			if _, err := d.captureJobArtifactsLocked(rec, existing); err != nil {
				d.artifactMu.Unlock()
				return nil, err
			}
			d.artifactMu.Unlock()
		}
	}
	if err := d.saveJob(rec); err != nil {
		return nil, err
	}
	if terminalJobState(rec.State) {
		return d.ensureJobArtifacts(rec)
	}
	if m, err := d.loadArtifactManifest(rec.ID); err == nil && m != nil {
		return m, nil
	}
	return emptyJobArtifacts(rec), nil
}

func validArtifactDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// artifactFilePath returns the on-disk blob path for streaming retrieval.
func (d *daemon) artifactFilePath(rec *jobRec, rel string) (client.JobArtifact, string, error) {
	clean, err := validateArtifactRelPath(rel)
	if err != nil {
		return client.JobArtifact{}, "", err
	}
	m, err := d.jobArtifacts(rec)
	if err != nil {
		return client.JobArtifact{}, "", err
	}
	for _, a := range m.Artifacts {
		if a.Path != clean {
			continue
		}
		if !validArtifactDigest(a.Digest) {
			return client.JobArtifact{}, "", internal("artifact %q has an invalid digest", clean)
		}
		p := d.artifactBlobPath(rec.ID, a.Digest)
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			if os.IsNotExist(err) {
				return client.JobArtifact{}, "", notFound("artifact %q content is no longer available", clean)
			}
			return client.JobArtifact{}, "", internal("artifact %q could not be read", clean)
		}
		return a, p, nil
	}
	return client.JobArtifact{}, "", notFound("artifact %q not found in job %s", clean, rec.ID)
}
