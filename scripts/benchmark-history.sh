#!/usr/bin/env bash
# Record benchmark baseline history entries and compare captured metrics
# against release baselines with explicit tolerances and existing budgets.
#
# Usage:
#   scripts/benchmark-history.sh record  [options]
#   scripts/benchmark-history.sh compare [options]
#   scripts/benchmark-history.sh report  [options]
#
# Modes:
#   record   Copy captured benchmark JSONL into a provenance-bearing history
#            entry under testdata/benchmarks/history/ (or --history-dir).
#   compare  Compare current JSONL metrics with a baseline history entry using
#            percentage tolerances, fixture checks, and optional absolute
#            budget configs via scripts/check-benchmark-budgets. Exits nonzero
#            on regressions, fixture mismatches, or budget failures.
#   report   Render a deterministic Markdown inventory/provenance/baseline
#            report for stored history entries (optionally to --output).
#
# Run `scripts/benchmark-history.sh <mode> --help` for mode flags. See
# docs/contributing/benchmark-history.md for provenance, tolerance, and missing-metric
# semantics. No network or benchmark execution is performed by this script.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

if [ -d "${HOME}/.local/bin" ]; then
  PATH="${HOME}/.local/bin:${PATH}"
  export PATH
fi
: "${GOTOOLCHAIN:=go1.26.5}"
export GOTOOLCHAIN

DEFAULT_HISTORY_DIR="testdata/benchmarks/history"

