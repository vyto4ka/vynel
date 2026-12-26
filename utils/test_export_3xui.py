#!/usr/bin/env python3
"""Тесты для utils/export-3xui.py (SQLite v2/v3, API v2/v3, дубликаты subId, edge cases)."""

from __future__ import annotations

import contextlib
import http.server
import importlib.util
import io
import json
import os
import shutil
import sqlite3
import stat
import tempfile
import threading
import unittest
import urllib.parse
from pathlib import Path

SCRIPT_PATH = Path(__file__).resolve().parent / "export-3xui.py"
SPEC = importlib.util.spec_from_file_location("export_3xui", SCRIPT_PATH)
assert SPEC and SPEC.loader
MOD = importlib.util.module_from_spec(SPEC)
import sys

sys.modules[SPEC.name] = MOD
SPEC.loader.exec_module(MOD)


def make_sqlite(sql: str) -> str:
    fd, path = tempfile.mkstemp(prefix="xui-test-", suffix=".db")
    os.close(fd)
    conn = sqlite3.connect(path)
    try:
        conn.executescript(sql)
        conn.commit()
    finally:
        conn.close()
    return path


class ExportSQLiteTests(unittest.TestCase):
    def test_merge_uses_enabled_policy_and_positive_limits(self) -> None:
        active = MOD.RawClient(email="synthetic", uuid="uuid-a", total_gb=-1, limit_hwid=-1, expiry_time=-86400000)
        disabled = MOD.RawClient(email="synthetic", uuid="uuid-a", enable=False, total_gb=1, limit_hwid=1, expiry_time=2000000000000)
        positive = MOD.RawClient(email="synthetic", uuid="uuid-a", total_gb=20, limit_hwid=5)
        for pair in ((active, disabled, positive), (disabled, active, positive)):
            payload, _ = MOD.build_export([MOD.RawClient(**c.__dict__) for c in pair])
            user = payload["users"][0]
            self.assertEqual(user["status"], "active")
            self.assertEqual(user["trafficLimitBytes"], 20)
            self.assertEqual(user["hwidLimit"], 5)
            self.assertNotIn("expireAt", user)
            self.assertIn("1d after first use", user["note"])

    def test_double_leading_slash_uses_local_sqlite_path(self) -> None:
        db = make_sqlite("CREATE TABLE inbounds (settings TEXT)")
        try:
            clients, _ = MOD.load_from_sqlite("//" + db.lstrip("/"))
            self.assertEqual(clients, [])
        finally:
            os.unlink(db)

    def test_reads_committed_clients_from_wal(self) -> None:
        db = make_sqlite("CREATE TABLE inbounds (settings TEXT)")
        try:
            writer = sqlite3.connect(db)
            try:
                writer.execute("PRAGMA journal_mode=WAL")
                writer.execute("PRAGMA wal_autocheckpoint=0")
                writer.execute(
                    "INSERT INTO inbounds VALUES (?)",
                    ('{"clients":[{"email":"synthetic-user","id":"uuid-a"}]}',),
                )
                writer.commit()
                clients, _ = MOD.load_from_sqlite(db)
                self.assertEqual([c.email for c in clients], ["synthetic-user"])
            finally:
                writer.close()
        finally:
            os.unlink(db)

    def test_merge_prefers_absolute_expiry_and_minimum_ip_limit(self) -> None:
        absolute = MOD.RawClient(email="synthetic-user", uuid="uuid-a", expiry_time=2000000000000, limit_ip=1)
        pending = MOD.RawClient(email="synthetic-user", uuid="uuid-a", expiry_time=-86400000, limit_ip=5)
        for pair in ((absolute, pending), (pending, absolute)):
            payload, _ = MOD.build_export([MOD.RawClient(**c.__dict__) for c in pair])
            self.assertEqual(payload["users"][0]["expireAt"], 2000000000)
            self.assertEqual(payload["users"][0]["ipLimit"], 1)

    def test_v2_classic_merges_email_keeps_subid_and_sets_group_3x(self) -> None:
        db = make_sqlite(
            """
            CREATE TABLE inbounds (id INTEGER PRIMARY KEY, settings TEXT);
            CREATE TABLE client_traffics (email TEXT, up INTEGER, down INTEGER);
            CREATE TABLE settings (key TEXT, value TEXT);
            INSERT INTO settings VALUES ('subPort', '2096'), ('subPath', '/sub/'), ('subDomain', 'sub.example.com');
            INSERT INTO inbounds (settings) VALUES ('{"clients":[
              {"id":"uuid-alice","email":"alice","subId":"subalice12345678","limitIp":2,"totalGB":10737418240,"expiryTime":1798761600000,"enable":true,"tgId":"777","comment":"vip","reset":30},
              {"password":"tro-pass","email":"bob","subId":"subbob1234567890","enable":false,"expiryTime":-2592000000}
            ]}');
            INSERT INTO inbounds (settings) VALUES ('{"clients":[
              {"id":"uuid-alice-2","email":"alice","subId":"subalice12345678","limitIp":0,"totalGB":21474836480,"expiryTime":0,"enable":true}
            ]}');
            INSERT INTO client_traffics VALUES ('alice', 100, 200), ('alice', 10, 20), ('bob', 5, 7);
            """
        )
        self.addCleanup(lambda: os.path.exists(db) and os.unlink(db))

        clients, hints = MOD.load_from_sqlite(db)
        payload, stats = MOD.build_export(clients, now_ts=1700000000, sub_hints=hints)

        self.assertEqual(payload["meta"]["format"], 1)
        self.assertEqual(payload["meta"]["source"], "3x-ui")
        self.assertEqual(payload["meta"]["users"], 2)
        self.assertEqual(stats.kept_sub_tokens, 2)
        self.assertEqual(stats.negative_expiry_count, 1)
        self.assertEqual(hints.sub_port, "2096")
        self.assertEqual(hints.sub_path, "/sub/")

        by_name = {u["username"]: u for u in payload["users"]}
        alice = by_name["alice"]
        self.assertEqual(alice["uuid"], "uuid-alice")
        self.assertEqual(alice["subToken"], "subalice12345678")
        self.assertEqual(alice["trafficLimitBytes"], 10737418240)
        self.assertEqual(alice["trafficUsedBytes"], 330)
        self.assertEqual(alice["expireAt"], 1798761600)
        self.assertEqual(alice["resetStrategy"], "month")
        self.assertEqual(alice["ipLimit"], 2)
        self.assertEqual(alice["telegramId"], 777)
        self.assertEqual(alice["note"], "vip")
        self.assertEqual(alice["groups"], ["3x"])

        bob = by_name["bob"]
        self.assertEqual(bob["uuid"], "tro-pass")
        self.assertEqual(bob["subToken"], "subbob1234567890")
        self.assertEqual(bob["status"], "disabled")
        self.assertNotIn("expireAt", bob)
        self.assertIn("30d after first use", bob["note"])
        self.assertEqual(bob["groups"], ["3x"])

    def test_v3_clients_table_with_hwid_and_groups(self) -> None:
        db = make_sqlite(
            """
            CREATE TABLE clients (
                email TEXT, uuid TEXT, password TEXT, sub_id TEXT, enable INTEGER,
                total_gb INTEGER, expiry_time INTEGER, limit_ip INTEGER, limit_hwid INTEGER,
                tg_id INTEGER, group_name TEXT, comment TEXT, reset INTEGER, traffic_reset TEXT
            );
            CREATE TABLE client_traffics (email TEXT, up INTEGER, down INTEGER);
            INSERT INTO clients VALUES (
                'dana', '11111111-2222-4333-8444-555555555555', '', 'sub-dana-uuid-1234', 1,
                5368709120, 0, 3, 2, 888, 'vip', 'paid', 0, 'weekly'
            );
            INSERT INTO client_traffics VALUES ('dana', 120, 380);
            """
        )
        self.addCleanup(lambda: os.path.exists(db) and os.unlink(db))

        clients, hints = MOD.load_from_sqlite(db)
        payload, _ = MOD.build_export(clients, target_group="3x", keep_3x_groups=True, sub_hints=hints)
        dana = payload["users"][0]
        self.assertEqual(dana["subToken"], "sub-dana-uuid-1234")
        self.assertEqual(dana["hwidLimit"], 2)
        self.assertEqual(dana["resetStrategy"], "week")
        self.assertEqual(dana["trafficUsedBytes"], 500)
        self.assertEqual(dana["groups"], ["3x", "vip"])

    def test_duplicate_subid_warn_and_merge_modes(self) -> None:
        raw = [
            MOD.RawClient(email="ivan-1", uuid="uuid-1", sub_id="sharedsub123456", up=10, down=20),
            MOD.RawClient(email="ivan-2", uuid="uuid-2", sub_id="sharedsub123456", up=30, down=40),
        ]
        # По умолчанию: два пользователя, первый сохраняет subToken, второй без subToken + предупреждение.
        p1, s1 = MOD.build_export([MOD.RawClient(**c.__dict__) for c in raw], merge_by_subid=False)
        self.assertEqual(len(p1["users"]), 2)
        self.assertEqual(p1["users"][0]["subToken"], "sharedsub123456")
        self.assertNotIn("subToken", p1["users"][1])
        self.assertEqual(len(s1.duplicate_sub_ids), 1)
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            MOD.print_summary(s1, "-", "")
        self.assertIn("Дубли ссылки подписки: 1", stderr.getvalue())
        self.assertIn("строки после объединения: 1, 2", stderr.getvalue())
        for client in raw:
            self.assertNotIn(client.sub_id, stderr.getvalue())
            self.assertNotIn(client.email, stderr.getvalue())

        # С --merge-by-subid: один пользователь с суммарным трафиком и общим subToken.
        p2, s2 = MOD.build_export([MOD.RawClient(**c.__dict__) for c in raw], merge_by_subid=True)
        self.assertEqual(len(p2["users"]), 1)
        self.assertEqual(p2["users"][0]["subToken"], "sharedsub123456")
        self.assertEqual(p2["users"][0]["trafficUsedBytes"], 100)
        self.assertEqual(s2.merged_by_sub_id, 1)

    def test_cli_writes_private_file_0600(self) -> None:
        db = make_sqlite(
            """
            CREATE TABLE inbounds (id INTEGER PRIMARY KEY, settings TEXT);
            INSERT INTO inbounds (settings) VALUES ('{"clients":[{"id":"uuid-1","email":"u1","subId":"tok12345678","enable":true}]}');
            """
        )
        out_dir = tempfile.mkdtemp(prefix="xui-out-")
        out_path = os.path.join(out_dir, "users.json")
        self.addCleanup(lambda: os.path.exists(db) and os.unlink(db))
        self.addCleanup(lambda: shutil.rmtree(out_dir, ignore_errors=True))

        rc = MOD.main([db, "-o", out_path, "--merge-by-subid"])
        self.assertEqual(rc, 0)
        mode = stat.S_IMODE(os.stat(out_path).st_mode)
        self.assertEqual(mode, 0o600)
        with open(out_path, encoding="utf-8") as fh:
            data = json.load(fh)
        self.assertEqual(data["users"][0]["groups"], ["3x"])
        self.assertEqual(data["users"][0]["subToken"], "tok12345678")


