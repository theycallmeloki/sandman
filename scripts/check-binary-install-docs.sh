#!/usr/bin/env bash
# Verify the documented binary download and checksum instructions against the
# repository's release metadata: the release workflow's platform matrix and
# asset/checksum layout, the updater's release owner/repo and asset naming,
# and `make install-release`'s fetch/verify/install steps. Also checks the
# documented install paths, example pipeline steps, and platform prerequisites
# against the Makefile, go.mod, deploy units, templates, and CLI flags.
#
# Static, offline, and bounded: reads a fixed set of files; no network, Docker,
# or Go toolchain. Diagnostics use file: rule form.
#
# Usage: scripts/check-binary-install-docs.sh [--root DIR]
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --root)
      [ "$#" -ge 2 ] || { echo "check-binary-install-docs: --root requires a directory" >&2; exit 2; }
      root="$(cd "$2" && pwd)"
      shift 2
      ;;
    --root=*)
      root="$(cd "${1#--root=}" && pwd)"
      shift
      ;;
    -h|--help)
      sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "check-binary-install-docs: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

readme="README.md"
install_doc="docs/getting-started/installation.md"
workflow=".github/workflows/release.yml"
updater="update.go"
makefile="Makefile"
gomod="go.mod"

for f in "$readme" "$install_doc" "$workflow" "$updater" "$makefile" "$gomod"; do
  [ -f "$root/$f" ] || { echo "check-binary-install-docs: missing required file: $f" >&2; exit 2; }
done

fail=0
err() {
  printf '%s: %s\n' "$1" "$2" >&2
  fail=1
}

# has_fixed FILE LITERAL rule-name
has_fixed() {
  local file="$1" needle="$2" rule="$3" content
  content="$(cat "$root/$file")"
  case "$content" in
    *"$needle"*) ;;
    *) err "$file" "missing expected text ($rule): $needle" ;;
  esac
}

# has_regex FILE REGEX rule-name
has_regex() {
  local file="$1" re="$2" rule="$3"
  grep -Eq -- "$re" "$root/$file" || err "$file" "missing expected pattern ($rule): $re"
}

# ---- release metadata: platform matrix and asset/checksum naming ----
platforms_raw="$(sed -n 's/.*for target in \(.*\); do.*/\1/p' "$root/$workflow" | head -n 1)"
[ -n "$platforms_raw" ] || { echo "check-binary-install-docs: cannot find release build platform loop in $workflow" >&2; exit 2; }

expected_assets=()
while IFS= read -r pair; do
  [ -n "$pair" ] || continue
  os="${pair%% *}"
  arch="${pair##* }"
  [ "$os" != "$pair" ] || { echo "check-binary-install-docs: malformed platform entry in $workflow: $pair" >&2; exit 2; }
  expected_assets+=("sandman-$os-$arch")
done < <(printf '%s\n' "$platforms_raw" | grep -oE '"[^"]+"' | tr -d '"')

[ "${#expected_assets[@]}" -ge 4 ] || {
  echo "check-binary-install-docs: expected at least four release platforms in $workflow, found ${#expected_assets[@]}" >&2
  exit 2
}

# The release workflow must build and checksum each platform named above,
# with the checksum file recording the bare filename.
has_fixed "$workflow" 'GOOS=$1 GOARCH=$2 CGO_ENABLED=0 go build' "release build uses matrix os/arch"
has_fixed "$workflow" '-o dist/sandman-$1-$2 .' "release asset name"
has_fixed "$workflow" '(cd dist && sha256sum sandman-$1-$2 > sandman-$1-$2.sha256)' "release checksum records bare filename"

owner="$(sed -n 's/^[[:space:]]*updateOwner[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$root/$updater" | head -n 1)"
repo="$(sed -n 's/^[[:space:]]*updateRepo[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' "$root/$updater" | head -n 1)"
[ -n "$owner" ] && [ -n "$repo" ] || { echo "check-binary-install-docs: cannot read updateOwner/updateRepo from $updater" >&2; exit 2; }
base_url="https://github.com/$owner/$repo/releases/download/v\$VERSION"

has_fixed "$updater" '"sandman-" + goos + "-" + goarch' "updater asset naming"
has_fixed "$updater" 'runtime.GOARCH+".sha256"' "updater checksum asset naming"

# ---- Makefile install-release must match the same URL, naming, and verification ----
has_fixed "$makefile" 'asset="sandman-$$os-$$goarch"' "install-release asset naming"
has_fixed "$makefile" "base=\"https://github.com/$owner/$repo/releases/download/v\$(VERSION)\"" "install-release release URL"
has_fixed "$makefile" 'sha256sum -c "$$asset.sha256"' "install-release sha256sum verification"
has_fixed "$makefile" 'shasum -a 256 -c "$$asset.sha256"' "install-release shasum fallback"
has_fixed "$makefile" 'install -m 0755 "$$tmp/$$asset" sandman' "install-release install step"
has_fixed "$makefile" 'install-release: release-fetch do-install' "install-release target"

go_version="$(sed -n 's/^go \([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' "$root/$gomod" | head -n 1)"
[ -n "$go_version" ] || { echo "check-binary-install-docs: cannot read go version from $gomod" >&2; exit 2; }

# Example install paths and environment the docs promise.
local_bin_install='mkdir -p "$HOME/.local/bin"'
local_bin_target='install -m 0755 "$asset" "$HOME/.local/bin/sandman"'
path_export='export PATH="$HOME/.local/bin:$PATH"'
version_cmd='sandman version'
init_cmd='sandman init python-etl python-etl-demo'
validate_cmd='sandman validate sandman.yaml'
dev_cmd='sandman dev --once'

