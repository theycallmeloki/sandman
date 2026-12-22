# Capability maturity and support-matrix schema

Status: Design — schema contract for capability maturity and support-matrix
entries; implemented by `docs/capability-support-matrix.json`,
`scripts/check-capability-support-matrix.sh`, and the generated human view
[capability-support-matrix.md](capability-support-matrix.md).

This document defines the contract for a machine-readable capability support
matrix. A capability entry records what a user or operator may rely on for one
capability: its maturity, supported environments, known restrictions, recovery
semantics, compatibility guarantees, evidence, trusted network assumptions, and
authoritative links.

The matrix is metadata about capabilities; it does not replace the
authoritative contract documents it links to and does not redefine the
evidence ladder in
[qualification-levels.md](../contributing/qualification-levels.md). Every
field below is part of this schema revision unless marked `Reused`; the
canonical source path is `docs/capability-support-matrix.json`, validated by
`scripts/check-capability-support-matrix.sh` (`make check-capability-support-matrix`)
and rendered into the generated human view
[capability-support-matrix.md](capability-support-matrix.md).

## Relationship to existing schemes

The support matrix must agree with the repository's existing maturity,
qualification, compatibility, trust, and boundary contracts rather than
introduce parallel vocabularies.

| Existing scheme | Authority | How the matrix uses it | What the matrix must not do |
| --- | --- | --- | --- |
| Documentation maturity labels | [documentation-conventions.md](../documentation-conventions.md) | `maturity` uses the four runtime capability labels `Stable`, `Preview`, `Experimental`, and `Design` with the same meanings, compatibility expectations, and review rules. | Do not add `Current`, `Bounded`, `Proposed`, `Historical`, or `Generated` as capability maturity values. |
| Qualification levels `L1`-`L6` | [qualification-registry.json](../qualification-registry.json) and [qualification-levels.md](../contributing/qualification-levels.md) | `testCoverage.qualificationFeatureRefs` references existing feature `id` values. The matrix reads evidence and observed levels from the qualification registry. | Do not copy `observedLevel`, redefine the ladder, duplicate evidence/gaps, or infer maturity from a level. |
| Cross-release compatibility | [compatibility.md](compatibility.md), [architecture/compatibility.md](../architecture/compatibility.md), [compatibility-support-policy.md](../contributing/compatibility-support-policy.md), and [upgrade-compatibility.md](../operations/upgrade-compatibility.md) | `compatibilityGuarantees.supportWindow` distinguishes the supported release window from current-release-only behavior and no guarantee; `linux-amd64` remains the release-qualification platform baseline. | Do not invent another support window, imply older releases are qualified, or inherit one platform's evidence for another platform. |
| Worker/daemon capability negotiation | [capabilities.md](capabilities.md) | Protocol and feature advertisement strings remain governed by the negotiation contract; this matrix describes capability-level support, not wire advertisement fields. | Do not treat an advertised capability string as proof of support or compatibility. |
| Trust boundary | [authentication.md](../operations/authentication.md), [sandman-threat-model.md](../concepts/sandman-threat-model.md), and [feature-boundaries.md](../architecture/feature-boundaries.md) | Every non-design entry states its trusted-network assumptions, required controls, and residual risk. | Do not claim untrusted-network safety, tenant isolation, daemon TLS, or per-worker identity that the current boundary does not provide. |
| Implemented-versus-deferred boundaries | [feature-boundaries.md](../architecture/feature-boundaries.md) | Entries for bounded slices link both the implemented slice and the design record where applicable; design-only entries link the design record and remain `Design`. | Do not present deferred design text as a current runtime support claim. |
| State, lifecycle, and recovery | [durability.md](../architecture/durability.md), [lifecycle-models.md](../architecture/lifecycle-models.md), [state-ownership.md](../operations/state-ownership.md), and [recovery-indexes.md](../operations/recovery-indexes.md) | `recoverySemantics` states durability class, crash/restart behavior, and the recovery procedure link. | Do not redefine state ownership or promise recovery behavior absent from the authoritative lifecycle and state contracts. |

### Maturity labels

| Label | Matrix meaning | Validation consequences |
| --- | --- | --- |
| **Stable** | Implemented current behavior, authoritative contract, or active policy for its stated scope; safe to rely on for automation and operator procedures within that scope. | Compatible with the supported release window, requires a migration path for breaking changes, and cannot exceed the `Status:` label of its authoritative document. |
| **Preview** | Implemented bounded slice with an opt-in/default gate, stated remaining limitations, and a real but evolving contract. | Uses `current-release-only` compatibility with documented migration when feasible; must state at least one known restriction and its activation gate. |
| **Experimental** | Prototype, spike, or bounded harness for evaluation and development only; no production or compatibility promise. | Uses `none` for compatibility window and migration; must declare its evaluation environment and at least one restriction; can never use `supported` environment status. |
| **Design** | Proposal or design record describing intended behavior; not evidence of current runtime behavior. | Has no supported environments or compatibility surfaces, must keep its authoritative design record as `Design`, and carries no runtime support claim. |

`Historical` and `Generated` are document provenance labels from
[documentation-conventions.md](../documentation-conventions.md), not
capability maturity values. A historical record is not an active capability
entry; a generated page derives from a source contract and is not an
independent capability entry.

