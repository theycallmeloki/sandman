# GO is overridable: user-local Go installs (e.g. ~/sdk/go/bin/go) are not
# on root's secure_path, so `sudo make install` needs
# `sudo make GO=$HOME/sdk/go/bin/go install`.
GO ?= go

# Two install shapes, picked by the host OS:
#
#   Linux — /usr/local, root, systemd units in /etc/systemd/system.
#   macOS — ~/.local, no root at all: a per-user launchd agent in
#           ~/Library/LaunchAgents, beside the per-user state directory
#           (internal/cli/platform.go) and the per-user Docker Desktop. Nothing on the
#           macOS path needs sudo, which is also what lets `sandman
#           update` replace the binary it is running from unelevated.
UNAME_S := $(shell uname -s)
ifeq ($(UNAME_S),Darwin)
PREFIX ?= $(HOME)/.local
LAUNCH_AGENTS ?= $(HOME)/Library/LaunchAgents
SANDMAN_LOG_DIR ?= $(HOME)/Library/Logs/sandman
else
PREFIX ?= /usr/local
endif

# Linux service identity. The systemd units run as this unprivileged user,
# own /var/lib/sandman, and reach the docker socket through DOCKER_GROUP
# as a supplementary group. `make install` creates the account, group and
# state directories idempotently; existing state is re-owned so an install
# over a root-run daemon keeps its repos/jobs.
SANDMAN_USER ?= sandman
SANDMAN_GROUP ?= sandman
DOCKER_GROUP ?= docker
SYSTEMD_DIR ?= /etc/systemd/system

.PHONY: build install install-release uninstall clean daemon worker test-k8s test-web test-browser-smoke smoke-k8s test-historical-execution test-promotion-quality-recovery check-binary-install-docs binary-install-docs-test test-revision-assessment-surfaces test-deep-check test-backup-properties test-lifecycle test-workflow-invariants test-json-contracts test-contracts test-architecture test-compatibility test-compatibility-lib test-compatibility-binary test-compatibility-report test-release-notes test-compatibility-releases test-race test-benchmark-history test-reference-document-intelligence benchmark-budgets benchmark-smoke benchmark-qualification check-lifecycle-docs-policy check-test-inventory test-test-inventory test-test-selection-guard check-qualification-registry check-qualification-matrix qualification-matrix-test qualification-release-notes-test operator-experience-baseline operator-qualify-clean-env qualify-clean-env-test rollout-rollback-drill qualify-promotion-quality qualify-consistency release-qualify install-paths install-service-user install-systemd-units worker-image worker-push release-check

# Role selection: `make install daemon` (default) vs `make install worker`
# picks the post-install enable hint only — do-install always writes both
# deploy/sandman.service (control plane) and deploy/sandman-worker.service
# (execution host), so a node can switch roles without reinstalling.
# The role word is a goal, so MAKECMDGOALS picks it up before `install` runs.
ifneq ($(filter worker,$(MAKECMDGOALS)),)
ROLE := worker
else
ROLE := daemon
endif

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w$(if $(VERSION), -X main.Version=$(VERSION),)" -o sandman .
# test-k8s: unit-test the metacontroller worker-fleet hook (deploy/k8s)
# without a cluster — requires node on PATH.
test-k8s:
	node --test deploy/k8s/test/sync.test.js

