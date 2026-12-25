# {{PROJECT}}

Starter project generated from the `image-processing` template.

## Layout

- `sandman.yaml`: project definition with one pipeline, `process`.
- `data/sample.ppm`: deterministic P3 ASCII PPM sample image.
- `.sandman/contexts.yaml`: local `dev` context (no secrets).
- `.sandman/workspace.yaml`: local `dev` workspace/environment binding.

## Pipeline

`process` reads `images` (`raw@master:/*.ppm`), converts each P3 PPM image
to grayscale, combines them left to right on a white canvas, and writes
`processed.ppm` plus `stats.json` (image count, canvas size, luminance
statistics). It uses only the Python standard library.

## Run it

```sh
sandman validate sandman.yaml
sandman dev --once
```

Edit `data/sample.ppm` and run `sandman dev` to watch and republish changes.
Deploy the project to another control plane with
`sandman plan sandman.yaml --context prod` and
`sandman apply sandman.yaml --context prod` after adding a `prod` context.
`apply` deploys the definition without uploading sample data; publish inputs
explicitly with `sandman put` when the other plane should run the pipeline.