WORK=""
cleanup() {
  if [ -n "$WORK" ] && [ -d "$WORK" ]; then
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

err() {
  printf 'benchmark-history: %s\n' "$*" >&2
}

die() {
  err "$*"
  exit 2
}

usage() {
  cat <<'EOF'
Usage:
  scripts/benchmark-history.sh record  --release R --commit C --metrics FILE [...] [options]
  scripts/benchmark-history.sh compare --current FILE [...] [--baseline ENTRY] [options]
  scripts/benchmark-history.sh report  [--entry ENTRY|all] [--output FILE]

Modes:
  record   Record a provenance-bearing baseline history entry. Inputs are
           copied byte-for-byte (JSONL lines concatenated in argument order)
           to <entry>/metrics.jsonl with provenance.env.
  compare  Compare current JSONL metrics against a stored baseline entry.
           Checks performance/resource regressions using explicit tolerances,
           fails on fixture/invariant mismatches, and optionally evaluates
           existing budget configs with scripts/check-benchmark-budgets.
           Exits 0 pass, 1 regression/budget/missing failure, 2 usage/input error.
  report   Render Markdown provenance, inventory, and baseline metric tables
           for stored history entries. Deterministic (no generated timestamp).

Common options:
  --history-dir DIR   History root (default testdata/benchmarks/history)
  -h, --help          Show this help (per-mode help via `<mode> --help`)

Run one of:
  scripts/benchmark-history.sh record --help
  scripts/benchmark-history.sh compare --help
  scripts/benchmark-history.sh report --help
EOF
}

usage_record() {
  cat <<'EOF'
Usage: scripts/benchmark-history.sh record --release R --commit C --metrics FILE [...] [options]

Copies captured JSONL metrics into a history entry with provenance. Existing
entries are never overwritten without --force.

Required:
  --release R          Release label (for example v0.3.29)
  --commit C           Base commit hash (7-40 hex chars; full hash recommended)
  --metrics FILE       Captured JSONL metrics; repeatable, concatenated into
                       one metrics.jsonl artifact in argument order

Options:
  --profile NAME       Budget/profile name (smoke, full, ...); default: the
                       uniform "mode" of the metrics records (mixed modes
                       require explicit --profile)
  --label NAME         Artifact label (default: --profile); use a distinct
                       label such as override-retention-100k for non-canonical
                       captures. Entries are only auto-selected as release
                       baselines when label == profile.
  --entry ID           Entry directory name (default RELEASE-SHORTCOMMIT-LABEL)
  --history-dir DIR    History root (default testdata/benchmarks/history)
  --captured-at TEXT   Capture time/source window (default: min..max
                       recordedAt timestamps from the metrics records)
  --source PATH        Provenance source path; repeatable. Default: the
                       --metrics paths in argument order.
  --host TEXT          Capture host description (default: hostname/uname/cpus)
  --toolchain TEXT     Tool/version description (default: GOTOOLCHAIN + go version)
  --purpose TEXT       Capture purpose (default: benchmark baseline capture)
  --caveat TEXT        Provenance caveat; repeatable
  --force              Replace an existing entry directory of the same name
  -h, --help           Show this help
EOF
}

usage_compare() {
  cat <<'EOF'
Usage: scripts/benchmark-history.sh compare --current FILE [...] [options]

Compares current JSONL metrics against a stored baseline history entry and
optionally evaluates one or more existing budget configs with
scripts/check-benchmark-budgets.

Metrics are compared by benchmark, using the median across multiple records
for each metric. Performance/resource metrics are lower-is-better unless they
match higher-is-better patterns (throughput_*, files_per_second, archive_mb_s,
correct_*, resolved_deliveries, pruned_jobs, small_done_before_large_end).
Fixture/invariant metrics (jobs, requests, items, revisions, publishers,
clients, files, transfers, etc.) must match the baseline exactly.

Options:
  --current FILE           Current captured JSONL metrics; repeatable
  --baseline SPEC          History entry id, entry path, release label, or
                           "latest" (default: latest canonical entry for the
                           profile, selected by captured_at then entry id)
  --history-dir DIR        History root (default testdata/benchmarks/history)
  --profile NAME           Profile/mode filter (default: uniform mode of the
                           current metrics; mixed modes require --profile)
  --config FILE            Existing budget config (scripts/benchmark-budgets/
                           {smoke,full,qualification}.yaml or custom); repeatable. Evaluated
                           with scripts/check-benchmark-budgets against the
                           current metrics.
  --fail-soft              Pass --fail-soft to the budget checker (soft budget
                           warnings become failures)
  --tolerance-pct N        Default regression tolerance percent (default 25)
  --tolerance SPEC=PCT     Override tolerance for BENCHMARK.METRIC, BENCHMARK.*,
                           or *; repeatable, last match wins
  --tolerances FILE        Tolerance file with lines PATTERN=PCT (# comments);
                           read before --tolerance overrides
  --ignore-metric SPEC     Skip a metric: METRIC, BENCHMARK.METRIC, or
                           BENCHMARK.*; repeatable
  --fail-missing           Treat baseline benchmarks/metrics absent from the
                           current capture as failures instead of warnings
  --report FILE            Write the complete comparison report to FILE as
                           well as stdout
  -h, --help               Show this help

Exit codes:
  0  all history comparisons and budget checks passed
  1  regression, fixture mismatch, budget failure, or missing with --fail-missing
  2  usage, input, baseline, artifact, or config error
EOF
}

usage_report() {
  cat <<'EOF'
Usage: scripts/benchmark-history.sh report [options]

Renders a deterministic Markdown report with entry inventory, provenance
(release, commit, capture time/source, host, toolchain, purpose, caveats),
artifact checksums, and baseline metric tables.

Options:
  --history-dir DIR    History root (default testdata/benchmarks/history)
  --entry SPEC         Entry id, release label, or "all" (default: all)
  --output FILE        Write the report to FILE as well as stdout
  -h, --help           Show this help
EOF
}

# emit_tsv TAG FILE... prints TSV rows:
#   TAG <TAB> benchmark <TAB> mode <TAB> recordedAt <TAB> metric <TAB> value
# and validates the flat metrics JSONL schema, failing with file:line context.
emit_tsv() {
  local tag="$1"
  shift
  awk -v tag="$tag" '
    function fail(msg) {
      printf "benchmark-history: %s:%d: %s\n", FILENAME, FNR, msg > "/dev/stderr"
      bad = 1
      exit 2
    }
    function strfield(line, key,   pat, tok) {
      pat = "\"" key "\"[[:space:]]*:[[:space:]]*\"[^\"]*\""
      if (match(line, pat)) {
        tok = substr(line, RSTART, RLENGTH)
        sub(/^.*:[[:space:]]*"/, "", tok)
        sub(/"$/, "", tok)
        return tok
      }
      return ""
    }
    {
      line = $0
      sub(/\r$/, "", line)
      sub(/[[:space:]]+$/, "", line)
      if (line ~ /^[[:space:]]*$/) next
      if (line !~ /\}$/) fail("malformed JSON line: missing closing brace")
      if (!match(line, /"schemaVersion"[[:space:]]*:[[:space:]]*1([[:space:]]*[,}]|$)/)) {
        fail("schemaVersion must be 1")
      }
      bench = strfield(line, "benchmark")
      if (bench == "") fail("benchmark name is required")
      mode = strfield(line, "mode")
      if (mode == "") fail("mode is required")
      rec = strfield(line, "recordedAt")
      if (rec == "") fail("recordedAt is required")
      pos = index(line, "\"metrics\"")
      if (pos == 0 || !match(substr(line, pos), /"metrics"[[:space:]]*:[[:space:]]*\{/)) {
        fail("metrics object is required")
      }
      rest = substr(line, pos + RSTART - 1 + RLENGTH)
      n = 0
      while (match(rest, /"[^"]+"[[:space:]]*:[[:space:]]*[^,}[:space:]]+/)) {
        tok = substr(rest, RSTART, RLENGTH)
        rest = substr(rest, RSTART + RLENGTH)
        colon = index(tok, ":")
        key = substr(tok, 1, colon - 1)
        sub(/^[[:space:]]*"/, "", key)
        sub(/"[[:space:]]*$/, "", key)
        val = substr(tok, colon + 1)
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", val)
        if (val ~ /^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?$/) {
          printf "%s\t%s\t%s\t%s\t%s\t%s\n", tag, bench, mode, rec, key, val
          n++
          seen = 1
        }
      }
      if (n == 0) fail("metrics object has no numeric metrics")
    }
    END {
      if (bad) exit 2
      if (!seen) {
        printf "benchmark-history: no benchmark metric records found\n" > "/dev/stderr"
        exit 2
      }
    }
  ' "$@"
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    die "sha256sum or shasum is required"
  fi
}

is_uint_or_decimal() {
  case "$1" in
    ''|*[!0-9.]*|*.*.*|.*|*.) return 1 ;;
    *) return 0 ;;
  esac
}

validate_no_newline() {
  local label="$1" value="$2"
  case "$value" in
    *$'\n'*|*$'\r'*) die "$label must not contain newlines" ;;
  esac
}

# Globals populated by load_provenance.
PROV_SCHEMA_VERSION=""
PROV_ENTRY=""
PROV_RELEASE=""
PROV_COMMIT=""
PROV_CAPTURED_AT=""
PROV_HOST=""
PROV_TOOLCHAIN=""
PROV_PURPOSE=""
PROV_PROFILE=""
PROV_LABEL=""
PROV_ARTIFACT=""
PROV_ARTIFACT_SHA256=""
PROV_RECORDS=""
PROV_SOURCES=()
PROV_CAVEATS=()

load_provenance() {
  local file="$1" line key val
  PROV_SCHEMA_VERSION=""
  PROV_ENTRY=""
  PROV_RELEASE=""
  PROV_COMMIT=""
  PROV_CAPTURED_AT=""
  PROV_HOST=""
  PROV_TOOLCHAIN=""
  PROV_PURPOSE=""
  PROV_PROFILE=""
  PROV_LABEL=""
  PROV_ARTIFACT=""
  PROV_ARTIFACT_SHA256=""
  PROV_RECORDS=""
  PROV_SOURCES=()
  PROV_CAVEATS=()
  if [ ! -r "$file" ]; then
    err "provenance file not readable: $file"
    return 2
  fi
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      ''|'#'*) continue ;;
    esac
    key="${line%%=*}"
    val="${line#*=}"
    case "$key" in
      schema_version) PROV_SCHEMA_VERSION="$val" ;;
      entry) PROV_ENTRY="$val" ;;
      release) PROV_RELEASE="$val" ;;
      commit) PROV_COMMIT="$val" ;;
      captured_at) PROV_CAPTURED_AT="$val" ;;
      host) PROV_HOST="$val" ;;
      toolchain) PROV_TOOLCHAIN="$val" ;;
      purpose) PROV_PURPOSE="$val" ;;
      profile) PROV_PROFILE="$val" ;;
      label) PROV_LABEL="$val" ;;
      source) PROV_SOURCES+=("$val") ;;
      artifact) PROV_ARTIFACT="$val" ;;
      artifact_sha256) PROV_ARTIFACT_SHA256="$val" ;;
      records) PROV_RECORDS="$val" ;;
      caveat) PROV_CAVEATS+=("$val") ;;
      *)
        err "invalid provenance key '$key' in $file"
        return 2
        ;;
    esac
  done < "$file"
  if [ "$PROV_SCHEMA_VERSION" != "1" ]; then
    err "provenance $file: schema_version must be 1"
    return 2
  fi
  local field
  for field in PROV_RELEASE PROV_COMMIT PROV_CAPTURED_AT PROV_PROFILE; do
    if [ -z "${!field}" ]; then
      err "provenance $file: missing required ${field#PROV_}"
      return 2
    fi
  done
  if [ -z "$PROV_ENTRY" ]; then
    PROV_ENTRY="$(basename "$(dirname "$file")")"
  fi
  if [ -z "$PROV_LABEL" ]; then
    PROV_LABEL="$PROV_PROFILE"
  fi
  if [ -z "$PROV_ARTIFACT" ]; then
    PROV_ARTIFACT="metrics.jsonl"
  fi
  return 0
}