### Qualification levels are orthogonal

Qualification levels measure evidence depth; capability maturity measures the
support and compatibility commitment. Neither field is derived from the other:

- A capability at `L4` is not automatically `Stable`; an `L5` feature does not
  promote its capability without the review rules in
  [documentation-conventions.md](../documentation-conventions.md).
- A `Stable` capability must still cite executable evidence or a
  qualification feature; its maturity does not excuse missing evidence.
- `qualificationFeatureRefs` is a many-to-many mapping: several capabilities
  may reference one qualification feature, and one capability may reference
  several features. When a capability and a qualification feature cover the
  same scope, prefer the same identifier rather than creating two names.
- Qualification `gaps` stay authoritative in the qualification registry.
  Operator-visible consequences belong in `knownRestrictions` with a link to
  the contract; evidence gaps are not copied into the matrix.

### Support windows and platforms

`compatibilityGuarantees.supportWindow` uses these values:

- `supported-release-window` — the compatibility support window defined by
  [compatibility-support-policy.md](../contributing/compatibility-support-policy.md):
  current release `N`, previous `N-1`, and oldest supported `N-2`, by release
  order. A `fail` outcome is an explicit refusal, not permission to fall back.
- `current-release-only` — the documented slice is a real contract in the
  current release, but a later release may change it with a release note and
  migration guidance where feasible; no cross-release window is promised.
- `none` — no compatibility guarantee (Experimental and Design).

`linux-amd64` is the required release-qualification platform under the
compatibility policy. Other platforms are separate evidence only: a
`supported` or `limited` environment entry for another platform needs its own
evidence references and never inherits `linux-amd64` results.

### Trusted-network assumptions

Sandman is designed for one team on a private network with one control plane
per LAN. The default deployment has no daemon TLS, no complete route
authorization, and no per-worker identity; see
[authentication.md](../operations/authentication.md) and
[sandman-threat-model.md](../concepts/sandman-threat-model.md). Capability
entries must state the assumptions and residual risk for their own surfaces.
In particular:

- A capability with an HTTP API, CLI, worker protocol, or remote transport
  surface cannot claim support on an untrusted network.
- Optional controls (for example the shared worker token, project-scoped
  RBAC, or pinned replication peer keys) are described as opt-in controls,
  not as a general replacement for network isolation.
- Design entries may describe intended trust assumptions, but they do not
  activate a deferred trust boundary or qualify a deployment shape.

## Top-level document shape

Canonical source: `docs/capability-support-matrix.json`. Unknown fields are
rejected; adding a field requires a schema revision and an update to this
document in the same change.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `schemaVersion` | integer | Yes | Reused | Must be `1` for this schema revision. |
| `kind` | string | Yes | Reused | Must be `sandman-capability-support-matrix`. |
| `capabilities` | array of capability entries | Yes | Proposed | Non-empty; unique `id`; entries validated by the rules below. |

```json
{
  "schemaVersion": 1,
  "kind": "sandman-capability-support-matrix",
  "capabilities": []
}
```

The empty array above is only the document skeleton; a published matrix
must contain at least one capability entry.

## Capability entry fields

All fields in a capability entry are required unless marked optional. Fields
marked `Reused` follow the existing naming/shape conventions in
`qualification-registry.json` or the linked documentation contracts; fields
marked `Proposed` are new support-matrix fields.

### Identity, classification, and activation

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `id` | string | Yes | Reused | Lowercase kebab-case matching `^[a-z0-9]+(?:-[a-z0-9]+)*$`; unique across the document; stable once published. May equal a qualification feature id when scopes coincide. |
| `name` | string | Yes | Reused | Non-empty human-readable capability name. |
| `area` | string | Yes | Reused | Must equal an `area` value present in `qualification-registry.json`; new areas are introduced in the qualification registry rather than only here. |
| `summary` | string | Yes | Reused | Short description of the supported scope, including the implemented slice for `Preview` and the design scope for `Design`. |
| `maturity` | enum | Yes | Proposed | One of `Stable`, `Preview`, `Experimental`, `Design`. Must satisfy the maturity invariants below. |
| `activation.mode` | enum | Yes | Proposed | One of `default`, `opt-in`, `test-only`, `none`. `none` is allowed only for `Design`; `test-only` only for `Experimental`. |
| `activation.gate` | string or null | Yes | Proposed | Non-empty configuration/opt-in gate for `opt-in` and `test-only`; must be `null` for `default` and `none`. |

### Supported environments

`supportedEnvironments` is an array of environment claim objects. It must be
empty for `Design`. `supported` and `limited` entries require at least one
`evidenceRefs` entry that resolves to an evidence record in the same
capability entry.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `kind` | enum | Yes | Proposed | One of `platform`, `deployment-shape`, `storage`, `transport`, `runtime`. |
| `id` | string | Yes | Proposed | Lowercase kebab-case; unique within the capability entry. Examples: `linux-amd64`, `single-daemon`, `multi-host-fleet`, `local-filesystem`, `private-lan`, `in-process-fake-peer`. |
| `status` | enum | Yes | Proposed | One of `supported`, `limited`, `unverified`, `unsupported`. `supported` means usable within the capability's stated scope; `limited` requires conditions; `unverified` means not tested/qualified here; `unsupported` means explicitly unsupported. |
| `conditions` | array of strings | Conditional | Proposed | Non-empty when `status` is `limited`; describes prerequisites or boundaries. May be empty otherwise. |
| `evidenceRefs` | array of strings | Conditional | Proposed | Required non-empty for `supported` and `limited`; each value must match an evidence `id` in `testCoverage.evidence`. May be empty for `unverified` and `unsupported`. |

