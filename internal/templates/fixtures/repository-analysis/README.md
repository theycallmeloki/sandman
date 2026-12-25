# {{PROJECT}}

Starter project generated from the `repository-analysis` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `analyze`.
- `data/repository.json`: deterministic sample repository snapshot.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`analyze` reads `snapshot` (`raw@master:/*.json`) and writes `analysis.json`
(file, language, commit, and author counts plus largest files) and
`summary.md` (Markdown per-repository tables). It uses only the Python
standard library and never clones or contacts a remote repository.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/repository.json` and run `sandman dev` to watch and republish
changes. Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.