# Verify source prerequisites and the example template/CLI actually exist.
has_fixed "$makefile" 'CGO_ENABLED=0 $(GO) build' "make build produces static binary"
has_regex "internal/templates/templates.go" '"python-etl"' "documented example template exists"
has_regex "internal/cli/dev.go" 'BoolVar\(&once, "once"' "documented dev --once flag exists"
has_regex "internal/cli/command_registry_data.go" 'Path: "version"' "documented version command exists"

# ---- README installation section ----
readme_install="$(awk '/^## Installation$/{f=1;next} /^## /{f=0} f' "$root/$readme")"
if [ -z "$readme_install" ]; then
  err "$readme" "missing '## Installation' section"
fi

check_readme_text() {
  local needle="$1" rule="$2"
  case "$readme_install" in
    *"$needle"*) ;;
    *) err "$readme" "Installation section missing ($rule): $needle" ;;
  esac
}

for asset in "${expected_assets[@]}"; do
  check_readme_text "$asset" "release asset"
done
check_readme_text '.sha256' "release checksum asset"
check_readme_text "$base_url" "release download base URL"
check_readme_text '$base/$asset.sha256' "release checksum download"
check_readme_text 'curl -fsSLO "$base/$asset" "$base/$asset.sha256"' "download binary and checksum"
check_readme_text 'sha256sum -c "$asset.sha256" || shasum -a 256 -c "$asset.sha256"' "checksum verification"
check_readme_text "$local_bin_install && $local_bin_target" "local bin install"
check_readme_text "$path_export" "PATH export"
check_readme_text "$init_cmd && cd python-etl-demo" "example init"
check_readme_text "$validate_cmd && $dev_cmd" "example validate/dev"
check_readme_text "Go $go_version" "source build Go version"
check_readme_text 'make build' "source build make target"
check_readme_text 'CGO_ENABLED=0 go build -o sandman .' "source build fallback"

# ---- installation.md ----
for asset in "${expected_assets[@]}"; do
  has_regex "$install_doc" "\| [^|]+ \| \`$asset\` \| \`$asset\.sha256\` \|" "asset table row for $asset"
  has_fixed "$install_doc" "\`$asset\`" "asset mention ($asset)"
  has_fixed "$install_doc" "\`$asset.sha256\`" "checksum mention ($asset)"
done
has_fixed "$install_doc" 'Each `.sha256` file contains the SHA-256 digest of the bare asset filename' "checksum file contents"
has_fixed "$install_doc" "$base_url" "release download base URL"
has_fixed "$install_doc" '$base/$asset.sha256' "release checksum download"
has_fixed "$install_doc" 'curl -fsSLO "$base/$asset" "$base/$asset.sha256"' "download binary and checksum"
has_fixed "$install_doc" 'sha256sum -c "$asset.sha256" || shasum -a 256 -c "$asset.sha256"' "checksum verification"
has_fixed "$install_doc" "$local_bin_install" "local bin directory"
has_fixed "$install_doc" "$local_bin_target" "local bin install"
has_fixed "$install_doc" "$path_export" "PATH export"
has_fixed "$install_doc" "$version_cmd" "version check"
has_fixed "$install_doc" 'sudo install -m 0755 "$asset" /usr/local/bin/sandman' "system-wide install"
has_fixed "$install_doc" "$init_cmd" "example init"
has_fixed "$install_doc" "$validate_cmd" "example validate"
has_fixed "$install_doc" "$dev_cmd" "example dev"
has_fixed "$install_doc" "Go $go_version" "source build Go version"
has_fixed "$install_doc" 'make build' "source build make target"
has_fixed "$install_doc" 'CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o sandman .' "source build fallback"
has_fixed "$install_doc" 'sudo make install' "service install from source"
has_fixed "$install_doc" 'sudo make install-release VERSION=x.y.z' "service install release"
has_fixed "$install_doc" 'make install-release VERSION=x.y.z daemon' "macOS launchd install release"
has_fixed "$install_doc" 'dev.sandman.daemon.plist' "macOS daemon launchd label"
has_fixed "$install_doc" 'dev.sandman.worker.plist' "macOS worker launchd label"
has_fixed "$install_doc" '`sandman.service`, `sandman-worker.service`' "systemd unit names"

# macOS install paths must match the Makefile defaults.
has_fixed "$makefile" 'LAUNCH_AGENTS ?= $(HOME)/Library/LaunchAgents' "launchd agents directory"
has_fixed "$install_doc" '~/Library/LaunchAgents' "launchd agents directory"
has_fixed "$makefile" 'deploy/sandman.plist > $(LAUNCH_AGENTS)/dev.sandman.daemon.plist' "daemon plist output name"
has_fixed "$makefile" 'deploy/sandman-worker.plist > $(LAUNCH_AGENTS)/dev.sandman.worker.plist' "worker plist output name"
for unit in deploy/sandman.service deploy/sandman-worker.service deploy/sandman.plist deploy/sandman-worker.plist; do
  [ -f "$root/$unit" ] || err "$unit" "unit referenced by docs is missing"
done

# Every concrete asset name in the docs must belong to the release matrix.
while IFS= read -r named; do
  [ -n "$named" ] || continue
  known=0
  for asset in "${expected_assets[@]}"; do
    [ "$named" = "$asset" ] && known=1 && break
  done
  [ "$known" -eq 1 ] || err "$install_doc" "documented asset not built by release workflow: $named"
done < <(grep -hoE 'sandman-(linux|darwin)-[a-z0-9]+' "$root/$readme" "$root/$install_doc" | sort -u)

if [ "$fail" -ne 0 ]; then
  exit 1
fi
printf 'binary install docs match release metadata (%d platforms)\n' "${#expected_assets[@]}"