Maturity rules for environments:

- **Stable**, **Preview**: at least one `supported` or `limited` entry, each
  evidence-backed; no `supported`/`limited` claim without evidence.
- **Experimental**: no `supported` entries; at least one `limited` evaluation
  entry with conditions and evidence (for example an in-process harness or a
  test-only backend).
- **Design**: `supportedEnvironments` must be `[]`.

### Known restrictions

`knownRestrictions` is an array of operator-visible limitations. It must be
non-empty for `Preview` and `Experimental`. `Stable` may use `[]` only when no
known restriction exists. Each restriction has its own stable identifier.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `id` | string | Yes | Proposed | Lowercase kebab-case; unique within the capability entry. |
| `summary` | string | Yes | Proposed | Non-empty description of the restriction. |
| `severity` | enum | Yes | Proposed | One of `blocking`, `limitation`, `caveat`. `blocking` means the capability cannot be used in the affected scope; `limitation` bounds normal use; `caveat` is an operational note. |
| `environmentIds` | array of strings | No | Proposed | Optional environment `id` references; unique and resolving within the capability entry. Omitted means applies to the capability generally. |
| `surfaces` | array of surface enum values | No | Proposed | Optional subset of `compatibilityGuarantees.surfaces` values; omit when the restriction is not surface-specific. |
| `workaround` | string | No | Proposed | Optional non-empty mitigation or alternative. |
| `reference` | string | No | Proposed | Optional repo-relative Markdown path with optional heading anchor; must resolve. Use for the authoritative limitation text. |

Do not use `knownRestrictions` as a copy of qualification evidence gaps; cite
the qualification feature instead, and state only the operator-visible effect.

### Recovery semantics

`recoverySemantics` states how capability state behaves across crashes and
restarts. It must agree with the state and lifecycle contracts linked from the
entry.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `durability` | enum | Yes | Proposed | One of `durable` (authoritative persisted state), `rebuildable` (derived state recoverable from authority), `ephemeral` (lost on restart by design), `none` (no capability state). `Design` must use `none`. |
| `crashBehavior` | string | Yes | Proposed | Non-empty description of crash/restart recovery behavior; for `none`/`Design`, explicitly state that there is no durable capability state. |
| `restartBehavior` | string | Yes | Proposed | Non-empty description of what survives restart, what is validated, and what is lost or rebuilt. |
| `recoveryProcedure` | string or null | Yes | Proposed | Repo-relative Markdown path with optional heading anchor, or `null`. Must be non-null for `Stable`, `Preview`, and `Experimental` when `durability` is `durable` or `rebuildable`; must be `null` for `Design`. |

### Compatibility guarantees

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `surfaces` | array of surface enum values | Yes | Proposed | Values: `http-api`, `cli`, `json-contracts`, `persisted-state`, `worker-protocol`, `config`, `events`, `metrics`, `sdk`. Must be non-empty for `Stable` and `Preview`; must be `[]` for `Design`; may be empty or list evaluated surfaces for `Experimental`. Extend this enum only with this schema document. |
| `supportWindow` | enum | Yes | Proposed | One of `supported-release-window`, `current-release-only`, `none`. Required values by maturity are in the invariant table. |
| `migrationPath` | enum | Yes | Proposed | One of `required`, `documented-when-feasible`, `none`. `Stable` requires `required`; `Preview` requires `documented-when-feasible`; `Experimental` and `Design` use `none`. |
| `statement` | string | Yes | Proposed | Non-empty capability-specific description of the compatibility promise, including what is excluded. For `Experimental` and `Design`, must explicitly state that no compatibility guarantee applies. |
| `exceptions` | array of strings | No | Proposed | Optional explicit deviations or excluded surfaces; each non-empty. |

### Trusted-network assumptions

`trustedNetworkAssumptions` is an array of assumption objects. It must be
non-empty for `Stable`, `Preview`, and `Experimental`; `Design` may use `[]`
or state design assumptions.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `statement` | string | Yes | Proposed | Non-empty assumption about network placement, caller identity, or peer trust. |
| `requiredControls` | array of strings | Yes | Proposed | Non-empty controls required for the assumption to hold (for example private network isolation, configured auth mode, shared worker token, pinned peer keys); use `[]` only when no additional control is required beyond the deployment baseline. |
| `residualRisk` | string | Yes | Proposed | Non-empty description of what the control does not protect against. |
| `environmentIds` | array of strings | No | Proposed | Optional environment `id` references; unique and resolving within the capability entry. Omitted means applies to all environments. |

### Test coverage and evidence

