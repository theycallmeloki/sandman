package cli

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCLIPutJSONAndConcurrencyControls(t *testing.T) {
	state := newCLIStreamServer()
	srv := httptest.NewServer(state)
	defer srv.Close()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"a.txt": "alpha",
		"b.txt": "bravo",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, code := runCLIStream(t, srv, "put", "--json", "--concurrency", "2", "--max-rate", "0",
		filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt"), "in@master:data/")
	if code != 0 {
		t.Fatalf("put --json exit %d stderr=%q stdout=%q", code, errOut, out)
	}
	var doc struct {
		SchemaVersion int    `json:"schemaVersion"`
		Commit        string `json:"commit"`
		Finished      bool   `json:"finished"`
		Uploads       []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"uploads"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode JSON output: %v: %q", err, out)
	}
	if doc.SchemaVersion != 1 || doc.Commit == "" || !doc.Finished {
		t.Fatalf("JSON doc = %+v", doc)
	}
	if len(doc.Uploads) != 2 || doc.Uploads[0].Path != "data/a.txt" || doc.Uploads[1].Path != "data/b.txt" ||
		doc.Uploads[0].Size != 5 || doc.Uploads[1].Size != 5 ||
		doc.Uploads[0].SHA256 != shaHex([]byte("alpha")) || doc.Uploads[1].SHA256 != shaHex([]byte("bravo")) {
		t.Fatalf("uploads = %+v", doc.Uploads)
	}
	// Invalid control values are usage errors before any network mutation.
	out, errOut, code = runCLIStream(t, srv, "put", "--concurrency", "0", filepath.Join(dir, "a.txt"), "in@master:a.txt")
	if code != 2 {
		t.Fatalf("concurrency 0 exit = %d stdout=%q stderr=%q", code, out, errOut)
	}
	_, _, code = runCLIStream(t, srv, "put", "--max-rate", "-1", filepath.Join(dir, "a.txt"), "in@master:a.txt")
	if code != 2 {
		t.Fatalf("negative max-rate exit = %d", code)
	}
}
