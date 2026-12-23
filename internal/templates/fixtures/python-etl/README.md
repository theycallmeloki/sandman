# {{PROJECT}}

Starter project generated from the `python-etl` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `transform`.
- `data/orders.csv`: deterministic sample CSV input.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`transform` reads `raw_files` (`raw@master:/*.csv`) and writes two output
files into `$OUT`: `clean.csv` (rows sorted, cancelled orders dropped) and
`summary.json`. The transform runs only Python standard-library code in the
pinned `python:3.12-slim` image and does not use the network.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/orders.csv` and run `sandman dev` to watch and republish changes.
Promote to another control plane with `sandman plan sandman.yaml --context prod`
and `sandman apply sandman.yaml --context prod` after adding a `prod` context.
