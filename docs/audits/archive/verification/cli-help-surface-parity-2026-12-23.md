# CLI help-surface parity and command description verification

> [!NOTE]
> Archived engineering record (frozen history). This is a dated verification
> record for CLI help-surface parity and public command description coverage.
> It is historical evidence, not current product or operator documentation.
> Current CLI discovery and workflow documentation remains in
> [`cli-discoverability.md`](../../../reference/cli-discoverability.md),
> [`cli-reference.md`](../../../reference/cli-reference.md), and the
> authoritative command registry in
> [`internal/cli/command_registry_data.go`](../../../../internal/cli/command_registry_data.go).

## Provenance and environment

| Field | Value |
| --- | --- |
| Verification date | 2026-12-23 (UTC) |
| Worktree / revision | `/tmp/sandman-fifth-g193`, detached at `748f2602140a9ca30d947c828f0f854ec5791cea` |
| Changed code | `internal/cli/command_registry.go` generated-command metadata; `internal/cli/help_surface_test.go` coverage and baseline cases |
| Toolchain | Go 1.26.5 via `GOTOOLCHAIN=go1.26.5`; GNU Make; Bash; Go `CGO_ENABLED=0` |
| Command environment | `umask 022`; `SANDMAN_ADDR` and `SANDMAN_AUTH_*` unset; no Docker, Kubernetes, network, release, or live-daemon operations |

## Surfaces and properties verified

- `sandman --help`, `sandman -h`, and `sandman help` all exit 0, write nothing
  to stderr, and produce byte-identical stdout derived from the command
  registry. `sandman` with no arguments exits 2 with that same text on stderr
  and empty stdout.
- Every non-root registry command (319 entries) resolves through the real
  binary: `help <path>`, `<path> --help`, and `<path> -h` agree for non-legacy
  commands, while legacy flag-parsing verbs keep their documented intentional
  divergence (`help <verb>` generic layout versus `<verb> --help`/`-h` stdlib
  flag help).
- Every public non-generated command renders its registry description (Long
  when present, otherwise Short) and its registry usage synopsis at the start
  of `help <path>`. Registry validation also enforces a non-empty Short
  description and synopsis for every metadata entry.
- Every registry example (159 command entries) is a valid `sandman`
  invocation against the real command tree and renders verbatim under its
  command's `Examples:` section. Group summaries and examples render in root
  help.
- Cobra-generated `help` and `completion` commands and completion's shell
  verbs have non-empty descriptions; completion's registry example is
  installed on the generated command.
- `docs/reference/cli-discoverability.md` group inventory and workflow
  command tokens match the executable command list, and its relative links
  resolve.
- Retired branding is absent from all tested help surfaces and the discovery
  document.

## Finding and fix

The broad command-by-command audit found one real registry/help mismatch:
`commandExampleData` defined an example for the public `completion` command,
but `ApplyGeneratedCommandMetadata` applied only `Short` and `GroupID` to
Cobra's generated help/completion commands. The registry example therefore
never rendered in `sandman help completion` or `sandman completion --help`,
even though the real command help was otherwise parity-clean.

`ApplyGeneratedCommandMetadata` now also installs `CommandMetadata.Example` on
generated commands. `TestCLIHelpCommandExamples` was strengthened from a
representative sample to every registry example, and the baseline harness now
pins `help help`, `help completion`, and `completion --help`. New tests
`TestCLIHelpCommandDescriptionsAndSynopses` and
`TestCLIHelpGeneratedCommandsHaveDescriptionsAndExamples` cover description and
synopsis rendering for every public command and generated command family.

## Observed command results

All commands were run in the worktree above on the candidate revision. Results
are the observed outputs from this verification.

| Check | Command | Observed result |
| --- | --- | --- |
| Formatting | `gofmt -l internal/cli/command_registry.go internal/cli/help_surface_test.go` | **PASS**: no output (formatted) |
| Root help parity and example validation | `CGO_ENABLED=0 go test -count=1 . -run 'TestRoot\|TestHelp\|TestNoDivergence'` | **PASS**: `ok sandman 0.647s` |
| CLI help surface, registry, and docs inventory tests | `CGO_ENABLED=0 go test -count=1 ./internal/cli -run 'TestCLIHelp\|TestCommandRegistry\|TestApplyCommandMetadata\|TestStaticUsage'` | **PASS**: `ok sandman/internal/cli 9.907s` |
| Root byte-parity check | built binary `--help`, `help`, `-h`; SHA-256 and `cmp` | **PASS**: all three exit 0, empty stderr, identical 9,918-byte stdout (`9918e7006783b0fcf7b58bc5eeb48542bfcb088857d9563425bfc3cf36563a73`); no-args exits 2 with identical stderr |
| All public command surface audit | built binary over all 319 non-root registry entries | **PASS**: 319 parity checks, 159 example render checks, 0 problems |
| Lifecycle/state docs policy | `make check-lifecycle-docs-policy` | **PASS**: `lifecycle-docs-policy: OK` |
| Broad Go suite excluding conformance | `CGO_ENABLED=0 go test -count=1 -timeout 15m . ./client/ ./internal/...` | **PASS**: 37 packages `ok` |
| Public secret scan | `scripts/secret-scan.sh --tree` | **PASS**: `secret-scan: clean` |

## Result and residual limits

Root help parity holds across `--help`, `-h`, and `help`; every public command
has a non-empty registry description and synopsis that render in its help
surface; every defined command example renders and resolves against the real
command tree; and registry, docs inventory, and help surfaces agree. The only
mismatch found (the dropped `completion` example) is fixed and covered by the
expanded tests and baseline.

Limitations and residual boundaries:

- This is bounded CLI help and registry verification, not a full command
  behavior or end-to-end conformance run. The full `./conformance` suite was
  intentionally excluded.
- Command examples are authored coverage for 159 high-use/public commands;
  commands without an authored example still expose a non-empty Short
  description and usage synopsis, and any example that is added is checked
  against the real command tree and rendered help.
- `help` and `completion` long text and nested shell/flag surface remain
  Cobra-generated; registry Short, group, and example metadata are applied,
  while generated runtime behavior is intentionally untouched.