# test-web: dependency-free node tests for dashboard helper contracts,
# dataset routes/promotion payloads, and dataset page accessibility markup.
test-web:
	node --test web/test/*.test.mjs

# test-browser-smoke: bounded offline dashboard browser smoke
# (scripts/dashboard-browser-smoke.mjs; docs/contributing/test-environment.md).
# Requires node, Go (unless SANDMAN_BIN is set), and Chrome/Chromium
# (CHROME_BIN or PATH). The target checks browser availability before launch:
# when no browser is installed it prints a named SKIP diagnostic and exits 0
# only if no explicit fail policy is set. Set SANDMAN_BROWSER_SMOKE_REQUIRE=1
# (or make BROWSER_SMOKE_REQUIRE=1) to fail closed on a missing browser; CI's
# browser-smoke job sets that fail policy. An invalid CHROME_BIN, missing node,
# build/smoke failure, or timeout always fails, never skips. The smoke keeps
# its exact loopback-only request blocking and 45s default internal deadline;
# BROWSER_SMOKE_TIMEOUT_MS overrides the deadline and timeout(1) adds a
# bounded wall-clock witness when available.
BROWSER_SMOKE_TIMEOUT_MS ?= 45000
BROWSER_SMOKE_REQUIRE ?= 0
test-browser-smoke:
	@echo "==> offline dashboard browser smoke"
	@set -eu; \
	case "$(BROWSER_SMOKE_TIMEOUT_MS)" in \
	  ''|*[!0-9]*|0) echo "test-browser-smoke: FAIL: BROWSER_SMOKE_TIMEOUT_MS must be a positive integer" >&2; exit 2 ;; \
	esac; \
	node_bin="$$(command -v node || true)"; \
	if [ -z "$$node_bin" ]; then \
	  echo "test-browser-smoke: FAIL: node not found on PATH (Node 18+ is required)" >&2; exit 1; \
	fi; \
	chrome=""; \
	if [ -n "$${CHROME_BIN:-}" ]; then \
	  if [ ! -x "$$CHROME_BIN" ]; then \
	    echo "test-browser-smoke: FAIL: CHROME_BIN is not executable: $$CHROME_BIN" >&2; exit 1; \
	  fi; \
	  chrome="$$CHROME_BIN"; \
	else \
	  for name in google-chrome google-chrome-stable chromium chromium-browser chrome; do \
	    if candidate="$$(command -v "$$name" 2>/dev/null || true)" && [ -n "$$candidate" ] && [ -x "$$candidate" ]; then \
	      chrome="$$candidate"; break; \
	    fi; \
	  done; \
	  if [ -z "$$chrome" ]; then \
	    for candidate in "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" "/Applications/Chromium.app/Contents/MacOS/Chromium"; do \
	      if [ -x "$$candidate" ]; then chrome="$$candidate"; break; fi; \
	    done; \
	  fi; \
	fi; \
	if [ -z "$$chrome" ]; then \
	  if [ "$${SANDMAN_BROWSER_SMOKE_REQUIRE:-0}" = "1" ] || [ "$(BROWSER_SMOKE_REQUIRE)" = "1" ]; then \
	    echo "test-browser-smoke: FAIL: Chrome/Chromium not found; install google-chrome/chromium or set CHROME_BIN (fail policy SANDMAN_BROWSER_SMOKE_REQUIRE=1)" >&2; exit 1; \
	  fi; \
	  echo "test-browser-smoke: SKIP: Chrome/Chromium not found; install google-chrome/chromium or set CHROME_BIN (set SANDMAN_BROWSER_SMOKE_REQUIRE=1 to fail instead)"; \
	  exit 0; \
	fi; \
	wall_seconds="$$(( $(BROWSER_SMOKE_TIMEOUT_MS) / 1000 + 15 ))"; \
	if command -v timeout >/dev/null 2>&1; then \
	  timeout "$$wall_seconds" "$$node_bin" scripts/dashboard-browser-smoke.mjs --chrome "$$chrome" --timeout-ms "$(BROWSER_SMOKE_TIMEOUT_MS)"; \
	else \
	  "$$node_bin" scripts/dashboard-browser-smoke.mjs --chrome "$$chrome" --timeout-ms "$(BROWSER_SMOKE_TIMEOUT_MS)"; \
	fi

# test-historical-execution: permanent historical-execution reproduction
# fixtures and the cross-feature matrix (including package-local watch/cache
# invariants). Bounded, deterministic, in-process; fails with the behavior
# test name on regression. The same target runs in CI's correctness job.
test-historical-execution:
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group historical-execution

# test-investigation-correctness: investigation snapshot/subject/base
# immutability, historical incremental attribution and predecessor provenance,
# destination deletion availability/lifecycle, focus validation/rejection,
# destination-plan-once resolution, and reproducible route/CLI parity
# fixtures. Bounded, deterministic, in-process; failures name the invariant.
.PHONY: test-investigation-correctness
test-investigation-correctness:
	@echo "==> investigation correctness fixtures (snapshots, attribution, destination lifecycle, focus, reproducible links)"
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group investigation-correctness

# test-install-release-discovery: real binary installation and separate
# core/SDK release discovery fixtures. Bounded and offline (local fixture
# servers and git repositories only).
.PHONY: test-install-release-discovery
test-install-release-discovery:
	@echo "==> binary install and release discovery fixtures"
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group install-release-discovery

# test-promotion-quality-recovery: permanent promotion/quality/recovery
# reproduction fixtures (docs/contributing/promotion-quality-recovery-fixtures.md).
# Bounded, deterministic, in-process; a failure names the behavior test or
# assessment invariant. The same target runs in CI's correctness job and
# release-qualify/release-check (also via qualify-promotion-quality).
test-promotion-quality-recovery:
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group promotion-quality-recovery

# test-revision-assessment-surfaces: bounded revision-assessment promotion
# eligibility, destination-policy, and operator/SDK surface fixtures
# (docs/contributing/promotion-quality-recovery-fixtures.md, docs/guides/revision-assessment.md).
# Deterministic, in-process, no Docker/network; failures name the assessment
# or promotion contract test.
test-revision-assessment-surfaces:
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group revision-assessment-surfaces

# test-deep-check: bounded deep semantic consistency fixtures (docs/operations/deep-check.md).
# Deterministic, in-process checks over the consistency engine, API route, CLI
# contract, and restore drill --deep. A failure names the behavior/contract
# test; wired into release-qualify, scripts/release-check.sh, CI correctness,
# and nightly.
test-deep-check:
	@echo "==> deep-check consistency fixtures"
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group deep-check

# test-backup-properties: concurrent backup/write/restore property and
# fault-injection fixtures plus restored-daemon validation (docs/operations/backup.md).
# Bounded and deterministic; a failure names the property/fault test. Wired
# into release-qualify, scripts/release-check.sh, CI correctness, and nightly.
test-backup-properties:
	@echo "==> backup property and fault-injection fixtures"
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group backup-properties

# test-lifecycle: deterministic seeded lifecycle property/failure campaigns and
# curated scenarios (docs/architecture/lifecycle-models.md). The default CI profile runs
# seeds 1..32 with 64-step traces and a 30s per-campaign wall-clock ceiling;
# failures print the failing seed/iteration, trace, and 1-minimal shrink.
# Override LIFECYCLE_SEEDS (comma-separated) or LIFECYCLE_ITERATIONS for
# deeper local runs; direct `go test` accepts the SANDMAN_LIFECYCLE_* env vars.
LIFECYCLE_SEEDS ?= $(SANDMAN_LIFECYCLE_SEEDS)
LIFECYCLE_ITERATIONS ?= $(or $(SANDMAN_LIFECYCLE_ITERATIONS),32)
LIFECYCLE_MAX_STEPS ?= $(or $(SANDMAN_LIFECYCLE_MAX_STEPS),64)
LIFECYCLE_MAX_SECONDS ?= $(or $(SANDMAN_LIFECYCLE_MAX_SECONDS),30)
LIFECYCLE_TIMEOUT ?= 5m
test-lifecycle:
	@echo "lifecycle campaign: seeds=$(if $(strip $(LIFECYCLE_SEEDS)),$(LIFECYCLE_SEEDS),1..$(LIFECYCLE_ITERATIONS)) max-steps=$(LIFECYCLE_MAX_STEPS) max-seconds=$(LIFECYCLE_MAX_SECONDS) timeout=$(LIFECYCLE_TIMEOUT)"
	CGO_ENABLED=0 \
	SANDMAN_LIFECYCLE_SEEDS="$(LIFECYCLE_SEEDS)" \
	SANDMAN_LIFECYCLE_ITERATIONS="$(LIFECYCLE_ITERATIONS)" \
	SANDMAN_LIFECYCLE_MAX_STEPS="$(LIFECYCLE_MAX_STEPS)" \
	SANDMAN_LIFECYCLE_MAX_SECONDS="$(LIFECYCLE_MAX_SECONDS)" \
	$(GO) test -count=1 -timeout $(LIFECYCLE_TIMEOUT) ./internal/lifecycle

# test-workflow-invariants: bounded deterministic long-chain workflow harness
# (docs/contributing/workflow-invariants.md). One in-process chain through the real daemon
# HTTP API and store: ingest -> train -> validate -> promote -> backfill ->
# replay -> backup -> restore -> rollback -> GC -> replay again, with
# assertions and stage-labelled failures at every stage, the bounded
# intermediate-boundary fault-injection matrix (ingest through GC), and the
# retained-revision/provenance/restore invariant companion. Wired into
# release-qualify, scripts/release-check.sh, CI correctness, and the nightly
# and release consistency-qualification jobs.
test-workflow-invariants:
	@echo "==> long-chain workflow invariant harness, retained-revision provenance, and boundary fault matrix"
	CGO_ENABLED=0 scripts/run-selected-tests $(GO) test -count=1 -timeout 5m -run '^TestWorkflowInvariant(LongChain|BoundaryFaults|RetainedRevisionsAndProvenance)$$' .

# test-local-first-smoke: bounded offline/deterministic verification of the
# primary local-first quickstart (docs/getting-started/quickstart.md): init -> validate ->
# dev --once. Uses the local docker CLI shim from the internal/cli tests and
# isolated HOME/state, so it needs no real Docker daemon, network access, or
# host state; the same target also verifies the documented Docker-unavailable
# preflight failure (init/validate still pass, dev fails cleanly before
# starting children). Requires python3 for the embedded template scripts; the
# Go test skips with an explicit message when python3 is absent. Wired into
# release-qualify, scripts/release-check.sh, and CI correctness.
.PHONY: test-local-first-smoke
test-local-first-smoke:
	@echo "==> local-first offline smoke (init -> validate -> dev --once)"
	CGO_ENABLED=0 scripts/run-selected-tests $(GO) test -count=1 -timeout 5m -run '^TestQuickstart' ./internal/cli

# test-json-contracts: stable JSON output/error-envelope contracts
# (docs/reference/json-contracts.md). The unanchored regex picks up both
# TestJSONContract* and Test*JSONContract* names across the root, client, CLI,
# and project packages.
test-json-contracts:
	@echo "==> JSON output contracts"
	CGO_ENABLED=0 scripts/run-selected-tests $(GO) test -count=1 -timeout 5m -run 'JSONContract' . ./client ./internal/cli ./internal/project

# test-contracts: permanent dataset contract/drift fixtures
# (docs/guides/dataset-contracts.md, testdata/contracts/expected-outcomes.json).
# Bounded, deterministic, in-process: strict parse/hash, conformance,
# compatibility, revision drift, missing-baseline evidence, and fixture-driven
# API boundary evaluation. Wired into CI correctness, release-qualify, and
# release-check.
test-contracts:
	@echo "==> dataset contract and drift fixtures"
	CGO_ENABLED=0 scripts/run-selected-tests $(GO) test -count=1 -timeout 5m -run '^TestDatasetContractFixture' . ./internal/contracts

# test-architecture: import-direction, root-extraction, dependency and
# package-state boundary guard.
test-architecture:
	@echo "==> architecture boundary tests"
	CGO_ENABLED=0 scripts/run-selected-tests $(GO) test -count=1 -timeout 5m -run '^TestArchitectureBoundary' .

# test-compatibility: mixed-version compatibility contract/matrix tests
# (docs/reference/compatibility.md). TestCompatibilityMatrix* covers the old/new
# CLI/daemon/worker wire contracts, state/backup fixtures, and expected
# pass/fail/unsupported outcomes.
test-compatibility:
	@echo "==> compatibility matrix tests"
	GO="$(GO)" CGO_ENABLED=0 scripts/run-test-group compatibility

# test-compatibility-lib: hermetic component self-tests for the extracted
# compatibility libraries under scripts/lib/compat/ (common, results,
# artifacts, environment, scenarios). Runs the shallow lib seam test and the
# deeper component test: JSON/escaping, artifact fixture/checksum/cache/tamper
# failures, result schema/truncation, stub daemon/worker/HTTP/polling/cleanup,
# Docker preflight, and the 43-case scenario inventory/orchestrator wiring.
# Network-free, Docker-free, and fast; also run inside
# scripts/compat-matrix-test.sh before the full lifecycle matrix.
test-compatibility-lib:
	@echo "==> compatibility harness library self-test"
	scripts/compat-matrix-lib-test.sh
	scripts/compat-matrix-lib-components-test.sh

# test-compatibility-binary: offline self-test for the released-binary
# compatibility harness (docs/contributing/compatibility-binary-matrix.md).
# Exercises the extracted scripts/lib/compat libraries (seam/component tests
# run first) and network-free stub releases for download verification,
# lifecycle, result JSON, release discovery, and moving-scenario selection.
# This is the bounded deterministic gate wired into release-qualify,
# scripts/release-check.sh, and the CI correctness job.
test-compatibility-binary:
	@echo "==> released-binary compatibility harness self-test"
	scripts/compat-matrix-test.sh

# test-compatibility-report: deterministic offline self-test for the
# sandman-verified-combinations report generator, release staging helper, and
# release/nightly compatibility workflow/publication wiring. Covers failed
# and missing scenarios, active-job availability/image mismatches, summary
# shape, and asset publication shape using mock release metadata and file://
# assets only; no GitHub network, Docker, or daemon startup. Also run as part
# of scripts/compat-matrix-test.sh / make test-compatibility-binary.
test-compatibility-report:
	@echo "==> compatibility verified-combinations report self-test"
	scripts/compat-verified-combinations-test.sh

# test-release-notes: deterministic offline fixture tests for release-note
# sectioning/classification/overrides/filtering (internal terminology omitted
# or translated, product false positives preserved, empty entries omitted,
# compare link kept) and verified-combinations/qualification section rendering
# (docs/contributing/release-qualification.md). Uses a temporary git fixture
# repository and local JSON fixtures; no network or release side effects.
test-release-notes:
	@echo "==> release-notes generation and compatibility publication tests"
	scripts/release-notes-test.sh

# test-compatibility-releases: network-dependent matrix over pinned actual
# GitHub release assets (fixed v0.3.30/v0.3.31 default; moving scenarios via
# --scenario) plus optional Docker active-job cases. Explicitly opt-in (not a
# deterministic PR gate); schedule or dispatch
# .github/workflows/compatibility-releases.yml to run it in CI. Override
# COMPAT_MATRIX_RESULTS to change the report path and COMPAT_MATRIX_ARGS to
# pass flags such as --scenario, --active-job-image, --keep-work, or --work-dir.
COMPAT_MATRIX_RESULTS ?= compat-matrix-results.json
COMPAT_MATRIX_ARGS ?=
test-compatibility-releases:
	@echo "==> released-binary compatibility matrix (network + optional Docker; opt-in)"
	scripts/compat-matrix.sh --results "$(COMPAT_MATRIX_RESULTS)" $(COMPAT_MATRIX_ARGS)

# test-benchmark-history: deterministic fixture tests for the benchmark
# baseline history/regression tool (docs/contributing/benchmark-history.md).
test-benchmark-history:
	@echo "==> benchmark history tool tests"
	scripts/benchmark-history-test.sh

# test-reference-document-intelligence: bounded deterministic end-to-end
# exercise of the examples/document-intelligence reference project
# (docs/guides/document-ingestion-reference.md). Builds a fresh CLI binary into a
# temp directory so an installed sandman cannot mask the checkout, then runs
# scripts/document-intelligence-reference-test.sh (pinned fixtures/goldens,
# ingest/extract/normalize/chunk/embed/search-index/search-api checks, daemon
# placement plan, and process-backend stage chain). Wired into
# .github/workflows/reference-document-intelligence.yml, release-qualify, and
# scripts/release-check.sh. Requires python3.
test-reference-document-intelligence:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-reference-doc-intelligence.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> reference document-intelligence workflow"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" scripts/document-intelligence-reference-test.sh

# test-local-document-intelligence: bounded deterministic end-to-end exercise
# of examples/local-document-intelligence (offline checks, a disposable
# loopback process-backend daemon, raw-1 document pipeline with contract
# check, degraded failure/quarantine drill, raw-3 incremental recovery and
# promotion, rollback, and optional GPU placement plan). Builds a fresh CLI
# binary into a temp directory so an installed sandman cannot mask the
# checkout, then runs scripts/local-document-intelligence-example-test.sh.
# Requires python3.
.PHONY: test-local-document-intelligence
test-local-document-intelligence:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-local-doc-intel.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> local document-intelligence example"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" scripts/local-document-intelligence-example-test.sh

# test-data-engineering-example: bounded deterministic end-to-end exercise of
# examples/data-engineering (offline connector/contract/project validation, a
# disposable loopback process-backend daemon with a deterministic fake
# PostgreSQL protocol server, cursor ingestion, schema-change reset recovery,
# quality failure/quarantine investigation and recovery, and promotion).
# Builds a fresh CLI binary into a temp directory so an installed sandman
# cannot mask the checkout, then runs scripts/data-engineering-example-test.sh.
# Requires python3.
.PHONY: test-data-engineering-example
test-data-engineering-example:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-data-eng-example.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> data-engineering example"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" scripts/data-engineering-example-test.sh

# test-distributed-gpu-inference: bounded deterministic end-to-end exercise
# of examples/distributed-gpu-inference (offline fixtures/goldens, CPU/process
# placement explain, intentional datum failure with bounded retry and
# failed-only pipeline-update recovery, whole-commit aggregation, and optional
# GPU placement declaration that never fabricates GPU execution or falls back
# to CPU). Builds a fresh CLI binary into a temp directory so an installed
# sandman cannot mask the checkout, then runs
# scripts/distributed-gpu-inference-example-test.sh. Requires python3.
.PHONY: test-distributed-gpu-inference
test-distributed-gpu-inference:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-distributed-gpu-example.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> distributed GPU inference example"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" scripts/distributed-gpu-inference-example-test.sh

# test-document-processing-search-example: bounded deterministic end-to-end
# exercise of examples/document-processing-search (pinned Markdown/text corpus,
# real text extraction, deterministic chunking, content-addressed lexical
# index, sandbox extract/chunk/index pipeline with quality contracts and
# promotion, live loopback HTTP search API with atomic bad-index reload, and an
# optional GPU placement declaration that reports an explicit skip when no GPU
# worker exists). Offline by design: no Docker, network, GPU, or external
# trust. Builds a fresh CLI binary into a temp directory so an installed
# sandman cannot mask the checkout, then runs
# scripts/document-processing-search-example-test.sh. Requires python3.
# Deterministic default gates are unchanged; this target is opt-in.
DOCUMENT_PROCESSING_SEARCH_EXAMPLE_ARGS ?=
.PHONY: test-document-processing-search-example
test-document-processing-search-example:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-doc-search-example.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> document-processing-search example (offline deterministic)"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" scripts/document-processing-search-example-test.sh $(DOCUMENT_PROCESSING_SEARCH_EXAMPLE_ARGS)

# test-postgres-docker-example: opt-in end-to-end exercise of
# examples/postgres-docker-workflow against a disposable real PostgreSQL
# container (default postgres:17-alpine) and a disposable loopback
# process-backend daemon. Docker is strictly opt-in: when the Docker CLI,
# daemon, or PostgreSQL image is unavailable the driver reports a named SKIP
# diagnostic and exits 0 by default. Set POSTGRES_DOCKER_EXAMPLE_REQUIRE=1
# (or pass POSTGRES_DOCKER_EXAMPLE_ARGS=--require-docker) to fail closed
# instead; CI's postgres-docker-example job sets the require policy. Building
# the PostgreSQL image may pull it once (the only network access); all other
# checks fail closed. Builds a fresh CLI binary into a temp directory so an
# installed sandman cannot mask the checkout, then runs
# scripts/postgres-docker-example-test.sh. Requires python3. Deterministic
# default gates are unchanged; this target is opt-in.
POSTGRES_DOCKER_EXAMPLE_REQUIRE ?= 0
POSTGRES_DOCKER_EXAMPLE_ARGS ?=
.PHONY: test-postgres-docker-example
test-postgres-docker-example:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-postgres-docker-example.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> postgres-docker workflow example (opt-in; require=$(POSTGRES_DOCKER_EXAMPLE_REQUIRE))"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" POSTGRES_DOCKER_EXAMPLE_REQUIRE="$(POSTGRES_DOCKER_EXAMPLE_REQUIRE)" scripts/postgres-docker-example-test.sh $(POSTGRES_DOCKER_EXAMPLE_ARGS)

# test-hardware-gpu-inference-example: opt-in hardware-backed GPU inference
# exercise of examples/hardware-gpu-inference. Runs a small quantized integer
# neural layer on a real NVIDIA device through the CUDA Driver API (embedded
# PTX kernel, no third-party Python package, no CPU fallback) and verifies the
# result matches the pure-Python reference and pinned expected outcomes; the
# generated Sandman project declaration (placement: gpu, gpu request 1) is
# validated offline. Strictly opt-in: when the CUDA driver or a device is
# unavailable the driver reports a named no_gpu_runtime SKIP diagnostic and
# exits 0 by default. Set GPU_INFERENCE_HARDWARE_REQUIRE=1 (or pass
# GPU_INFERENCE_HARDWARE_ARGS=--require-gpu) to fail closed instead. Builds a
# fresh CLI binary into a temp directory and runs
# scripts/hardware-gpu-inference-example-test.sh. Requires python3. No Docker,
# network, or external model service is used. Deterministic default gates are
# unchanged; this target is opt-in.
GPU_INFERENCE_HARDWARE_REQUIRE ?= 0
GPU_INFERENCE_HARDWARE_ARGS ?=
.PHONY: test-hardware-gpu-inference-example
test-hardware-gpu-inference-example:
	@set -e; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-hardware-gpu-inference.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> hardware GPU inference example (opt-in; require=$(GPU_INFERENCE_HARDWARE_REQUIRE))"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || exit 1; \
	SANDMAN_BIN="$$tmp/sandman" GPU_INFERENCE_HARDWARE_REQUIRE="$(GPU_INFERENCE_HARDWARE_REQUIRE)" scripts/hardware-gpu-inference-example-test.sh $(GPU_INFERENCE_HARDWARE_ARGS)

# test-reference-examples: bounded deterministic verification of the three
# checked-in reference examples (docs/examples/README.md). Builds one fresh
# temporary CLI binary and runs the local document-intelligence,
# data-engineering, and distributed GPU example scripts in order against
# isolated loopback process-backend daemons. Requires the Go toolchain and
# python3; missing prerequisites fail closed with a named diagnostic and no
# step silently skips. No Docker, GPU, network, cloud account, or external
# service is required; the GPU profiles validate placement declarations and
# deterministic unplaceable/no-fallback behavior only.
.PHONY: test-reference-examples
test-reference-examples:
	@set -e; \
	command -v python3 >/dev/null 2>&1 || { echo "test-reference-examples: FAIL: python3 is required (no skip)" >&2; exit 1; }; \
	tmp=$$(mktemp -d "$${TMPDIR:-/tmp}/sandman-reference-examples.XXXXXX") || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	echo "==> building sandman CLI for reference examples"; \
	CGO_ENABLED=0 $(GO) build -trimpath -o "$$tmp/sandman" . || { echo "test-reference-examples: FAIL: go build failed (Go toolchain required)" >&2; exit 1; }; \
	for script in local-document-intelligence-example-test.sh data-engineering-example-test.sh distributed-gpu-inference-example-test.sh; do \
	  echo "==> reference example: $$script"; \
	  SANDMAN_BIN="$$tmp/sandman" "scripts/$$script" || { echo "test-reference-examples: FAIL: $$script failed" >&2; exit 1; }; \
	done; \
	echo "test-reference-examples: all reference examples passed"

# check-qualification-registry: validate the machine-readable L1-L6 feature
# registry (docs/contributing/qualification-levels.md) without overclaiming evidence.
check-qualification-registry:
	@echo "==> qualification registry checks"
	scripts/check-qualification-registry.sh

# operator-experience-baseline: opt-in isolated baseline procedure
# (docs/contributing/operator-experience-metrics.md); not a per-PR timing gate.
operator-experience-baseline:
	scripts/operator-experience-baseline.sh

# check-qualification-matrix: verify generated qualification matrix JSON/docs
# (docs/contributing/qualification-matrix.md) are reproducible and not stale.
check-qualification-matrix:
	@echo "==> qualification matrix checks"
	scripts/qualification-matrix.sh --check

# check-capability-support-matrix: validate the populated capability support
# matrix (docs/capability-support-matrix.json) against its schema and verify
# the generated human-readable view is fresh. Static and offline.
.PHONY: check-capability-support-matrix capability-support-matrix-test
check-capability-support-matrix:
	@echo "==> capability support matrix checks"
	scripts/check-capability-support-matrix.sh

# capability-support-matrix-test: deterministic positive/negative fixture
# tests for the capability support matrix validator and generator.
capability-support-matrix-test:
	scripts/check-capability-support-matrix-test.sh

# check-binary-install-docs: verify the documented binary download, asset
# naming, checksum verification, PATH, and example steps in README.md and
# docs/getting-started/installation.md against the release workflow, updater,
# Makefile install-release, and deploy units. Static and offline.
.PHONY: check-binary-install-docs binary-install-docs-test
check-binary-install-docs:
	@echo "==> binary install documentation checks"
	scripts/check-binary-install-docs.sh

# binary-install-docs-test: deterministic positive/negative fixture tests for
# the binary install documentation checker.
binary-install-docs-test:
	scripts/check-binary-install-docs-test.sh

# verify-sdk-clean-env: bounded clean-environment verification of built Python
# SDK artifacts and documented installation identity/extras behavior.
.PHONY: verify-sdk-clean-env
verify-sdk-clean-env:
	scripts/verify-sdk-clean-env.sh

# check-test-inventory: verify the selected behavioral test inventory for the
# qualification/CI selector manifest (scripts/test-inventory/selectors.json)
# against the committed baseline, and verify every release-critical guarantee
# in scripts/test-inventory/guarantees.json has all of its mandatory tests
# present in the live tree and selected by its owning selector. Lists tests
# with "go test -list" (no test execution); fail closed when a mandatory test
# is omitted, removed, or renamed. Run scripts/check-test-inventory --update
# for intentional inventory changes.
check-test-inventory:
	@echo "==> selected test inventory checks"
	scripts/check-test-inventory --check

# test-test-inventory: deterministic self-tests for the selected test inventory
# checker (fixture modules, drift/mismatch/update behavior, no test execution).
test-test-inventory:
	@echo "==> selected test inventory tool tests"
	CGO_ENABLED=0 $(GO) test -count=1 -timeout 5m ./scripts/testinventory

# test-test-selection-guard: deterministic hermetic self-tests for the
# zero-selection guard (scripts/run-selected-tests). A fixture module proves
# selectors matching zero tests/benchmarks fail closed before execution while
# matching selectors still run go test normally.
test-test-selection-guard:
	@echo "==> zero-selection guard tool tests"
	scripts/run-selected-tests-test.sh

# qualification-matrix-test: generator failure/staleness fixture tests.
qualification-matrix-test:
	scripts/qualification-matrix-test.sh

# qualification-release-notes-test: release note comparison fixture tests.
qualification-release-notes-test:
	scripts/qualification-release-notes-test.sh

# qualify-clean-env-test: isolated clean-environment qualification runner tests.
qualify-clean-env-test:
	scripts/qualify-clean-env-test.sh

# operator-qualify-clean-env: opt-in clean-environment operator qualification
# measurement (scheduled CI workflow / release evidence, not a PR timing gate).
operator-qualify-clean-env:
	scripts/qualify-clean-env.sh

# test-race: bounded race-detector run for one shard of packages. CI invokes
# this target from a matrix (.github/workflows/go.yml) so no runner carries
# the full race cost. Override RACE_PACKAGES with a space-separated package
# list and RACE_TIMEOUT with the go test timeout; unknown packages fail fast
# before compiling.
RACE_PACKAGES ?= .
RACE_TIMEOUT ?= 10m
test-race:
	@echo "==> race shard: packages=$(RACE_PACKAGES) timeout=$(RACE_TIMEOUT)"
	@CGO_ENABLED=1 $(GO) list $(RACE_PACKAGES) >/dev/null || { echo "test-race: unknown package in RACE_PACKAGES=$(RACE_PACKAGES)" >&2; exit 2; }
	CGO_ENABLED=1 $(GO) test -race -count=1 -timeout $(RACE_TIMEOUT) $(RACE_PACKAGES)

# benchmark-budgets: validate the smoke, full, and qualification benchmark
# budget configs. CI runs the bounded smoke benchmark suite via
# `make benchmark-smoke`, and the bounded qualification fixture/profile via
# `make benchmark-qualification`; full qualification metrics are evaluated
# with `SANDMAN_BENCH_QUALIFY_METRICS`.
benchmark-budgets:
	scripts/check-benchmark-budgets --validate-config \
		--config scripts/benchmark-budgets/smoke.yaml \
		--config scripts/benchmark-budgets/full.yaml \
		--config scripts/benchmark-budgets/qualification.yaml

# benchmark-smoke: validate the budget configs, capture bounded smoke metrics,
# and evaluate them against the smoke profile. Wrapped in a wall-clock timeout
# so a hang fails instead of stalling CI; the temporary metrics file is removed
# on exit. Full/10 GiB benchmark runs stay opt-in release qualification work.
BENCHMARK_SMOKE_TIMEOUT ?= 10m
benchmark-smoke: benchmark-budgets
	@set -e; \
	metrics=$$(mktemp "$${TMPDIR:-/tmp}/sandman-smoke.XXXXXX") || exit 1; \
	trap 'rm -f "$$metrics"' EXIT; \
	timeout_cmd=$$(command -v timeout || command -v gtimeout || true); \
	echo "==> benchmark smoke (timeout=$(BENCHMARK_SMOKE_TIMEOUT), metrics=$$metrics)"; \
	if [ -n "$$timeout_cmd" ]; then \
		"$$timeout_cmd" $(BENCHMARK_SMOKE_TIMEOUT) scripts/benchmarks.sh --mode smoke --metrics "$$metrics"; \
	else \
		scripts/benchmarks.sh --mode smoke --metrics "$$metrics"; \
	fi; \
	scripts/check-benchmark-budgets --config scripts/benchmark-budgets/smoke.yaml --metrics "$$metrics"

# benchmark-qualification: bounded qualification benchmark profile. Runs the
# bounded smoke fixtures (transfer large-object/small-file, indexed recovery,
# the index/query workloads, and the operations benchmark workloads) under a
# wall-clock timeout, evaluates them against
# scripts/benchmark-budgets/qualification.yaml (hard invariants/bounds block;
# soft timing budgets warn), then runs the bounded deterministic transfer
# fault scenarios (TestTransferQualification*) with their own 5m test timeout.
# Heavy 100 GiB / 1M-file and full-scale runs remain explicit opt-in work.
QUALIFICATION_BENCH_TIMEOUT ?= 5m
benchmark-qualification: benchmark-budgets
	@set -e; \
	metrics=$$(mktemp "$${TMPDIR:-/tmp}/sandman-qualification-bench.XXXXXX") || exit 1; \
	trap 'rm -f "$$metrics"' EXIT; \
	timeout_cmd=$$(command -v timeout || command -v gtimeout || true); \
	run_bounded() { if [ -n "$$timeout_cmd" ]; then "$$timeout_cmd" $(QUALIFICATION_BENCH_TIMEOUT) "$$@"; else "$$@"; fi; }; \
	echo "==> bounded qualification benchmark profile (timeout=$(QUALIFICATION_BENCH_TIMEOUT), metrics=$$metrics)"; \
	run_bounded scripts/benchmarks.sh --mode smoke --metrics "$$metrics" \
		--bench '^Benchmark(LargeObjectTransfer|SmallFileTransfer|PublicationRecoveryIndexed|RepositoryStartupIndexed|IndexQuery|OperationsMatrix)$$'; \
	scripts/check-benchmark-budgets --config scripts/benchmark-budgets/qualification.yaml --metrics "$$metrics"; \
	echo "==> transfer fault qualification scenarios"; \
	run_bounded scripts/benchmarks.sh --transfer-faults

# rollout-rollback-drill: stub-environment staged rollout + rollback exercise
# using the real rollout-worker.sh (docs/contributing/rollout-rollback-drill.md).
rollout-rollback-drill:
	@echo "==> staged rollout and rollback drill"
	scripts/rollout-rollback-drill.sh

# check-lifecycle-docs-policy: deterministic lifecycle/state documentation
# policy gate. Verifies required docs and relative links, then runs targeted
# state-ownership and lifecycle model alignment guards. Bounded and
# in-process; no full-suite scan, Docker, or benchmark run.
check-lifecycle-docs-policy:
	@echo "==> lifecycle/state docs policy"
	scripts/check-lifecycle-docs-policy.sh

# qualify-promotion-quality: bounded promotion-quality qualification gate set
# shared by CI, nightly, release-qualify, and release-check: the permanent
# promotion/quality/recovery reproduction fixtures plus the revision-assessment
# promotion/operator/SDK surface fixtures. Aggregate target, not a duplicate
# test definition.
qualify-promotion-quality: test-promotion-quality-recovery test-revision-assessment-surfaces
	@echo "qualify-promotion-quality: promotion, quality, recovery, revision-assessment, and promotion surface gates passed"

# qualify-consistency: bounded consistency qualification gate set shared by
# release-qualify and release publishing: deep-check consistency fixtures,
# backup property/fault-injection fixtures, mixed-version compatibility
# contract matrix, released-binary compatibility harness self-test, and the
# bounded qualification benchmark profile (which validates the smoke/full/
# qualification budget configs). CI correctness, nightly, and
# scripts/release-check.sh run the same underlying targets individually so
# each gate keeps its own failure label. Failures propagate as a non-zero exit
# with the failing target/test name; there are no retries or
# continue-on-error.
qualify-consistency: test-deep-check test-backup-properties test-compatibility test-compatibility-binary benchmark-qualification
	@echo "qualify-consistency: deep-check, property, compatibility, and benchmark gates passed"

# release-qualify: run the bounded deterministic release qualification gates
# locally (the same gates wired into CI and scripts/release-check.sh):
# lifecycle docs policy, historical-execution fixtures, investigation snapshot
# and historical attribution fixtures, binary installation and release
# discovery fixtures, promotion-quality
# qualification (promotion/quality/recovery fixtures plus revision-assessment
# surfaces via qualify-promotion-quality), consistency qualification
# (deep-check, backup property/fault-injection fixtures, compatibility matrix,
# released-binary compatibility harness self-test, and bounded qualification
# benchmark profile/budget validation via qualify-consistency), lifecycle,
# long-chain workflow invariants, JSON contracts, dataset contract/drift
# fixtures, architecture boundaries, reference document-intelligence workflow,
# reference examples, benchmark history tool tests, qualification registry declarations, and
# qualification matrix freshness, selected test inventory baseline, and
# release-critical guarantee coverage. Promotion-quality and consistency
# qualification enter through their aggregate targets so their component
# suites run once; the workflow invariant harness stays explicit because
# qualify-consistency does not include it, and benchmark-budgets is reached
# through benchmark-qualification. It does not run the full benchmark,
# conformance, or opt-in network/Docker released-binary matrix; use
# `make benchmark-smoke` for the full bounded smoke profile,
# `make test-compatibility-releases` or the compatibility-releases workflow
# for the real released-binary matrix, and CI/nightly for the docker-backed
# conformance shards.
release-qualify: check-lifecycle-docs-policy test-historical-execution test-investigation-correctness test-install-release-discovery qualify-promotion-quality qualify-consistency test-contracts test-lifecycle test-workflow-invariants test-local-first-smoke test-json-contracts test-architecture test-reference-document-intelligence test-reference-examples test-benchmark-history test-release-notes check-qualification-registry check-qualification-matrix check-capability-support-matrix check-test-inventory
	@echo "release-qualify: deterministic gates passed"

# smoke-k8s: cluster-backed check that the worker fleet is up and
# registered (requires kubectl; SANDMAN_ADDR + sandman on PATH for the
# registration check).
smoke-k8s:
	bash deploy/k8s/test/smoke.sh

# install: build from source, then install the binary + the unit for the
# chosen role. `systemctl enable --now sandman` (daemon) or
# `sandman-worker` (worker) and the node joins the fleet.
install: build do-install

# install-release: install the newest published release binary instead of
# building — no Go toolchain needed on the target. The release workflow
# (.github/workflows/release.yml) publishes sandman-<os>-<arch> + .sha256
# per v* tag; this fetches, checksum-verifies, and installs them.
install-release: release-fetch do-install

# release-fetch downloads into a private 0700 mktemp dir: the old fixed
# /tmp/sandman-<os>-<arch> paths were a local-user attack surface — a
# pre-created symlink at the predictable path made root's curl write
# through it (an arbitrary-file overwrite on curl versions that follow
# symlinks; newer curls refuse the write, which breaks the installer
# either way).
release-fetch:
	@printf '%s\n' "$(VERSION)" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$$' || (echo "VERSION '$(VERSION)' is not a release tag — use 'make install' (builds from source)" >&2; exit 1)
	@set -e; os=$$(uname -s | tr 'A-Z' 'a-z'); arch=$$(uname -m); \
	case "$$arch" in x86_64|amd64) goarch=amd64;; aarch64|arm64) goarch=arm64;; *) echo "unsupported arch $$arch" >&2; exit 1;; esac; \
	asset="sandman-$$os-$$goarch"; \
	base="https://github.com/theycallmeloki/sandman/releases/download/v$(VERSION)"; \
	tmp=$$(mktemp -d) || exit 1; \
	trap 'rm -rf "$$tmp"' EXIT; \
	curl -fsSL -o "$$tmp/$$asset" "$$base/$$asset"; \
	curl -fsSL -o "$$tmp/$$asset.sha256" "$$base/$$asset.sha256"; \
	(cd "$$tmp" && (sha256sum -c "$$asset.sha256" >/dev/null 2>&1 || shasum -a 256 -c "$$asset.sha256" >/dev/null)); \
	install -m 0755 "$$tmp/$$asset" sandman

# do-install: the actual install (binary + service definition). The role
# word is a goal, so ROLE was picked up at parse time above. Linux writes
# systemd units; macOS writes launchd agents with this node's paths baked
# in (a plist cannot express $HOME, and the macOS install is per-user).
ifeq ($(UNAME_S),Darwin)
do-install:
	install -d $(PREFIX)/bin $(LAUNCH_AGENTS) $(SANDMAN_LOG_DIR)
	install -m 0755 sandman $(PREFIX)/bin/sandman
	sed -e 's|@SANDMAN_BIN@|$(PREFIX)/bin/sandman|g' -e 's|@SANDMAN_LOG_DIR@|$(SANDMAN_LOG_DIR)|g' \
		-e 's|@SANDMAN_HOME@|$(HOME)|g' \
		deploy/sandman.plist > $(LAUNCH_AGENTS)/dev.sandman.daemon.plist
	sed -e 's|@SANDMAN_BIN@|$(PREFIX)/bin/sandman|g' -e 's|@SANDMAN_LOG_DIR@|$(SANDMAN_LOG_DIR)|g' \
		-e 's|@SANDMAN_HOME@|$(HOME)|g' \
		deploy/sandman-worker.plist > $(LAUNCH_AGENTS)/dev.sandman.worker.plist
	@echo "installed $(PREFIX)/bin/sandman ($(ROLE) role)"
	@if [ "$(ROLE)" = "worker" ]; then \
		echo "start the worker:  launchctl bootstrap gui/$$(id -u) $(LAUNCH_AGENTS)/dev.sandman.worker.plist"; \
	else \
		echo "start the node:  launchctl bootstrap gui/$$(id -u) $(LAUNCH_AGENTS)/dev.sandman.daemon.plist"; \
	fi
	@echo "an agent that is already loaded must be re-booted first:  launchctl bootout gui/$$(id -u)/dev.sandman.$(ROLE)"
else
do-install: install-service-user install-systemd-units
	install -m 0755 sandman $(PREFIX)/bin/sandman
	systemctl daemon-reload || true
	@echo "installed $(PREFIX)/bin/sandman ($(ROLE) role)"
	@if [ "$(ROLE)" = "worker" ]; then \
		echo "start the worker:  systemctl enable --now sandman-worker"; \
	else \
		echo "start the node:  systemctl enable --now sandman"; \
	fi

# install-service-user: idempotent service account, docker group membership
# and state-directory ownership. Safe to re-run: user/group creation is
# guarded, usermod -aG is idempotent, and chown -R converges state written
# by an earlier root-run install. Runs only on the Linux/systemd install.
install-service-user:
	@set -e; \
	if ! getent group "$(SANDMAN_GROUP)" >/dev/null 2>&1; then \
		groupadd --system "$(SANDMAN_GROUP)"; \
		echo "created group $(SANDMAN_GROUP)"; \
	fi
	@set -e; \
	if ! id -u "$(SANDMAN_USER)" >/dev/null 2>&1; then \
		useradd --system --gid "$(SANDMAN_GROUP)" \
			--home-dir "/var/lib/sandman" --no-create-home \
			--shell /usr/sbin/nologin "$(SANDMAN_USER)"; \
		echo "created user $(SANDMAN_USER)"; \
	fi
	@if getent group "$(DOCKER_GROUP)" >/dev/null 2>&1; then \
		usermod -aG "$(DOCKER_GROUP)" "$(SANDMAN_USER)"; \
	else \
		echo "warning: group '$(DOCKER_GROUP)' does not exist; $(SANDMAN_USER) cannot use the docker socket." >&2; \
		echo "warning: install Docker first, or add $(SANDMAN_USER) to the socket's group and use a systemd drop-in with SupplementaryGroups=<group>." >&2; \
	fi
	@if [ -S /var/run/docker.sock ]; then \
		sock_group=$$(stat -c '%G' /var/run/docker.sock 2>/dev/null || true); \
		if [ -n "$$sock_group" ] && [ "$$sock_group" != "$(DOCKER_GROUP)" ]; then \
			echo "warning: /var/run/docker.sock is owned by group '$$sock_group', not '$(DOCKER_GROUP)'." >&2; \
			echo "warning: add $(SANDMAN_USER) to '$$sock_group' and set SupplementaryGroups in a drop-in (systemctl edit sandman)." >&2; \
		fi; \
	fi
	install -d -o "$(SANDMAN_USER)" -g "$(SANDMAN_GROUP)" -m 0750 "/var/lib/sandman"
	install -d -o "$(SANDMAN_USER)" -g "$(SANDMAN_GROUP)" -m 0750 "/var/lib/sandman/jobs"
	chown -R "$(SANDMAN_USER):$(SANDMAN_GROUP)" "/var/lib/sandman"

# install-systemd-units: install both unit files and their hardening
# drop-ins. A sandman-worker.service that is already enabled is preserved:
# install.sh bakes each worker's -name/-advertise/-control/labels into that
# file, and overwriting it would silently re-point or strand the worker.
# `make install` still refreshes the drop-in around it.
install-systemd-units:
	install -d "$(SYSTEMD_DIR)/sandman.service.d" "$(SYSTEMD_DIR)/sandman-worker.service.d"
	install -m 0644 deploy/sandman.service "$(SYSTEMD_DIR)/sandman.service"
	install -m 0644 deploy/sandman-hardening.conf "$(SYSTEMD_DIR)/sandman.service.d/10-hardening.conf"
	install -m 0644 deploy/sandman-worker-hardening.conf "$(SYSTEMD_DIR)/sandman-worker.service.d/10-hardening.conf"
	@if [ -f "$(SYSTEMD_DIR)/sandman-worker.service" ] && systemctl is-enabled --quiet sandman-worker 2>/dev/null; then \
		echo "preserving enabled host-specific $(SYSTEMD_DIR)/sandman-worker.service"; \
	else \
		install -m 0644 deploy/sandman-worker.service "$(SYSTEMD_DIR)/sandman-worker.service"; \
	fi
endif

# `make install daemon` / `make install worker`: the role goal is a no-op
# target so the command line parses; ROLE above already saw it.
daemon worker:
	@true

# install-paths prints what the macOS installer bakes into the launchd
# agent (binary, then log directory), so install.sh cannot drift from
# do-install's PREFIX — an agent pointing at a binary nobody installed
# would fail silently at login. It is the darwin half of the install
# surface; on Linux the units are static files and nothing needs it.
install-paths:
	@echo $(PREFIX)/bin/sandman
	@echo $(SANDMAN_LOG_DIR)

ifeq ($(UNAME_S),Darwin)
uninstall:
	-launchctl bootout gui/$$(id -u)/dev.sandman.daemon 2>/dev/null
	-launchctl bootout gui/$$(id -u)/dev.sandman.worker 2>/dev/null
	rm -f $(PREFIX)/bin/sandman $(LAUNCH_AGENTS)/dev.sandman.daemon.plist $(LAUNCH_AGENTS)/dev.sandman.worker.plist
else
uninstall:
	rm -f $(PREFIX)/bin/sandman /etc/systemd/system/sandman.service /etc/systemd/system/sandman-worker.service
	rm -f "$(SYSTEMD_DIR)/sandman.service.d/10-hardening.conf" "$(SYSTEMD_DIR)/sandman-worker.service.d/10-hardening.conf"
	-rmdir "$(SYSTEMD_DIR)/sandman.service.d" "$(SYSTEMD_DIR)/sandman-worker.service.d" 2>/dev/null || true
	systemctl daemon-reload || true
	@echo "left user $(SANDMAN_USER), group $(SANDMAN_GROUP), and state /var/lib/sandman in place; remove them explicitly to roll back"
endif

# VERSION is baked into the binary as main.Version, so a source-built
# daemon reports the tag it came from instead of main.go's 0.0.1 default.
# Core version discovery accepts only vX.Y.Z release tags (ignoring sdk-v*
# SDK release tags and other non-core tags). It defaults to git describe over
# matching v* tags with the leading v stripped, pinning the nearest core tag
# plus commit distance when several tags share one revision. An explicit
# `make VERSION=...` or environment value wins. A source tarball (install.sh
# fetches the archive, which has no .git) has no tags to describe: fall back
# to the newest core vX.Y.Z GitHub release, then to 0.0.1 when the network is
# unavailable too.
VERSION ?= $(shell git describe --tags --always --match 'v*' 2>/dev/null | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+-g[0-9a-f]+)?$$' | sed 's/^v//')
ifeq ($(VERSION),)
VERSION := $(shell git tag --merged HEAD --sort=-creatordate 2>/dev/null | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$$' | head -n1 | sed 's/^v//')
endif
ifeq ($(VERSION),)
VERSION := $(shell curl -fsSL --max-time 5 'https://api.github.com/repos/theycallmeloki/sandman/releases?per_page=100' 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | sed 's/.*"tag_name": *"\([^"]*\)".*/\1/' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$$' | head -n1 | sed 's/^v//')
endif
ifeq ($(VERSION),)
VERSION := 0.0.1
endif

# Worker image: `make worker-image` builds exactly the release binary
# (Dockerfile.worker stamps -X main.Version=$(VERSION)) and
# `make worker-push` pushes it. WORKER_REGISTRY defaults to the public
# DockerHub namespace the fleet pulls from; override it for another
# registry. WORKER_IMAGE is fully overridable. The k8s pin must use the
# same reference — `make release-check` enforces that.
WORKER_REGISTRY ?= docker.io/ogmiladyloki
WORKER_IMAGE ?= $(WORKER_REGISTRY)/sandman:worker-v$(VERSION)
worker-image:
	docker build -f deploy/k8s/Dockerfile.worker --build-arg VERSION=$(VERSION) -t $(WORKER_IMAGE) .

worker-push: worker-image
	docker push $(WORKER_IMAGE)

# release-check: assert the release version and the worker image pin in
# deploy/k8s (hook configmap + sync test) agree before tagging. Pass
# VERSION explicitly; the git-describe default carries a commit suffix.
release-check:
	scripts/release-check.sh $(VERSION)

clean:
	rm -f sandman
