package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/internal/upload"
)

func TestUploadChunkDigestVerificationAndSessionEvidence(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	full := []byte("abcdef")
	fullSum := sha256.Sum256(full)
	fullSHA := hex.EncodeToString(fullSum[:])

	send := func(method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	initBody, _ := json.Marshal(map[string]any{
		"id": "digest-session", "commit": cm.ID, "path": "f.bin",
		"size": len(full), "sha256": fullSHA,
	})
	if rec := send("POST", "/api/v1/uploads", string(initBody), nil); rec.Code != http.StatusCreated {
		t.Fatalf("create session: %d %s", rec.Code, rec.Body.String())
	}
	chunkA, chunkB := []byte("abc"), []byte("def")
	sumA := sha256.Sum256(chunkA)
	bad := strings.Repeat("0", 64)
	rec := send("PATCH", "/api/v1/uploads/digest-session", string(chunkA), map[string]string{
		"Upload-Offset": "0", "X-Chunk-SHA256": bad,
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "chunk sha256 mismatch") {
		t.Fatalf("bad chunk digest = %d %s", rec.Code, rec.Body.String())
	}
	// Offset and chunk metadata stayed at zero; the part was rolled back.
	rec = send("GET", "/api/v1/uploads/digest-session", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status after rejected chunk: %d %s", rec.Code, rec.Body.String())
	}
	var view struct {
		Received int64 `json:"received"`
		Chunks   []struct {
			Offset int64  `json:"offset"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"chunks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Received != 0 || len(view.Chunks) != 0 {
		t.Fatalf("rejected chunk advanced session: %+v", view)
	}
	rec = send("PATCH", "/api/v1/uploads/digest-session", string(chunkA), map[string]string{
		"Upload-Offset": "0", "X-Chunk-SHA256": hex.EncodeToString(sumA[:]),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid first chunk: %d %s", rec.Code, rec.Body.String())
	}
	sumB := sha256.Sum256(chunkB)
	rec = send("PATCH", "/api/v1/uploads/digest-session", string(chunkB), map[string]string{
		"Upload-Offset": "3", "X-Chunk-SHA256": hex.EncodeToString(sumB[:]),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid second chunk: %d %s", rec.Code, rec.Body.String())
	}
	rec = send("GET", "/api/v1/uploads/digest-session", "", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Received != int64(len(full)) || len(view.Chunks) != 2 ||
		view.Chunks[0].Offset != 0 || view.Chunks[0].Size != 3 ||
		view.Chunks[0].SHA256 != hex.EncodeToString(sumA[:]) ||
		view.Chunks[1].Offset != 3 || view.Chunks[1].SHA256 != hex.EncodeToString(sumB[:]) {
		t.Fatalf("session chunks = %+v", view)
	}
	rec = send("POST", "/api/v1/uploads/digest-session/complete", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	got, err := d.store.GetFile(cm.ID, "f.bin")
	if err != nil || string(got) != string(full) {
		t.Fatalf("committed content = %q, %v", got, err)
	}
}

func TestCleanupExpiredUploadsRemovesAbandonedSessions(t *testing.T) {
	d, h := uploadTestDaemon(t)
	cm := uploadTestCommit(t, d.store)
	for _, id := range []string{"expired", "active"} {
		body, _ := json.Marshal(map[string]any{"id": id, "commit": cm.ID, "path": id + ".bin"})
		req := httptest.NewRequest("POST", "/api/v1/uploads", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("init %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	dir := d.store.StagingDir()
	// Touch part files and age the expired session's metadata.
	for _, id := range []string{"expired", "active"} {
		if err := os.WriteFile(filepath.Join(dir, id+".part"), []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	metaPath := filepath.Join(dir, "expired.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatal(err)
	}
	meta["updatedAt"] = time.Now().Add(-upload.SessionTTL - time.Hour).UTC().Format(time.RFC3339Nano)
	raw, _ = json.Marshal(meta)
	if err := os.WriteFile(metaPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if n := d.cleanupExpiredUploads(time.Now().UTC()); n < 0 {
		t.Fatalf("cleanup count = %d", n)
	}
	if _, err := os.Stat(metaPath); !os.IsNotExist(err) {
		t.Fatalf("expired metadata survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "expired.part")); !os.IsNotExist(err) {
		t.Fatalf("expired part survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "active.json")); err != nil {
		t.Fatalf("active metadata removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "active.part")); err != nil {
		t.Fatalf("active part removed: %v", err)
	}
}