class ExportAPITests(unittest.TestCase):
    def _start_server(self, handler_cls: type[http.server.BaseHTTPRequestHandler]) -> tuple[http.server.HTTPServer, str]:
        srv = http.server.HTTPServer(("127.0.0.1", 0), handler_cls)
        th = threading.Thread(target=srv.serve_forever, daemon=True)
        th.start()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        host, port = srv.server_address
        return srv, f"http://{host}:{port}/secret"

    def test_api_v3_bearer_token(self) -> None:
        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: object) -> None:
                return

            def do_GET(self) -> None:
                if self.headers.get("Authorization") != "Bearer adm-tok":
                    self.send_response(401)
                    self.end_headers()
                    return
                if self.path == "/secret/panel/api/clients/list":
                    body = json.dumps(
                        {
                            "success": True,
                            "obj": [
                                {
                                    "email": "api_user",
                                    "uuid": "uuid-api-1",
                                    "subId": "apisubtoken12345",
                                    "enable": True,
                                    "limitHwid": 4,
                                    "trafficReset": "monthly",
                                    "traffic": {"up": 50, "down": 150},
                                }
                            ],
                        }
                    ).encode()
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(body)
                    return
                self.send_response(404)
                self.end_headers()

            def do_POST(self) -> None:
                if self.path == "/secret/panel/api/setting/all":
                    body = json.dumps({"success": True, "obj": {"subPort": 2096, "subPath": "/sub/"}}).encode()
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(body)
                    return
                self.send_response(404)
                self.end_headers()

        _, base = self._start_server(Handler)
        clients, hints = MOD.load_from_api(base, token="adm-tok")
        payload, _ = MOD.build_export(clients, sub_hints=hints)
        self.assertEqual(len(payload["users"]), 1)
        u = payload["users"][0]
        self.assertEqual(u["username"], "api_user")
        self.assertEqual(u["subToken"], "apisubtoken12345")
        self.assertEqual(u["hwidLimit"], 4)
        self.assertEqual(u["trafficUsedBytes"], 200)
        self.assertEqual(u["groups"], ["3x"])
        self.assertEqual(hints.sub_port, "2096")

    def test_api_v2_login_and_inbounds_fallback(self) -> None:
        state = {"authed": False, "logged_out": False}

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: object) -> None:
                return

            def do_GET(self) -> None:
                if self.path == "/secret/csrf-token":
                    self.send_response(404)
                    self.end_headers()
                    return
                if self.path == "/secret/":
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b"<html>login</html>")
                    return
                if "3x-ui=ok" not in (self.headers.get("Cookie") or ""):
                    self.send_response(404)
                    self.end_headers()
                    return
                if self.path == "/secret/panel/api/clients/list":
                    self.send_response(404)
                    self.end_headers()
                    return
                if self.path == "/secret/panel/api/inbounds/list":
                    body = json.dumps(
                        {
                            "success": True,
                            "obj": [
                                {
                                    "settings": json.dumps(
                                        {
                                            "clients": [
                                                {
                                                    "id": "uuid-v2",
                                                    "email": "v2user",
                                                    "subId": "v2subtoken123456",
                                                    "enable": True,
                                                    "reset": 7,
                                                }
                                            ]
                                        }
                                    ),
                                    "clientStats": [{"email": "v2user", "up": 70, "down": 30}],
                                }
                            ],
                        }
                    ).encode()
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(body)
                    return
                self.send_response(404)
                self.end_headers()

            def do_POST(self) -> None:
                length = int(self.headers.get("Content-Length") or "0")
                raw = self.rfile.read(length).decode("utf-8", errors="replace")
                if self.path == "/secret/login":
                    form = urllib.parse.parse_qs(raw)
                    ok = form.get("username") == ["admin"] and form.get("password") == ["pass"] and form.get("twoFactorCode") == ["123456"]
                    state["authed"] = ok
                    self.send_response(200)
                    if ok:
                        self.send_header("Set-Cookie", "3x-ui=ok; Path=/")
                    self.end_headers()
                    self.wfile.write(json.dumps({"success": ok}).encode())
                    return
                if self.path == "/secret/logout":
                    state["logged_out"] = True
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b'{"success":true}')
                    return
                self.send_response(404)
                self.end_headers()

        _, base = self._start_server(Handler)
        clients, hints = MOD.load_from_api(base, username="admin", password="pass", totp="123456")
        self.assertTrue(state["authed"])
        self.assertTrue(state["logged_out"])
        payload, _ = MOD.build_export(clients, sub_hints=hints)
        u = payload["users"][0]
        self.assertEqual(u["username"], "v2user")
        self.assertEqual(u["subToken"], "v2subtoken123456")
        self.assertEqual(u["resetStrategy"], "week")
        self.assertEqual(u["trafficUsedBytes"], 100)


if __name__ == "__main__":
    unittest.main()
