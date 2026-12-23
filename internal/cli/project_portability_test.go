package cli

// TestProjectPortabilityLocalToRemoteJourney is the bounded automated journey
// for the local-to-remote project portability workflow documented in
// docs/guides/project-definition.md. It uses the real CLI binary, a local
// isolated dev environment, a second checkout of the project, and a remote
// control plane on loopback with HTTP Basic Auth, an explicit process worker,
// and the deterministic docker shim used by the other project workflow tests.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/project"
)

func TestProjectPortabilityLocalToRemoteJourney(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is required to execute the template transform through the local docker shim")
	}

	root := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	hostState := filepath.Join(t.TempDir(), "host-state")
	fakeBin := t.TempDir()
	if err := os.WriteFile(filepath.Join(fakeBin, "docker"), []byte(workflowFakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		projectName = "demo"
		pipeline    = "transform"
		secretName  = "transform-token"
		secretKey   = "token"
		secretEnv   = "TRANSFORM_TOKEN"
		authUser    = "portability-operator"
		authPass    = "portability-auth-password-value"
		secretValue = "portability-secret-value-123"
		passEnvName = "PORTABILITY_PROD_PASSWORD"
		ambientUser = "portability-ambient-user"
		ambientPass = "portability-ambient-password-value"
		ambientTok  = "portability-ambient-worker-token"
	)
	secrets := []string{authPass, secretValue, ambientUser, ambientPass, ambientTok}

	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("SANDMAN_STATE", hostState)
	t.Setenv("SANDMAN_ADDR", "127.0.0.1:1")
	t.Setenv("SANDMAN_AUTH_USER", ambientUser)
	t.Setenv("SANDMAN_AUTH_PASSWORD", ambientPass)
	t.Setenv("SANDMAN_WORKER_TOKEN", ambientTok)
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(t.TempDir(), "no-real-docker.sock"))

	dataEnv := cleanSandmanEnv()
	localEnv := cleanSandmanEnv("SANDMAN_STATE=" + hostState)

	// ---- 1. Local project: init, validate, isolated dev run ----
	sourceRoot := filepath.Join(root, "original")
	if err := os.MkdirAll(sourceRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := workflowRunCLI(t, sourceRoot, dataEnv, "init", "python-etl", projectName)
	if code != 0 || errOut != "" {
		t.Fatalf("init exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	checkoutA := filepath.Join(sourceRoot, projectName)
	if out, errOut, code = workflowRunCLI(t, checkoutA, localEnv, "validate", "sandman.yaml"); code != 0 || errOut != "" {
		t.Fatalf("validate exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}

	out, errOut, code = workflowRunCLI(t, checkoutA, localEnv,
		"dev", "--once", "--port", "0", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("dev --once exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "dev --once", out+errOut, secrets)
	var dev DevSummary
	if err := json.Unmarshal([]byte(out), &dev); err != nil {
		t.Fatalf("decode dev summary: %v\n%s", err, out)
	}
	if dev.SchemaVersion != 1 || dev.Project != projectName || dev.Context != "dev" ||
		dev.Job.Pipeline != pipeline || dev.Job.State != "success" || dev.Job.OutputCommit == "" ||
		!workflowHasString(dev.Worker.Labels, "cpu") {
		t.Fatalf("local dev summary = %+v", dev)
	}

	// Verify the persisted local output by serving the dev state on a
	// separate loopback daemon; this is the local baseline for remote output
	// comparison.
	localPort := workflowFreePort(t)
	localAddr := fmt.Sprintf("127.0.0.1:%d", localPort)
	localLog := filepath.Join(t.TempDir(), "local-daemon.log")
	localDaemon := startWorkflowProcess(t, "portability-local-daemon", checkoutA, localEnv, localLog,
		"daemon", "-name", "portability-local", "-port", strconv.Itoa(localPort),
		"-state", filepath.Join(checkoutA, ".sandman", "dev", "state"),
		"-bind", "127.0.0.1", "-no-mdns")
	workflowWaitDaemon(t, localDaemon, localAddr, 20*time.Second)
	localSummary := workflowMustCLI(t, checkoutA, dataEnv, "get", pipeline+"@master:summary.json", "--addr", localAddr)
	localClean := workflowMustCLI(t, checkoutA, dataEnv, "get", pipeline+"@master:clean.csv", "--addr", localAddr)
	assertSampleOutput(t, "local", localSummary, localClean)
	workflowAssertNoSecrets(t, "local outputs", localSummary+localClean, secrets)
	if err := localDaemon.stop(syscall.SIGTERM, 15*time.Second); err != nil {
		t.Fatalf("stop local daemon: %v\n%s", err, localDaemon.logContents())
	}

	// ---- 2. Checkout elsewhere: only portable project files, no dev state ----
	checkoutRoot := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(checkoutRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	checkoutB := filepath.Join(checkoutRoot, projectName)
	portabilityCopyProject(t, checkoutA, checkoutB)
	if _, err := os.Stat(filepath.Join(checkoutB, ".sandman", "dev")); !os.IsNotExist(err) {
		t.Fatalf("checkout B unexpectedly contains local dev state: %v", err)
	}
	for _, rel := range []string{"sandman.yaml", "data/orders.csv", ".sandman/template.json", ".sandman/workspace.yaml"} {
		a, err := os.ReadFile(filepath.Join(checkoutA, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(checkoutB, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("checkout copy changed %s", rel)
		}
	}
	sourceProjectBytes, err := os.ReadFile(filepath.Join(checkoutA, "sandman.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	// The ported project declares a secret (names only) and binds its key
	// into the pipeline environment; the value lives only in the remote
	// control plane's secret store.
	projectYAML := string(sourceProjectBytes)
	projectYAML = strings.Replace(projectYAML, "\ninputs:\n",
		"\nsecrets:\n  - name: "+secretName+"\n\ninputs:\n", 1)
	projectYAML = strings.Replace(projectYAML, "    input: raw_files\n",
		"    input: raw_files\n    secrets:\n      - name: "+secretName+"\n        key: "+secretKey+"\n        envVar: "+secretEnv+"\n", 1)
	if !strings.Contains(projectYAML, "name: "+secretName) || !strings.Contains(projectYAML, "envVar: "+secretEnv) {
		t.Fatal("test project did not gain the expected secret declaration/binding")
	}
	projectBPath := filepath.Join(checkoutB, "sandman.yaml")
	if err := os.WriteFile(projectBPath, []byte(projectYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := workflowRunCLI(t, checkoutB, dataEnv, "validate", "sandman.yaml"); code != 0 || errOut != "" {
		t.Fatalf("validate ported project with secret requirement exit=%d stderr=%q", code, errOut)
	}

	// ---- 3. Remote control plane with auth, context configuration ----
	prodPort := workflowFreePort(t)
	for prodPort == localPort {
		prodPort = workflowFreePort(t)
	}
	prodAddr := fmt.Sprintf("127.0.0.1:%d", prodPort)
	prodRunDir := t.TempDir()
	prodState := filepath.Join(prodRunDir, "state")
	authFile := filepath.Join(prodRunDir, "prod-password")
	if err := os.WriteFile(authFile, []byte(authPass+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prodDaemonLog := filepath.Join(prodRunDir, "daemon.log")
	prodDaemon := startWorkflowProcess(t, "portability-prod-daemon", checkoutB, dataEnv, prodDaemonLog,
		"daemon", "-name", "portability-prod-daemon", "-port", strconv.Itoa(prodPort),
		"-state", prodState, "-runner", "process", "-bind", "127.0.0.1", "-no-mdns",
		"-auth-user", authUser, "-auth-password-file", authFile)
	prodClient := client.New(prodAddr, client.WithBasicAuth(authUser, authPass))
	waitPortabilityDaemon(t, prodDaemon, prodClient, 20*time.Second)

	prodDataEnv := cleanSandmanEnv(
		"SANDMAN_ADDR="+prodAddr,
		"SANDMAN_AUTH_USER="+authUser,
		"SANDMAN_AUTH_PASSWORD_FILE="+authFile,
	)
	ctxEnv := cleanSandmanEnv(
		passEnvName+"="+authPass,
		"SANDMAN_ADDR=127.0.0.1:1",
		"SANDMAN_AUTH_USER="+ambientUser,
		"SANDMAN_AUTH_PASSWORD="+ambientPass,
	)

	contextsPath := filepath.Join(checkoutB, ".sandman", "contexts.yaml")
	contextsYAML := fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  dev:
    address: 127.0.0.1:14242
    project: %s
  prod:
    address: %s
    project: %s
    authUser: %s
    authPasswordEnv: %s
`, projectName, prodAddr, projectName, authUser, passEnvName)
	if err := os.WriteFile(contextsPath, []byte(contextsYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	workflowAssertNoSecrets(t, "contexts.yaml", contextsYAML, secrets)

	// A missing auth env source fails locally before any network call; a
	// wrong password fails unauthorized; both avoid echoing secrets.
	out, errOut, code = workflowRunCLI(t, checkoutB, cleanSandmanEnv("SANDMAN_ADDR=127.0.0.1:1"),
		"plan", "sandman.yaml", "--context", "prod", "--json")
	if code == 0 || !strings.Contains(out+errOut, passEnvName) {
		t.Fatalf("plan without auth env exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	workflowAssertNoSecrets(t, "missing auth env", out+errOut, secrets)

	wrongEnv := cleanSandmanEnv(passEnvName+"=wrong-password-value", "SANDMAN_ADDR=127.0.0.1:1")
	out, errOut, code = workflowRunCLI(t, checkoutB, wrongEnv, "plan", "sandman.yaml", "--context", "prod", "--json")
	if code == 0 || !strings.Contains(strings.ToLower(out+errOut), "unauthorized") {
		t.Fatalf("plan wrong password exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	workflowAssertNoSecrets(t, "wrong password", out+errOut, append(secrets, "wrong-password-value"))

	// Context project assertion conflict is refused locally before mutation.
	mismatchPath := filepath.Join(prodRunDir, "mismatch-contexts.yaml")
	mismatchYAML := fmt.Sprintf(`apiVersion: sandman.contexts/v1
kind: Contexts
contexts:
  prod:
    address: %s
    project: another-project
    authUser: %s
    authPasswordEnv: %s
`, prodAddr, authUser, passEnvName)
	if err := os.WriteFile(mismatchPath, []byte(mismatchYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"plan", "sandman.yaml", "--context", "prod", "--contexts-file", mismatchPath, "--json")
	if code == 0 || !strings.Contains(out+errOut, "expects project") {
		t.Fatalf("plan project mismatch exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	workflowAssertNoSecrets(t, "context project mismatch", out+errOut, secrets)

	// Non-project data verbs apply the same context project assertion and
	// address/auth flag conflict checks before any network request.
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"ls", "--context", "prod", "--contexts-file", mismatchPath, "--json")
	if code == 0 || !strings.Contains(out+errOut, "expects project") {
		t.Fatalf("ls project mismatch exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"put", "data/orders.csv", "raw@master:orders.csv", "--context", "prod", "--addr", "127.0.0.1:1")
	if code != 2 || !strings.Contains(out+errOut, "cannot be combined") {
		t.Fatalf("put context+addr conflict exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	workflowAssertNoSecrets(t, "data verb context refusals", out+errOut, secrets)

	// ---- 4. Deployment preview and missing-secret refusal ----
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"plan", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("plan --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "plan --context prod", out+errOut, secrets)
	var prodPlan project.Plan
	if err := json.Unmarshal([]byte(out), &prodPlan); err != nil {
		t.Fatalf("decode prod plan: %v\n%s", err, out)
	}
	if prodPlan.Context == nil || prodPlan.Context.Name != "prod" || prodPlan.Context.Address != prodAddr ||
		prodPlan.Context.Project != projectName || !prodPlan.Context.AuthConfigured || prodPlan.Context.AuthSource != project.AuthSourceEnv {
		t.Fatalf("prod plan context = %+v", prodPlan.Context)
	}
	if prodPlan.NoChanges || len(prodPlan.NewRepos) != 1 || prodPlan.NewRepos[0] != "raw" ||
		len(prodPlan.Pipelines) != 1 || prodPlan.Pipelines[0].Name != pipeline ||
		prodPlan.Pipelines[0].Action != project.ActionCreate ||
		len(prodPlan.MissingSecrets) != 1 || prodPlan.MissingSecrets[0] != secretName {
		t.Fatalf("prod plan = %+v", prodPlan)
	}
	if repos, err := prodClient.ListRepos(); err != nil || len(repos) != 0 {
		t.Fatalf("plan mutated remote repos: %+v err=%v", repos, err)
	}

	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"apply", "sandman.yaml", "--context", "prod", "--json")
	if code == 0 || !strings.Contains(out+errOut, secretName) || !strings.Contains(out+errOut, "missing secret") ||
		!strings.Contains(out+errOut, "--context prod") {
		t.Fatalf("apply with missing secret exit=%d stdout=%s stderr=%s", code, out, errOut)
	}
	workflowAssertNoSecrets(t, "apply missing secret", out+errOut, secrets)
	if repos, err := prodClient.ListRepos(); err != nil || len(repos) != 0 {
		t.Fatalf("refused apply left remote repos: %+v err=%v", repos, err)
	}

	// Secret value is supplied out of band to the remote plane only.
	secretFile := filepath.Join(prodRunDir, "secret.json")
	if err := os.WriteFile(secretFile, []byte(`{"`+secretKey+`":"`+secretValue+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Context selection works for the data/secret verbs too: the selected
	// context supplies address/auth and ambient SANDMAN_ADDR/AUTH are ignored.
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"secret", "create", secretName, secretFile, "--context", "prod")
	if code != 0 || errOut != "" || !strings.Contains(out, "created secret "+secretName) {
		t.Fatalf("secret create exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "secret create", out+errOut, secrets)

	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"plan", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("plan after secret create exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	if err := json.Unmarshal([]byte(out), &prodPlan); err != nil {
		t.Fatalf("decode plan after secret: %v\n%s", err, out)
	}
	if len(prodPlan.MissingSecrets) != 0 {
		t.Fatalf("plan still reports missing secrets: %v", prodPlan.MissingSecrets)
	}

	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"apply", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("apply --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "apply --context prod", out+errOut, secrets)
	var prodApply project.ApplyResult
	if err := json.Unmarshal([]byte(out), &prodApply); err != nil {
		t.Fatalf("decode prod apply: %v\n%s", err, out)
	}
	if prodApply.Context == nil || prodApply.Context.Name != "prod" || prodApply.Context.Address != prodAddr ||
		prodApply.Project != projectName || prodApply.NoChanges || prodApply.TransactionID == "" ||
		len(prodApply.CreatedRepos) != 1 || prodApply.CreatedRepos[0] != "raw" ||
		len(prodApply.CreatedPipelines) != 1 || prodApply.CreatedPipelines[0].Name != pipeline {
		t.Fatalf("prod apply = %+v", prodApply)
	}

	// ---- 5. Remote config/image/placement evaluation ----
	extracted := workflowMustCLI(t, checkoutB, ctxEnv, "pipeline", "extract", pipeline, "--context", "prod")
	workflowAssertNoSecrets(t, "pipeline extract", extracted, secrets)
	var remoteSpec client.Pipeline
	if err := json.Unmarshal([]byte(extracted), &remoteSpec); err != nil {
		t.Fatalf("decode pipeline extract: %v\n%s", err, extracted)
	}
	if remoteSpec.Name != pipeline || remoteSpec.Placement != "cpu" ||
		remoteSpec.Transform == nil || remoteSpec.Transform.Image != "python:3.12-slim" ||
		len(remoteSpec.Transform.Secrets) != 1 ||
		remoteSpec.Transform.Secrets[0].Name != secretName ||
		remoteSpec.Transform.Secrets[0].Key != secretKey ||
		remoteSpec.Transform.Secrets[0].EnvVar != secretEnv {
		t.Fatalf("remote pipeline spec = %+v", remoteSpec)
	}
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"explain", "pipeline", pipeline, "--json", "--context", "prod")
	if code != 0 || errOut != "" {
		t.Fatalf("explain pipeline exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "explain pipeline", out+errOut, secrets)
	explain := decodePortabilityExplainPipeline(t, out)
	if explain.Placement.Label != "cpu" || len(explain.EligibleWorkers) != 0 || len(explain.AvailableWorkers) != 0 {
		t.Fatalf("placement before worker = %+v", explain)
	}

	// ---- 6. Placement evaluation and placed remote worker ----
	prodWorkerLog := filepath.Join(prodRunDir, "worker.log")
	prodWorker := startWorkflowProcess(t, "portability-prod-worker", checkoutB, dataEnv, prodWorkerLog,
		"worker", "-control", "http://"+prodAddr, "-name", "portability-prod-worker",
		"-port", "0", "-label", "cpu", "-auth-user", authUser, "-auth-password-file", authFile)
	prodHost := workflowWaitHost(t, prodClient, "portability-prod-worker", 20*time.Second)
	if !workflowHasString(prodHost.Labels, "cpu") {
		t.Fatalf("remote worker labels = %v, want cpu", prodHost.Labels)
	}
	nodesOut := workflowMustCLI(t, checkoutB, prodDataEnv, "nodes")
	if !strings.Contains(nodesOut, "portability-prod-worker") || !strings.Contains(nodesOut, "cpu") {
		t.Fatalf("nodes output missing remote worker/cpu label:\n%s", nodesOut)
	}
	workflowAssertNoSecrets(t, "nodes", nodesOut, secrets)
	out = workflowMustCLI(t, checkoutB, ctxEnv, "explain", "pipeline", pipeline, "--json", "--context", "prod")
	workflowAssertNoSecrets(t, "explain placed pipeline", out, secrets)
	placedExplain := decodePortabilityExplainPipeline(t, out)
	if placedExplain.Placement.Label != "cpu" || !workflowHasString(placedExplain.EligibleWorkers, "portability-prod-worker") {
		t.Fatalf("placement after worker registration = %+v", placedExplain)
	}

	// ---- 7. Explicit data transfer and remote path/layout checks ----
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"put", "data/orders.csv", "raw@master:orders.csv", "--context", "prod")
	if code != 0 || errOut != "" || !strings.Contains(out, "wrote raw@master:orders.csv") {
		t.Fatalf("put exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "put", out+errOut, secrets)

	prodJob := workflowWaitJobSuccess(t, prodClient, pipeline, 60*time.Second, prodDaemon, prodWorker)
	if prodJob.ID == "" || prodJob.OutputCommit == "" || prodJob.State != "success" {
		t.Fatalf("remote job = %+v", prodJob)
	}
	rawHead, err := prodClient.HeadCommit("raw", "master")
	if err != nil {
		t.Fatalf("remote raw head: %v", err)
	}
	if !workflowContainsString(prodJob.InputCommits, rawHead.ID) {
		t.Fatalf("remote job input commits = %v, want raw head %s", prodJob.InputCommits, rawHead.ID)
	}
	manifest, err := prodClient.GetJobManifest(prodJob.ID)
	if err != nil {
		t.Fatalf("remote job manifest: %v", err)
	}
	if manifest.Worker.Identity != "portability-prod-worker" || manifest.Worker.Kind != "worker" ||
		!workflowHasString(manifest.Worker.Labels, "cpu") {
		t.Fatalf("remote job worker = %+v", manifest.Worker)
	}
	if manifest.ImageDigest == nil || *manifest.ImageDigest != workflowE2EFakeDigest ||
		manifest.Transform.Image != "python:3.12-slim" {
		t.Fatalf("remote job image = %q digest=%v, want python:3.12-slim %s",
			manifest.Transform.Image, manifest.ImageDigest, workflowE2EFakeDigest)
	}
	if !workflowHasString(manifest.Transform.SecretNames, secretName) ||
		!workflowHasString(manifest.Transform.SecretEnvNames, secretEnv) {
		t.Fatalf("manifest transform secrets = %v env=%v, want %s/%s",
			manifest.Transform.SecretNames, manifest.Transform.SecretEnvNames, secretName, secretEnv)
	}
	manifestJSON, _ := json.Marshal(manifest)
	workflowAssertNoSecrets(t, "job manifest JSON", string(manifestJSON), secrets)

	rawLS := workflowMustCLI(t, checkoutB, ctxEnv, "ls", "raw@master", "--context", "prod")
	if !strings.Contains(rawLS, "orders.csv") || strings.Contains(rawLS, "sandman.yaml") || strings.Contains(rawLS, ".sandman") {
		t.Fatalf("remote raw listing unexpected:\n%s", rawLS)
	}
	outLS := workflowMustCLI(t, checkoutB, ctxEnv, "ls", pipeline+"@master", "--context", "prod")
	if !strings.Contains(outLS, "clean.csv") || !strings.Contains(outLS, "summary.json") {
		t.Fatalf("remote output listing missing files:\n%s", outLS)
	}
	prodSummary := workflowMustCLI(t, checkoutB, ctxEnv, "get", pipeline+"@master:summary.json", "--context", "prod")
	prodClean := workflowMustCLI(t, checkoutB, ctxEnv, "get", pipeline+"@master:clean.csv", "--context", "prod")
	assertSampleOutput(t, "remote", prodSummary, prodClean)
	if prodSummary != localSummary || prodClean != localClean {
		t.Fatalf("remote output differs from local dev output\nlocal summary=%q\nremote summary=%q\nlocal clean=%q\nremote clean=%q",
			localSummary, prodSummary, localClean, prodClean)
	}
	workflowAssertNoSecrets(t, "remote outputs", prodSummary+prodClean, secrets)

	logsOut := workflowMustCLI(t, checkoutB, ctxEnv, "logs", prodJob.ID, "--context", "prod")
	workflowAssertNoSecrets(t, "remote job logs", logsOut, secrets)

	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"status", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("status --context prod exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	workflowAssertNoSecrets(t, "status --context prod", out+errOut, secrets)
	var prodStatus project.StatusReport
	if err := json.Unmarshal([]byte(out), &prodStatus); err != nil {
		t.Fatalf("decode prod status: %v\n%s", err, out)
	}
	if prodStatus.Context == nil || prodStatus.Context.Name != "prod" || prodStatus.Context.Address != prodAddr ||
		prodStatus.Project != projectName || prodStatus.Status != project.StatusInSync ||
		len(prodStatus.Pipelines) != 1 || !prodStatus.Pipelines[0].Deployed ||
		prodStatus.Jobs.Failed != 0 || len(prodStatus.Drift.MissingSecrets) != 0 {
		t.Fatalf("prod status = %+v", prodStatus)
	}

	// Reapplying the same definition is an idempotent no-op and does not
	// create duplicate jobs, commits, or later pipeline versions.
	jobsBefore, err := prodClient.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
	if err != nil {
		t.Fatal(err)
	}
	headBefore, err := prodClient.HeadCommit(pipeline, "master")
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, code = workflowRunCLI(t, checkoutB, ctxEnv,
		"apply", "sandman.yaml", "--context", "prod", "--json")
	if code != 0 || errOut != "" {
		t.Fatalf("second apply exit=%d stderr=%q\nstdout=%s", code, errOut, out)
	}
	var noop project.ApplyResult
	if err := json.Unmarshal([]byte(out), &noop); err != nil {
		t.Fatalf("decode no-op apply: %v\n%s", err, out)
	}
	if !noop.NoChanges || len(noop.CreatedRepos) != 0 || len(noop.CreatedPipelines) != 0 || len(noop.UpdatedPipelines) != 0 {
		t.Fatalf("second apply was not a no-op: %+v", noop)
	}
	jobsAfter, err := prodClient.ListJobsFiltered(client.JobFilter{Pipeline: pipeline})
	if err != nil {
		t.Fatal(err)
	}
	headAfter, err := prodClient.HeadCommit(pipeline, "master")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobsAfter) != len(jobsBefore) || headAfter.ID != headBefore.ID {
		t.Fatalf("no-op apply changed remote state: jobs %d->%d head %s->%s",
			len(jobsBefore), len(jobsAfter), headBefore.ID, headAfter.ID)
	}

	// ---- 8. Cleanup and isolation/leakage checks ----
	if err := prodWorker.stop(syscall.SIGTERM, 15*time.Second); err != nil {
		t.Fatalf("stop remote worker: %v\n%s", err, prodWorker.logContents())
	}
	if err := prodDaemon.stop(syscall.SIGTERM, 20*time.Second); err != nil {
		t.Fatalf("stop remote daemon: %v\n%s", err, prodDaemon.logContents())
	}
	workflowAssertNoSecrets(t, "remote daemon log", prodDaemon.logContents(), secrets)
	workflowAssertNoSecrets(t, "remote worker log", prodWorker.logContents(), secrets)
	workflowAssertNoSecrets(t, "local daemon log", localDaemon.logContents(), secrets)
	if len(bytes.TrimSpace([]byte(prodDaemon.logContents()))) == 0 || len(bytes.TrimSpace([]byte(prodWorker.logContents()))) == 0 {
		t.Fatal("remote daemon/worker logs are empty")
	}

	finalContexts, err := os.ReadFile(contextsPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(finalContexts) != contextsYAML {
		t.Fatalf("contexts.yaml was rewritten:\n%s", finalContexts)
	}
	workflowAssertNoSecrets(t, "final contexts.yaml", string(finalContexts), secrets)
	portedBytes, err := os.ReadFile(projectBPath)
	if err != nil {
		t.Fatal(err)
	}
	workflowAssertNoSecrets(t, "ported sandman.yaml", string(portedBytes), secrets)
	if _, err := os.Stat(hostState); !os.IsNotExist(err) {
		t.Fatalf("journey touched host state %s: %v", hostState, err)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("journey wrote into HOME: %v err=%v", entries, err)
	}
}

// portabilityCopyProject copies a project directory to another checkout while
// omitting local dev state, mirroring a fresh checkout of portable project
// files and data.
func portabilityCopyProject(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dst, 0o755)
		}
		if rel == filepath.Join(".sandman", "dev") || strings.HasPrefix(rel, filepath.Join(".sandman", "dev")+string(filepath.Separator)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
	if err != nil {
		t.Fatalf("copy project %s -> %s: %v", src, dst, err)
	}
}

func waitPortabilityDaemon(t *testing.T, proc *workflowProcess, c *client.Client, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		if proc.isDone() {
			t.Fatalf("%s exited before becoming ready: %v\n%s", proc.name, proc.err(), proc.logContents())
		}
		if _, err := c.Version(); err == nil {
			return
		} else {
			lastErr = err
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not become ready within %s: %v\n%s", proc.name, timeout, lastErr, proc.logContents())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func decodePortabilityExplainPipeline(t *testing.T, raw string) client.ExplainPipeline {
	t.Helper()
	var out client.ExplainPipeline
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode explain pipeline: %v\n%s", err, raw)
	}
	if out.Name == "" && out.Placement.Label == "" {
		t.Fatalf("explain pipeline JSON missing name/placement:\n%s", raw)
	}
	return out
}
