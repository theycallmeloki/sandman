#!/usr/bin/env bash
# Deterministic self-test for scripts/check-markdown-links.sh.
#
# Proves that valid internal relative links and GitHub heading anchors pass
# (including duplicate-heading suffixes, punctuation/code slugs, images,
# external links, fenced/inline code, and frozen archive prose), while broken
# relative file targets, broken heading anchors, and links escaping the
# repository fail with file:line diagnostics.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUNNER="$ROOT/scripts/check-markdown-links.sh"
[ -x "$RUNNER" ] || { echo "check-markdown-links-test: $RUNNER is not executable" >&2; exit 1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/sandman-link-check-test.XXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT

out="$tmp/out.txt"
case_dir=""
case_no=0

new_case() {
  case_no=$((case_no + 1))
  case_dir="$tmp/case-$case_no"
  mkdir -p "$case_dir"
}

write_file() {
  local rel="$1"
  mkdir -p "$case_dir/$(dirname "$rel")"
  cat > "$case_dir/$rel"
}

expect_rc() {
  local want="$1"
  local rc=0
  set +e
  "$RUNNER" --root "$case_dir" >"$out" 2>&1
  rc=$?
  set -e
  if [ "$rc" -ne "$want" ]; then
    echo "check-markdown-links-test: FAIL: case $case_no: expected exit $want, got $rc" >&2
    cat "$out" >&2
    exit 1
  fi
}

assert_has() {
  if ! grep -Fq -- "$1" "$out"; then
    echo "check-markdown-links-test: FAIL: case $case_no: output missing '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}

assert_not_has() {
  if grep -Fq -- "$1" "$out"; then
    echo "check-markdown-links-test: FAIL: case $case_no: output unexpectedly contains '$1'" >&2
    cat "$out" >&2
    exit 1
  fi
}

# 1. Valid repository fixture: relative files, directories, images, anchors,
#    duplicate heading suffixes, punctuation/code slugs, inline/self anchors,
#    external links, fenced/inline code, and frozen archive anchors all pass.
new_case
write_file "README.md" <<'EOF'
# Demo

See [guide](docs/guide.md#limits), [duplicate](docs/guide.md#limits-1),
[punctuation](docs/guide.md#punctuation--code), [self](#demo), and
[asset](docs/asset.txt), plus ![image](docs/image.png) and [directory](docs/).

External [web](https://example.com/missing) and [mail](mailto:x@example.com)
are ignored. Inline code `[broken](docs/missing.md)` is ignored.

```md
[broken](docs/missing.md)
[broken anchor](docs/guide.md#not-a-heading)
```

EOF
write_file "docs/guide.md" <<'EOF'
# Guide

## Limits

## Limits

## Punctuation & `code`

## Daemon state directory (`<state>/`)
EOF
write_file "docs/asset.txt" <<'EOF'
asset
EOF
write_file "docs/image.png" <<'EOF'
image
EOF
write_file "docs/audits/archive/notes.md" <<'EOF'
# Archive notes

## Removed later
EOF
write_file "docs/audits/archive/old.md" <<'EOF'
# Old record

Frozen archive [anchor](notes.md#removed-section) keeps its original anchor.
EOF
write_file "docs/adr/0001-example.md" <<'EOF'
# ADR example

[state anchor](../guide.md#daemon-state-directory-state)
EOF
# Also verify a valid link to the state-directory slug from a non-root file.
write_file "deploy/README.md" <<'EOF'
# Deploy

See [guide](../docs/guide.md#daemon-state-directory-state).
EOF
expect_rc 0
assert_has "link-check: OK"

# 2. Broken relative file target and broken image target fail with file:line
#    and the resolved path.
new_case
write_file "README.md" <<'EOF'
# Demo

See [missing](docs/nope.md) and ![missing image](docs/nope.png).
EOF
expect_rc 1
assert_has "README.md:3:"
assert_has "broken relative link 'docs/nope.md'"
assert_has "'docs/nope.md' does not exist"
assert_has "broken relative link 'docs/nope.png'"
assert_has "link-check: FAILED"

# 3. Broken same-file heading anchor fails and suggests the nearest slug.
new_case
write_file "README.md" <<'EOF'
# Existing heading

See [bad](#existng).
EOF
expect_rc 1
assert_has "README.md:3:"
assert_has "broken heading anchor '#existng'"
assert_has "did you mean '#existing-heading'?"

# 4. Duplicate headings follow GitHub's -1 suffix: #repeat and #repeat-1 pass,
#    #repeat-2 fails; punctuation slug mismatch fails.
new_case
write_file "docs/guide.md" <<'EOF'
# Guide

## Repeat

## Repeat

## Punctuation & `code`
EOF
write_file "README.md" <<'EOF'
# Demo

[first](docs/guide.md#repeat)
[second](docs/guide.md#repeat-1)
[third](docs/guide.md#repeat-2)
[wrong punctuation](docs/guide.md#punctuation-code)
EOF
expect_rc 1
assert_has "README.md:5:"
assert_has "broken heading anchor '#repeat-2' in 'docs/guide.md'"
assert_has "README.md:6:"
assert_has "broken heading anchor '#punctuation-code' in 'docs/guide.md'"
assert_not_has "README.md:3:"
assert_not_has "README.md:4:"

# 5. Archive prose is frozen for anchors, but relative file targets in archive
#    Markdown must still resolve.
new_case
write_file "docs/audits/archive/old.md" <<'EOF'
# Old record

[stale anchor](notes.md#removed-section)
[broken target](missing.md)
EOF
write_file "docs/audits/archive/notes.md" <<'EOF'
# Archive notes
EOF
expect_rc 1
assert_has "docs/audits/archive/old.md:4:"
assert_has "broken relative link 'missing.md'"
assert_not_has "removed-section"

# 6. A relative link that resolves outside the repository fails.
new_case
write_file "README.md" <<'EOF'
# Demo

[outside](../../etc/passwd)
EOF
expect_rc 1
assert_has "README.md:3:"
assert_has "resolves outside the repository"

# 7. Links outside the checked document scope are not scanned.
new_case
write_file "README.md" <<'EOF'
# Demo
EOF
write_file "web/eva/README.md" <<'EOF'
# Out of scope

[broken](missing.md)
EOF
expect_rc 0

# 8. Markdown and HTML images require alt text and existing local targets.
new_case
write_file "README.md" <<'EOF'
# Demo

![](docs/image.png)
<img src="docs/missing.png">
<img alt="present" src="docs/image.png">
EOF
write_file "docs/image.png" <<'EOF'
image
EOF
expect_rc 1
assert_has "README.md:3:"
assert_has "image 'docs/image.png' has no alt text"
assert_has "README.md:4:"
assert_has "image 'docs/missing.png' has no alt text"
assert_has "broken relative image 'docs/missing.png'"
assert_has "'docs/missing.png' does not exist"
assert_not_has "README.md:5:"

# 9. Editorial prose, punctuation, navigation wording, and image order are not
#    enforced when real assets and links resolve.
new_case
write_file "README.md" <<'EOF'
# Demo — editorial punctuation

Next: [Start here](docs/guide.md#welcome)

![second image](docs/image.png)

TODO: polish the toolbar prose later.

![first image](docs/image.png)
EOF
write_file "docs/guide.md" <<'EOF'
# Guide

## Welcome
EOF
write_file "docs/image.png" <<'EOF'
image
EOF
expect_rc 0
assert_has "link-check: OK"

# 10. The production repository passes the checker.
new_case
set +e
"$RUNNER" --root "$ROOT" >"$out" 2>&1
rc=$?
set -e
if [ "$rc" -ne 0 ]; then
  echo "check-markdown-links-test: FAIL: production repository failed link check" >&2
  cat "$out" >&2
  exit 1
fi
assert_has "link-check: OK"

echo "check-markdown-links-test: OK"
