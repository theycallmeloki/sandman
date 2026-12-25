# {{PROJECT}}

Starter project generated from the `embeddings` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `embed`.
- `data/corpus.jsonl`: deterministic sample corpus.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`embed` reads `corpus` (`raw@master:/*.jsonl`) and writes
`embeddings.jsonl` (id, text, deterministic 8-dimensional vector) plus
`index.json` (dimension, count, sorted ids). Hashing uses SHA-256 from the
Python standard library, so no model download or network access is needed.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/corpus.jsonl` and run `sandman dev` to watch and republish changes.
Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.
