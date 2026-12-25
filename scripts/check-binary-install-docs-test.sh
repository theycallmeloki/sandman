#!/usr/bin/env bash
# Deterministic self-test for scripts/check-binary-install-docs.sh.
#
# Runs the checker against the repository, against a semantically equivalent
# shell installation snippet (renamed temporary directory and equivalent
# command spelling), and against fixture copies with release platform, asset
# naming, checksum, URL, and platform-metadata drift, asserting each drift
# fails with the expected diagnostic.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHECKER="$ROOT/scripts/check-binary-install-docs.sh"
[ -f "$CHECKER" ] || { echo "binary-install-docs-test: checker is missing: $CHECKER" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-binary-install-docs-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

FILES=(
  README.md
  docs/getting-started/installation.md
  .github/workflows/release.yml
  update.go
  Makefile
  go.mod
  deploy/sandman.service
  deploy/sandman-worker.service
  deploy/sandman.plist
  deploy/sandman-worker.plist
  internal/templates/templates.go
  internal/cli/dev.go
  internal/cli/command_registry_data.go
)

fresh() {
  local dest="$1"
  rm -rf "$dest"
  mkdir -p "$dest"
  local f
  for f in "${FILES[@]}"; do
    mkdir -p "$dest/$(dirname "$f")"
    cp "$ROOT/$f" "$dest/$f"
  done
}

replace_file() {
  local file="$1" old="$2" new="$3"
  OLD="$old" NEW="$new" perl -0pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/g' "$file"
  if ! grep -Fq -- "$new" "$file"; then
    echo "binary-install-docs-test: fixture mutation did not apply to $file: $old" >&2
    exit 1
  fi
}

# Positive: the repository itself satisfies every rule.
if ! "$CHECKER" --root "$ROOT" >"$tmp/positive.out" 2>"$tmp/positive.err"; then
  echo "binary-install-docs-test: checker failed on repository docs" >&2
  cat "$tmp/positive.err" >&2
  exit 1
fi

# Positive: a semantically equivalent shell implementation with a renamed
# temporary directory and equivalent flags still satisfies the metadata-only
# checker.
fixture="$tmp/equivalent"
fresh "$fixture"
for file in README.md docs/getting-started/installation.md; do
  replace_file "$fixture/$file" 'tmp="$(mktemp -d' 'download_dir="$(mktemp -d'
  replace_file "$fixture/$file" '"$tmp' '"$download_dir'
  replace_file "$fixture/$file" 'curl -fsSL' 'curl --fail --silent --show-error --location'
  replace_file "$fixture/$file" 'sha256sum -c' 'sha256sum --check'
done
# Semantically equivalent prose (different wording for version selection and
# checksum contents, and a different explanation of download failures) still
# satisfies the metadata-only checker.
replace_file "$fixture/docs/getting-started/installation.md" 'Releases page' 'releases list'
replace_file "$fixture/docs/getting-started/installation.md" \
  'Each `.sha256` file contains the SHA-256 digest of the bare asset filename, so' \
  'Every checksum file records the digest for its bare asset filename, so'
replace_file "$fixture/README.md" 'fresh temporary directory' 'fresh temporary directory. Each URL downloads separately'
if ! "$CHECKER" --root "$fixture" >"$tmp/equivalent.out" 2>"$tmp/equivalent.err"; then
  echo "binary-install-docs-test: semantic-equivalent shell fixture unexpectedly failed" >&2
  cat "$tmp/equivalent.err" >&2
  exit 1
fi

# Negative fixture cases: each mutates one documented contract.
# Format: name|file|old|new|expected stderr fragment
cases=(
  'readme asset drift|README.md|sandman-linux-amd64|sandman-linux-x64|README.md:'
  'readme base url drift|README.md|github.com/theycallmeloki/sandman|github.com/example/sandman|README.md: Installation section missing (release download base URL)'
  'readme checksum metadata drift|README.md|.sha256|.sha|release checksum asset'
  'install table checksum drift|docs/getting-started/installation.md|`sandman-linux-arm64.sha256`|`sandman-linux-arm64.sha256sum`|docs/getting-started/installation.md: missing expected pattern (asset table row for sandman-linux-arm64)'
  'install base url drift|docs/getting-started/installation.md|github.com/theycallmeloki/sandman|github.com/example/sandman|release download base URL'
  'install go version drift|docs/getting-started/installation.md|Go 1.26.5|Go 1.25.0|Go version'
  'install launchd path drift|docs/getting-started/installation.md|~/Library/LaunchAgents|~/.config/LaunchAgents|launchd agents directory'
  'readme go version drift|README.md|Go 1.26.5|Go 1.25.0|Go version'
  'workflow platform drift|.github/workflows/release.yml|"linux arm64"|"linux riscv64"|asset table row for sandman-linux-riscv64'
  'workflow platform loop drift|.github/workflows/release.yml|"linux amd64" "linux arm64" "darwin amd64" "darwin arm64"|"linux amd64" "linux arm64"|expected at least four release platforms'
  'workflow checksum drift|.github/workflows/release.yml|sha256sum sandman-$1-$2 > sandman-$1-$2.sha256|sha256sum sandman-$1-$2 > checksum-$1-$2.txt|release checksum records bare filename'
  'makefile asset naming drift|Makefile|asset="sandman-$$os-$$goarch"|asset="sandman-$$goarch-$$os"|Makefile: missing expected text (install-release asset naming)'
  'makefile launchd output drift|Makefile|dev.sandman.daemon.plist|dev.sandman.control.plist|Makefile: missing expected text (daemon plist output name)'
  'updater owner drift|update.go|updateOwner = "theycallmeloki"|updateOwner = "someoneelse"|release download base URL'
  'updater asset naming drift|update.go|"sandman-" + goos + "-" + goarch|"sandman-" + goarch + "-" + goos|update.go: missing expected text (updater asset naming)'
  'updater checksum asset naming drift|update.go|runtime.GOARCH+".sha256"|runtime.GOARCH+".sum"|update.go: missing expected text (updater checksum asset naming)'
  'guide sdk release guidance drift|docs/getting-started/installation.md|sdk-v*|sdk-*|version selection guidance'
)

failed=0
for entry in "${cases[@]}"; do
  IFS='|' read -r name file old new want <<<"$entry"
  fixture="$tmp/case"
  fresh "$fixture"
  replace_file "$fixture/$file" "$old" "$new"
  if "$CHECKER" --root "$fixture" >"$tmp/out" 2>"$tmp/err"; then
    echo "binary-install-docs-test: case '$name' unexpectedly passed" >&2
    failed=1
    continue
  fi
  if ! grep -Fq -- "$want" "$tmp/err"; then
    echo "binary-install-docs-test: case '$name' diagnostic mismatch; expected '$want', got:" >&2
    cat "$tmp/err" >&2
    failed=1
  fi
done

# Missing required file is a usage error (exit 2), not a doc drift.
fixture="$tmp/case"
fresh "$fixture"
rm -f "$fixture/README.md"
set +e
"$CHECKER" --root "$fixture" >"$tmp/out" 2>"$tmp/err"
status=$?
set -e
if [ "$status" -ne 2 ] || ! grep -Fq 'missing required file: README.md' "$tmp/err"; then
  echo "binary-install-docs-test: missing README.md should exit 2 with a diagnostic, got status $status" >&2
  cat "$tmp/err" >&2
  failed=1
fi

if [ "$failed" -ne 0 ]; then
  exit 1
fi
printf 'binary install docs checker: %d drift cases rejected\n' "${#cases[@]}"
