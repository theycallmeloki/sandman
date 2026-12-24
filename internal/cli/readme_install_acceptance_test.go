package cli

// Clean and reused-directory execution of the documented README binary
// installation and first-run workflow.
//
// The test extracts the README Installation shell block, substitutes the
// documented release-version, platform-asset, and release-base placeholders
// with values served by a local release fixture server, and runs the block
// verbatim with real curl, checksum, and shell tools under ordinary reader
// shell semantics (no injected set -e) in fresh temporary HOME/working
// directories, clean or seeded with older matching asset/checksum files and a
// previous binary. The fixture emulates the release download path and returns
// HTTP 404 for missing assets; no network is used. The existing docker CLI
// shim keeps init/validate/dev --once offline. It then verifies the installed
// binary, generated project, and dev output.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const releaseFixturePathPrefix = "/theycallmeloki/sandman/releases/download/v"

// releaseFixture serves local release assets over HTTP using the documented
// GitHub release URL path layout. Missing files return 404 so real curl -f
// fails exactly as it would against the release host.
type releaseFixture struct {
	mu       sync.Mutex
	files    map[string][]byte
	requests []string
	prefix   string
	baseURL  string
}

func startReleaseFixture(t *testing.T, version string) *releaseFixture {
	t.Helper()
	prefix := releaseFixturePathPrefix + version + "/"
	f := &releaseFixture{
		files:  make(map[string][]byte),
		prefix: prefix,
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.baseURL = srv.URL + strings.TrimSuffix(prefix, "/")
	return f
}

func (f *releaseFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.URL.Path, f.prefix) {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, f.prefix)
	if name == "" || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	data, ok := f.files[name]
	if ok {
		data = append([]byte(nil), data...)
	}
	f.requests = append(f.requests, name)
	f.mu.Unlock()
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func (f *releaseFixture) setFile(name string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[name] = append([]byte(nil), data...)
}

func (f *releaseFixture) removeFile(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, name)
}

func (f *releaseFixture) setRelease(asset string, binary []byte) {
	sum := sha256.Sum256(binary)
	f.setFile(asset, binary)
	f.setFile(asset+".sha256", []byte(hex.EncodeToString(sum[:])+"  "+asset+"\n"))
}

func (f *releaseFixture) requestCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, requested := range f.requests {
		if requested == name {
			count++
		}
	}
	return count
}

func markdownShellBlock(t *testing.T, markdown, heading string) string {
	t.Helper()
	padded := "\n" + markdown
	marker := "\n" + heading + "\n"
	start := strings.Index(padded, marker)
	if start < 0 {
		t.Fatalf("document missing %q section", heading)
	}
	rest := padded[start+len(marker):]
	if next := strings.Index(rest, "\n## "); next >= 0 {
		rest = rest[:next]
	}
	blockStart := strings.Index(rest, "```sh\n")
	if blockStart < 0 {
		t.Fatalf("%s section has no ```sh block", heading)
	}
	body := rest[blockStart+len("```sh\n"):]
	blockEnd := strings.Index(body, "\n```")
	if blockEnd < 0 {
		t.Fatalf("%s shell block is unterminated", heading)
	}
	return body[:blockEnd]
}

// documentedInstallScript substitutes the release placeholders in a documented
// install block and leaves the remaining commands verbatim under ordinary
// reader shell semantics: no set -e is injected, so the published commands
// must abort explicitly on every failure path. The release base points at the
// local fixture server, which preserves the documented path.
func documentedInstallScript(t *testing.T, block, version, asset, baseURL string) string {
	t.Helper()
	var lines []string
	var sawVersion, sawAsset, sawBase bool
	for _, line := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "VERSION="):
			lines = append(lines, "VERSION="+version)
			sawVersion = true
		case strings.HasPrefix(trimmed, "asset="):
			lines = append(lines, "asset="+asset)
			sawAsset = true
		case strings.HasPrefix(trimmed, "base="):
			lines = append(lines, `base="`+baseURL+`"`)
			sawBase = true
		default:
			lines = append(lines, line)
		}
	}
	if !sawVersion || !sawAsset || !sawBase {
		t.Fatalf("documented install block missing VERSION/asset/base declarations:\n%s", block)
	}
	return strings.Join(lines, "\n") + "\n"
}

