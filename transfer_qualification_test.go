package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQualPatternReaderReadBoundaryIndependent(t *testing.T) {
	total := int64(3*qualPatternBlockSize + 123)
	readAll := func(chunk int) []byte {
		r := &qualPatternReader{total: total}
		var out bytes.Buffer
		buf := make([]byte, chunk)
		for {
			n, err := r.Read(buf)
			out.Write(buf[:n])
			if err != nil {
				if err != io.EOF {
					t.Fatalf("read chunk %d: %v", chunk, err)
				}
				break
			}
		}
		return out.Bytes()
	}
	large := readAll(1 << 16)
	tiny := readAll(7)
	if !bytes.Equal(large, tiny) {
		t.Fatalf("pattern differs by read size: large=%d bytes tiny=%d bytes", len(large), len(tiny))
	}
	if int64(len(large)) != total {
		t.Fatalf("pattern length = %d, want %d", len(large), total)
	}
	if bytes.Equal(large[:qualPatternBlockSize], large[qualPatternBlockSize:2*qualPatternBlockSize]) {
		t.Fatal("consecutive pattern blocks are identical; fixture blocks must be distinct")
	}
	h := sha256.Sum256(large)
	if hex.EncodeToString(h[:]) == hex.EncodeToString(make([]byte, 32)) {
		t.Fatal("pattern has unexpected empty digest")
	}
}

func TestQualSmallFilePayloadUniqueAndDeterministic(t *testing.T) {
	a := qualSmallFilePayload(7, 256)
	b := qualSmallFilePayload(7, 256)
	c := qualSmallFilePayload(8, 256)
	if !bytes.Equal(a, b) {
		t.Fatal("same index produced different payloads")
	}
	if bytes.Equal(a, c) {
		t.Fatal("different indices produced identical payloads")
	}
	if bytes.Equal(a, make([]byte, len(a))) {
		t.Fatal("payload is all zero")
	}
}

func TestQualCheckStorageCapacity(t *testing.T) {
	base := qualStorageCapacity{FreeBytes: 1000, FreeInodes: 100, BlockSize: 4096}
	if err := qualCheckStorageCapacity(base, 1000, 100, false, true, "fixture", "/tmp/x"); err != nil {
		t.Fatalf("capacity at exact limits rejected: %v", err)
	}
	if err := qualCheckStorageCapacity(base, 1001, 100, false, true, "fixture", "/tmp/x"); err == nil || !strings.Contains(err.Error(), "free bytes") {
		t.Fatalf("insufficient bytes error = %v, want free bytes", err)
	}
	if err := qualCheckStorageCapacity(base, 1000, 101, false, true, "fixture", "/tmp/x"); err == nil || !strings.Contains(err.Error(), "free inodes") {
		t.Fatalf("insufficient inodes error = %v, want free inodes", err)
	}
	tmpfs := base
	tmpfs.Tmpfs = true
	if err := qualCheckStorageCapacity(tmpfs, 1, 1, false, true, "fixture", "/tmp/x"); err == nil || !strings.Contains(err.Error(), "tmpfs") {
		t.Fatalf("tmpfs large-fixture error = %v, want tmpfs", err)
	}
	if err := qualCheckStorageCapacity(tmpfs, 1, 1, true, true, "fixture", "/tmp/x"); err != nil {
		t.Fatalf("allowTmpfs override rejected: %v", err)
	}
	if err := qualCheckStorageCapacity(tmpfs, 1, 1, false, false, "fixture", "/tmp/x"); err != nil {
		t.Fatalf("small fixture on tmpfs rejected: %v", err)
	}
}

func TestQualWalkStateClassifiesMetadataObjectsAndStaging(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	write("repos/.objects/aa/bb", "12345")
	write("repos/bench/commits/c1.json", "commit-record")
	write("repos/bench/refs/master", "c1\n")
	write("deliveries/key.json", "delivery")
	write(".tmp-uploads/partial.part", "partial-staging")

	got, err := qualWalkState(root)
	if err != nil {
		t.Fatalf("walk state: %v", err)
	}
	if got.ObjectFiles != 1 || got.ObjectBytes != 5 {
		t.Fatalf("objects = %d files / %d bytes, want 1 / 5", got.ObjectFiles, got.ObjectBytes)
	}
	if got.StagingFiles != 1 || got.StagingBytes != int64(len("partial-staging")) {
		t.Fatalf("staging = %d files / %d bytes", got.StagingFiles, got.StagingBytes)
	}
	wantMetaFiles := 3
	wantMetaBytes := int64(len("commit-record") + len("c1\n") + len("delivery"))
	if got.MetadataFiles != wantMetaFiles || got.MetadataBytes != wantMetaBytes {
		t.Fatalf("metadata = %d files / %d bytes, want %d / %d", got.MetadataFiles, got.MetadataBytes, wantMetaFiles, wantMetaBytes)
	}
	if got.TotalFiles != 5 || got.TotalBytes != 5+int64(len("partial-staging"))+wantMetaBytes {
		t.Fatalf("total = %d files / %d bytes", got.TotalFiles, got.TotalBytes)
	}
}
