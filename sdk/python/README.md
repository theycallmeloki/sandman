# Sandman Python SDK

Typed synchronous and asynchronous Python client for the Sandman HTTP JSON API.

## Install

The distribution name is **`sandman-pipelines`**; the import package is
**`sandman`**, so imports such as `from sandman import Sandman` work unchanged.
The bare `sandman` distribution name on public indexes belongs to an unrelated
project and is not this SDK.

The base install has no third-party dependencies. Install from a repository
checkout (run from the repository root, or adjust the path):

```sh
pip install ./sdk/python                 # base client (stdlib only)
pip install "./sdk/python[pandas]"       # pandas helpers
pip install "./sdk/python[pyarrow]"      # PyArrow helpers
pip install "./sdk/python[data]"         # pandas + PyArrow helpers
```

The optional extras declared in `pyproject.toml` install only the DataFrame
helpers' dependencies:

| Extra | Installs | Enables |
| --- | --- | --- |
| `pandas` | `pandas>=2.0` | `sandman.extras.to_dataframe` |
| `pyarrow` | `pyarrow>=14` | `sandman.extras.to_arrow_table` |
| `data` | `pandas>=2.0`, `pyarrow>=14` | both helpers |
| `dev` | pytest, pytest-asyncio, respx, ruff, mypy, build, twine | contributor tooling and packaging checks |

Public package index availability for `sandman-pipelines` is not confirmed;
install from a checkout or a released wheel/sdist artifact until the index
listing is verified. Released artifacts are attached to GitHub releases tagged
`sdk-v*`. To install a released wheel or sdist instead of the checkout, use
the artifact filename in place of `./sdk/python`:

```sh
pip install sandman_pipelines-0.1.0-py3-none-any.whl
pip install "./sandman_pipelines-0.1.0-py3-none-any.whl[pandas]"
```

Release artifacts ship with a per-file `.sha256` checksum; verify before
installing:

```sh
sha256sum -c sandman_pipelines-0.1.0-py3-none-any.whl.sha256
```

Run the bounded clean-environment verification from the repository root to
build (or reuse `SANDMAN_SDK_DIST_DIR`) the wheel and sdist, verify their
checksums and README instructions, install the wheel and sdist into clean
virtual environments, and check distribution identity, version, imports, and
extras behavior offline:

```sh
scripts/verify-sdk-clean-env.sh
```

```python
from sandman import Sandman

with Sandman("127.0.0.1:4242") as client:
    repo = client.repos.create("my-data")
    with repo.commit(description="first import") as tx:
        tx.put_text("data/input.csv", "id,value\n1,alpha\n")
    print(repo.head().id)
```

See [docs/guides/sdk.md](../../docs/guides/sdk.md) for the API guide, async usage, typed
errors, streaming, replay/backfill/promotion/quality namespaces, and the
version compatibility policy.

## Tests

The unit suite uses the standard library `unittest` runner and has no runtime
dependencies. It can also be run with `pytest` (listed in the `dev` extra):

```sh
cd sdk/python
PYTHONPATH=src:. python3 -m unittest discover -s tests -t . -p 'test_*.py'
python3 -m pip install pytest
PYTHONPATH=src:. python3 -m pytest -q
```

Real-daemon integration tests remain opt-in with
`SANDMAN_TEST_INTEGRATION=1`; see [docs/guides/sdk.md](../../docs/guides/sdk.md).
