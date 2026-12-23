"""Optional pandas/PyArrow helpers.

The base SDK has no third-party dependencies. These helpers import pandas or
PyArrow lazily and raise :class:`MissingOptionalDependencyError` with the
install extra name when the optional package is absent.
"""

from __future__ import annotations

from dataclasses import asdict, is_dataclass
from typing import Any, Iterable, Mapping, Sequence

from ..errors import MissingOptionalDependencyError


def _records(records: Iterable[Any]) -> list[dict[str, Any]]:
    rows: list[dict[str, Any]] = []
    for record in records:
        if isinstance(record, Mapping):
            rows.append(dict(record))
        elif is_dataclass(record):
            rows.append(asdict(record))
        elif hasattr(record, "to_json"):
            value = record.to_json()
            if not isinstance(value, Mapping):
                raise TypeError("record.to_json() did not return a mapping")
            rows.append(dict(value))
        else:
            raise TypeError(
                f"unsupported record type {type(record).__name__}; "
                "expected a mapping, dataclass, or model with to_json()"
            )
    return rows


def _require(module: str, extra: str) -> Any:
    try:
        __import__(module)
    except ImportError as exc:
        raise MissingOptionalDependencyError(
            f"optional dependency {module!r} is required for this helper; "
            f"install `sandman-pipelines[{extra}]`",
            details={"dependency": module, "extra": extra},
        ) from exc
    module_name = module.split(".", 1)[0]
    import sys

    return sys.modules[module_name]


def to_dataframe(records: Iterable[Any], *, columns: Sequence[str] | None = None) -> Any:
    """Build a pandas DataFrame from SDK models or mappings."""

    pandas = _require("pandas", "pandas")
    rows = _records(records)
    return pandas.DataFrame(rows, columns=list(columns) if columns is not None else None)


def to_arrow_table(records: Iterable[Any], *, columns: Sequence[str] | None = None) -> Any:
    """Build a PyArrow Table from SDK models or mappings."""

    pa = _require("pyarrow", "pyarrow")
    rows = _records(records)
    if columns is not None:
        names = list(columns)
        rows = [{name: row.get(name) for name in names} for row in rows]
        return pa.Table.from_pylist(rows, names=names)
    return pa.Table.from_pylist(rows)


__all__ = ["to_arrow_table", "to_dataframe"]
