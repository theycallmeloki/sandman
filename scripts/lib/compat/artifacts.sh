#!/usr/bin/env bash
# Release artifact retrieval and verification for scripts/compat-matrix.sh.
#
# Owns pinned fixture readers, download/cache, double digest verification
# (published checksum and pinned fixture), asset lifecycle fragments, and
# fail-closed lifecycle result emission. Sourced by the harness; defines
# functions and asset fragment state only (no traps/options).
ASSET_FILES=()
ASSET_INDEX=0

# ---- release fixture helpers (offline selection + acquisition) ------------

fixture_expected_sha() { # file tag platform
  local f=$1 tag=$2 plat=$3
  [ -f "$f" ] || return 1
  grep -Eq '"format"[[:space:]]*:[[:space:]]*"sandman-release-fixture"' "$f" || return 1
  grep -Eq '"version"[[:space:]]*:[[:space:]]*1([[:space:]]*,|[[:space:]]*$)' "$f" || return 1
  grep -Eq "\"tag\"[[:space:]]*:[[:space:]]*\"${tag}\"" "$f" || return 1
  awk -v plat="$plat" '
    $0 ~ ("^[[:space:]]*\"" plat "\"[[:space:]]*:[[:space:]]*\\{") { inblock=1; next }
    inblock && /"sha256"[[:space:]]*:/ {
      if (match($0, /"[0-9a-f]{64}"/)) { print substr($0, RSTART+1, RLENGTH-2); exit }
    }
    inblock && /^[[:space:]]*}/ { inblock=0 }
  ' "$f"
}

fixture_version_number() {
  sed -n 's/.*"versionNumber"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$1" | head -n 1
}


# ---- release fixtures/download/verify ------------------------------------

record_asset() {
  # role tag asset url checksum_url cache_hit downloaded checksum_sha fixture_sha
  # computed checksum_ok fixture_ok status error
  local role=$1 tag=$2 asset=$3 url=$4 checksum_url=$5 cache_hit=$6 downloaded=$7
  local checksum_sha=$8 fixture_sha=$9 computed=${10} checksum_ok=${11} fixture_ok=${12} status=${13} err=${14}
  local frag
  frag="$WORK/results/assets/$(printf '%03d' "$ASSET_INDEX")-${role}.json"
  ASSET_INDEX=$((ASSET_INDEX + 1))
  {
    printf '{"role":"%s","tag":"%s","asset":"%s","url":"%s","checksumUrl":"%s","cacheHit":%s,"downloaded":%s,"sha256":"%s","checksumSha256":"%s","fixtureSha256":"%s","computedSha256":"%s","checksumVerified":%s,"fixtureVerified":%s,"status":"%s"' \
      "$role" "$tag" "$asset" "$(json_escape "$url")" "$(json_escape "$checksum_url")" \
      "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$(json_escape "$fixture_sha")" "$computed" \
      "$checksum_ok" "$fixture_ok" "$status"
    if [ -n "$err" ]; then
      printf ',"error":"%s"' "$(json_escape "$err")"
    fi
    printf '}\n'
  } > "$frag"
  ASSET_FILES+=("$frag")
}

fail_lifecycle() {
  local msg=$1
  LIFECYCLE_ERROR=$msg
  log "ERROR: $msg"
  write_results "fail" "$msg" || true
  exit 1
}

download_file() { # url dest stderr_file
  local url=$1 dest=$2 errfile=$3
  local timeout=${DOWNLOAD_TIMEOUT_SECONDS:-300}
  curl -fsSL --retry 3 --retry-delay 1 --connect-timeout 20 --max-time "$timeout" -o "$dest" "$url" 2>"$errfile"
}

