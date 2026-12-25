# {{PROJECT}}

Starter project generated from the `document-ocr` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `ocr`.
- `data/receipt.pgm`: deterministic P2 ASCII PGM sample document.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`ocr` reads `documents` (`raw@master:/*.pgm`), parses P2 ASCII PGM images,
and writes `ocr.json` (document metadata and dark-pixel counts) plus
`ocr.txt` (a deterministic ASCII rendering). This is a dependency-free
starter shape, not a production OCR engine.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/receipt.pgm` and run `sandman dev` to watch and republish changes.
Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.
