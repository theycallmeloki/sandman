# ADR 0026: Portable contract expression semantics

- Status: Accepted (design-only guardrail; no expression surface, validator, or
  evaluator is implemented by this record)
- Date: 2027-01-01
- Scope: The expression language and fixed semantics any future Sandman
  contract derived field, row filter, or custom metric must use; portable versus
  rejected constructs; and the deferred validation/evaluation surface.
- Related: [`0011-dataset-contracts.md`](0011-dataset-contracts.md) (current
  contract document, expectations, and drift authority),
  [`dataset-contracts.md`](../guides/dataset-contracts.md) (current operator
  and wire contract), [`dataset-contract.schema.json`](../dataset-contract.schema.json),
  [`quality-gates.md`](../reference/quality-gates.md),
  [`json-contracts.md`](../reference/json-contracts.md),
  [`sandman-threat-model.md`](../concepts/sandman-threat-model.md),
  [`correctness-invariants.md`](../architecture/correctness-invariants.md).

## Context

Sandman dataset contracts currently evaluate a fixed, declarative set of
expectations (counts, null/duplicate ratios, freshness, distribution, embedding
bounds, model-evaluation metrics) and drift ([ADR 0011](0011-dataset-contracts.md)).
There is no expression surface for derived fields, row filters, or custom
metrics inside a contract. Users who need more expressiveness write a pipeline
`quality` command with arbitrary SQL or code, which executes inside the job
container rather than as portable contract evidence.

If Sandman later adds contract expressions, adopting each backend's SQL
semantics is a portability trap. Engines differ on NULL ordering, `ROUND` tie
behavior, `DATEDIFF` boundary counting, integer versus true division,
division-by-zero results, aggregate placement, and date/time function argument
forms. Sandman's evidence and reproducibility guarantees require the same
contract to produce the same result regardless of which backend or container
evaluates it.

Apache Ossie specifies a portable expression language, `OSSIE_SQL_2026`, in
`core-spec/expression_language.md`, with a reference grammar
(`core-spec/grammar/OssieExpression.g4`), valid/invalid compliance fixtures
(`compliance/expressions/`), and a portability-report/grader model
(`compliance/portability/`, `validation/validate.py`). It is the closest open,
testable standard for the subset Sandman needs, and it already fixes the
semantic traps listed above.

This record adopts that language as the design rule *before* any derived-field,
filter, or custom-metric expression field exists. It adds no runtime behavior,
no parser, and no dependency today.

## Decision

### 1. One portable language: `OSSIE_SQL_2026`

Any future contract expression surface uses the portable `OSSIE_SQL_2026`
expression language from Apache Ossie as its only accepted syntax. There is no
second Sandman dialect.

- A contract expression is a single SQL *expression*, not a query. The contract
  document and evaluator supply the input relation, row scope, grouping, and
  ordering; the expression supplies only scalar, aggregate, conditional,
  date/time, string, math, and window operations.
- The portable subset is the **REQUIRED** constructs of
  `OSSIE_SQL_2026`: identifiers and field references, arithmetic
  (`+`, `-`, `*`, `/`, `%`), comparisons, `AND`/`OR`/`NOT`, `BETWEEN`,
  `IN`/`NOT IN` value lists, `LIKE`/`ILIKE`, `IS [NOT] NULL`,
  `IS [NOT] DISTINCT FROM`, searched/simple `CASE`, `IF`/`IFF`, `NULLIF`,
  `COALESCE`/`IFNULL`/`NVL`/`NVL2`, `ZEROIFNULL`/`NULLIFZERO`, the required
  aggregate and statistical/percentile functions, `FILTER (WHERE ...)`,
  required date/time, string, math, conversion (`CAST`), and window functions.
