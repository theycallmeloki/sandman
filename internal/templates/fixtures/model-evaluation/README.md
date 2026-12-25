# {{PROJECT}}

Starter project generated from the `model-evaluation` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `evaluate`.
- `data/evaluation.csv`: deterministic expected-versus-predicted label sample.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`evaluate` reads `dataset` (`raw@master:/*.csv`) with `expected` and
`predicted` columns and writes `metrics.json` (accuracy plus per-label
precision, recall, f1, support) and `report.md` (Markdown table). It uses
only the Python standard library.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/evaluation.csv` and run `sandman dev` to watch and republish
changes. Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.