`testCoverage` links the matrix to existing evidence without creating a second
evidence ladder. Evidence `kind` values are the same vocabulary used by
`qualification-registry.json`; if that vocabulary changes, both documents and
validators change together.

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `qualificationFeatureRefs` | array of strings | Yes | Reused | Unique `id` values that must exist in `qualification-registry.json` `features`. May be empty only when the maturity rules allow capability-level evidence instead. |
| `evidence` | array of evidence objects | Yes | Proposed | Unique evidence `id` values within the capability. Empty allowed only for `Design`; environment `evidenceRefs` must resolve. |

Each evidence object:

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `id` | string | Yes | Proposed | Lowercase kebab-case; unique within the capability entry. |
| `kind` | enum | Yes | Reused | One of `doc`, `schema`, `adr`, `test`, `benchmark`, `script`, `gate`, `ci`, `baseline`. |
| `path` | string | Yes | Reused | Repo-relative path that exists; no absolute paths or paths escaping the repository root. |
| `name` | string | Conditional | Reused | Required for `test` and `benchmark`; must be a test/benchmark identifier that occurs in the cited file. |
| `command` | string | Conditional | Reused | Required for `test` and `benchmark`; must be a bounded selector for the named test/benchmark (for example a `-run`/`-bench` selector, not a full suite). |
| `note` | string | No | Reused | Optional non-empty context. |
| `caveat` | string | No | Reused | Optional non-empty scope limitation (environment, shim, fixture, or unrun aspect). |

Executable evidence kinds are `test`, `benchmark`, `script`, `gate`, `ci`,
and `baseline`. Documentation kinds are `doc`, `schema`, and `adr`.

Maturity rules for coverage:

- **Stable**, **Preview**: `qualificationFeatureRefs` must be non-empty, or
  `evidence` must include at least one executable evidence record. Every
  `supported`/`limited` environment must reference an evidence record.
- **Experimental**: `qualificationFeatureRefs` or `evidence` must be
  non-empty; documentation-only evidence is allowed but must state the
  prototype/harness scope.
- **Design**: both arrays may be empty; design links belong in `links`.

### Links

`links` points to the authoritative documents and related entries. All paths
are repo-relative and must resolve; Markdown heading anchors follow the same
checker rules as [link-checking.md](../contributing/link-checking.md).

| Field | Type | Required | Origin | Rules |
| --- | --- | --- | --- | --- |
| `authority` | string | Yes | Proposed | Repo-relative Markdown path to the primary contract/design document. Must exist, carry exactly one canonical inline `Status:` label, and satisfy the authority-status rule below. |
| `contracts` | array of strings | No | Proposed | Optional repo-relative paths to contracts, schemas, or additional contract documents. |
| `operations` | array of strings | No | Proposed | Optional repo-relative paths to operator procedures or runbooks. |
| `adrs` | array of strings | No | Proposed | Optional repo-relative Markdown paths under `docs/adr/`; ADRs keep their own `Proposed`/`Accepted`/`Superseded` vocabulary. |
| `relatedCapabilities` | array of strings | No | Proposed | Optional unique `id` values of other capability entries; no self-reference. |

Authority-status rule:

- The `maturity` rank must not exceed the authority document's canonical
  `Status:` rank: `Design < Experimental < Preview < Stable`.
- `Design` entries must have an authority document labeled `Design`.
- `Historical` and `Generated` documents are not valid as `links.authority`.
- A lower-ranked capability may cite a higher-ranked document only when the
  document explicitly states the bounded/experimental/design slice boundary;
  reviewers verify that boundary text rather than relying on the rank check
  alone.

## Maturity invariants

The validator enforces the following matrix in addition to field-level
types and references.

| Field/rule | Stable | Preview | Experimental | Design |
| --- | --- | --- | --- | --- |
| `activation.mode` | `default` or `opt-in` | `default` or `opt-in` | `opt-in` or `test-only` | `none` |
| `activation.gate` | non-null for `opt-in`, null for `default` | non-null for `opt-in`, null for `default` | always non-null | `null` |
| `supportedEnvironments` | ≥1 `supported`/`limited`, evidence-backed | ≥1 `supported`/`limited`, evidence-backed | ≥1 `limited`, no `supported`, conditions + evidence backed | `[]` |
| `knownRestrictions` | `[]` only if none known | ≥1 | ≥1 | may be empty |
| `recoverySemantics.recoveryProcedure` | non-null if `durable`/`rebuildable` | non-null if `durable`/`rebuildable` | non-null if `durable`/`rebuildable` | `null`, durability `none` |
| `compatibilityGuarantees.surfaces` | non-empty | non-empty | may be empty | `[]` |
| `supportWindow` | `supported-release-window` | `current-release-only` | `none` | `none` |
| `migrationPath` | `required` | `documented-when-feasible` | `none` | `none` |
| `trustedNetworkAssumptions` | ≥1 | ≥1 | ≥1 | may be empty |
| `testCoverage` | feature refs or executable evidence | feature refs or executable evidence | feature refs or evidence non-empty | may be empty |
| `links.authority` status | `Stable` | `Preview` or `Stable` | `Experimental`, `Preview`, or `Stable` | `Design` |

Additional cross-checks:

1. Every cited repository path exists; every Markdown relative file link and
   heading anchor resolves; no path escapes the repository root.
