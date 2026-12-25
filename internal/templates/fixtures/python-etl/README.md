# {{PROJECT}}

Starter project generated from the `python-etl` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `transform`.
- `data/orders.csv`: deterministic sample CSV input used by the first run.
- `data/orders/january.csv`, `february.csv`, `march.csv`, `april.csv`:
  optional monthly fixtures for the partial-reuse follow-up below.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`transform` reads `raw_files` (`raw@master:/*.csv`) recursively for CSV files
and writes output into `$OUT`. A single top-level input keeps `clean.csv`
(rows sorted, cancelled orders dropped) and `summary.json`. When the input
glob selects multiple files or nested paths, each input gets its own
`clean/<relative-path>` and `summary/<relative-path without .csv>.json` so
datum outputs never merge. The transform runs only Python standard-library
code in the pinned `python:3.12-slim` image and does not use the network.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

The default glob `/*.csv` matches only `data/orders.csv`, so the first run
still reports `inputFiles: 1`, `rowsRead: 5`, `rowsWritten: 4`,
`totalAmount: 272.5`.

Edit `data/orders.csv` and run `sandman dev` to watch and republish changes.
Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.

## Optional follow-up: partial reuse across monthly orders

To process the four monthly fixtures as independent datums instead, change
the `raw_files` glob in `sandman.yaml` from `"/*.csv"` to `"/orders/*.csv"`
and run `sandman dev`. The first run processes four datums and writes
`clean/orders/<month>.csv` and `summary/orders/<month>.json` for each month.

While `sandman dev` is running, edit only March (the `perl` one-liner can be
replaced with a text editor):

```sh
perl -pi -e 's/4002,globex,30\.00,pending/4002,globex,35.00,pending/' data/orders/march.csv
```

The next job reuses January, February, and April and processes only March.
`sandman explain job <job-id>` reports `counts: total=4 processed=1 failed=0
skipped=3` with `by reason: cache_miss_input_changed=1`, and
`sandman compare` between the two revisions reports only March's
`clean/orders/march.csv` and `summary/orders/march.json` as modified.
`sandman trace transform@master:clean/orders/march.csv` names
`orders/march.csv` as the input evidence. The Sandman repository's
`docs/reference/templates.md#optional-monthly-partial-reuse-exercise` owns the
full exercise; `docs/getting-started/quickstart.md` introduces it.
