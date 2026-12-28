# Internal Markdown link and anchor checking

Status: Stable — active contributor procedure for repository documentation links.

`scripts/check-markdown-links.sh` is the deterministic guard for internal
Markdown relative links, heading anchors, and image references. It runs as part of
`scripts/check-lifecycle-docs-policy.sh` in both static and full modes, so the
existing Go workflow and release-qualification path execute it without a
separate CI job. The documentation policy itself lives in
[documentation-conventions.md](../documentation-conventions.md); this page
covers checker scope, slug rules, diagnostics, and fixes.

## What is checked

The checker scans Markdown files in the working tree:

- `README.md`, `CONTRIBUTING.md`, and `SECURITY.md` at the repository root;
- every `*.md` file under `docs/`, `deploy/`, and `examples/`.

For each inline Markdown link or image it checks:

1. **Relative file targets** resolve to an existing file or directory inside
   the repository. Targets are resolved relative to the linking file, or from
   the repository root when they start with `/`.
2. **Heading anchors** (`#fragment` or `path.md#fragment`) resolve to a
   GitHub-flavored heading slug in the target Markdown file. Slugs are
   lowercased, punctuation is removed, spaces become hyphens, inline code and
   punctuation keep their text, and duplicate headings receive GitHub's
   `-1`, `-2`, ... suffixes.

External URLs (`https://`, `http://`, other URI schemes, and protocol-relative
`//` links), `mailto:` links, fenced code blocks, inline code spans, and HTML
comments are ignored. Markdown images and HTML `<img>` tags must have non-empty
alt text, and local image targets are resolved and checked like links.

## Running the checker

```sh
scripts/check-markdown-links.sh
scripts/check-lifecycle-docs-policy.sh --static-only   # includes the link checker
scripts/check-lifecycle-docs-policy.sh                 # includes the link checker plus Go guards
scripts/check-markdown-links-test.sh                   # checker self-test
```

`make check-lifecycle-docs-policy` runs the full policy gate, including the
link checker. The checker exits `0` when all links and anchors pass, `1` with
`file:line` failures otherwise, and `2` on usage errors.

## Fixing failures

Each failure names the source file and line, the unresolved target, and a hint:

- **Broken relative link**: open the linking file and update the path relative
  to that file's directory. For example, a link in `docs/operations/` to
  `docs/contributing/guide.md` is `../contributing/guide.md`, not
  `../guide.md`. Confirm the target exists and stays inside the repository;
  paths that escape the repository fail. Links to directories (such as
  `docs/adr/`) are allowed when the directory exists.
- **Broken heading anchor**: open the target file and use the heading's
  GitHub slug. Lowercase the heading, replace spaces with hyphens, remove
  punctuation such as `:`, `,`, `.`, `/`, `(`, and `)`, and keep letters,
  digits, underscores, and existing hyphens. A heading such as
  `## Daemon state directory (`<state>/`)` becomes
  `#daemon-state-directory-state`. If a heading is duplicated, the first
  occurrence uses `#name`, then `#name-1`, `#name-2`, and so on; link to the
  exact occurrence. The checker prints the nearest matching slug when one is
  close to the requested anchor.
- **Link outside the repository**: replace the path with a repository-relative
  target. Do not link to files outside the checkout.
- **Anchor-only links**: confirm the heading exists in the same file. Prefer
  linking a file plus anchor when referring to another document.

## Self-test

`scripts/check-markdown-links-test.sh` builds temporary repository fixtures
and proves that valid links, images, external URLs, code examples, duplicate
heading suffixes, and GitHub punctuation/code slug rules pass. Broken targets,
missing image alt text, invalid anchors and paths outside the repository fail
with diagnostics. It also runs the checker
against the repository itself and requires a passing result.