2. Every `qualificationFeatureRefs` value exists in
   [qualification-registry.json](../qualification-registry.json); no
   `observedLevel` is stored or compared here.
3. Environment and evidence references resolve; `relatedCapabilities` resolve;
   no duplicate ids inside an entry and no duplicate capability ids.
4. Every `supported`/`limited` environment has at least one evidence
   reference; `limited` has non-empty conditions.
5. `test`/`benchmark` evidence names occur in the cited file; commands are
   bounded selectors. Static checking mirrors the style of
   `scripts/check-qualification-registry.sh`.
6. No entry may claim an environment, trust boundary, or compatibility
   guarantee contradicted by its authority document, the trust-boundary
   documents, or the compatibility policy. Validation failures are
   deterministic diagnostics naming the field and rule; the check is offline,
   static, and bounded (no network, Docker, cluster, or full test suite).

## Authoring and migration guidance

1. **Start from the authority document.** Classify the capability from what
   is implemented in the tree using the rules in
   [documentation-conventions.md](../documentation-conventions.md). If there
   is no authoritative document, add or fix one before adding the matrix
   entry. Do not raise a matrix label above the authority document's label.
2. **Reuse existing identifiers.** Use the same `id` as a qualification
   feature when the capability covers that feature's scope; otherwise choose a
   behavior-named capability id and list the qualification feature ids in
   `qualificationFeatureRefs`. Reuse `area` values from the qualification
   registry.
3. **Record support only where evidence exists.** Every environment claim
   points to an evidence record; every executable evidence record names a real
   path, identifier, and bounded command. Do not copy tests from another
   capability or claim a platform because `linux-amd64` passed. Record
   unverified or unsupported environments explicitly with `status` rather than
   omitting them when they affect operator expectations.
4. **State the slice and its gate.** `Preview` entries name the implemented
   slice, opt-in/default gate, and remaining limitations. `Experimental`
   entries name the evaluation harness/backend and have no production support
   claim. `Design` entries link the design record and any separate bounded
   slice, with no runtime support fields populated.
5. **State recovery and trust explicitly.** Use `durable`, `rebuildable`,
   `ephemeral`, or `none`; link the recovery procedure when recovery is
   promised. State the private-network assumption, required controls, and
   residual risk; do not imply untrusted-network support.
6. **Promote or demote in one change.** Promotion or demotion updates the
   authority document `Status:` line, the matrix entry, relevant evidence and
   restrictions, the docs-home row where present, and any linked design/slice
   docs in the same change. `Stable` and `Preview` promotions or demotions
   need maintainer sign-off per
   [documentation-conventions.md](../documentation-conventions.md).
7. **Retire cleanly.** Remove retired capabilities from the active matrix
   once no current authority remains; do not assign a `Historical` maturity
   value. Follow the archive rules in
   [naming-and-archive-policy.md](../naming-and-archive-policy.md) for the
   retired document.
8. **Keep history out of active entries.** Do not put development chronology,
   milestone/gate codes, private tracker identifiers, audit-round labels, or
   worktree/process narration in capability entries. Name behavior,
   contract, release versions, and evidence paths as required by the
   [documentation style and navigation guide](../contributing/documentation-style-and-navigation.md).
9. **Migrate legacy labels carefully.** The docs-home labels `Current`,
   `Bounded / opt-in`, `Proposed / design`, and similar map to canonical
   labels through [documentation-conventions.md](../documentation-conventions.md);
   do not introduce those legacy labels into the matrix. Review each page's
   behavior and evidence rather than mechanically converting labels.

## Example entries

These examples are illustrative schema examples, not a claim that the matrix
exists or that wording is final. All paths and identifiers refer to the
current tree.

### Stable: worker input cache