type documentedInstallBlock struct {
	name  string
	block string
}

func documentedInstallBlocks(t *testing.T) []documentedInstallBlock {
	t.Helper()
	repoRoot := moduleRoot()
	blocks := []documentedInstallBlock{
		{name: "README", block: "## Installation"},
		{name: "installation guide", block: "## Install the binary"},
	}
	paths := []string{"README.md", "docs/getting-started/installation.md"}
	for i := range blocks {
		data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(paths[i])))
		if err != nil {
			t.Fatalf("read %s: %v", paths[i], err)
		}
		blocks[i].block = markdownShellBlock(t, string(data), blocks[i].block)
	}
	return blocks
}

// writeStaleRelease seeds a reused working directory with an older matching
// asset and checksum pair whose checksum verifies. A fresh temp directory is
// required for the documented install to ignore these files.
func writeStaleRelease(t *testing.T, dir, asset string) ([]byte, []byte) {
	t.Helper()
	binary := []byte("older release fixture binary\n")
	sum := sha256.Sum256(binary)
	checksum := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
	if err := os.WriteFile(filepath.Join(dir, asset), binary, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, asset+".sha256"), checksum, 0o644); err != nil {
		t.Fatal(err)
	}
	return binary, checksum
}

// writeDestination seeds an existing installed binary and returns its path.
func writeDestination(t *testing.T, home string, content []byte, mode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "sandman")
	if err := os.WriteFile(dest, content, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dest, mode); err != nil {
		t.Fatal(err)
	}
	return dest
}

func assertFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s bytes = %q, want %q", path, got, want)
	}
}

// assertNoInstallTempDirs checks that the documented install removed its
// private mktemp directory on both success and failure paths.
func assertNoInstallTempDirs(t *testing.T, tmpDir string) {
	t.Helper()
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("read TMPDIR %s: %v", tmpDir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "sandman-install.") {
			t.Fatalf("documented install left temporary directory %s", entry.Name())
		}
	}
}

func hostReleaseAsset(t *testing.T) string {
	t.Helper()
	asset := "sandman-" + runtime.GOOS + "-" + runtime.GOARCH
	switch asset {
	case "sandman-linux-amd64", "sandman-linux-arm64", "sandman-darwin-amd64", "sandman-darwin-arm64":
		return asset
	default:
		t.Skipf("no documented release asset for host %s/%s", runtime.GOOS, runtime.GOARCH)
		return ""
	}
}

func requireBinaryInstallTools(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is required to execute documented shell commands")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is required to execute documented download commands")
	}
	_, sha256sumErr := exec.LookPath("sha256sum")
	_, shasumErr := exec.LookPath("shasum")
	if sha256sumErr != nil && shasumErr != nil {
		t.Skip("sha256sum or shasum is required to verify the release checksum")
	}
}

func installTestEnv(home, tmpDir, hostState, fakeBin string) []string {
	env := make([]string, 0, len(os.Environ())+8)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		switch {
		case strings.HasPrefix(upper, "SANDMAN_"),
			strings.HasPrefix(upper, "HTTP_PROXY"),
			strings.HasPrefix(upper, "HTTPS_PROXY"),
			strings.HasPrefix(upper, "ALL_PROXY"),
			strings.HasPrefix(upper, "NO_PROXY"):
			continue
		}
		env = append(env, kv)
	}
	path := os.Getenv("PATH")
	if fakeBin != "" {
		path = fakeBin + string(os.PathListSeparator) + path
	}
	return append(env,
		"HOME="+home,
		"TMPDIR="+tmpDir,
		"PATH="+path,
		"SANDMAN_STATE="+hostState,
		"DOCKER_HOST=unix://"+filepath.Join(tmpDir, "no-real-docker.sock"),
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	)
}

func runBashScript(t *testing.T, root, script string, env []string) (string, string, error) {
	t.Helper()
	scriptPath := filepath.Join(root, "install.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", scriptPath)
	cmd.Dir = root
	cmd.Env = env
	var out, errB bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errB
	err := cmd.Run()
	return out.String(), errB.String(), err
}

func TestReadmeBinaryInstallWorkflowCleanEnv(t *testing.T) {
	runReadmeBinaryInstallWorkflow(t, false)
}