# Prints captured_at <TAB> entry <TAB> dir sorted ascending.
list_entries() {
  local history_dir="$1" prov dir entry cap
  for prov in "$history_dir"/*/provenance.env; do
    [ -e "$prov" ] || continue
    dir="$(dirname "$prov")"
    entry="$(basename "$dir")"
    cap="$(awk -F= '$1=="captured_at"{print substr($0,index($0,"=")+1); exit}' "$prov")"
    printf '%s\t%s\t%s\n' "$cap" "$entry" "$dir"
  done | LC_ALL=C sort -t $'\t' -k1,1 -k2,2
}

RESOLVED_DIR=""
RESOLVED_ENTRY=""
RESOLVED_PROV=""

resolve_baseline() {
  local history_dir="$1" spec="$2" profile="$3"
  local line cap entry dir prov entry_id latest_mode=0
  RESOLVED_DIR=""
  RESOLVED_ENTRY=""
  RESOLVED_PROV=""

  if [ -d "$spec" ] && [ -f "$spec/provenance.env" ]; then
    RESOLVED_DIR="$spec"
    RESOLVED_PROV="$spec/provenance.env"
    RESOLVED_ENTRY="$(basename "$spec")"
    return 0
  fi
  if [ -f "$spec" ] && [ "$(basename "$spec")" = "provenance.env" ]; then
    RESOLVED_DIR="$(dirname "$spec")"
    RESOLVED_PROV="$spec"
    RESOLVED_ENTRY="$(basename "$RESOLVED_DIR")"
    return 0
  fi
  if [ -d "$history_dir/$spec" ] && [ -f "$history_dir/$spec/provenance.env" ]; then
    RESOLVED_DIR="$history_dir/$spec"
    RESOLVED_PROV="$history_dir/$spec/provenance.env"
    RESOLVED_ENTRY="$(basename "$RESOLVED_DIR")"
    return 0
  fi
  if [ -e "$spec" ]; then
    err "baseline path is not a history entry directory: $spec"
    return 2
  fi

  case "$spec" in
    latest|auto) latest_mode=1 ;;
  esac

  while IFS=$'\t' read -r cap entry dir; do
    [ -n "$dir" ] || continue
    prov="$dir/provenance.env"
    load_provenance "$prov" || return 2
    entry_id="${PROV_ENTRY:-$entry}"
    if [ "$latest_mode" -eq 1 ]; then
      if [ "$PROV_PROFILE" = "$profile" ] && [ "$PROV_LABEL" = "$profile" ]; then
        RESOLVED_DIR="$dir"
        RESOLVED_ENTRY="$entry_id"
        RESOLVED_PROV="$prov"
      fi
    elif [ "$entry" = "$spec" ] || [ "$entry_id" = "$spec" ]; then
      RESOLVED_DIR="$dir"
      RESOLVED_ENTRY="$entry_id"
      RESOLVED_PROV="$prov"
    elif [ "$PROV_RELEASE" = "$spec" ] && [ "$PROV_PROFILE" = "$profile" ] && [ "$PROV_LABEL" = "$profile" ]; then
      RESOLVED_DIR="$dir"
      RESOLVED_ENTRY="$entry_id"
      RESOLVED_PROV="$prov"
    fi
  done < <(list_entries "$history_dir")

  if [ -z "$RESOLVED_DIR" ]; then
    err "no baseline history entry matches '$spec' for profile '$profile' in $history_dir"
    local entries
    entries="$(list_entries "$history_dir")"
    if [ -n "$entries" ]; then
      err "available entries:"
      list_entries "$history_dir" | awk -F'\t' '{printf "  %s (%s)\n", $2, $3}' >&2
    fi
    return 2
  fi
  return 0
}

verify_artifact() {
  local entry_dir="$1" prov_file="$2" artifact_path actual records_tmp
  load_provenance "$prov_file" || return 2
  artifact_path="$entry_dir/$PROV_ARTIFACT"
  if [ ! -r "$artifact_path" ]; then
    err "entry $entry_dir: artifact not readable: $artifact_path"
    return 2
  fi
  if [ -n "$PROV_ARTIFACT_SHA256" ]; then
    actual="$(sha256_file "$artifact_path")"
    if [ "$actual" != "$PROV_ARTIFACT_SHA256" ]; then
      err "entry $entry_dir: artifact checksum mismatch for $PROV_ARTIFACT (want $PROV_ARTIFACT_SHA256 got $actual)"
      return 2
    fi
  fi
  if [ -n "$PROV_RECORDS" ]; then
    records_tmp="$(wc -l < "$artifact_path" | tr -d '[:space:]')"
    # Count non-empty lines (emit_tsv validates records separately).
    records_tmp="$(awk 'NF{n++} END{print n+0}' "$artifact_path")"
    if [ "$records_tmp" != "$PROV_RECORDS" ]; then
      err "entry $entry_dir: record count mismatch for $PROV_ARTIFACT (provenance=$PROV_RECORDS actual=$records_tmp)"
      return 2
    fi
  fi
  ARTIFACT_PATH="$artifact_path"
  return 0
}

cmd_record() {
  local release="" commit="" profile="" label="" entry="" history_dir="$DEFAULT_HISTORY_DIR"
  local captured_at="" host="" toolchain="" purpose="benchmark baseline capture" force=0
  local metrics_files=() sources=() caveats=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --release) [ $# -ge 2 ] || die "--release needs a value"; release="$2"; shift 2 ;;
      --commit) [ $# -ge 2 ] || die "--commit needs a value"; commit="$2"; shift 2 ;;
      --profile) [ $# -ge 2 ] || die "--profile needs a value"; profile="$2"; shift 2 ;;
      --label) [ $# -ge 2 ] || die "--label needs a value"; label="$2"; shift 2 ;;
      --entry) [ $# -ge 2 ] || die "--entry needs a value"; entry="$2"; shift 2 ;;
      --history-dir) [ $# -ge 2 ] || die "--history-dir needs a value"; history_dir="$2"; shift 2 ;;
      --captured-at) [ $# -ge 2 ] || die "--captured-at needs a value"; captured_at="$2"; shift 2 ;;
      --source) [ $# -ge 2 ] || die "--source needs a value"; sources+=("$2"); shift 2 ;;
      --host) [ $# -ge 2 ] || die "--host needs a value"; host="$2"; shift 2 ;;
      --toolchain) [ $# -ge 2 ] || die "--toolchain needs a value"; toolchain="$2"; shift 2 ;;
      --purpose) [ $# -ge 2 ] || die "--purpose needs a value"; purpose="$2"; shift 2 ;;
      --caveat) [ $# -ge 2 ] || die "--caveat needs a value"; caveats+=("$2"); shift 2 ;;
      --metrics) [ $# -ge 2 ] || die "--metrics needs a file"; metrics_files+=("$2"); shift 2 ;;
      --force) force=1; shift ;;
      -h|--help) usage_record; exit 0 ;;
      *) die "record: unknown argument: $1 (try --help)" ;;
    esac
  done
  [ -n "$release" ] || die "record: --release is required"
  [ -n "$commit" ] || die "record: --commit is required"
  [ "${#metrics_files[@]}" -gt 0 ] || die "record: at least one --metrics file is required"
  case "$release" in
    *[!A-Za-z0-9._+-]*|.*) die "record: invalid release '$release'" ;;
  esac
  if ! [[ "$commit" =~ ^[0-9a-fA-F]{7,40}$ ]]; then
    die "record: commit must be 7-40 hex characters: $commit"
  fi
  local f
  for f in "${metrics_files[@]}"; do
    [ -r "$f" ] || die "record: metrics file not readable: $f"
  done
  validate_no_newline "release" "$release"
  validate_no_newline "purpose" "$purpose"

  WORK="$(mktemp -d "${TMPDIR:-/tmp}/sandman-bench-history.XXXXXX")"
  local rec_tsv="$WORK/records.tsv"
  emit_tsv v "${metrics_files[@]}" > "$rec_tsv"
  local count inferred range
  inferred="$(awk -F'\t' 'NR==1{p=$3} $3!=p{bad=1} END{if(bad) print "MIXED"; else print p}' "$rec_tsv")"
  if [ -z "$profile" ]; then
    if [ "$inferred" = "MIXED" ]; then
      die "record: metrics contain multiple modes; specify --profile explicitly"
    fi
    profile="$inferred"
  fi
  case "$profile" in
    *[!A-Za-z0-9._+-]*|.*) die "record: invalid profile '$profile'" ;;
  esac
  if [ -z "$label" ]; then
    label="$profile"
  fi
  case "$label" in
    *[!A-Za-z0-9._+-]*|.*) die "record: invalid label '$label'" ;;
  esac
  if [ -z "$entry" ]; then
    entry="${release}-${commit:0:7}-${label}"
  fi
  case "$entry" in
    *[!A-Za-z0-9._+-]*|.*) die "record: invalid entry name '$entry'" ;;
  esac
  validate_no_newline "profile" "$profile"
  validate_no_newline "label" "$label"
  range="$(awk -F'\t' 'NR==1{mn=$4; mx=$4} {if($4<mn)mn=$4; if($4>mx)mx=$4} END{if(mn==mx) print mn; else print mn ".." mx}' "$rec_tsv")"
  if [ -z "$captured_at" ]; then
    captured_at="$range"
  fi

  [ -n "$captured_at" ] || die "record: captured_at is empty"
  validate_no_newline "captured_at" "$captured_at"
  if [ -z "$host" ]; then
    host="$(hostname 2>/dev/null || echo unknown) $(uname -srm 2>/dev/null || true) cpus=$(nproc 2>/dev/null || echo unknown)"
    host="$(printf '%s' "$host" | tr -s ' ' | sed 's/ *$//')"
  fi
  if [ -z "$toolchain" ]; then
    toolchain="GOTOOLCHAIN=${GOTOOLCHAIN:-unset} $(go version 2>/dev/null || echo 'go unknown')"
  fi
  validate_no_newline "host" "$host"
  validate_no_newline "toolchain" "$toolchain"
  if [ "${#sources[@]}" -eq 0 ]; then
    sources=("${metrics_files[@]}")
  fi
  local s
  for s in "${sources[@]}"; do
    validate_no_newline "source" "$s"
  done
  local c
  for c in "${caveats[@]}"; do
    validate_no_newline "caveat" "$c"
  done

  local entry_dir="$history_dir/$entry"
  if [ -e "$entry_dir" ] && [ "$force" -ne 1 ]; then
    die "record: entry already exists: $entry_dir (use --force to replace)"
  fi

  mkdir -p "$WORK/entry"
  local out="$WORK/entry/metrics.jsonl"
  : > "$out"
  for f in "${metrics_files[@]}"; do
    if [ -s "$f" ] && [ "$(tail -c 1 "$f" | wc -l)" -eq 0 ]; then
      cat "$f" >> "$out"
      printf '\n' >> "$out"
    else
      cat "$f" >> "$out"
    fi
  done
  # Re-validate the combined artifact to catch partial newline corruption.
  emit_tsv v "$out" > /dev/null
  count="$(awk 'NF{n++} END{print n+0}' "$out")"
  [ "$count" -gt 0 ] || die "record: no records found"
  local sha
  sha="$(sha256_file "$out")"

  {
    printf 'schema_version=1\n'
    printf 'entry=%s\n' "$entry"
    printf 'release=%s\n' "$release"
    printf 'commit=%s\n' "$commit"
    printf 'captured_at=%s\n' "$captured_at"
    printf 'host=%s\n' "$host"
    printf 'toolchain=%s\n' "$toolchain"
    printf 'purpose=%s\n' "$purpose"
    printf 'profile=%s\n' "$profile"
    printf 'label=%s\n' "$label"
    for s in "${sources[@]}"; do
      printf 'source=%s\n' "$s"
    done
    printf 'artifact=metrics.jsonl\n'
    printf 'artifact_sha256=%s\n' "$sha"
    printf 'records=%s\n' "$count"
    for c in "${caveats[@]}"; do
      printf 'caveat=%s\n' "$c"
    done
  } > "$WORK/entry/provenance.env"

  mkdir -p "$history_dir"
  if [ -e "$entry_dir" ]; then
    rm -rf -- "$entry_dir"
  fi
  mv "$WORK/entry" "$entry_dir"
  printf 'benchmark-history: recorded entry %s (%s records, profile=%s, label=%s)\n' \
    "$entry" "$count" "$profile" "$label"
  printf 'benchmark-history: provenance: %s/provenance.env\n' "$entry_dir"
  printf 'benchmark-history: artifact: %s/metrics.jsonl sha256=%s\n' "$entry_dir" "$sha"
}

cmd_compare() {
  local history_dir="$DEFAULT_HISTORY_DIR" baseline="latest" profile=""
  local tolerance_pct="25" fail_soft=0 fail_missing=0 report_path=""
  local current_files=() configs=() tolerance_specs=() tolerance_files=() ignores=()
  while [ $# -gt 0 ]; do
    case "$1" in
      --current) [ $# -ge 2 ] || die "--current needs a file"; current_files+=("$2"); shift 2 ;;
      --baseline) [ $# -ge 2 ] || die "--baseline needs a value"; baseline="$2"; shift 2 ;;
      --history-dir) [ $# -ge 2 ] || die "--history-dir needs a value"; history_dir="$2"; shift 2 ;;
      --profile) [ $# -ge 2 ] || die "--profile needs a value"; profile="$2"; shift 2 ;;
      --config) [ $# -ge 2 ] || die "--config needs a file"; configs+=("$2"); shift 2 ;;
      --fail-soft) fail_soft=1; shift ;;
      --tolerance-pct) [ $# -ge 2 ] || die "--tolerance-pct needs a value"; tolerance_pct="$2"; shift 2 ;;
      --tolerance) [ $# -ge 2 ] || die "--tolerance needs a value"; tolerance_specs+=("$2"); shift 2 ;;
      --tolerances) [ $# -ge 2 ] || die "--tolerances needs a file"; tolerance_files+=("$2"); shift 2 ;;
      --ignore-metric) [ $# -ge 2 ] || die "--ignore-metric needs a value"; ignores+=("$2"); shift 2 ;;
      --fail-missing) fail_missing=1; shift ;;
      --report) [ $# -ge 2 ] || die "--report needs a file"; report_path="$2"; shift 2 ;;
      -h|--help) usage_compare; exit 0 ;;
      *) die "compare: unknown argument: $1 (try --help)" ;;
    esac
  done
  [ "${#current_files[@]}" -gt 0 ] || die "compare: at least one --current file is required"
  local f
  for f in "${current_files[@]}"; do
    [ -r "$f" ] || die "compare: current metrics not readable: $f"
  done
  if ! is_uint_or_decimal "$tolerance_pct"; then
    die "compare: --tolerance-pct must be a non-negative number: $tolerance_pct"
  fi

  WORK="$(mktemp -d "${TMPDIR:-/tmp}/sandman-bench-history.XXXXXX")"
  local cur_tsv="$WORK/current.tsv"
  emit_tsv c "${current_files[@]}" > "$cur_tsv"

  if [ -z "$profile" ]; then
    local inferred
    inferred="$(awk -F'\t' 'NR==1{p=$3} $3!=p{bad=1} END{if(bad) print "MIXED"; else print p}' "$cur_tsv")"
    if [ "$inferred" = "MIXED" ]; then
      die "compare: current metrics contain multiple modes; specify --profile explicitly"
    fi
    profile="$inferred"
  fi
  case "$profile" in
    ''|*[!A-Za-z0-9._+-]*|.*) die "compare: invalid profile '$profile'" ;;
  esac

  resolve_baseline "$history_dir" "$baseline" "$profile" || exit 2
  local entry_dir="$RESOLVED_DIR" entry_prov="$RESOLVED_PROV"
  load_provenance "$entry_prov" || exit 2
  local base_profile="$PROV_PROFILE"
  if [ "$base_profile" != "$profile" ]; then
    err "baseline entry $RESOLVED_ENTRY has profile '$base_profile' but comparison profile is '$profile'"
    exit 2
  fi
  verify_artifact "$entry_dir" "$entry_prov" || exit 2
  local baseline_metrics="$ARTIFACT_PATH"
  local base_tsv="$WORK/baseline.tsv"
  emit_tsv b "$baseline_metrics" > "$base_tsv"

  # Build tolerance map. Patterns are BENCHMARK.METRIC, BENCHMARK.*, or *.
  local tol_file="$WORK/tolerances.tsv"
  : > "$tol_file"
  local tf line
  for tf in "${tolerance_files[@]}"; do
    [ -r "$tf" ] || die "compare: tolerances file not readable: $tf"
    awk -v fname="$tf" '
      function trim(s) { gsub(/^[ \t]+|[ \t]+$/, "", s); return s }
      {
        line = trim($0)
        if (line == "" || substr(line, 1, 1) == "#") next
        eq = index(line, "=")
        if (eq == 0) {
          printf "benchmark-history: %s:%d: malformed tolerance line (want PATTERN=PCT): %s\n", fname, FNR, line > "/dev/stderr"
          bad = 1
          next
        }
        pat = trim(substr(line, 1, eq - 1))
        pct = trim(substr(line, eq + 1))
        if (pat == "" || pct !~ /^[0-9]+(\.[0-9]+)?$/) {
          printf "benchmark-history: %s:%d: malformed tolerance entry: %s\n", fname, FNR, line > "/dev/stderr"
          bad = 1
          next
        }
        print pat "\t" pct
      }
      END { if (bad) exit 2 }
    ' "$tf" >> "$tol_file" || exit 2
  done
  local spec pat pct
  for spec in "${tolerance_specs[@]}"; do
    case "$spec" in
      *=*) ;;
      *) die "compare: --tolerance must be PATTERN=PCT: $spec" ;;
    esac
    pat="${spec%%=*}"
    pct="${spec#*=}"
    [ -n "$pat" ] || die "compare: --tolerance pattern is empty: $spec"
    is_uint_or_decimal "$pct" || die "compare: --tolerance percent must be a non-negative number: $spec"
    printf '%s\t%s\n' "$pat" "$pct" >> "$tol_file"
  done

  local ign_file="$WORK/ignores.txt"
  : > "$ign_file"
  local ign
  for ign in "${ignores[@]}"; do
    [ -n "$ign" ] || die "compare: --ignore-metric value is empty"
    printf '%s\n' "$ign" >> "$ign_file"
  done

  local out="$WORK/report.txt"
  {
    printf 'benchmark-history compare\n'
    printf 'history_dir=%s\n' "$history_dir"
    printf 'baseline_entry=%s\n' "$RESOLVED_ENTRY"
    printf 'baseline_release=%s\n' "$PROV_RELEASE"
    printf 'baseline_commit=%s\n' "$PROV_COMMIT"
    printf 'baseline_captured_at=%s\n' "$PROV_CAPTURED_AT"
    printf 'baseline_host=%s\n' "$PROV_HOST"
    printf 'baseline_toolchain=%s\n' "$PROV_TOOLCHAIN"
    printf 'baseline_purpose=%s\n' "$PROV_PURPOSE"
    printf 'baseline_profile=%s\n' "$PROV_PROFILE"
    printf 'baseline_label=%s\n' "$PROV_LABEL"
    local s c
    for s in "${PROV_SOURCES[@]}"; do
      printf 'baseline_source=%s\n' "$s"
    done
    for c in "${PROV_CAVEATS[@]}"; do
      printf 'baseline_caveat=%s\n' "$c"
    done
    printf 'baseline_artifact=%s\n' "$baseline_metrics"
    printf 'profile=%s\n' "$profile"
    for f in "${current_files[@]}"; do
      printf 'current=%s\n' "$f"
    done
    printf 'tolerance_default=%s%%\n' "$tolerance_pct"
    if [ "${#tolerance_specs[@]}" -gt 0 ]; then
      for spec in "${tolerance_specs[@]}"; do
        printf 'tolerance_override=%s\n' "$spec"
      done
    fi
    if [ "${#ignores[@]}" -gt 0 ]; then
      for ign in "${ignores[@]}"; do
        printf 'ignore_metric=%s\n' "$ign"
      done
    fi
    printf '=== history comparison ===\n'
  } > "$out"

  cat "$base_tsv" "$cur_tsv" > "$WORK/all.tsv"
  local history_rc=0
  if awk -v profile="$profile" -v default_tol="$tolerance_pct" \
    -v fail_missing="$fail_missing" -v tolfile="$tol_file" \
    -v ignfile="$ign_file" -v baseline="$RESOLVED_ENTRY" '
    function trim(s) { gsub(/^[ \t]+|[ \t]+$/, "", s); return s }
    function fmt(v) { return sprintf("%.10g", v) }
    function delta_pct(cur, base,   d) {
      if (base == 0) {
        if (cur == 0) return "0.00%"
        return "n/a"
      }
      d = (cur - base) / base * 100
      return sprintf("%+.2f%%", d)
    }
    function median(arr, key,   n, i, j, t) {
      n = arr[key, 0]
      if (n <= 0) return 0
      for (i = 1; i <= n; i++) tmpv[i] = arr[key, i]
      for (i = 1; i < n; i++) {
        for (j = i + 1; j <= n; j++) {
          if (tmpv[j] < tmpv[i]) {
            t = tmpv[i]; tmpv[i] = tmpv[j]; tmpv[j] = t
          }
        }
      }
      if (n % 2 == 1) return tmpv[(n + 1) / 2]
      return (tmpv[n / 2] + tmpv[n / 2 + 1]) / 2
    }
    function sort_strings(arr, n,   i, j, t) {
      for (i = 2; i <= n; i++) {
        t = arr[i]
        j = i - 1
        while (j >= 1 && arr[j] > t) {
          arr[j + 1] = arr[j]
          j--
        }
        arr[j + 1] = t
      }
    }
    function nearly(a, b,   d, scale) {
      d = a - b
      if (d < 0) d = -d
      scale = a
      if (scale < 0) scale = -scale
      if (b < 0) b = -b
      if (b > scale) scale = b
      if (scale < 1) scale = 1
      return d <= 1e-9 * scale
    }
    function is_fixture(metric) {
      return metric ~ /^(jobs|requests|samples_per_op|total_requests|iterations|revisions|planned_jobs|affected_pipes|items|projected_full_updates|repositories|commits|publishers|completed_deliveries|pending_deliveries|journal_files|clients|files|transfers|transfer_bytes|chunk_bytes|large_dir_files|cas_objects|repos|writers|terminal_jobs|unresolved_deliveries|changes|ingested_files|ingest_bytes|remote_bytes|fixture_files)$/
    }
    function is_higher(metric) {
      return metric ~ /^(throughput_.*|files_per_second|archive_mb_s|correct_.*|resolved_deliveries|pruned_jobs|small_done_before_large_end)$/
    }
    function ignored_metric(bench, metric) {
      if (("*" in ignore) || (metric in ignore) || (bench "." metric in ignore) || (bench ".*" in ignore)) return 1
      return 0
    }
    function tolerance_for(bench, metric,   key) {
      key = bench "." metric
      if (key in tolmap) return tolmap[key] + 0
      if ((bench ".*") in tolmap) return tolmap[bench ".*"] + 0
      if ("*" in tolmap) return tolmap["*"] + 0
      return default_tol + 0
    }
    BEGIN {
      if (tolfile != "") {
        while ((getline line < tolfile) > 0) {
          split(line, a, "\t")
          if (a[1] != "") tolmap[a[1]] = a[2] + 0
        }
        close(tolfile)
      }
      if (ignfile != "") {
        while ((getline line < ignfile) > 0) {
          line = trim(line)
          if (line != "") ignore[line] = 1
        }
        close(ignfile)
      }
    }
    {
      if ($0 == "") next
      if (NF < 6) {
        printf "benchmark-history: malformed internal metric row\n" > "/dev/stderr"
        fatal = 1
        exit 2
      }
      if ($3 != profile) {
        ignored_records++
        next
      }
      src = $1
      bench = $2
      metric = $5
      val = $6 + 0
      key = bench SUBSEP metric
      if (src == "b") {
        b_records++
        bbench[bench] = 1
        mkeys[bench, metric] = 1
        n = bvals[key, 0] + 1
        bvals[key, 0] = n
        bvals[key, n] = val
      } else if (src == "c") {
        c_records++
        cbench[bench] = 1
        mkeys[bench, metric] = 1
        n = cvals[key, 0] + 1
        cvals[key, 0] = n
        cvals[key, n] = val
      }
    }
    END {
      if (fatal) exit 2
      if (b_records == 0) {
        printf "benchmark-history: baseline artifact has no records for profile %s\n", profile > "/dev/stderr"
        exit 2
      }
      if (c_records == 0) {
        printf "benchmark-history: current metrics have no records for profile %s\n", profile > "/dev/stderr"
        exit 2
      }

      nb = 0
      for (b in bbench) allbench[b] = 1
      for (b in cbench) allbench[b] = 1
      for (b in allbench) benchlist[++nb] = b
      sort_strings(benchlist, nb)

      passed = 0
      failures = 0
      missing = 0
      new_count = 0
      compared = 0
      skipped_ignored = 0

      for (bi = 1; bi <= nb; bi++) {
        b = benchlist[bi]
        if ((b in bbench) && !(b in cbench)) {
          if (fail_missing) {
            failures++
            printf "[FAIL] benchmark %s: absent from current metrics (baseline=%s; --fail-missing)\n", b, baseline
          } else {
            missing++
            printf "[MISSING] benchmark %s: absent from current metrics (baseline=%s)\n", b, baseline
          }
          continue
        }
        if (!(b in bbench) && (b in cbench)) {
          new_count++
          printf "[NEW] benchmark %s: no baseline metrics in entry %s; skipped\n", b, baseline
          continue
        }
        nm = 0
        for (key in mkeys) {
          split(key, parts, SUBSEP)
          if (parts[1] == b) mlist[++nm] = parts[2]
        }
        sort_strings(mlist, nm)
        for (mi = 1; mi <= nm; mi++) {
          metric = mlist[mi]
          key = b SUBSEP metric
          if (ignored_metric(b, metric)) {
            skipped_ignored++
            continue
          }
          hasb = ((key, 0) in bvals)
          hasc = ((key, 0) in cvals)
          if (hasb && !hasc) {
            if (fail_missing) {
              failures++
              printf "[FAIL] %s.%s: absent from current metrics (baseline=%s; --fail-missing)\n", b, metric, fmt(median(bvals, key))
            } else {
              missing++
              printf "[MISSING] %s.%s: absent from current metrics (baseline=%s)\n", b, metric, fmt(median(bvals, key))
            }
            continue
          }
          if (!hasb && hasc) {
            new_count++
            printf "[NEW] %s.%s: no baseline value (current=%s); skipped\n", b, metric, fmt(median(cvals, key))
            continue
          }
          bv = median(bvals, key)
          cv = median(cvals, key)
          compared++
          if (is_fixture(metric)) {
            if (!nearly(cv, bv)) {
              failures++
              printf "[FAIL] %s.%s: current=%s baseline=%s (fixture/invariant mismatch; metrics must match exactly; fix fixture or capture matching baseline)\n", b, metric, fmt(cv), fmt(bv)
            } else {
              passed++
              printf "[PASS] %s.%s: current=%s baseline=%s (fixture/invariant match)\n", b, metric, fmt(cv), fmt(bv)
            }
            continue
          }
          tol = tolerance_for(b, metric)
          if (is_higher(metric)) {
            floor = bv * (1 - tol / 100)
            if (cv < floor) {
              failures++
              printf "[FAIL] %s.%s: current=%s baseline=%s delta=%s tolerance=%s%% limit=%s direction=higher-is-better (regression: below floor; inspect recent changes or update baseline with fresh evidence)\n", b, metric, fmt(cv), fmt(bv), delta_pct(cv, bv), fmt(tol), fmt(floor)
            } else {
              passed++
              printf "[PASS] %s.%s: current=%s baseline=%s delta=%s tolerance=%s%% limit=%s direction=higher-is-better\n", b, metric, fmt(cv), fmt(bv), delta_pct(cv, bv), fmt(tol), fmt(floor)
            }
          } else {
            limit = bv * (1 + tol / 100)
            if (cv > limit) {
              failures++
              printf "[FAIL] %s.%s: current=%s baseline=%s delta=%s tolerance=%s%% limit=%s direction=lower-is-better (regression: exceeded tolerance; inspect recent changes or update baseline with fresh evidence)\n", b, metric, fmt(cv), fmt(bv), delta_pct(cv, bv), fmt(tol), fmt(limit)
            } else {
              passed++
              printf "[PASS] %s.%s: current=%s baseline=%s delta=%s tolerance=%s%% limit=%s direction=lower-is-better\n", b, metric, fmt(cv), fmt(bv), delta_pct(cv, bv), fmt(tol), fmt(limit)
            }
          }
        }
      }

      if (compared == 0 && failures == 0) {
        failures++
        printf "[FAIL] no comparable baseline/current metrics found for profile %s (baseline entry %s)\n", profile, baseline
      }
      printf "benchmark-history history: profile=%s baseline=%s compared=%d passed=%d failures=%d missing=%d new=%d ignored=%d ignored_records=%d\n", profile, baseline, compared, passed, failures, missing, new_count, skipped_ignored, ignored_records
      if (failures > 0) exit 1
      exit 0
    }
  ' "$WORK/all.tsv" >> "$out" 2>&1; then
    history_rc=0
  else
    history_rc=$?
  fi

  local budget_rc=0
  local cfg
  if [ "${#configs[@]}" -gt 0 ]; then
    for cfg in "${configs[@]}"; do
      {
        printf '\n=== budget config: %s ===\n' "$cfg"
      } >> "$out"
      if [ ! -r "$cfg" ]; then
        printf 'benchmark-history: budget config not readable: %s\n' "$cfg" >> "$out"
        [ "$budget_rc" -lt 2 ] && budget_rc=2
        continue
      fi
      local checker_args=(--config "$cfg")
      for f in "${current_files[@]}"; do
        checker_args+=(--metrics "$f")
      done
      if [ "$fail_soft" -eq 1 ]; then
        checker_args+=(--fail-soft)
      fi
      local rc=0
      if "$ROOT/scripts/check-benchmark-budgets" "${checker_args[@]}" >> "$out" 2>&1; then
        rc=0
      else
        rc=$?
      fi
      if [ "$rc" -eq 2 ]; then
        budget_rc=2
      elif [ "$rc" -ne 0 ] && [ "$budget_rc" -eq 0 ]; then
        budget_rc=1
      fi
    done
  fi

  local overall=0
  if [ "$history_rc" -eq 2 ] || [ "$budget_rc" -eq 2 ]; then
    overall=2
  elif [ "$history_rc" -ne 0 ] || [ "$budget_rc" -ne 0 ]; then
    overall=1
  fi
  case "$overall" in
    0) printf 'benchmark-history compare: PASS\n' >> "$out" ;;
    1) printf 'benchmark-history compare: FAIL (history_rc=%s budget_rc=%s)\n' "$history_rc" "$budget_rc" >> "$out" ;;
    2) printf 'benchmark-history compare: ERROR (history_rc=%s budget_rc=%s)\n' "$history_rc" "$budget_rc" >> "$out" ;;
  esac

  if [ -n "$report_path" ]; then
    if ! cat "$out" > "$report_path"; then
      err "cannot write report: $report_path"
      exit 2
    fi
  fi
  cat "$out"
  exit "$overall"
}

report_metric_table() {
  local tsv="$1"
  awk -F'\t' '
    function fmt(v) { return sprintf("%.6g", v) }
    function median(arr, key,   n, i, j, t) {
      n = arr[key, 0]
      if (n <= 0) return 0
      for (i = 1; i <= n; i++) tmpv[i] = arr[key, i]
      for (i = 1; i < n; i++) {
        for (j = i + 1; j <= n; j++) {
          if (tmpv[j] < tmpv[i]) {
            t = tmpv[i]; tmpv[i] = tmpv[j]; tmpv[j] = t
          }
        }
      }
      if (n % 2 == 1) return tmpv[(n + 1) / 2]
      return (tmpv[n / 2] + tmpv[n / 2 + 1]) / 2
    }
    function sort_strings(arr, n,   i, j, t) {
      for (i = 2; i <= n; i++) {
        t = arr[i]
        j = i - 1
        while (j >= 1 && arr[j] > t) {
          arr[j + 1] = arr[j]
          j--
        }
        arr[j + 1] = t
      }
    }
    BEGIN {
      split("op_ms peak_rss_mb latency_p95_ms cpu_ms op_alloc_mb files_per_second throughput_ops_per_s throughput_mb_s archive_mb_s", cols, " ")
      nc = 9
    }
    {
      bench = $2
      metric = $5
      val = $6 + 0
      key = bench SUBSEP metric
      benchset[bench] = 1
      n = vals[key, 0] + 1
      vals[key, 0] = n
      vals[key, n] = val
    }
    END {
      for (c = 1; c <= nc; c++) wanted[cols[c]] = 1
      nb = 0
      for (b in benchset) benchlist[++nb] = b
      sort_strings(benchlist, nb)
      printf "| Benchmark | Records | op_ms | peak_rss_mb | latency_p95_ms | cpu_ms | op_alloc_mb | files_per_second | throughput_ops_per_s | throughput_mb_s | archive_mb_s |\n"
      printf "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n"
      for (bi = 1; bi <= nb; bi++) {
        b = benchlist[bi]
        # Count records for this benchmark via any metric key.
        recs = 0
        for (key in vals) {
          split(key, parts, SUBSEP)
          if (parts[1] == b && parts[3] == "0") {
            if (vals[key] > recs) recs = vals[key]
          }
        }
        printf "| `%s` | %d", b, recs
        for (c = 1; c <= nc; c++) {
          m = cols[c]
          key = b SUBSEP m
          if ((key, 0) in vals) {
            printf " | %s", fmt(median(vals, key))
          } else {
            printf " | -"
          }
        }
        printf " |\n"
      }
    }
  ' "$tsv"
}

cmd_report() {
  local history_dir="$DEFAULT_HISTORY_DIR" entry_spec="all" output=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --history-dir) [ $# -ge 2 ] || die "--history-dir needs a value"; history_dir="$2"; shift 2 ;;
      --entry) [ $# -ge 2 ] || die "--entry needs a value"; entry_spec="$2"; shift 2 ;;
      --output) [ $# -ge 2 ] || die "--output needs a file"; output="$2"; shift 2 ;;
      -h|--help) usage_report; exit 0 ;;
      *) die "report: unknown argument: $1 (try --help)" ;;
    esac
  done
  [ -d "$history_dir" ] || die "report: history directory not found: $history_dir"

  WORK="$(mktemp -d "${TMPDIR:-/tmp}/sandman-bench-history.XXXXXX")"
  local selected="$WORK/selected.tsv"
  : > "$selected"
  local line cap entry dir prov matched
  while IFS=$'\t' read -r cap entry dir; do
    [ -n "$dir" ] || continue
    prov="$dir/provenance.env"
    load_provenance "$prov" || exit 2
    matched=0
    if [ "$entry_spec" = "all" ]; then
      matched=1
    else
      if [ "$entry" = "$entry_spec" ] || [ "$PROV_ENTRY" = "$entry_spec" ] || [ "$PROV_RELEASE" = "$entry_spec" ]; then
        matched=1
      fi
      if [ -d "$entry_spec" ] && [ "$dir" = "$entry_spec" ]; then
        matched=1
      fi
    fi
    if [ "$matched" -eq 1 ]; then
      printf '%s\t%s\t%s\n' "$cap" "$entry" "$dir" >> "$selected"
    fi
  done < <(list_entries "$history_dir")

  if [ ! -s "$selected" ]; then
    die "report: no history entries match '$entry_spec' in $history_dir"
  fi

  local out="$WORK/report.md"
  {
    printf '# Benchmark baseline history report\n\n'
    printf 'Generated deterministically by `scripts/benchmark-history.sh report` from checked-in provenance and metrics JSONL artifacts. No generated timestamp is embedded; entry order is captured_at ascending, then entry id.\n\n'
    printf '## Inventory\n\n'
    printf '| Entry | Release | Commit | Profile | Label | Captured at | Records | Artifact | sha256 |\n'
    printf '|---|---|---|---|---|---|---:|---|---|\n'
  } > "$out"

  # First pass builds inventory and per-entry data.
  local inventory_rows="$WORK/inventory.md"
  local entries_detail="$WORK/details.md"
  local all_hist="$WORK/all-history.tsv"
  : > "$inventory_rows"
  : > "$entries_detail"
  : > "$all_hist"
  while IFS=$'\t' read -r cap entry dir; do
    prov="$dir/provenance.env"
    load_provenance "$prov" || exit 2
    verify_artifact "$dir" "$prov" || exit 2
    local artifact="$ARTIFACT_PATH" sha="${PROV_ARTIFACT_SHA256:--}" records
    records="$(awk 'NF{n++} END{print n+0}' "$artifact")"
    local tsv="$WORK/entry.tsv"
    emit_tsv v "$artifact" > "$tsv"
    printf '| `%s` | `%s` | `%s` | `%s` | `%s` | `%s` | %s | `%s` | `%s` |\n' \
      "${PROV_ENTRY:-$entry}" "$PROV_RELEASE" "$PROV_COMMIT" "$PROV_PROFILE" "$PROV_LABEL" "$PROV_CAPTURED_AT" "$records" "$PROV_ARTIFACT" "$sha" >> "$inventory_rows"
    {
      printf '\n## Entry `%s`\n\n' "${PROV_ENTRY:-$entry}"
      printf -- '- **Release:** `%s`\n' "$PROV_RELEASE"
      printf -- '- **Commit:** `%s`\n' "$PROV_COMMIT"
      printf -- '- **Profile:** `%s`\n' "$PROV_PROFILE"
      printf -- '- **Label:** `%s`\n' "$PROV_LABEL"
      printf -- '- **Captured at:** `%s`\n' "$PROV_CAPTURED_AT"
      printf -- '- **Host:** %s\n' "${PROV_HOST:-unknown}"
      printf -- '- **Toolchain:** %s\n' "${PROV_TOOLCHAIN:-unknown}"
      printf -- '- **Purpose:** %s\n' "${PROV_PURPOSE:-unspecified}"
      printf -- '- **Artifact:** `%s` (%s records, sha256 `%s`)\n' "$PROV_ARTIFACT" "$records" "$sha"
      printf -- '- **Sources:**\n'
      local s c
      if [ "${#PROV_SOURCES[@]}" -gt 0 ]; then
        for s in "${PROV_SOURCES[@]}"; do
          printf -- '  - `%s`\n' "$s"
        done
      else
        printf -- '  - not recorded\n'
      fi
      printf -- '- **Caveats:**\n'
      if [ "${#PROV_CAVEATS[@]}" -gt 0 ]; then
        for c in "${PROV_CAVEATS[@]}"; do
          printf -- '  - %s\n' "$c"
        done
      else
        printf -- '  - none recorded\n'
      fi
      printf '\n### Baseline metrics (medians across records)\n\n'
      report_metric_table "$tsv"
    } >> "$entries_detail"
    # Aggregate normalized lines for trend summary: release, benchmark, metric.
    awk -v rel="$PROV_RELEASE" -F'\t' 'BEGIN{OFS="\t"} {print rel, $2, $5}' "$tsv" >> "$all_hist"
  done < "$selected"

  cat "$inventory_rows" >> "$out"
  cat "$entries_detail" >> "$out"
  {
    printf '\n## Release-over-release trend\n\n'
  } >> "$out"
  awk -F'\t' '
    {
      rel = $1; bench = $2; metric = $3
      releases[rel] = 1
      if (!((bench "." metric, rel) in seen)) {
        seen[bench "." metric, rel] = 1
        nm[bench "." metric]++
      }
    }
    END {
      nr = 0
      for (r in releases) rlist[++nr] = r
      for (i = 2; i <= nr; i++) {
        t = rlist[i]; j = i - 1
        while (j >= 1 && rlist[j] > t) { rlist[j + 1] = rlist[j]; j-- }
        rlist[j + 1] = t
      }
      printf "- Captured releases in this report: %d", nr
      if (nr > 0) {
        printf " ("
        for (i = 1; i <= nr; i++) {
          if (i > 1) printf ", "
          printf "`%s`", rlist[i]
        }
        printf ")"
      }
      printf "\n"
      multi = 0
      for (k in nm) if (nm[k] > 1) multi++
      printf "- Benchmark/metric pairs captured in more than one release: %d\n", multi
      if (multi == 0) {
        printf "- No metric currently has baselines in more than one captured release; release-over-release trend comparison is unavailable. Missing release captures are never synthesized; use `record` after capturing real metrics for a new release and `compare` to evaluate it.\n"
      } else {
        printf "- Use `scripts/benchmark-history.sh compare --current FILE --baseline latest` to evaluate regressions across the newest matching baseline; multi-release pairs are available for trend review in the per-entry tables above.\n"
      }
    }
  ' "$all_hist" >> "$out"

  if [ -n "$output" ]; then
    if ! cat "$out" > "$output"; then
      err "cannot write report: $output"
      exit 2
    fi
  fi
  cat "$out"
}

if [ $# -eq 0 ]; then
  usage
  exit 2
fi
mode="$1"
shift
case "$mode" in
  record) cmd_record "$@" ;;
  compare) cmd_compare "$@" ;;
  report) cmd_report "$@" ;;
  -h|--help|help) usage; exit 0 ;;
  *) die "unknown mode '$mode' (want record, compare, or report; try --help)" ;;
esac