```json
{
  "id": "worker-input-cache",
  "name": "Worker input caching and scheduler affinity",
  "area": "fleet",
  "summary": "Local content-addressed worker input cache with verified reads, eviction, scheduler affinity, and cache reporting.",
  "maturity": "Stable",
  "activation": {
    "mode": "opt-in",
    "gate": "Worker -cache-dir or SANDMAN_WORKER_CACHE_DIR configuration."
  },
  "supportedEnvironments": [
    {
      "kind": "platform",
      "id": "linux-amd64",
      "status": "supported",
      "conditions": [],
      "evidenceRefs": ["cache-unit-test"]
    },
    {
      "kind": "deployment-shape",
      "id": "multi-host-fleet",
      "status": "limited",
      "conditions": [
        "Cache directory is local to each worker; the cache is rebuildable derived state and never proof of correctness."
      ],
      "evidenceRefs": ["cache-unit-test"]
    }
  ],
  "knownRestrictions": [
    {
      "id": "disabled-by-default",
      "summary": "Input caching is disabled until a local cache directory is configured on the worker.",
      "severity": "caveat",
      "workaround": "Configure -cache-dir or SANDMAN_WORKER_CACHE_DIR on each worker.",
      "reference": "docs/reference/worker-cache.md"
    }
  ],
  "recoverySemantics": {
    "durability": "rebuildable",
    "crashBehavior": "Entries are staged in unique temp files and atomically renamed; corrupt entries fail digest verification and are treated as misses.",
    "restartBehavior": "The cache directory persists when configured; reads re-verify SHA-256 and evict stale or corrupt entries.",
    "recoveryProcedure": "docs/reference/worker-cache.md"
  },
  "compatibilityGuarantees": {
    "surfaces": ["http-api", "cli", "json-contracts", "config", "metrics"],
    "supportWindow": "supported-release-window",
    "migrationPath": "required",
    "statement": "Documented flags, environment variables, cache-report fields, and metrics remain additive-compatible within the supported release window; breaking changes follow the repository compatibility and migration process.",
    "exceptions": []
  },
  "trustedNetworkAssumptions": [
    {
      "statement": "Worker cache reports and object downloads stay on the private control-plane/worker network.",
      "requiredControls": ["Keep daemon and worker ports private."],
      "residualRisk": "Transport is plaintext HTTP with an optional shared worker token; there is no per-worker TLS identity or route-level authorization on worker routes.",
      "environmentIds": ["linux-amd64", "multi-host-fleet"]
    }
  ],
  "testCoverage": {
    "qualificationFeatureRefs": [],
    "evidence": [
      {
        "id": "cache-unit-test",
        "kind": "test",
        "path": "internal/cache/cache_test.go",
        "name": "TestOversizedObjectNotCached",
        "command": "go test -count=1 -run '^TestOversizedObjectNotCached$' ./internal/cache"
      },
      {
        "id": "cache-contract-doc",
        "kind": "doc",
        "path": "docs/reference/worker-cache.md"
      }
    ]
  },
  "links": {
    "authority": "docs/reference/worker-cache.md",
    "contracts": [],
    "operations": ["docs/operations/state-ownership.md"],
    "adrs": ["docs/adr/0014-transfer-and-locality-decision.md"],
    "relatedCapabilities": ["worker-fleet-placement-draining"]
  }
}
```

### Preview: cross-installation dataset replication

```json
{
  "id": "dataset-replication",
  "name": "Cross-installation dataset replication",
  "area": "data-lifecycle",
  "summary": "Bounded destination-initiated one-way pull of immutable origin-qualified dataset revisions with pinned peer identity and scoped grants.",
  "maturity": "Preview",
  "activation": {
    "mode": "opt-in",
    "gate": "Explicit peer pin, source grant, and replication link configuration."
  },
  "supportedEnvironments": [
    {
      "kind": "platform",
      "id": "linux-amd64",
      "status": "limited",
      "conditions": [
        "Bounded selected pull path only; non-production-qualified and no WAN/split-brain qualification."
      ],
      "evidenceRefs": ["replication-api-test"]
    },
    {
      "kind": "transport",
      "id": "pinned-tls-or-loopback-http",
      "status": "limited",
      "conditions": [
        "HTTPS with pinned certificate or system CA verification, or explicit loopback HTTP for local operation."
      ],
      "evidenceRefs": ["replication-api-test"]
    }
  ],
  "knownRestrictions": [
    {
      "id": "one-way-pull-only",
      "summary": "No active-active, multi-writer, bidirectional sync, automatic merge, or cross-installation promotion.",
      "severity": "limitation",
      "reference": "docs/guides/dataset-replication.md"
    },
    {
      "id": "deferred-production-trust",
      "summary": "Request signing/mTLS, key-rotation overlap, revocation propagation, automatic source assessment, and WAN qualification remain deferred.",
      "severity": "limitation",
      "reference": "docs/architecture/dataset-replication-and-trust.md"
    }
  ],
  "recoverySemantics": {
    "durability": "durable",
    "crashBehavior": "Durable operation journals reconcile interrupted apply and materialization operations idempotently on startup and before syncs; verification failures fail closed.",
    "restartBehavior": "Durable replication state, cursors, and journals reload on daemon restart; partial staging resumes or is discarded on mismatch.",
    "recoveryProcedure": "docs/guides/dataset-replication.md"
  },
  "compatibilityGuarantees": {
    "surfaces": ["http-api", "cli", "json-contracts", "persisted-state", "events"],
    "supportWindow": "current-release-only",
    "migrationPath": "documented-when-feasible",
    "statement": "The bounded selected path is a real contract in the current release; it may change as replication stabilizes, with release notes and migration guidance where feasible. Deferred full-scope design carries no compatibility promise.",
    "exceptions": []
  },
  "trustedNetworkAssumptions": [
    {
      "statement": "Peers are pinned out of band by installation identity, key id, public key, and fingerprint; source grants are scoped read-only tokens stored as hashes.",
      "requiredControls": ["Pin peer keys and fingerprints.", "Configure scoped source grants.", "Use pinned TLS verification or explicit loopback HTTP."],
      "residualRisk": "No mTLS, request signing, key-rotation overlap chains, or revocation propagation; the deployment is not qualified for WAN or untrusted network operation.",
      "environmentIds": ["linux-amd64", "pinned-tls-or-loopback-http"]
    }
  ],
  "testCoverage": {
    "qualificationFeatureRefs": [],
    "evidence": [
      {
        "id": "replication-api-test",
        "kind": "test",
        "path": "api_replication_test.go",
        "name": "TestReplicationHTTPAPISourceDestinationEndToEnd",
        "command": "go test -count=1 -run '^TestReplicationHTTPAPISourceDestinationEndToEnd$' ."
      },
      {
        "id": "replication-guide",
        "kind": "doc",
        "path": "docs/guides/dataset-replication.md"
      }
    ]
  },
  "links": {
    "authority": "docs/guides/dataset-replication.md",
    "contracts": ["docs/architecture/dataset-replication-and-trust.md"],
    "operations": ["docs/architecture/feature-boundaries.md"],
    "adrs": [],
    "relatedCapabilities": []
  }
}
```

