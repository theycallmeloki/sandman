#!/usr/bin/env python3
"""Deterministic minimal PostgreSQL protocol 3.0 server for the example.

This is a protocol fixture, not a PostgreSQL release claim. It implements only
the wire slice the Sandman PostgreSQL source connector uses for loopback
cursor-mode extraction:

* startup with trust authentication and ReadyForQuery;
* the read-only session setup simple queries and read-only transactions;
* extended-query Parse/Bind/Describe/Execute/Sync for result-schema
  introspection and keyset pages over ``(updated_at, id)``; and
* text-format rows from the current fixture JSON file, sorted by
  ``(updated_at, id)`` with a strict ``>`` cursor filter.

The fixture file is re-read for every new connection so the driver can
atomically replace it between connector runs without restarting the server.
No network service, real database, or credential is involved.
"""

from __future__ import annotations

import argparse
import json
import os
import signal
import socket
import struct
import sys
import threading
from pathlib import Path
from typing import Any


SCHEMA_VERSION = 1
DEFAULT_BOOL_OID = 16
DEFAULT_BOOL_SIZE = 1


class ProtocolError(Exception):
    pass


class Connection:
    def __init__(self, sock: socket.socket, fixture_path: Path) -> None:
        self.sock = sock
        self.r = sock.makefile("rb")
        self.w = sock.makefile("wb")
        self.fixture_path = fixture_path
        self.columns: list[dict[str, Any]] = []
        self.rows: list[list[str | None]] = []
        self.query = ""
        self.param_count = 0
        self.params: list[str | None] = []
        self.tx = False
        self.closed = False
        self._load_fixture()

    # -- wire helpers -----------------------------------------------------

    def write_msg(self, typ: bytes, payload: bytes = b"") -> None:
        self.w.write(typ + struct.pack(">I", len(payload) + 4) + payload)
        self.w.flush()

    def send_ready(self) -> None:
        self.write_msg(b"Z", b"T" if self.tx else b"I")

    def send_command_complete(self, tag: str) -> None:
        self.write_msg(b"C", tag.encode("utf-8") + b"\x00")

    def send_error(self, sqlstate: str, message: str) -> None:
        payload = bytearray()
        for code, value in (
            (b"S", "ERROR"),
            (b"V", "ERROR"),
            (b"C", sqlstate),
            (b"M", message),
        ):
            payload += code + value.encode("utf-8") + b"\x00"
        payload += b"\x00"
        self.write_msg(b"E", bytes(payload))

    def send_row_description(self, columns: list[dict[str, Any]]) -> None:
        payload = bytearray()
        payload += struct.pack(">H", len(columns))
        for col in columns:
            payload += col["name"].encode("utf-8") + b"\x00"
            payload += struct.pack(">I", 0)  # table OID
            payload += struct.pack(">h", 0)  # column attribute number
            payload += struct.pack(">I", int(col["typeOid"]))
            payload += struct.pack(">h", int(col["typeSize"]))
            payload += struct.pack(">i", int(col["typeModifier"]))
            payload += struct.pack(">h", 0)  # text result format
        self.write_msg(b"T", bytes(payload))

    def send_data_row(self, values: list[str | None]) -> None:
        payload = bytearray()
        payload += struct.pack(">H", len(values))
        for value in values:
            if value is None:
                payload += struct.pack(">i", -1)
                continue
            raw = value.encode("utf-8")
            payload += struct.pack(">i", len(raw))
            payload += raw
        self.write_msg(b"D", bytes(payload))

    def send_parse_complete(self) -> None:
        self.write_msg(b"1")

    def send_bind_complete(self) -> None:
        self.write_msg(b"2")

    def send_close_complete(self) -> None:
        self.write_msg(b"3")

    # -- fixture ----------------------------------------------------------

    def _load_fixture(self) -> None:
        data = json.loads(self.fixture_path.read_text(encoding="utf-8"))
        if data.get("schemaVersion") != SCHEMA_VERSION:
            raise ProtocolError("unsupported fixture schemaVersion")
        columns = data.get("columns")
        rows = data.get("rows")
        if not isinstance(columns, list) or not columns:
            raise ProtocolError("fixture has no columns")
        if not isinstance(rows, list):
            raise ProtocolError("fixture rows must be a list")
        for index, col in enumerate(columns, start=1):
            if int(col.get("ordinal", 0)) != index:
                raise ProtocolError("fixture column ordinals must be sequential")
            if not col.get("name"):
                raise ProtocolError("fixture column name is empty")
            for key in ("typeOid", "typeSize", "typeModifier"):
                if key not in col:
                    raise ProtocolError(f"fixture column missing {key}")
        for row in rows:
            if not isinstance(row, list) or len(row) != len(columns):
                raise ProtocolError("fixture row width does not match columns")
        self.columns = columns
        self.rows = [[None if v is None else str(v) for v in row] for row in rows]

    def _column_names(self) -> list[str]:
        return [str(col["name"]) for col in self.columns]

    def _index(self, name: str) -> int:
        names = self._column_names()
        if name not in names:
            raise ProtocolError(f"fixture has no column {name!r}")
        return names.index(name)

    # -- query handling ---------------------------------------------------

    def _sorted_rows(self) -> list[list[str | None]]:
        updated_idx = self._index("updated_at")
        id_idx = self._index("id")

        def key(row: list[str | None]) -> tuple[str, int]:
            updated = row[updated_idx] or ""
            try:
                ident = int(row[id_idx] or "0")
            except ValueError:
                ident = 0
            return (updated, ident)

        return sorted(self.rows, key=key)

    def _page_rows(self) -> list[list[str | None]]:
        rows = self._sorted_rows()
        updated_idx = self._index("updated_at")
        id_idx = self._index("id")
        params = self.params
        if not params:
            return rows
        limit_raw = params[-1]
        try:
            limit = int(limit_raw) if limit_raw is not None else 0
        except ValueError:
            limit = 0
        if limit < 0:
            limit = 0
        cursors = params[:-1]
        query = self.query
        if " >= $" in query:
            if len(cursors) != 1:
                raise ProtocolError("rewind query expects one cursor parameter")
            cursor = cursors[0] or ""
            filtered = [row for row in rows if (row[updated_idx] or "") >= cursor]
        elif ") > (" in query:
            if len(cursors) != 2:
                raise ProtocolError("keyset query expects two cursor parameters")
            cursor_updated = cursors[0] or ""
            try:
                cursor_id = int(cursors[1] or "0")
            except ValueError:
                cursor_id = 0
            filtered = []
            for row in rows:
                updated = row[updated_idx] or ""
                try:
                    ident = int(row[id_idx] or "0")
                except ValueError:
                    ident = 0
                if updated > cursor_updated or (updated == cursor_updated and ident > cursor_id):
                    filtered.append(row)
        else:
            filtered = rows
        if limit > 0 and len(filtered) > limit:
            filtered = filtered[:limit]
        return filtered

    def handle_simple_query(self, query: str) -> None:
        upper = query.strip().upper()
        if upper.startswith("SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"):
            self.send_command_complete("SET")
            self.send_ready()
            return
        if upper.startswith("SET STATEMENT_TIMEOUT"):
            self.send_command_complete("SET")
            self.send_ready()
            return
        if upper.startswith("SELECT ROLSUPER FROM PG_CATALOG.PG_ROLES"):
            cols = [
                {
                    "ordinal": 1,
                    "name": "rolsuper",
                    "type": "bool",
                    "typeOid": DEFAULT_BOOL_OID,
                    "typeSize": DEFAULT_BOOL_SIZE,
                    "typeModifier": -1,
                }
            ]
            self.send_row_description(cols)
            self.send_data_row(["f"])
            self.send_command_complete("SELECT 1")
            self.send_ready()
            return
        if upper.startswith("BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY") or upper.startswith(
            "BEGIN TRANSACTION READ ONLY"
        ):
            self.tx = True
            self.send_command_complete("BEGIN")
            self.send_ready()
            return
        if upper.startswith("SET LOCAL TIME ZONE") or upper.startswith("SET TIME ZONE"):
            self.send_command_complete("SET")
            self.send_ready()
            return
        if upper.startswith("ROLLBACK"):
            self.tx = False
            self.send_command_complete("ROLLBACK")
            self.send_ready()
            return
        self.send_error("42601", "fake server does not execute simple user queries")
        self.send_ready()

    def handle_parse(self, payload: bytes) -> None:
        statement, rest = read_cstring(payload)
        query, rest = read_cstring(rest)
        if len(rest) < 2:
            raise ProtocolError("short Parse message")
        count = struct.unpack(">H", rest[:2])[0]
        if len(rest) < 2 + 4 * count:
            raise ProtocolError("short Parse parameter list")
        self.query = query
        self.param_count = count
        self.send_parse_complete()

    def handle_bind(self, payload: bytes) -> None:
        _portal, rest = read_cstring(payload)
        _statement, rest = read_cstring(rest)
        if len(rest) < 2:
            raise ProtocolError("short Bind message")
        format_count = struct.unpack(">H", rest[:2])[0]
        rest = rest[2 + 2 * format_count :]
        if len(rest) < 2:
            raise ProtocolError("short Bind parameter count")
        param_count = struct.unpack(">H", rest[:2])[0]
        rest = rest[2:]
        params: list[str | None] = []
        for _ in range(param_count):
            if len(rest) < 4:
                raise ProtocolError("truncated Bind parameter length")
            length = struct.unpack(">i", rest[:4])[0]
            rest = rest[4:]
            if length == -1:
                params.append(None)
                continue
            if length < 0 or len(rest) < length:
                raise ProtocolError("truncated Bind parameter value")
            params.append(rest[:length].decode("utf-8"))
            rest = rest[length:]
        if len(rest) < 2:
            raise ProtocolError("missing Bind result format count")
        result_format_count = struct.unpack(">H", rest[:2])[0]
        if len(rest) < 2 + 2 * result_format_count:
            raise ProtocolError("truncated Bind result formats")
        self.params = params
        self.send_bind_complete()

    def handle_describe(self, payload: bytes) -> None:
        if not payload:
            raise ProtocolError("empty Describe message")
        kind = payload[:1]
        if kind == b"S":
            # ParameterDescription then RowDescription for the statement.
            self.write_msg(b"t", struct.pack(">H", self.param_count))
            self.send_row_description(self.columns)
        elif kind == b"P":
            self.send_row_description(self.columns)
        else:
            raise ProtocolError("unknown Describe target")

    def handle_execute(self, payload: bytes) -> None:
        _portal, rest = read_cstring(payload)
        if len(rest) < 4:
            raise ProtocolError("short Execute message")
        max_rows = struct.unpack(">I", rest[:4])[0]
        rows = self._page_rows()
        if max_rows > 0 and len(rows) > max_rows:
            rows = rows[:max_rows]
        for row in rows:
            self.send_data_row(row)
        self.send_command_complete(f"SELECT {len(rows)}")

    def serve(self) -> None:
        try:
            header = self.r.read(4)
            if len(header) < 4:
                return
            length = struct.unpack(">I", header)[0]
            if length < 8 or length > (1 << 20):
                return
            body = self.r.read(length - 4)
            if len(body) != length - 4:
                return
            # AuthOk, BackendKeyData, server_version, ReadyForQuery.
            self.write_msg(b"R", struct.pack(">I", 0))
            self.write_msg(b"K", struct.pack(">II", 1, 2))
            params = bytearray()
            params += b"server_version\x0016.0\x00"
            params += b"client_encoding\x00UTF8\x00"
            self.write_msg(b"S", bytes(params))
            self.tx = False
            self.send_ready()
            while not self.closed:
                typ = self.r.read(1)
                if not typ:
                    return
                len_buf = self.r.read(4)
                if len(len_buf) < 4:
                    return
                msg_len = struct.unpack(">I", len_buf)[0]
                if msg_len < 4 or msg_len > (16 << 20):
                    return
                payload = self.r.read(msg_len - 4)
                if len(payload) != msg_len - 4:
                    return
                if typ == b"Q":
                    query, _ = read_cstring(payload)
                    self.handle_simple_query(query)
                elif typ == b"P":
                    self.handle_parse(payload)
                elif typ == b"B":
                    self.handle_bind(payload)
                elif typ == b"D":
                    self.handle_describe(payload)
                elif typ == b"E":
                    self.handle_execute(payload)
                elif typ == b"C":
                    self.send_close_complete()
                elif typ == b"S":
                    self.send_ready()
                elif typ == b"X":
                    return
                elif typ == b"H":
                    continue
                else:
                    self.send_error("08P01", f"unsupported frontend message type {typ!r}")
                    self.send_ready()
        except (BrokenPipeError, ConnectionResetError, OSError):
            return
        except ProtocolError:
            try:
                self.send_error("08P01", "fake PostgreSQL protocol error")
                self.send_ready()
            except OSError:
                pass
        finally:
            self.closed = True
            try:
                self.r.close()
            except OSError:
                pass
            try:
                self.w.close()
            except OSError:
                pass
            try:
                self.sock.close()
            except OSError:
                pass