acquire_release() { # role tag -> sets PREV_BIN/CURR_BIN
  local role=$1 tag=$2 version=${2#v}
  local fixture="$FIXTURES_DIR/release-${tag}.json"
  local asset="sandman-${PLATFORM}"
  local checksum_asset="${asset}.sha256"
  local url="${RELEASE_BASE_URL}/${tag}/${asset}"
  local checksum_url="${RELEASE_BASE_URL}/${tag}/${checksum_asset}"
  local fixture_sha="" fixture_error="" fixture_version=""
  if [ -f "$fixture" ]; then
    fixture_version=$(fixture_version_number "$fixture")
    fixture_sha=$(fixture_expected_sha "$fixture" "$tag" "$PLATFORM" || true)
    if [ -n "$fixture_version" ] && [ "$fixture_version" != "$version" ]; then
      fixture_error="fixture $fixture versionNumber=$fixture_version does not match tag $tag"
    elif [ -z "$fixture_sha" ]; then
      fixture_error="fixture $fixture has no valid sha256 for platform $PLATFORM"
    fi
  else
    fixture_error="missing release fixture: $fixture"
  fi
  if [ -n "$fixture_error" ]; then
    record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" false false "" "$fixture_sha" "" false false "fail" "$fixture_error"
    fail_lifecycle "$fixture_error"
  fi

  local asset_dir
  if [ -n "$CACHE_DIR" ]; then
    asset_dir="${CACHE_DIR}/${tag}"
  else
    asset_dir="${WORK}/assets/${tag}"
  fi
  mkdir -p "$asset_dir"
  local dest="${asset_dir}/${asset}"
  local chk="${asset_dir}/${checksum_asset}"
  local cache_hit=false downloaded=false

  if [ -f "$dest" ] && [ -f "$chk" ]; then
    cache_hit=true
    log "${role} ${tag}: using cached ${asset} (reverifying)"
  else
    downloaded=true
    log "${role} ${tag}: downloading ${asset}"
    local tmp="${dest}.tmp.$$" tmperr="${WORK}/logs/download-${role}.err"
    if ! download_file "$url" "$tmp" "$tmperr"; then
      local derr
      derr=$(cat "$tmperr" 2>/dev/null || true)
      rm -f "$tmp"
      record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "" "$fixture_sha" "" false false "fail" "download failed: $derr"
      fail_lifecycle "download failed for ${tag}/${asset}: $derr"
    fi
    mv "$tmp" "$dest"
    local chktmp="${chk}.tmp.$$"
    if ! download_file "$checksum_url" "$chktmp" "$tmperr"; then
      local cerr
      cerr=$(cat "$tmperr" 2>/dev/null || true)
      rm -f "$chktmp"
      record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "" "$fixture_sha" "" false false "fail" "checksum download failed: $cerr"
      fail_lifecycle "checksum download failed for ${tag}/${checksum_asset}: $cerr"
    fi
    mv "$chktmp" "$chk"
  fi

  local checksum_sha="" checksum_label=""
  read -r checksum_sha checksum_label < "$chk" || true
  local computed
  computed=$(sha256_file "$dest")
  local checksum_ok=false fixture_ok=false error=""

  case "$checksum_sha" in
    *[!0-9a-f]*) error="malformed checksum file ${chk}: expected lowercase 64-hex sha256" ;;
  esac
  if [ -z "$error" ] && [ "${#checksum_sha}" -ne 64 ]; then
    error="malformed checksum file ${chk}: expected 64-hex sha256"
  fi
  if [ -z "$error" ]; then
    checksum_label=${checksum_label#\*}
    checksum_label=${checksum_label##*/}
    if [ "$checksum_label" != "$asset" ]; then
      error="checksum file labels '${checksum_label}', want '${asset}'"
    elif [ "$computed" != "$checksum_sha" ]; then
      error="sha256 mismatch for ${asset}: computed ${computed}, checksum file ${checksum_sha}"
    else
      checksum_ok=true
    fi
  fi
  if [ -z "$error" ]; then
    if [ "$computed" != "$fixture_sha" ]; then
      error="sha256 mismatch for ${asset}: computed ${computed}, pinned fixture ${fixture_sha}"
    else
      fixture_ok=true
    fi
  fi
  if [ -n "$error" ]; then
    record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$computed" "$checksum_ok" "$fixture_ok" "fail" "$error"
    fail_lifecycle "$error"
  fi
  chmod +x "$dest" 2>/dev/null || fail_lifecycle "failed to mark ${dest} executable"

  record_asset "$role" "$tag" "$asset" "$url" "$checksum_url" "$cache_hit" "$downloaded" "$checksum_sha" "$fixture_sha" "$computed" "$checksum_ok" "$fixture_ok" "pass" ""
  log "${role} ${tag}: verified ${asset} (${computed})"
  if [ "$role" = "previous" ]; then PREV_BIN=$dest; else CURR_BIN=$dest; fi
}