func TestReadmeBinaryInstallWorkflowReusedDirectory(t *testing.T) {
	runReadmeBinaryInstallWorkflow(t, true)
}

func runReadmeBinaryInstallWorkflow(t *testing.T, reused bool) {
	t.Helper()
	requireBinaryInstallTools(t)
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required for the docker shim")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:14242")
	if err != nil {
		t.Skipf("documented dev default port 127.0.0.1:14242 is not free: %v", err)
	}
	_ = ln.Close()

	repoRoot := moduleRoot()
	readmeBytes, err := os.ReadFile(filepath.Join(repoRoot, "README.md"))
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	block := markdownShellBlock(t, string(readmeBytes), "## Installation")
	asset := hostReleaseAsset(t)
	if !strings.Contains(block, asset) {
		t.Fatalf("README Installation block does not document host asset %s:\n%s", asset, block)
	}

	const version = "9.9.9"
	fixture := startReleaseFixture(t, version)
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	fixture.setRelease(asset, binBytes)

	script := documentedInstallScript(t, block, version, asset, fixture.baseURL)

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	var staleAsset, staleChecksum []byte
	if reused {
		staleAsset, staleChecksum = writeStaleRelease(t, root, asset)
		writeDestination(t, home, []byte("older installed sandman binary\n"), 0o750)
	}
	tmpDir := t.TempDir()
	hostState := filepath.Join(t.TempDir(), "host-state")
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	env := installTestEnv(home, tmpDir, hostState, fakeBin)

	stdout, errOut, err := runBashScript(t, root, script, env)
	if err != nil {
		t.Fatalf("README installation workflow failed: %v\nstderr:\n%s\nstdout:\n%s", err, errOut, stdout)
	}
	if _, err := exec.LookPath("sha256sum"); err == nil && strings.TrimSpace(errOut) != "" {
		t.Fatalf("README installation workflow stderr:\n%s", errOut)
	}
	for _, want := range []string{
		"Initialized python-etl project python-etl-demo",
		"created   sandman.yaml",
		"ok: sandman.yaml",
		"phase 1/6 preflight: checking project and prerequisites",
		"prerequisites: docker=ok",
		"output: transform@master commit ",
		"files=clean.csv, summary.json",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("README installation workflow output missing %q:\n%s", want, stdout)
		}
	}
	if fixture.requestCount(asset) != 1 || fixture.requestCount(asset+".sha256") != 1 {
		t.Fatalf("README workflow did not download asset and checksum separately: asset=%d checksum=%d",
			fixture.requestCount(asset), fixture.requestCount(asset+".sha256"))
	}

	installed := filepath.Join(home, ".local", "bin", "sandman")
	info, err := os.Stat(installed)
	if err != nil {
		t.Fatalf("README workflow did not install %s: %v", installed, err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed sandman is not executable: %v", info.Mode())
	}
	installedBytes, err := os.ReadFile(installed)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(installedBytes, binBytes) {
		t.Fatalf("installed binary bytes do not match the verified release fixture")
	}
	if reused {
		assertFileBytes(t, filepath.Join(root, asset), staleAsset)
		assertFileBytes(t, filepath.Join(root, asset+".sha256"), staleChecksum)
	}
	assertNoInstallTempDirs(t, tmpDir)
	versionCmd := exec.Command(installed, "version")
	versionCmd.Dir = root
	versionCmd.Env = env
	versionOut, err := versionCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("installed sandman version failed: %v\n%s", err, versionOut)
	}
	if !strings.Contains(string(versionOut), "sandman ") {
		t.Fatalf("installed sandman version output unexpected:\n%s", versionOut)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 1 || entries[0].Name() != ".local" {
		t.Fatalf("README workflow wrote unexpected entries under HOME: %v", entries)
	}
	projectDir := filepath.Join(root, "python-etl-demo")
	for _, rel := range []string{
		"sandman.yaml", "data/orders.csv", ".sandman/contexts.yaml",
		".sandman/workspace.yaml", ".sandman/dev/state",
	} {
		if _, err := os.Stat(filepath.Join(projectDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("README workflow did not produce %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("README workflow touched host state: %v", err)
	}
}