### Experimental: federated execution prototype

```json
{
  "id": "federated-execution-prototype",
  "name": "Federated execution prototype",
  "area": "execution",
  "summary": "Isolated in-process fake-peer prototype for selected federated execution scenarios; no live federation or durable state.",
  "maturity": "Experimental",
  "activation": {
    "mode": "test-only",
    "gate": "In-process internal/federation package; daemon status endpoint is read-only and opt-in."
  },
  "supportedEnvironments": [
    {
      "kind": "runtime",
      "id": "in-process-fake-peer",
      "status": "limited",
      "conditions": [
        "Evaluation only: deterministic fake peers in process; no network listener, live peers, durable state, or production deployment."
      ],
      "evidenceRefs": ["federation-api-test"]
    }
  ],
  "knownRestrictions": [
    {
      "id": "no-live-federation",
      "summary": "Prototype has no network listeners, durable enrollments/grants/leases, or live remote workers; capability declarations are not attestation.",
      "severity": "blocking",
      "reference": "docs/architecture/federated-execution-prototype.md"
    },
    {
      "id": "memory-only-state",
      "summary": "Prototype state is in memory only and is lost on process restart.",
      "severity": "limitation",
      "reference": "docs/architecture/federated-execution-prototype.md"
    }
  ],
  "recoverySemantics": {
    "durability": "ephemeral",
    "crashBehavior": "No durable capability state is persisted; in-memory prototype state is lost.",
    "restartBehavior": "Fake peers and prototype state must be recreated; there is no recovery procedure.",
    "recoveryProcedure": null
  },
  "compatibilityGuarantees": {
    "surfaces": ["http-api", "cli", "json-contracts"],
    "supportWindow": "none",
    "migrationPath": "none",
    "statement": "No compatibility or migration guarantee; APIs, flags, and state may change or be removed without a deprecation path. Evaluation and development only.",
    "exceptions": []
  },
  "trustedNetworkAssumptions": [
    {
      "statement": "The only daemon surface is an opt-in read-only status endpoint under the existing private-network daemon boundary.",
      "requiredControls": ["Keep the daemon port on the private network."],
      "residualRisk": "No live federation transport, mTLS, remote peer authentication, or secret payload delivery exists in the prototype.",
      "environmentIds": ["in-process-fake-peer"]
    }
  ],
  "testCoverage": {
    "qualificationFeatureRefs": [],
    "evidence": [
      {
        "id": "federation-api-test",
        "kind": "test",
        "path": "api_federation_test.go",
        "name": "TestFederationStatusAPIDefaultOffAndOptIn",
        "command": "go test -count=1 -run '^TestFederationStatusAPIDefaultOffAndOptIn$' ."
      },
      {
        "id": "federation-prototype-doc",
        "kind": "doc",
        "path": "docs/architecture/federated-execution-prototype.md"
      }
    ]
  },
  "links": {
    "authority": "docs/architecture/federated-execution-prototype.md",
    "contracts": ["docs/architecture/federated-execution-and-remote-trust.md"],
    "operations": [],
    "adrs": [],
    "relatedCapabilities": []
  }
}
```

### Design: shared object storage and transfer design

```json
{
  "id": "shared-object-storage-and-transfer",
  "name": "Shared distributed object storage and worker transfer",
  "area": "data-plane",
  "summary": "Design record for shared object storage and worker-to-worker transfer; the bounded filesystem mirror slice has its own Preview entry.",
  "maturity": "Design",
  "activation": {
    "mode": "none",
    "gate": null
  },
  "supportedEnvironments": [],
  "knownRestrictions": [
    {
      "id": "design-only",
      "summary": "No runtime behavior or compatibility contract follows from this design record; the bounded filesystem mirror is documented separately.",
      "severity": "limitation",
      "reference": "docs/architecture/shared-object-storage-and-transfer.md"
    }
  ],
  "recoverySemantics": {
    "durability": "none",
    "crashBehavior": "Not applicable — design record only; no runtime behavior.",
    "restartBehavior": "Not applicable — design record only; no runtime behavior.",
    "recoveryProcedure": null
  },
  "compatibilityGuarantees": {
    "surfaces": [],
    "supportWindow": "none",
    "migrationPath": "none",
    "statement": "Design record only; not a runtime contract and carries no compatibility expectation. Any implemented slice has its own Preview or Stable capability entry.",
    "exceptions": []
  },
  "trustedNetworkAssumptions": [],
  "testCoverage": {
    "qualificationFeatureRefs": [],
    "evidence": []
  },
  "links": {
    "authority": "docs/architecture/shared-object-storage-and-transfer.md",
    "contracts": [],
    "operations": ["docs/operations/shared-object-storage.md"],
    "adrs": ["docs/adr/0014-transfer-and-locality-decision.md"],
    "relatedCapabilities": []
  }
}
```

