# Sandman Python SDK

Typed synchronous and asynchronous Python client for the Sandman HTTP JSON API.

The base install has no third-party dependencies. Optional DataFrame helpers are
available through extras:

```sh
pip install sandman                 # base client (stdlib only)
pip install "sandman[pandas]"       # pandas helpers
pip install "sandman[pyarrow]"      # PyArrow helpers
pip install "sandman[data]"         # both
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
