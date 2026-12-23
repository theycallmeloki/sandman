# Reference examples verification (local document intelligence, data engineering, distributed GPU inference)

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for the three checked-in reference examples and their automated
> verification targets. It is historical evidence, not current product or
> operator documentation. Current example contracts remain in
> [`docs/examples/README.md`](../../../examples/README.md), each example README,
> and the example specifications linked there.

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g1910`, detached at `447db8af6bb6fd42a1591aeff905314f6e94b3e8` |
| Working tree at start | Clean |
| Working tree change | This dated verification record only |
| Host | Linux `7.3.0-1004-oem`, x86_64, 32 logical CPUs |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Python 3.14.4 |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; `CGO_ENABLED=0` for the example build; no Docker, Kubernetes, GPU, outbound service, or release operation |
| CLI under test | Fresh temporary `CGO_ENABLED=0 go build -trimpath` binary; an unrelated installed `sandman` on `PATH` was present in the host but was not used by the Make targets or direct driver runs |

## Scope and method

- Read [`docs/examples/README.md`](../../../examples/README.md), the three
  example specifications
  ([local document intelligence](../../../examples/local-document-intelligence-specification.md),
  [data engineering](../../../examples/data-engineering-example-specification.md),
  [distributed GPU inference](../../../examples/distributed-gpu-example-specification.md)),
  the three example READMEs, the `test-reference-examples` and per-example
  Make targets, and the three
  `scripts/*-example-test.sh` wrappers.
- Confirmed static wiring: `make test-reference-examples` builds one fresh
  temporary CLI, runs the three wrappers in order with `SANDMAN_BIN`, and fails
  closed on missing `python3` or build failure. The target is invoked from
  `.github/workflows/go.yml`, `scripts/release-check.sh`, and the
  `release-qualify` Make target; the per-example targets build their own fresh
  temporary CLI.
- Ran `make test-reference-examples` twice, each per-example Make target once,
  and each driver twice directly against one temporary binary to compare
  normalized summaries.
- Verified intentional-failure handling by passing a copied expected-outcomes
  manifest with one pinned content digest replaced by an all-zero SHA-256 to
  each driver via `--outcomes`; each run must fail closed, name the failed
  check, and report expected versus actual values.
- Exercised the optional data-engineering S3 declaration profile and the
  distributed GPU offline no-daemon check documented in its README.
- Checked documentation link/anchor, terminology, lifecycle docs policy, and
  the working-tree secret scan.

## Observed results

### Full target and individual targets

| Check | Command | Observed result |
| --- | --- | --- |
| All reference examples (run 1) | `make GO=go test-reference-examples` | **PASS**: `test-reference-examples: all reference examples passed`; exit 0, ~20 s |
| All reference examples (run 2) | `make GO=go test-reference-examples` | **PASS**: `test-reference-examples: all reference examples passed`; exit 0, ~17 s |
| Local document intelligence | `make GO=go test-local-document-intelligence` | **PASS**: exit 0, `schemaVersion: 1`, `ok: true` |
| Data engineering | `make GO=go test-data-engineering-example` | **PASS**: exit 0, `schemaVersion: 1`, `ok: true` |
| Distributed GPU inference | `make GO=go test-distributed-gpu-inference` | **PASS**: exit 0, `schemaVersion: 1`, `ok: true` |
| Optional S3 declaration profile | `python3 examples/data-engineering/run_example.py --sandman <temp-bin> --json --connector s3` | **PASS**: exit 0, 51 checks, `s3.requested: true`, `s3.offlineValidated: true`, `s3.verified: false` (explicitly reported unverified substitution) |
| Distributed GPU offline no-daemon check | `(cd examples/distributed-gpu-inference/fixtures && sha256sum -c SHA256SUMS)` and `python3 .../scripts/run_local.py --out <temp-dir>` | **PASS**: all eight fixture sums OK; deterministic tree/file hashes matched the README table |

Each driver summary reported all assertions passing and one schema-versioned
JSON document:

| Example | Checks | `ok` | Key observed digests matching the expected manifests and specifications |
| --- | ---: | --- | --- |
| Local document intelligence | 55 | `true` | `raw-1` tree `46fea2b5…9ccc77`; `raw-3` tree `b6049d49…8f648`; `degraded` tree `6df2a08a…3dd76c`; v1/v2 stage trees and `embed@master` v2/rollback digests; contract `document-embeddings` hash `37e15d35…e558ba`; quarantine payload `e4ebb336…bddabc` |
| Data engineering | 50 | `true` | v1 raw `74b2c678…c13ed`, curated `30bd66a4…6d7095`; schema-change raw `0b08cd7e…de6f2`; quality-failure raw `358d535d…3cd1`, quarantine payload `619f1d46…9b66` (contract fails); recovered raw `966a2c79…9d08`, curated `64d7938a…90cf5`; contract `orders-curated` hash `8c06739d…f883d` |
| Distributed GPU inference | 29 | `true` | dataset tree `4b821379…10ae`; partial inference `9fd442a8…4d44d`; complete inference `007bd645…ecc6`; aggregate tree `27843018…2561`; `results.json` `00885bf5…96a87` and `results.summary.json` `b1bdfeab…ea4479c`; GPU reason `no execution host bearing placement label "gpu" with 2 free GPUs`, no CPU fallback |

Intentional failure and recovery behavior was exercised inside every default
run and passed: local document intelligence failed `corrupt-truncated` and
`encrypted` (`corrupt_pdf`/`encrypted_pdf`) with `low-confidence-scan` failing
the quality contract, quarantined the seven-document staged payload, left
candidate/master state unchanged, and refused validation-required promotion;
data engineering failed with `schema_changed` (retryable `false`) and reset
recovered, then failed the `orders-quality` gate, quarantined five records,
reported `quality_rejected`/abandoned output/blocked promotion, and recovered;
distributed GPU inference failed `rec-05` after two attempts with seven
predictions retained, then retried only `rec-05` on pipeline update, skipped
seven carried datums, and aggregated all eight records at a passing quality
ratio of `0.125 <= 0.15`.

### Repeat determinism

Two direct driver runs per example (same temporary binary, fresh disposable
work directories and loopback ports) produced identical normalized summaries:
every check name, check outcome, content digest, tree digest, record count,
placement reason, and expected/actual assertion matched. Only explicitly
non-content identities differed across runs: ephemeral loopback ports, commit,
job, run, promotion and binding IDs, and the data-engineering connector-create
spec hash derived from the documented random ephemeral `pg-password` secret.
`connector validate` spec/identity hashes were byte-identical across runs.

### Intentional failure of the verifiers

Each copied expected-outcomes manifest with one pinned digest zeroed caused the
driver to exit `1` with a named check and expected/actual values, with no
silent skip:

| Example | Corrupted field | Observed failure |
| --- | --- | --- |
| Local document intelligence | `stages.raw-1.extract` | `FAIL: v1.tree.extract: extract raw-1 tree digest: expected '0000…0000', got '19b3f61c…07fd0'` |
| Data engineering | `states.v1.curatedTreeSha256` | `FAIL: v1.curated.tree.tree: v1 curated tree digest: expected '0000…0000', got '30bd66a4…6d7095'` |
| Distributed GPU inference | `trees.completeInference` | `FAIL: offline.tree.completeInference: run_local completeInference tree digest: expected '0000…0000', got '007bd645…ecc6'` |

### Documentation, policy, and secret checks

| Check | Command | Observed result |
| --- | --- | --- |
| Markdown links and anchors | `scripts/check-markdown-links.sh` | **PASS**: `link-check: OK: scanned 208 Markdown files, checked 5774 internal link(s) and 816 heading anchor(s)` (re-run after this record was added) |
| Terminology guard | `scripts/check-terminology.sh` | **PASS**: `terminology: OK: scanned 218 Markdown docs and 510 non-test Go product files with 24 allowlist rule(s)` (re-run after this record was added) |
| Lifecycle/state docs policy | `make GO=go check-lifecycle-docs-policy` | **PASS**: `lifecycle-docs-policy: OK` (link, terminology, state-ownership sync, registry, and lifecycle alignment guards passed) |
| Secret scan | `scripts/secret-scan.sh --tree` | **PASS**: `secret-scan: clean`, no leaks found (re-run after this record was added) |
| Generated cache cleanliness | `find examples -type d -name __pycache__` | **PASS**: no generated `__pycache__` directories; `git status --short` shows only this record |

## Findings and fixes

No functional, documentation, or automation defect was found in the three
examples, their specifications, the Make targets, or the wrapper scripts; no
code or current-documentation change was required. The only repository change
is this dated verification record.

## Hardware, network, and residual limits

- All three examples ran on the loopback process backend with host Python 3;
  no Docker image pull, container execution, Kubernetes, cloud account, external
  PostgreSQL/S3 service, or outbound network service was used. The optional S3
  declaration is validated offline only and reported `verified: false`; the
  PostgreSQL profile is the executed data-engineering scenario.
- No GPU hardware, driver, or `nvidia-smi` was used. GPU profiles validated
  declarations and deterministic unplaceable/no-fallback behavior only; no GPU
  kernel ran and no placement occurred.
- Resource requests (CPU, memory, disk, GPU) are accepted and recorded but not
  enforced by the process backend.
- The deterministic OCR, embedding, and classifier oracles are fixtures, not
  production model-quality or container-runtime claims.
- Windows-native hosts were not tested; the examples target Linux/macOS POSIX
  hosts. The missing-`python3` fail-closed branch and port-conflict failure
  path were inspected in the Make targets/wrappers but not simulated by
  removing `python3` or occupying ports during this run.
