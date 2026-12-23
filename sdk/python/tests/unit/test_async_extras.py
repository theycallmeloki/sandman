from __future__ import annotations

import asyncio
import sys
import types
import unittest
from unittest import mock

from sandman import AsyncSandman, BasicAuth, MissingOptionalDependencyError
from sandman.extras import to_arrow_table, to_dataframe

try:
    from tests.fake_sandman import FakeSandmanBackend
    from tests.helpers import FakeServer
except ImportError:  # pragma: no cover
    from fake_sandman import FakeSandmanBackend
    from helpers import FakeServer


class AsyncSandmanTests(unittest.TestCase):
    def setUp(self) -> None:
        self.backend = FakeSandmanBackend()
        self.server = FakeServer(self.backend).__enter__()
        self.addCleanup(self.server.__exit__, None, None, None)

    def test_async_repo_commit_job_and_namespaces(self) -> None:
        async def scenario() -> None:
            async with AsyncSandman(addr=self.server.url) as client:
                self.assertTrue((await client.server_version()).endswith("0.3.27"))
                repo = await client.repos.create("async-repo")
                self.assertEqual(repo.name, "async-repo")
                tx = await repo.commit(description="async commit")
                async with tx as open_tx:
                    await open_tx.put_text("data/a.txt", "alpha")
                head = await repo.head()
                self.assertTrue(head.id)
                self.assertEqual((await client.repos.list())[0].name, "async-repo")
                self.assertEqual(await client.pipelines.list(), [])
                jobs = await client.jobs.list()
                self.assertEqual(jobs.jobs, ())

        asyncio.run(scenario())

    def test_async_repr_redacts_credentials(self) -> None:
        client = AsyncSandman(addr="https://example.com:4242", auth=BasicAuth("ops", password="SENTINEL"))
        self.assertEqual(repr(client), "AsyncSandman(addr='https://example.com:4242', profile='default')")
        self.assertNotIn("SENTINEL", repr(client))
        client.close()


class ExtrasTests(unittest.TestCase):
    def test_missing_pandas_and_pyarrow_have_typed_errors(self) -> None:
        with mock.patch.dict(sys.modules, {"pandas": None}):
            with self.assertRaises(MissingOptionalDependencyError) as cm:
                to_dataframe([{"a": 1}])
            self.assertEqual(cm.exception.details.get("extra"), "pandas")
            self.assertIn("sandman-pipelines[pandas]", str(cm.exception))
        with mock.patch.dict(sys.modules, {"pyarrow": None}):
            with self.assertRaises(MissingOptionalDependencyError) as cm:
                to_arrow_table([{"a": 1}])
            self.assertEqual(cm.exception.details.get("extra"), "pyarrow")
            self.assertIn("sandman-pipelines[pyarrow]", str(cm.exception))

    def test_fake_optional_modules_are_used_lazily(self) -> None:
        class FakeDataFrame:
            def __init__(self, rows, columns=None):
                self.rows = rows
                self.columns = columns

        fake_pandas = types.ModuleType("pandas")
        fake_pandas.DataFrame = FakeDataFrame

        class FakeTable:
            @classmethod
            def from_pylist(cls, rows, names=None):
                return {"rows": rows, "names": names}

        fake_pyarrow = types.ModuleType("pyarrow")
        fake_pyarrow.Table = FakeTable
        with mock.patch.dict(sys.modules, {"pandas": fake_pandas, "pyarrow": fake_pyarrow}):
            df = to_dataframe([{"a": 1}, {"a": 2}], columns=["a"])
            self.assertEqual(df.columns, ["a"])
            self.assertEqual(df.rows, [{"a": 1}, {"a": 2}])
            table = to_arrow_table([{"a": 1, "b": 2}], columns=["a"])
            self.assertEqual(table["rows"], [{"a": 1}])
            self.assertEqual(table["names"], ["a"])

    def test_base_import_does_not_load_optional_dependencies(self) -> None:
        self.assertNotIn("pandas", sys.modules)
        self.assertNotIn("pyarrow", sys.modules)


if __name__ == "__main__":
    unittest.main()