- RECOMMENDED and EXPERIMENTAL constructs are not part of the initial portable
  subset. In particular, approximate aggregates (`APPROX_COUNT_DISTINCT`,
  `APPROX_PERCENTILE`), trigonometric functions, `TRY_CAST`, experimental
  format-model parsing/formatting (`TO_DATE(string, format)`,
  `TO_TIMESTAMP(string, format)`, `TO_CHAR(date, format)`), and locale-dependent
  tokens are rejected until a later decision admits them with deterministic
  semantics. See [Open questions](#open-questions).
- Function names are case-insensitive. Regular unquoted identifiers are
  case-insensitive; double-quoted identifiers are exact. Identifiers are at
  most 128 characters and follow ANSI SQL naming. Function names `AGG` and
  `METRIC` are reserved by the language and are handled as explicit contract
  errors (see §5).
- A contract expression never declares a vendor dialect. `nonportable_dialects`
  and dialect-specific equivalents are rejected: a contract must not silently
  evaluate differently on a different backend.

### 2. Expression contexts and placement rules

The contract schema gains no expression field in this change. When a future
field is added, the schema must declare each expression's context, and the
following placement rules apply:

- **Row-level scalar context** (derived field, row filter, or scalar check
  argument): expressions are row-level. Aggregate functions and window
  functions are rejected here. `SUM(amount)` is not a derived-field expression;
  `amount > AVG(amount)` is not a row filter.
- **Aggregate context** (custom metric or aggregate expectation): aggregate
  functions are allowed, including `COUNT(*)`, `COUNT(DISTINCT expr)`,
  `SUM(DISTINCT expr)`, and `FILTER (WHERE ...)`. Aggregate arguments are
  row-level scalar expressions. Aggregates may not be nested
  (`SUM(AVG(amount))` is rejected) and may not appear in a row predicate except
  as the aggregate's `FILTER (WHERE ...)` modifier. `FILTER` filters the rows
  an aggregate considers; it never changes which output groups exist.
- **Window context**: window functions use only the inline `OVER (...)` form;
  named windows (`OVER w`) are rejected. A window function without `OVER`
  (for example `RANK(amount)`) is rejected. Because Sandman contract evidence
  must be deterministic, a window expression is portable only when its
  `ORDER BY` fixes the row order completely for the evaluation input, or its
  result is invariant under tie order; the evaluator/validator must reject or
  normalize an ambiguous tie order rather than inherit arbitrary backend
  ordering. Exact deterministic tie-breaking is an open implementation detail
  below.
- `FILTER (WHERE ...)` is valid only immediately after an aggregate call whose
  argument list has been closed. `SUM(amount) FILTER (amount > 0)` is rejected
  because the required `WHERE` is missing. `SUM(CASE WHEN status = 'paid' THEN
  amount END)` (no `ELSE`) is the portable equivalent and must agree with the
  `FILTER` form.

`AGG(...)` and `METRIC(...)` are reserved Ossie scope markers for measure and
metric-definition relations. Sandman contracts have no model/dataset measure
namespace, so a contract expression that calls either reserved name is an
explicit error rather than a custom function or a silently ignored scope
marker.

### 3. Fixed semantics

These semantics are normative for any future contract expression; a backend
adapter or evaluator that cannot produce them must evaluate an equivalent
expression or report an explicit error rather than emit a different result.

#### NULL ordering and NULL propagation

- Inside a window `ORDER BY`, omitted `NULLS FIRST`/`NULLS LAST` means NULL
  sorts as the largest value: **last for `ASC`, first for `DESC`**. `NULLS
  FIRST` and `NULLS LAST` state placement explicitly and are independent of
  sort direction. The same placement applies to any future contract surface
  that orders rows by an expression.
- Example over values `10`, `NULL`, `5`:
  - `ROW_NUMBER() OVER (ORDER BY revenue)` produces `5`, `10`, `NULL`.
  - `ROW_NUMBER() OVER (ORDER BY revenue DESC)` produces `NULL`, `10`, `5`.
  - `ROW_NUMBER() OVER (ORDER BY revenue DESC NULLS LAST)` produces `10`, `5`,
    `NULL`.
- Ordinary comparisons with NULL (`=`, `<>`, `<`, `>`, `<=`, `>=`) return
  NULL, not `TRUE` or `FALSE`. `IS NULL`/`IS NOT NULL` test nullness.
  `IS DISTINCT FROM`/`IS NOT DISTINCT FROM` are null-safe.
- Aggregates ignore NULL inputs (`COUNT(*)` counts rows; `COUNT(expr)` counts
  non-null values). `GREATEST` and `LEAST` return NULL if any argument is NULL
  (SQL:2023 T054). A `CASE` without `ELSE` returns NULL when no branch matches.

#### `ROUND` ties

- `ROUND(x, d)` breaks ties **half away from zero**:
  `ROUND(2.5, 0)` is `3`, `ROUND(-2.5, 0)` is `-3`, and
  `ROUND(0.125, 2)` is `0.13`.
- The rule is exact for `DECIMAL`/`NUMERIC` values. For `FLOAT`/`DOUBLE` it
  applies to the value as stored; binary floating-point ties are best effort
  because values such as `2.675` are not exactly halfway in binary. Contract
  authors who need exact tie behavior use `DECIMAL` values or integer-scaled
  arithmetic, not binary floats.
- An engine whose native `ROUND` breaks ties half-to-even or has no two-argument
  form must rewrite to an equivalent expression; Sandman never accepts
  backend-dependent tie behavior.

#### `DATEDIFF` boundaries

- `DATEDIFF(part, start_date, end_date)` counts **boundaries of `part` crossed**
  going from `start_date` to `end_date`. Equivalently, it is the number of whole
  `part` units between `DATE_TRUNC(part, start_date)` and
  `DATE_TRUNC(part, end_date)`. Components smaller than `part` do not count.
- `part` is unquoted and is one of `year`, `quarter`, `month`, `week`, `day`,
  `hour`, `minute`, `second`. `DATE_TRUNC` takes the part as a string literal
  (`DATE_TRUNC('month', d)`). Week boundaries are ISO weeks, starting Monday;
  `DAYOFWEEK` is ISO 8601 (Monday `1` through Sunday `7`) and does not depend on
  session settings.
- Examples:
  - `DATEDIFF(month, DATE '2015-12-31', DATE '2016-01-01')` is `1`.
  - `DATEDIFF(year, DATE '2015-12-31', DATE '2016-01-01')` is `1`.
  - `DATEDIFF(month, DATE '2026-01-01', DATE '2026-01-31')` is `0`.
  - `DATEDIFF(day, TIMESTAMP_NTZ '2026-01-01 23:59:59', TIMESTAMP_NTZ '2026-01-02 00:00:01')`
    is `1`.
  - `DATEDIFF(month, DATE '2016-01-01', DATE '2015-12-31')` is `-1`; the result
    is negative when `end_date` is before `start_date`.
- Elapsed time is derived from a smaller part, for example
  `DATEDIFF(second, start_ts, end_ts) / 86400.0` for days within one second.
  Interval literals (`INTERVAL '7 days'`) and vendor date-add forms are not part
  of the language; use `DATEADD(part, amount, date_expr)`.

#### True division and division by zero

- `/` is **true division** regardless of operand types: `5 / 2` is `2.5`, not
  `2`. Integer division is explicit: `TRUNC(x / y, 0)` truncates toward zero;
  `FLOOR(x / y)` rounds down. `%` and `MOD(x, y)` are modulo.
- OSSIE_SQL_2026 fixes true division but leaves division by zero to the host
  dialect. Sandman narrows this for contract evidence: an unguarded division by
  zero in contract expression evaluation is a deterministic
  `expression_division_by_zero` evaluation error, never a backend-specific
  `NULL`, `Infinity`, `NaN`, or silent zero. Authors guard with
  `CASE WHEN y = 0 THEN ... ELSE x / y END` or `x / NULLIF(y, 0)`.

#### Aggregate placement and empty input

- Aggregate functions are legal only in an aggregate context, at the top level
  of an aggregate expression or inside scalar arithmetic/function calls over
  aggregate results (`SUM(amount) / COUNT(*)`). They are not legal in row-level
  scalar expressions or in row filters.
- Aggregates do not nest. An aggregate may contain scalar expressions, `CASE`,
  `CAST`, `DISTINCT`, and a trailing `FILTER (WHERE ...)`; another aggregate
  inside its arguments is rejected.
- Null and empty-input follows standard SQL: `COUNT` over an empty input is `0`;
  `SUM`, `AVG`, `MIN`, `MAX`, `STDDEV`, `VARIANCE`, and percentile aggregates
  over an empty input or all-NULL input are NULL unless the aggregate is
  `COUNT`.
- Percentile syntax is `PERCENTILE_CONT(p) WITHIN GROUP (ORDER BY expr)` and
  `PERCENTILE_DISC(p) WITHIN GROUP (ORDER BY expr)` with `0 <= p <= 1`; `MEDIAN`
  is the 50th percentile.

#### Date/time construction and identifiers

- ISO-8601 forms are the portable default: typed literals
  `DATE '2024-01-15'`, `TIME '10:30:00'`,
  `TIMESTAMP_NTZ '2024-01-15 10:30:00'`, `CAST(...)`, `TO_DATE(string)`, and
  `TO_TIMESTAMP(string)`. Time-zone-bearing timestamp types beyond the
  documented `TIMESTAMP_NTZ` / UTC forms are outside this subset until the
  contract type system and evaluator define them.
- `EXTRACT(part FROM expr)` and `DATE_PART('part', expr)` support the documented
  parts (`YEAR`, `QUARTER`, `MONTH`, `WEEK`, `DAY`, `DAYOFWEEK`, `DAYOFYEAR`,
  `HOUR`, `MINUTE`, `SECOND`, `MILLISECOND`).

### 4. Portable versus rejected constructs

The following table is the design contract for validation diagnostics. Every
rejected construct is an explicit deterministic error with a stable code; none
is silently rewritten or passed through to a backend.

| Construct | Example | Outcome |
| --- | --- | --- |
| Arithmetic, comparisons, boolean logic | `(amount - discount) * 1.1`, `status = 'paid' AND amount > 0` | Portable |
| Null-safe predicates | `deleted_at IS NULL`, `a IS DISTINCT FROM b` | Portable |
| Conditional and null functions | `CASE WHEN amount > 0 THEN 'pos' ELSE 'other' END`, `COALESCE(tier, 'unknown')`, `x / NULLIF(y, 0)` | Portable |
| Aggregate with filter/distinct | `SUM(amount) FILTER (WHERE status = 'paid')`, `COUNT(DISTINCT customer_id)`, `SUM(DISTINCT amount)` | Portable |
| Percentile aggregates | `MEDIAN(amount)`, `PERCENTILE_CONT(0.75) WITHIN GROUP (ORDER BY amount)` | Portable |
| Date/time | `DATE_TRUNC('month', order_date)`, `DATEADD(day, 7, order_date)`, `DATEDIFF(month, start_date, end_date)`, `EXTRACT(YEAR FROM order_date)` | Portable |
| String and regex | `CONCAT(first_name, ' ', last_name)`, `LOWER(status)`, `SUBSTRING(code, 1, 3)`, `REGEXP_LIKE(code, '^[A-Z]+$')` | Portable |
| Window function with inline frame | `ROW_NUMBER() OVER (ORDER BY revenue DESC NULLS LAST)` | Portable |
| Query or clause | `SELECT amount FROM orders`, `SUM(amount) FROM orders`, `amount > 0 WHERE status = 'paid'`, `GROUP BY status`, `JOIN other ON ...` | Rejected: `expression_unsupported_construct` |
| CTE, set operation, subquery, VALUES | `WITH t AS (SELECT 1) SELECT 1`, `a UNION b`, `amount IN (SELECT amount FROM other)`, `VALUES (1)` | Rejected: `expression_unsupported_construct` |
| Projection list or statement root | `SUM(x), SUM(y)`, `DROP TABLE t`, `INSERT INTO ...` | Rejected: `expression_unsupported_construct` |
| Reserved scope markers | `AGG(source.total_revenue)`, `AGG(orders.total_revenue)`, `METRIC(SUM(amount))` | Rejected: `expression_reserved_scope_marker` |
| Aggregates in scalar/row context or nested | `SUM(amount)` as a derived field, `amount > AVG(amount)` as a row filter, `SUM(AVG(amount))` | Rejected: `expression_aggregate_placement` |
| Malformed aggregate/filter/window syntax | `SUM(amount) FILTER (amount > 0)`, `RANK(amount)`, `SUM(x) OVER w`, `SUM(DISTINCT)`, `x IN ()` | Rejected: `expression_syntax` or `expression_unsupported_construct` |
| Vendor syntax and Cast shorthand | `amount::INT`, `INTERVAL '7 days'`, `DATE_ADD(d, INTERVAL 7 DAY)`, `ARRAY[1]`, `amount[1]`, `{...}` literal, `x LIKE p ESCAPE '\'`, `?` parameter | Rejected: `expression_unsupported_construct` |
| Chained comparisons and unparenthesized NOT in values | `a = b = c`, `x = NOT a` (write `x = (NOT a)`), `FALSE = NULL IS NULL` without parentheses | Rejected: `expression_syntax` |
| Vendor dialect variants | placing an expression under `nonportable_dialects`, using `SAFE_DIVIDE`, or relying on `~` / engine-only operators | Rejected: `expression_nonportable_dialect` |
| Recommended/experimental not yet admitted | `TRY_CAST(x AS INT)`, `APPROX_COUNT_DISTINCT(id)`, `TO_CHAR(order_date, 'YYYY-MM')` | Rejected: `expression_not_portable` |
| Unknown function or wrong arity | `MY_CUSTOM_FN(x)`, `ROUND(x)`, `DATEDIFF(month, start)` | Rejected: `expression_unknown_function` or `expression_syntax` |
| Undeclared field or ambiguous reference | `unknown_column`, a name not declared by the surrounding schema/view | Rejected: `expression_unresolved_reference` |
| Incompatible typed operands | `amount + 'paid'`, `DATE_TRUNC(1, order_date)` | Rejected: `expression_type_mismatch` |

Function names `AGG` and `METRIC` are reserved only as function names; a field
may still be named `agg` or `metric` and referenced as a bare identifier.

### 5. Deferred validator and evaluator

This ADR is a guardrail, not an implementation. There is no expression field in
`sandman.contracts/v1`, no new command, and no new dependency now.

When an expression field is first added:

1. **Pure Go offline validator.** Extend the strict contract parser and
   `sandman contract validate` with a Go expression validator for the subset
   in this record. The single static binary must not depend on Python or
   `sqlglot`; validation is a local, offline, deterministic preflight and never
   a daemon runtime dependency on an external SQL parser. A hand-written
   recursive-descent parser matching the Ossie grammar is preferred; any
   generated parser must be committed or reproducibly generated within the
   existing build constraints.
2. **Stable diagnostics.** Diagnostics reuse the contract validation report
   shape (`{code, path, message}` plus the existing schemaVersion-1 envelope),
   are sorted deterministically by path then code, and are bounded. Stable
   codes are the `expression_` codes in §4 plus:
   - `expression_syntax` — grammar, token, or malformed-expression error;
   - `expression_unsupported_construct` — a query construct, statement, vendor
     syntax, or disallowed construct that parses as SQL but is not an
     expression;
   - `expression_reserved_scope_marker` — a call to reserved `AGG` or `METRIC`;
   - `expression_nonportable_dialect` — a dialect-specific variant or dialect
     declaration in a contract expression;
   - `expression_not_portable` — a RECOMMENDED/EXPERIMENTAL function or form not
     admitted to the initial subset;
   - `expression_unknown_function` — a call to a function outside the admitted
     subset or with an unsupported signature;
   - `expression_aggregate_placement` — an aggregate in a row-level context, a
     window function where the context has no ordering, or a nested aggregate;
   - `expression_unresolved_reference` — a reference to an undeclared field or
     name not visible in the expression's scope;
   - `expression_type_mismatch` — an operand/argument type incompatible with
     the documented contract type system;
   - `expression_limit_exceeded` — expression length, AST depth, node count, or
     diagnostic count exceeds the configured bound.
3. **Conformance tests.** The validator carries deterministic unit fixtures for
   every accepted and rejected example in this record, plus a curated subset of
   Ossie's `compliance/expressions/valid.txt` and `invalid.txt` fixtures with
   Apache-2.0 attribution. Tests prove the concrete rejection examples produce
   the stable codes above, that accepted expressions produce no diagnostics,
   and that validation is bounded and order-independent. Adding a fixture must
   never require a Python runtime in CI or release artifacts.
4. **No evaluator until an expression field exists.** The evaluator is
   designed with the first expression field, not in this change. It must
   evaluate the fixed semantics in §3 over parsed contract values, never execute
   code, never access the filesystem/network/secrets, and never delegate
   differently-behaving SQL to a backend without an equivalent-semantics check.
   If evaluation is delegated to a container, it stays inside existing
   runner/trust boundaries and the same fixed semantics apply.
5. **Documented expression field and schema version.** Adding the field changes
   the closed contract document grammar, so it requires a new contract
   `apiVersion` (and a report `schemaVersion` bump if report shapes change).
   Existing `sandman.contracts/v1` documents, hashes, versions, and evaluations
   remain readable and unchanged; the field is additive and opt-in for authors
   who choose the new version.

### 6. Compatibility, migration, and scope

- **No behavior change today.** Existing contracts, quality commands, drift
  reports, bindings, and promotion evidence are unaffected. This record adds no
  schema field and no endpoint.
- **Future expressions are additive and opt-in.** A later contract version may
  add derived fields, row filters, or custom metrics using only this language.
  Unknown fields and unsupported constructs remain strict errors; there is no
  lossy coercion or silent fallback to engine SQL.
- **Current authority remains ADR 0011 and the dataset contracts guide.** This
  ADR does not restate the current expectation or drift surface; it constrains
  any future expression extension.
- **No deferred bet expansion.** This is a bounded design rule and prerequisite
  guardrail. It does not add a query engine, a new stored state root, an
  evaluator job type, or a new runtime dependency.

### 7. Security and trust

Contract expressions will be untrusted input evaluated over untrusted data, so
the design requires:

- no code execution, template expansion, filesystem access, network access, or
  secret access from an expression;
- bounded input size, token/node count, recursion depth, and diagnostic count,
  with `expression_limit_exceeded` rather than unbounded parsing;
- deterministic parse, validation, and (when implemented) evaluation results
  independent of backend and session defaults;
- diagnostics and reports that never echo raw data values, secrets, or host
  paths;
- errors using the shared JSON error envelope and stable diagnostic codes from
  [`json-contracts.md`](../reference/json-contracts.md), with no new listener,
  authentication path, or trust boundary.

## Alternatives considered

- **Adopt DuckDB semantics and rely on container execution.** Simple to
  implement, but contracts become backend-specific and the same contract can
  produce different evidence on different runners. Rejected.
- **Support multiple SQL dialects with warnings.** Multiplies grammar and test
  surface while leaving silent semantic differences in NULL ordering, rounding,
  date boundaries, and division. Rejected.
- **Invent a Sandman expression language.** Duplicates an existing open
  standard and its compliance fixtures, and gives authors a non-portable
  vocabulary. Rejected.
- **Defer the decision until an expression feature is requested.** The first
  derived-field/filter PR would likely bake a backend dialect into the contract
  schema and evidence hashes. Deciding the subset and fixed semantics first is
  cheaper and keeps future fields additive. Rejected.
- **Bundle Ossie's Python validator or `sqlglot`.** Adds a Python/runtime
  dependency to the static binary and daemon; a pure Go offline validator is
  the chosen path. Rejected.

## Consequences

- Contract authors and reviewers get a single portable language and explicit
  rejection diagnostics for constructs that would diverge across backends.
- Future implementation must build a Go parser/validator and a semantics-exact
  evaluator, with a larger test corpus than ordinary built-in expectations.
- `ROUND` on binary floats remains best effort; contract authors who need exact
  tie behavior must use `DECIMAL` or integer-scaled values.
- OSSIE_SQL_2026 continues to evolve; future Ossie versions are adopted only by
  an explicit update to this ADR and contract version, not implicitly by a
  dependency upgrade.
- Division-by-zero behavior is stricter than Ossie's host-dialect wording; this
  is intentional for reproducible evidence.

## Open questions

1. **Division-by-zero evidence classification.** The decision fixes the error
   code (`expression_division_by_zero`), but the future evaluator must define
   whether a data-caused division-by-zero makes a contract check `failed` or
   `unavailable`, and how it aggregates with other findings.
2. **Recommended/experimental functions.** Should a later version admit
   deterministic regex-extract/replace/count or trigonometric functions, and
   should approximate aggregates be permanently excluded from evidence because
   they are non-deterministic? The initial subset excludes all of them.
3. **Type and numeric coercion lattice.** The evaluator must fix arithmetic
   result types, decimal precision/scale promotion, and implicit casts beyond
   the documented `CAST` forms. Today this ADR fixes only the semantic traps
   above.
4. **Derived-field reference rules.** OSSIE_SQL_2026 field expressions reference
   source columns only. If Sandman allows a derived field to reference another
   declared field, it must define dependency ordering, cycle detection, and
   whether source columns and declared fields share a namespace.
5. **Window determinism and tie-breaking.** The fixed NULL placement is
   decided; the deterministic tie-break/input-order rule for window functions
   over contract records (including partitioned aggregates and `LAG`/`LEAD`) is
   left to the first window-expression surface.
6. **Future expression field schema scope.** Which contract locations accept
   expressions (derived fields, row filters, custom metrics, drift selectors),
   their exact JSON field names, and whether they bind to declared schema fields
   or raw source columns are product/schema decisions for the implementing
   change.
7. **Conformance corpus size and licensing.** The future validator should share
   at least the concrete examples here; whether to vendor all of Ossie's
   `valid.txt`/`invalid.txt` or a curated attributed subset is an implementation
   decision.

## Future implementation checklist

- [ ] New contract `apiVersion`/`schemaVersion` adds the opt-in expression
  field(s) and documents each expression context.
- [ ] Pure Go validator implements the §4 subset, emits the stable
  `expression_*` diagnostics, and is exposed through `sandman contract validate`
  and the API strict validation path without a Python/`sqlglot` dependency.
- [ ] Validator tests cover accepted examples, every concrete rejection example,
  Ossie conformance fixtures (attributed), bounds, and deterministic ordering.
- [ ] Evaluator implements §3 fixed semantics with parity tests across
  supported evaluation backends/containers and explicit errors where an
  equivalent cannot be produced.
- [ ] No new state root or listener; diagnostics and reports follow existing
  redaction, bounds, and JSON envelope rules.
- [ ] Update the dataset contracts guide, schema mirror, and capabilities
  registry when the field becomes available; this ADR remains the design
  authority.

## Related documents

- [ADR 0011: Versioned dataset contracts, compatibility, expectations, and drift detection](0011-dataset-contracts.md)
- [Dataset contracts and drift](../guides/dataset-contracts.md)
- [Quality gates](../reference/quality-gates.md)
- [JSON output and scripting contracts](../reference/json-contracts.md)
- [Correctness invariants](../architecture/correctness-invariants.md)
- [Sandman threat model](../concepts/sandman-threat-model.md)
