#!/usr/bin/env bash
# Deterministic self-test for scripts/check-capability-support-matrix.sh.
#
# Verifies the repository matrix passes and that positive/negative fixture
# matrices fail with deterministic diagnostics for every schema, enumeration,
# reference, link, evidence, and maturity rule exercised by the contract.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CHECKER="$ROOT/scripts/check-capability-support-matrix.sh"
[ -x "$CHECKER" ] || { echo "capability-support-matrix-test: checker is not executable: $CHECKER" >&2; exit 1; }
[ -f "$ROOT/docs/capability-support-matrix.json" ] || { echo "capability-support-matrix-test: matrix JSON is missing" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-capability-matrix-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

# Build a fixture repository root that reuses repository files through
# symlinks while allowing fixture authority documents under docs/ and
# navigation negative cases without touching the repository.
build_fixture_root() {
  local dest="$1"
  mkdir -p "$dest"
  cp -R "$ROOT/docs" "$dest/docs"
  for entry in "$ROOT"/*; do
    base="$(basename "$entry")"
    [ "$base" = "docs" ] && continue
    ln -s "$entry" "$dest/$base"
  done
  if [ -d "$ROOT/.github" ]; then
    ln -s "$ROOT/.github" "$dest/.github"
  fi
  rm -f "$dest/README.md"
  cp "$ROOT/README.md" "$dest/README.md"
}

fixture_root="$tmp/root"
build_fixture_root "$fixture_root"

mkdir -p "$tmp/cases"
manifest="$tmp/cases/cases.tsv"
: > "$manifest"

# Fixture authority documents used by the maturity/status checks.
cat > "$fixture_root/docs/guides/fixture-preview-authority.md" <<'EOF'
# Fixture preview authority

Status: Preview — fixture authority for status tests.
EOF
cat > "$fixture_root/docs/guides/fixture-experimental-authority.md" <<'EOF'
# Fixture experimental authority

Status: Experimental — fixture authority for status tests.
EOF
cat > "$fixture_root/docs/guides/fixture-design-authority.md" <<'EOF'
# Fixture design authority

Status: Design — fixture authority for status tests.
EOF
cat > "$fixture_root/docs/guides/fixture-historical-authority.md" <<'EOF'
# Fixture historical authority

Status: Historical — fixture authority for status tests.
EOF
cat > "$fixture_root/docs/guides/fixture-generated-authority.md" <<'EOF'
# Fixture generated authority

Status: Generated — fixture authority for status tests.
EOF

python3 - "$ROOT/docs/capability-support-matrix.json" "$tmp/cases" "$manifest" <<'PY'
import copy
import json
import os
import sys

source, out_dir, manifest = sys.argv[1:4]
with open(source, encoding="utf-8") as fh:
    original = json.load(fh)


def cap(doc, cap_id):
    for entry in doc["capabilities"]:
        if entry["id"] == cap_id:
            return entry
    raise KeyError(cap_id)


def without_evidence(entry):
    entry["testCoverage"]["qualificationFeatureRefs"] = []
    entry["testCoverage"]["evidence"] = [
        {
            "id": "doc-only",
            "kind": "doc",
            "path": "docs/reference/data-plane.md",
        }
    ]
    for env in entry["supportedEnvironments"]:
        env["evidenceRefs"] = ["doc-only"]


cases = []


def case(name, expected, mutate):
    doc = copy.deepcopy(original)
    mutate(doc)
    cases.append((name, expected, doc))


case("unknown-top-field", "unknown field", lambda d: d.__setitem__("extraField", True))
case("unknown-capability-field", "unknown field", lambda d: cap(d, "content-store").__setitem__("extraField", True))
case("missing-required-field", "missing required field", lambda d: cap(d, "content-store").pop("summary"))


def duplicate_capability(d):
    cap(d, "content-store")["id"] = "pipeline-execution-datums"


case("duplicate-capability-id", "duplicate capability id", duplicate_capability)


def duplicate_environment(d):
    entry = cap(d, "content-store")
    entry["supportedEnvironments"].append({
        "kind": "platform",
        "id": "linux-amd64",
        "status": "unverified",
        "conditions": [],
        "evidenceRefs": [],
    })


case("duplicate-environment-id", "duplicate environment id", duplicate_environment)


def duplicate_evidence(d):
    entry = cap(d, "content-store")
    entry["testCoverage"]["evidence"].append({
        "id": "content-store-concurrency-test",
        "kind": "doc",
        "path": "docs/reference/data-plane.md",
    })


case("duplicate-evidence-id", "duplicate evidence id", duplicate_evidence)
case("unknown-maturity", "unknown maturity", lambda d: cap(d, "content-store").__setitem__("maturity", "Proposed"))
case("unknown-enum-value", "unknown activation mode", lambda d: cap(d, "content-store")["activation"].__setitem__("mode", "sometimes"))
case("unknown-evidence-kind", "unknown evidence kind", lambda d: cap(d, "content-store")["testCoverage"]["evidence"][1].__setitem__("kind", "video"))


def unknown_feature(d):
    cap(d, "content-store")["testCoverage"]["qualificationFeatureRefs"].append("does-not-exist")


case("unresolved-qualification-feature", "unknown qualification feature", unknown_feature)


def unresolved_related(d):
    cap(d, "content-store")["links"]["relatedCapabilities"] = ["ghost-capability"]


case("unresolved-related-capability", "unresolved related capability", unresolved_related)


def unresolved_env_ref(d):
    cap(d, "content-store")["trustedNetworkAssumptions"][0]["environmentIds"] = ["ghost-environment"]


case("unresolved-environment-reference", "unresolved environment reference", unresolved_env_ref)


def unresolved_evidence_ref(d):
    cap(d, "content-store")["supportedEnvironments"][0]["evidenceRefs"] = ["ghost-evidence"]


case("unresolved-evidence-reference", "unresolved evidence reference", unresolved_evidence_ref)


def missing_limited_conditions(d):
    for env in cap(d, "content-store")["supportedEnvironments"]:
        if env["status"] == "limited":
            env["conditions"] = []


case("missing-limited-conditions", "limited environments require non-empty conditions", missing_limited_conditions)


def missing_supported_evidence(d):
    cap(d, "content-store")["supportedEnvironments"][0]["evidenceRefs"] = []


case("missing-supported-environment-evidence", "supported and limited environments require evidenceRefs", missing_supported_evidence)


def missing_recovery_procedure(d):
    cap(d, "content-store")["recoverySemantics"]["recoveryProcedure"] = None


case("missing-recovery-procedure", "requires a non-null recoveryProcedure", missing_recovery_procedure)


def design_runtime_fields(d):
    entry = cap(d, "deployment-approvals-design")
    entry["supportedEnvironments"] = [{
        "kind": "platform",
        "id": "linux-amd64",
        "status": "supported",
        "conditions": [],
        "evidenceRefs": ["design-runtime-evidence"],
    }]
    entry["testCoverage"]["evidence"] = [{
        "id": "design-runtime-evidence",
        "kind": "doc",
        "path": "docs/reference/data-plane.md",
    }]


case("design-with-runtime-environments", "Design capabilities must have an empty supportedEnvironments array", design_runtime_fields)


def experimental_supported(d):
    entry = cap(d, "federated-execution-prototype")
    entry["supportedEnvironments"][0]["status"] = "supported"


case("experimental-supported-environment", "Experimental capabilities cannot claim a supported environment", experimental_supported)


def stable_no_executable(d):
    without_evidence(cap(d, "source-connector-kafka"))


case("stable-without-executable-evidence", "requires non-empty qualificationFeatureRefs or at least one executable evidence record", stable_no_executable)


def preview_no_executable(d):
    without_evidence(cap(d, "dataset-replication"))


case("preview-without-executable-evidence", "requires non-empty qualificationFeatureRefs or at least one executable evidence record", preview_no_executable)


def authority_lower_status(d):
    cap(d, "content-store")["links"]["authority"] = "docs/guides/fixture-preview-authority.md"


case("authority-status-lower-than-maturity", "exceeds authority status Preview", authority_lower_status)


def authority_historical(d):
    cap(d, "content-store")["links"]["authority"] = "docs/guides/fixture-historical-authority.md"


case("historical-authority-rejected", "is not valid for links.authority", authority_historical)


def authority_generated(d):
    cap(d, "content-store")["links"]["authority"] = "docs/guides/fixture-generated-authority.md"


case("generated-authority-rejected", "is not valid for links.authority", authority_generated)


def broken_relative_path(d):
    cap(d, "content-store")["links"]["contracts"] = ["docs/guides/does-not-exist-fixture.md"]


case("broken-relative-path", "path does not exist", broken_relative_path)


def broken_anchor(d):
    cap(d, "content-store")["knownRestrictions"][0]["reference"] = "docs/operations/backup.md#missing-fixture-anchor"


case("broken-relative-anchor", "heading anchor does not resolve", broken_anchor)


def missing_test_identifier(d):
    entry = cap(d, "content-store")
    for ev in entry["testCoverage"]["evidence"]:
        if ev["id"] == "content-store-concurrency-test":
            ev["name"] = "TestDoesNotExistFixture"
            ev["command"] = "go test -count=1 -run '^TestDoesNotExistFixture$' ./internal/store"


case("missing-test-identifier", "not found in", missing_test_identifier)


def unbounded_test_command(d):
    entry = cap(d, "content-store")
    for ev in entry["testCoverage"]["evidence"]:
        if ev["id"] == "content-store-concurrency-test":
            ev["command"] = "go test -count=1 ./internal/store TestConcurrentCommitsDoNotSilentlyLoseChanges"


case("unbounded-test-command", "must be a bounded selector", unbounded_test_command)


for name, expected, doc in cases:
    path = os.path.join(out_dir, name + ".json")
    with open(path, "w", encoding="utf-8") as fh:
        json.dump(doc, fh, indent=2)
        fh.write("\n")

with open(manifest, "w", encoding="utf-8") as fh:
    for name, expected, _ in cases:
        fh.write(f"{name}\t{expected}\n")
PY

failures=0
fail() {
  printf 'check-capability-support-matrix-test: FAIL: %s\n' "$*" >&2
  failures=1
}

# Positive checks: repository matrix and fixture-root copy both validate.
if ! "$CHECKER" >"$tmp/positive.out" 2>&1; then
  cat "$tmp/positive.out" >&2
  fail "repository matrix check failed"
fi
if ! "$CHECKER" --repo-root "$fixture_root" >"$tmp/positive-fixture.out" 2>&1; then
  cat "$tmp/positive-fixture.out" >&2
  fail "fixture-root matrix check failed"
fi

# Negative fixture cases: each must fail with the expected diagnostic.
while IFS=$'\t' read -r name expected; do
  [ -n "$name" ] || continue
  out="$tmp/cases/$name.out"
  rc=0
  set +e
  "$CHECKER" --repo-root "$fixture_root" --matrix "$tmp/cases/$name.json" --skip-doc-check >"$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -eq 0 ]; then
    fail "$name: expected validation failure, got success"
    continue
  fi
  if ! grep -Fq -- "$expected" "$out"; then
    cat "$out" >&2
    fail "$name: output missing expected diagnostic: $expected"
  fi
done < "$manifest"

# Stale and missing generated-doc checks.
echo "stale content" > "$tmp/stale.md"
rc=0
set +e
"$CHECKER" --repo-root "$fixture_root" --doc "$tmp/stale.md" >"$tmp/stale.out" 2>&1
rc=$?
set -e
if [ "$rc" -eq 0 ] || ! grep -Fq -- "generated Markdown view is stale" "$tmp/stale.out"; then
  cat "$tmp/stale.out" >&2
  fail "stale generated doc was not rejected"
fi

rc=0
set +e
"$CHECKER" --repo-root "$fixture_root" --doc "$tmp/missing.md" >"$tmp/missing.out" 2>&1
rc=$?
set -e
if [ "$rc" -eq 0 ] || ! grep -Fq -- "generated Markdown view is missing" "$tmp/missing.out"; then
  cat "$tmp/missing.out" >&2
  fail "missing generated doc was not rejected"
fi

# --write regenerates the doc and makes the check pass for that fixture root.
if ! "$CHECKER" --repo-root "$fixture_root" --doc "$tmp/written.md" --write >"$tmp/write.out" 2>&1; then
  cat "$tmp/write.out" >&2
  fail "--write failed on fixture root"
fi
if [ ! -s "$tmp/written.md" ]; then
  fail "--write did not create a non-empty Markdown view"
fi
if ! "$CHECKER" --repo-root "$fixture_root" --doc "$tmp/written.md" >"$tmp/written-check.out" 2>&1; then
  cat "$tmp/written-check.out" >&2
  fail "written Markdown view failed freshness check"
fi

# Generated view links every capability from its summary table.
if ! python3 - "$tmp/written.md" "$ROOT/docs/capability-support-matrix.json" <<'PY'
import json
import sys

doc_path, matrix_path = sys.argv[1:3]
with open(doc_path, encoding="utf-8") as fh:
    text = fh.read()
with open(matrix_path, encoding="utf-8") as fh:
    cap_ids = [cap["id"] for cap in json.load(fh)["capabilities"]]
summary = text.split("## Capabilities", 1)[0]
missing = [cap_id for cap_id in cap_ids if f"(`{cap_id}`)](#" not in summary]
if missing:
    print("missing summary links for: " + ", ".join(missing), file=sys.stderr)
    raise SystemExit(1)
PY
then
  fail "generated Markdown view does not link every capability from its summary"
fi

# Publication navigation checks: README.md and docs/README.md must keep a
# resolvable Markdown link to the generated capability matrix view.
nav_missing_readme="$tmp/nav-missing-readme"
build_fixture_root "$nav_missing_readme"
python3 - "$nav_missing_readme/README.md" <<'PY'
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as fh:
    text = fh.read()
text = text.replace(
    "(docs/reference/capability-support-matrix.md)",
    "(docs/reference/capabilities.md)",
)
with open(path, "w", encoding="utf-8") as fh:
    fh.write(text)
PY
rc=0
set +e
"$CHECKER" --repo-root "$nav_missing_readme" >"$tmp/nav-readme.out" 2>&1
rc=$?
set -e
if [ "$rc" -eq 0 ] || ! grep -Fq -- "README.md: must link to the capability support matrix view" "$tmp/nav-readme.out"; then
  cat "$tmp/nav-readme.out" >&2
  fail "README.md without a matrix link was not rejected"
fi

nav_missing_docs="$tmp/nav-missing-docs"
build_fixture_root "$nav_missing_docs"
python3 - "$nav_missing_docs/docs/README.md" <<'PY'
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as fh:
    text = fh.read()
text = text.replace(
    "(reference/capability-support-matrix.md)",
    "(reference/capabilities.md)",
)
with open(path, "w", encoding="utf-8") as fh:
    fh.write(text)
PY
rc=0
set +e
"$CHECKER" --repo-root "$nav_missing_docs" >"$tmp/nav-docs.out" 2>&1
rc=$?
set -e
if [ "$rc" -eq 0 ] || ! grep -Fq -- "docs/README.md: must link to the capability support matrix view" "$tmp/nav-docs.out"; then
  cat "$tmp/nav-docs.out" >&2
  fail "docs/README.md without a matrix link was not rejected"
fi

nav_bad_anchor="$tmp/nav-bad-anchor"
build_fixture_root "$nav_bad_anchor"
python3 - "$nav_bad_anchor/README.md" <<'PY'
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as fh:
    text = fh.read()
text = text.replace(
    "(docs/reference/capability-support-matrix.md)",
    "(docs/reference/capability-support-matrix.md#missing-fixture-anchor)",
)
with open(path, "w", encoding="utf-8") as fh:
    fh.write(text)
PY
rc=0
set +e
"$CHECKER" --repo-root "$nav_bad_anchor" >"$tmp/nav-anchor.out" 2>&1
rc=$?
set -e
if [ "$rc" -eq 0 ] || ! grep -Fq -- "unresolved heading anchor" "$tmp/nav-anchor.out"; then
  cat "$tmp/nav-anchor.out" >&2
  fail "README.md matrix link with an unresolved anchor was not rejected"
fi

if [ "$failures" -ne 0 ]; then
  exit 1
fi
echo "check-capability-support-matrix-test: OK: positive matrix and negative fixture diagnostics passed"