def read_cstring(data: bytes) -> tuple[str, bytes]:
    idx = data.find(b"\x00")
    if idx < 0:
        raise ProtocolError("unterminated cstring")
    return data[:idx].decode("utf-8"), data[idx + 1 :]


class Server:
    def __init__(self, fixture_path: Path) -> None:
        self.fixture_path = fixture_path
        self.sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        self.sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        self.sock.bind(("127.0.0.1", 0))
        self.sock.listen(16)
        self.port = int(self.sock.getsockname()[1])
        self.stop_event = threading.Event()
        self.threads: list[threading.Thread] = []

    def serve_forever(self) -> None:
        while not self.stop_event.is_set():
            try:
                conn, _addr = self.sock.accept()
            except OSError:
                break
            thread = threading.Thread(target=self._serve_conn, args=(conn,), daemon=True)
            self.threads.append(thread)
            thread.start()

    def _serve_conn(self, conn: socket.socket) -> None:
        try:
            connection = Connection(conn, self.fixture_path)
            connection.serve()
        except Exception:  # pragma: no cover - defensive: drop malformed connections
            try:
                conn.close()
            except OSError:
                pass

    def shutdown(self) -> None:
        self.stop_event.set()
        try:
            self.sock.close()
        except OSError:
            pass


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="deterministic fake PostgreSQL protocol 3.0 server")
    parser.add_argument("--fixture", required=True, help="fixture JSON path (re-read per connection)")
    parser.add_argument("--port-file", default="", help="write the bound loopback port to this file")
    args = parser.parse_args(argv)

    fixture_path = Path(args.fixture).resolve()
    if not fixture_path.is_file():
        print(f"fake_postgres: fixture not found: {fixture_path}", file=sys.stderr)
        return 2
    server = Server(fixture_path)

    def stop(_signum: int, _frame: Any) -> None:
        server.shutdown()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)

    if args.port_file:
        tmp = Path(args.port_file + ".tmp")
        tmp.write_text(f"{server.port}\n", encoding="utf-8")
        os.replace(tmp, args.port_file)
    print(f"127.0.0.1:{server.port}", flush=True)
    try:
        server.serve_forever()
    finally:
        server.shutdown()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