## Acceptance criteria for follow-on implementation

The work below is proposed and can land as separate changes. Each stage must
preserve existing documentation and qualification contracts rather than
replacing them.

### Stage 1: schema source and deterministic validator

- Add the canonical `docs/capability-support-matrix.json` with
  `schemaVersion: 1`, `kind: sandman-capability-support-matrix`, and an
  explicit empty or populated `capabilities` array as appropriate for the
  change.
- Add an offline validator (for example
  `scripts/check-capability-support-matrix.sh` with a
  `make check-capability-support-matrix` target) that enforces all structural,
  enum, uniqueness, reference, link, evidence-name, and maturity-invariant
  rules in this document with deterministic `file:field: rule` diagnostics.
- Add positive and negative fixture tests for at least: unknown field,
  missing required field, duplicate capability/environment/evidence id,
  unknown `maturity`/enum value, unresolved qualification feature,
  unresolved environment/evidence reference, missing `limited` conditions,
  missing supported-environment evidence, missing recovery procedure for
  durable/rebuildable capabilities, `Design` with runtime fields populated,
  `Experimental` with a `supported` environment, `Stable`/`Preview` without
  executable evidence or qualification reference, authority doc status lower
  than capability maturity, `Historical`/`Generated` authority rejection,
  broken relative path/anchor, and missing test identifier in its cited file.
- The validator is static, offline, bounded, and wired into the appropriate
  documentation/qualification gate without running the full test suite,
  Docker, or network operations.

### Stage 2: initial capability coverage and migration

- Produce one entry for every active capability in scope, using
  [docs/README.md](../README.md) capability rows,
  [qualification-registry.json](../qualification-registry.json) features, and
  [feature-boundaries.md](../architecture/feature-boundaries.md) as the
  coverage inventory. Every qualification feature id is referenced by at
  least one capability entry or explicitly accounted for as not being a
  user-facing capability.
- Reuse qualification feature ids where scopes coincide; map broader or
  narrower capabilities through `qualificationFeatureRefs`; do not duplicate
  qualification evidence or gaps.
- Every `Stable`/`Preview` claim matches or is lower than its authority
  document `Status:`; every `Preview` has a gate and known restrictions; every
  `Experimental` has an evaluation environment and no `supported` claim;
  every `Design` has no runtime support fields and links its design record and
  any bounded slice.
- Every environment support claim cites evidence and every executable evidence
  record uses a real bounded test/benchmark command. `linux-amd64` remains the
  release-qualification baseline; other platforms have independent evidence.
- All entries state recovery semantics, trusted-network assumptions, and
  links; all paths, anchors, test names, and related capability ids resolve.

### Stage 3: publication, navigation, and ongoing checks

- If a human-readable matrix is generated, label it
  `Status: Generated — derived from docs/capability-support-matrix.json; do
  not edit by hand.`, generate deterministically (stable ordering, no
  nondeterministic timestamps), and provide a check that fails on stale
  output. If a static human view is used instead, it carries the corresponding
  maturity label and links the machine-readable source.
- Add the capability matrix/schema to the docs-home navigation and ensure the
  docs-home label agrees with the page `Status:` line; cross-link from the
  capabilities, compatibility, and qualification pages where readers expect
  support information.
- Wire the matrix check into the same deterministic documentation and
  qualification gates as the other policy checks, and record the exact
  commands and results in the change. All Markdown links/anchors, terminology,
  lifecycle docs policy static/full checks, and qualification registry/matrix
  checks must pass.

## Related documents

- [Sandman documentation home](../README.md)
- [Capability support matrix source](../capability-support-matrix.json)
- [Capability support matrix human view](capability-support-matrix.md)
- [Documentation maturity and metadata conventions](../documentation-conventions.md)
- [Documentation style and navigation guide](../contributing/documentation-style-and-navigation.md)
- [Evidence and qualification levels](../contributing/qualification-levels.md)
- [Qualification registry](../qualification-registry.json)
- [Feature qualification matrix](../contributing/qualification-matrix.md)
- [Cross-release compatibility matrix](compatibility.md)
- [Compatibility and mixed-version interoperation](../architecture/compatibility.md)
- [Compatibility support policy](../contributing/compatibility-support-policy.md)
- [Upgrade compatibility and verified configurations](../operations/upgrade-compatibility.md)
- [Worker and daemon capabilities](capabilities.md)
- [Feature boundaries](../architecture/feature-boundaries.md)
- [Authentication and trust boundary](../operations/authentication.md)
- [Sandman threat model](../concepts/sandman-threat-model.md)
- [Durability, crash consistency, and recovery](../architecture/durability.md)
- [Lifecycle state-machine models](../architecture/lifecycle-models.md)
- [Persistent state ownership and lifecycle](../operations/state-ownership.md)
- [Publication recovery indexes](../operations/recovery-indexes.md)
- [Internal Markdown link and anchor checking](../contributing/link-checking.md)
- [Naming and engineering-archive policy](../naming-and-archive-policy.md)
