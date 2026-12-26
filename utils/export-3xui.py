#!/usr/bin/env python3
"""Экспорт пользователей и ссылок подписок (subId) из 3x-ui (v2.x и v3.x) в формат vynel.

Создаёт JSON-файл в нативном формате vynel (ExportFile format=1), который можно
напрямую загрузить в веб-панели («Пользователи» -> «Импорт» -> «Файл») или через CLI:
  vynel admin user transfer import users-3xui.json --create-groups

Работает на стандартной библиотеке Python 3 без внешних зависимостей.
Поддерживает два источника:
  1. Локальный файл SQLite x-ui.db (по умолчанию /etc/x-ui/x-ui.db) — v2.x и v3.x.
  2. API живой панели 3x-ui (--url) — Bearer-токен (v3) или логин/пароль/2FA (v2/v3).
"""

from __future__ import annotations

import argparse
import getpass
import http.cookiejar
import json
import os
import re
import sqlite3
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from typing import Any

VYNEL_FORMAT = 1
SOURCE_XUI = "3x-ui"
DEFAULT_DB_PATH = "/etc/x-ui/x-ui.db"
DEFAULT_GROUP = "3x"

# Совпадает с safeImportSubTokenRe в internal/panel/usertransfer/import.go
SAFE_SUB_TOKEN_RE = re.compile(r"^[A-Za-z0-9_-]{6,64}$")
CSRF_META_RE = re.compile(
    r'<meta\s+name=["\']csrf-token["\']\s+content=["\']([^"\']+)["\']',
    re.IGNORECASE,
)


def valid_uuid(value: str) -> bool:
    if not value or len(value) > 64:
        return False
    for ch in value:
        code = ord(ch)
        if code <= 0x20 or code >= 0x7F or ch in ('"', "\\"):
            return False
    return True


def valid_sub_token(value: str) -> bool:
    return bool(SAFE_SUB_TOKEN_RE.match(value))


def parse_tg_id(value: Any) -> int:
    if isinstance(value, bool) or value is None:
        return 0
    if isinstance(value, (int, float)):
        n = int(value)
        return n if n > 0 else 0
    if isinstance(value, str):
        text = value.strip()
        if text.isdigit():
            n = int(text)
            return n if n > 0 else 0
    return 0


def parse_bool(value: Any, default: bool = True) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return value != 0
    if isinstance(value, str):
        low = value.strip().lower()
        if low in ("1", "true", "yes", "on"):
            return True
        if low in ("0", "false", "no", "off", ""):
            return False
    return default


def parse_int(value: Any, default: int = 0) -> int:
    if isinstance(value, bool) or value is None:
        return default
    try:
        return int(value)
    except (TypeError, ValueError):
        return default


def map_reset_strategy(reset_days: int, traffic_reset: str = "") -> str:
    tr = (traffic_reset or "").strip().lower()
    if tr in ("day", "daily"):
        return "day"
    if tr in ("week", "weekly"):
        return "week"
    if tr in ("month", "monthly"):
        return "month"
    if tr in ("never", "no"):
        return "no"

    # В 3x-ui v2 поле reset задаётся в днях (1, 7, 30), в старых конвертерах встречались коды 1/2/3.
    if reset_days == 1:
        return "day"
    if reset_days in (2, 7):
        return "week"
    if reset_days in (3, 28, 29, 30, 31):
        return "month"
    return "no"


@dataclass
class RawClient:
    email: str
    uuid: str
    sub_id: str = ""
    enable: bool = True
    total_gb: int = 0
    expiry_time: int = 0
    limit_ip: int = 0
    limit_hwid: int = 0
    tg_id: int = 0
    group_name: str = ""
    comment: str = ""
    reset: int = 0
    traffic_reset: str = ""
    up: int = 0
    down: int = 0


@dataclass
class SubHints:
    sub_enable: str = ""
    sub_port: str = ""
    sub_path: str = ""
    sub_domain: str = ""
    sub_uri: str = ""


@dataclass
class ExportStats:
    raw_clients: int = 0
    exported_users: int = 0
    kept_sub_tokens: int = 0
    missing_or_invalid_sub_tokens: int = 0
    duplicate_sub_ids: list[tuple[int, int]] = field(default_factory=list)
    merged_by_sub_id: int = 0
    negative_expiry_count: int = 0
    skipped_bad_uuid: list[str] = field(default_factory=list)
    sub_hints: SubHints = field(default_factory=SubHints)


def merge_clients(dst: RawClient, src: RawClient) -> None:
    dst.up += max(src.up, 0)
    dst.down += max(src.down, 0)
    if not dst.sub_id and src.sub_id:
        dst.sub_id = src.sub_id
    if src.enable and not dst.enable:
        dst.total_gb, dst.limit_ip, dst.limit_hwid = src.total_gb, src.limit_ip, src.limit_hwid
        dst.expiry_time = src.expiry_time
        dst.reset, dst.traffic_reset = src.reset, src.traffic_reset
    elif dst.enable == src.enable:
        if src.total_gb > 0 and (dst.total_gb <= 0 or src.total_gb < dst.total_gb):
            dst.total_gb = src.total_gb
        if (
            dst.expiry_time == 0
            or (src.expiry_time > 0 and (dst.expiry_time < 0 or src.expiry_time < dst.expiry_time))
            or (src.expiry_time < 0 and dst.expiry_time < src.expiry_time)
        ):
            dst.expiry_time = src.expiry_time
        if src.limit_ip > 0 and (dst.limit_ip <= 0 or src.limit_ip < dst.limit_ip):
            dst.limit_ip = src.limit_ip
        if src.limit_hwid > 0 and (dst.limit_hwid <= 0 or src.limit_hwid < dst.limit_hwid):
            dst.limit_hwid = src.limit_hwid
        if not dst.traffic_reset and src.traffic_reset:
            dst.traffic_reset = src.traffic_reset
        if not dst.reset and src.reset:
            dst.reset = src.reset
    if not dst.tg_id and src.tg_id:
        dst.tg_id = src.tg_id
    if not dst.comment and src.comment:
        dst.comment = src.comment
    if not dst.group_name and src.group_name:
        dst.group_name = src.group_name
    dst.enable = dst.enable or src.enable


def append_note(note: str, tag: str) -> str:
    note = note.strip()
    if not note:
        return tag
    if tag in note:
        return note
    return f"{note} ({tag})"


def build_export(
    clients: list[RawClient],
    *,
    target_group: str = DEFAULT_GROUP,
    keep_3x_groups: bool = False,
    merge_by_subid: bool = False,
    pending_expiry: str = "note",
    now_ts: int | None = None,
    sub_hints: SubHints | None = None,
) -> tuple[dict[str, Any], ExportStats]:
    now = int(time.time()) if now_ts is None else int(now_ts)
    stats = ExportStats(raw_clients=len(clients), sub_hints=sub_hints or SubHints())

    # 1. Сливаем дубли одного email с разных инбаундов (классика 3x-ui v2).
    by_email: dict[str, RawClient] = {}
    order: list[str] = []
    for raw in clients:
        email = raw.email.strip()
        if not email:
            continue
        raw.email = email
        raw.uuid = raw.uuid.strip()
        raw.sub_id = raw.sub_id.strip()
        raw.comment = raw.comment.strip()
        raw.group_name = raw.group_name.strip()
        if email in by_email:
            merge_clients(by_email[email], raw)
        else:
            by_email[email] = raw
            order.append(email)

    merged_list = [by_email[e] for e in order]

    # 2. Опционально склеиваем разных email с одним subId в одного подписчика.
    if merge_by_subid:
        by_sub: dict[str, RawClient] = {}
        deduped: list[RawClient] = []
        for c in merged_list:
            if c.sub_id and valid_sub_token(c.sub_id):
                if c.sub_id in by_sub:
                    merge_clients(by_sub[c.sub_id], c)
                    stats.merged_by_sub_id += 1
                    continue
                by_sub[c.sub_id] = c
            deduped.append(c)
        merged_list = deduped

    seen_sub_tokens: dict[str, int] = {}
    users_out: list[dict[str, Any]] = []
    target_group = target_group.strip()

    for row, c in enumerate(merged_list, 1):
        if not valid_uuid(c.uuid):
            stats.skipped_bad_uuid.append(c.email)
            continue

        note = c.comment
        expire_at: int | None = None
        if c.expiry_time > 0:
            expire_at = int(c.expiry_time // 1000)
        elif c.expiry_time < 0:
            stats.negative_expiry_count += 1
            dur_sec = abs(c.expiry_time) // 1000
            if pending_expiry == "from-now":
                expire_at = now + int(dur_sec)
            elif pending_expiry == "note":
                days = max(1, round(dur_sec / 86400))
                note = append_note(note, f"3x-ui: +{days}d after first use")

        sub_token = ""
        if c.sub_id and valid_sub_token(c.sub_id):
            if c.sub_id in seen_sub_tokens:
                stats.duplicate_sub_ids.append((seen_sub_tokens[c.sub_id], row))
                stats.missing_or_invalid_sub_tokens += 1
            else:
                seen_sub_tokens[c.sub_id] = row
                sub_token = c.sub_id
                stats.kept_sub_tokens += 1
        else:
            stats.missing_or_invalid_sub_tokens += 1

        groups: list[str] = []
        if target_group:
            groups.append(target_group)
        if keep_3x_groups and c.group_name and c.group_name not in groups:
            groups.append(c.group_name)

        user: dict[str, Any] = {
            "username": c.email,
            "uuid": c.uuid,
            "status": "active" if c.enable else "disabled",
            "trafficUsedBytes": max(c.up, 0) + max(c.down, 0),
            "resetStrategy": map_reset_strategy(c.reset, c.traffic_reset),
        }
        if sub_token:
            user["subToken"] = sub_token
        if expire_at is not None:
            user["expireAt"] = expire_at
        if c.total_gb > 0:
            user["trafficLimitBytes"] = c.total_gb
        if c.limit_hwid > 0:
            user["hwidLimit"] = c.limit_hwid
        if c.limit_ip > 0:
            user["ipLimit"] = c.limit_ip
        if c.tg_id > 0:
            user["telegramId"] = c.tg_id
        if note:
            user["note"] = note
        if groups:
            user["groups"] = groups

        users_out.append(user)

    stats.exported_users = len(users_out)
    payload = {
        "meta": {
            "format": VYNEL_FORMAT,
            "createdAt": now,
            "source": SOURCE_XUI,
            "users": len(users_out),
        },
        "users": users_out,
    }
    return payload, stats


# ---- Чтение из SQLite x-ui.db (v2.x и v3.x) ----


def _open_sqlite_readonly(path: str) -> sqlite3.Connection:
    if not os.path.isfile(path):
        raise FileNotFoundError(f"Файл базы 3x-ui не найден: {path}")
    encoded = urllib.parse.quote("/" + os.path.abspath(path).lstrip("/"))
    mem = sqlite3.connect(":memory:")
    try:
        src = sqlite3.connect(f"file:{encoded}?mode=ro", uri=True, timeout=5.0)
        try:
            src.backup(mem)
            return mem
        finally:
            src.close()
    except sqlite3.Error as exc:
        mem.close()
        raise RuntimeError("Не удалось прочитать снимок SQLite. Создайте отдельную копию командой sqlite3 .backup.") from exc


def _table_columns(conn: sqlite3.Connection, table: str) -> set[str]:
    try:
        rows = conn.execute(f"PRAGMA table_info({table})").fetchall()
    except sqlite3.Error:
        return set()
    return {str(r[1]) for r in rows}


def _read_traffic_map(conn: sqlite3.Connection) -> dict[str, tuple[int, int]]:
    totals: dict[str, tuple[int, int]] = {}
    cols = _table_columns(conn, "client_traffics")
    if not {"email", "up", "down"}.issubset(cols):
        return totals
    for email, up, down in conn.execute("SELECT email, up, down FROM client_traffics"):
        key = str(email or "").strip()
        if not key:
            continue
        prev_up, prev_down = totals.get(key, (0, 0))
        totals[key] = (prev_up + max(parse_int(up), 0), prev_down + max(parse_int(down), 0))
    return totals


def _read_sub_hints_from_db(conn: sqlite3.Connection) -> SubHints:
    hints = SubHints()
    cols = _table_columns(conn, "settings")
    if not {"key", "value"}.issubset(cols):
        return hints
    wanted = {"subEnable", "subPort", "subPath", "subDomain", "subURI"}
    vals: dict[str, str] = {}
    for k, v in conn.execute("SELECT key, value FROM settings"):
        if k in wanted and v is not None:
            vals[str(k)] = str(v).strip()
    hints.sub_enable = vals.get("subEnable", "")
    hints.sub_port = vals.get("subPort", "")
    hints.sub_path = vals.get("subPath", "")
    hints.sub_domain = vals.get("subDomain", "")
    hints.sub_uri = vals.get("subURI", "")
    return hints


def load_from_sqlite(path: str) -> tuple[list[RawClient], SubHints]:
    conn = _open_sqlite_readonly(path)
    try:
        traffic = _read_traffic_map(conn)
        hints = _read_sub_hints_from_db(conn)
        clients: list[RawClient] = []

        # 3x-ui v3: нормализованная таблица clients (приоритетный источник истины).
        c_cols = _table_columns(conn, "clients")
        if {"email"}.issubset(c_cols) and ("uuid" in c_cols or "password" in c_cols):
            select_cols = [
                "email",
                "uuid" if "uuid" in c_cols else "''",
                "password" if "password" in c_cols else "''",
                "auth" if "auth" in c_cols else "''",
                "sub_id" if "sub_id" in c_cols else "''",
                "enable" if "enable" in c_cols else "1",
                "total_gb" if "total_gb" in c_cols else "0",
                "expiry_time" if "expiry_time" in c_cols else "0",
                "limit_ip" if "limit_ip" in c_cols else "0",
                "limit_hwid" if "limit_hwid" in c_cols else "0",
                "tg_id" if "tg_id" in c_cols else "0",
                "group_name" if "group_name" in c_cols else "''",
                "comment" if "comment" in c_cols else "''",
                "reset" if "reset" in c_cols else "0",
                "traffic_reset" if "traffic_reset" in c_cols else "''",
            ]
            query = f"SELECT {', '.join(select_cols)} FROM clients ORDER BY rowid"
            for row in conn.execute(query):
                email = str(row[0] or "").strip()
                if not email:
                    continue
                ident = str(row[1] or "").strip() or str(row[2] or "").strip() or str(row[3] or "").strip()
                up, down = traffic.get(email, (0, 0))
                clients.append(
                    RawClient(
                        email=email,
                        uuid=ident,
                        sub_id=str(row[4] or "").strip(),
                        enable=parse_bool(row[5], True),
                        total_gb=parse_int(row[6]),
                        expiry_time=parse_int(row[7]),
                        limit_ip=parse_int(row[8]),
                        limit_hwid=parse_int(row[9]),
                        tg_id=parse_tg_id(row[10]),
                        group_name=str(row[11] or "").strip(),
                        comment=str(row[12] or "").strip(),
                        reset=parse_int(row[13]),
                        traffic_reset=str(row[14] or "").strip(),
                        up=up,
                        down=down,
                    )
                )
            if clients:
                return clients, hints

        # 3x-ui v2 (classic): клиенты в JSON-поле inbounds.settings.
        ib_cols = _table_columns(conn, "inbounds")
        if "settings" not in ib_cols:
            raise RuntimeError("В базе не найдены таблицы clients или inbounds — это точно x-ui.db?")

        traffic_applied: set[str] = set()
        for (settings_raw,) in conn.execute("SELECT settings FROM inbounds WHERE settings != '' ORDER BY rowid"):
            try:
                doc = json.loads(settings_raw)
            except (TypeError, ValueError):
                continue
            raw_list = doc.get("clients") if isinstance(doc, dict) else None
            if not isinstance(raw_list, list):
                continue
            for cl in raw_list:
                if not isinstance(cl, dict):
                    continue
                email = str(cl.get("email") or "").strip()
                if not email:
                    continue
                ident = (
                    str(cl.get("id") or "").strip()
                    or str(cl.get("password") or "").strip()
                    or str(cl.get("auth") or "").strip()
                )
                up, down = (0, 0)
                if email not in traffic_applied and email in traffic:
                    up, down = traffic[email]
                    traffic_applied.add(email)
                clients.append(
                    RawClient(
                        email=email,
                        uuid=ident,
                        sub_id=str(cl.get("subId") or "").strip(),
                        enable=parse_bool(cl.get("enable"), True),
                        total_gb=parse_int(cl.get("totalGB")),
                        expiry_time=parse_int(cl.get("expiryTime")),
                        limit_ip=parse_int(cl.get("limitIp")),
                        limit_hwid=parse_int(cl.get("limitHwid")),
                        tg_id=parse_tg_id(cl.get("tgId")),
                        group_name=str(cl.get("group") or "").strip(),
                        comment=str(cl.get("comment") or "").strip(),
                        reset=parse_int(cl.get("reset")),
                        traffic_reset=str(cl.get("trafficReset") or "").strip(),
                        up=up,
                        down=down,
                    )
                )
        return clients, hints
    finally:
        conn.close()


# ---- Чтение по API 3x-ui (v2.x и v3.x) ----


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def _build_opener(insecure: bool, jar: http.cookiejar.CookieJar | None) -> urllib.request.OpenerDirector:
    handlers: list[Any] = [_NoRedirect()]
    if jar is not None:
        handlers.append(urllib.request.HTTPCookieProcessor(jar))
    if insecure:
        ctx = ssl.create_default_context()
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
        handlers.append(urllib.request.HTTPSHandler(context=ctx))
    return urllib.request.build_opener(*handlers)


def _http_request(
    opener: urllib.request.OpenerDirector,
    method: str,
    url: str,
    *,
    headers: dict[str, str] | None = None,
    data: bytes | None = None,
    timeout: float = 20.0,
) -> tuple[int, bytes]:
    req = urllib.request.Request(url, data=data, method=method)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    try:
        with opener.open(req, timeout=timeout) as resp:
            return resp.status, resp.read(32 << 20)
    except urllib.error.HTTPError as exc:
        body = exc.read(1 << 20) if exc.fp else b""
        return exc.code, body


def _fetch_csrf_token(opener: urllib.request.OpenerDirector, base: str) -> str:
    status, body = _http_request(opener, "GET", f"{base}/csrf-token")
    if status == 200:
        try:
            doc = json.loads(body.decode("utf-8", errors="replace"))
            if isinstance(doc, dict) and doc.get("success") and isinstance(doc.get("obj"), str):
                return doc["obj"].strip()
        except ValueError:
            pass
    # Fallback для промежуточных сборок v3: meta-тег на странице входа.
    status, body = _http_request(opener, "GET", f"{base}/")
    if status == 200:
        match = CSRF_META_RE.search(body.decode("utf-8", errors="replace"))
        if match:
            return match.group(1).strip()
    return ""


def _parse_api_v3_clients(items: list[Any]) -> list[RawClient]:
    out: list[RawClient] = []
    for item in items:
        if not isinstance(item, dict):
            continue
        email = str(item.get("email") or "").strip()
        if not email:
            continue
        ident = (
            str(item.get("uuid") or "").strip()
            or str(item.get("id") or "").strip()
            or str(item.get("password") or "").strip()
            or str(item.get("auth") or "").strip()
        )
        traffic = item.get("traffic") if isinstance(item.get("traffic"), dict) else {}
        out.append(
            RawClient(
                email=email,
                uuid=ident,
                sub_id=str(item.get("subId") or "").strip(),
                enable=parse_bool(item.get("enable"), True),
                total_gb=parse_int(item.get("totalGB")),
                expiry_time=parse_int(item.get("expiryTime")),
                limit_ip=parse_int(item.get("limitIp")),
                limit_hwid=parse_int(item.get("limitHwid")),
                tg_id=parse_tg_id(item.get("tgId")),
                group_name=str(item.get("group") or "").strip(),
                comment=str(item.get("comment") or "").strip(),
                reset=parse_int(item.get("reset")),
                traffic_reset=str(item.get("trafficReset") or "").strip(),
                up=max(parse_int(traffic.get("up")), 0),
                down=max(parse_int(traffic.get("down")), 0),
            )
        )
    return out


def _parse_api_inbounds(items: list[Any]) -> list[RawClient]:
    out: list[RawClient] = []
    for ib in items:
        if not isinstance(ib, dict):
            continue
        stats_by_email: dict[str, tuple[int, int]] = {}
        raw_stats = ib.get("clientStats")
        if isinstance(raw_stats, list):
            for st in raw_stats:
                if not isinstance(st, dict):
                    continue
                em = str(st.get("email") or "").strip()
                if not em:
                    continue
                pu, pd = stats_by_email.get(em, (0, 0))
                stats_by_email[em] = (pu + max(parse_int(st.get("up")), 0), pd + max(parse_int(st.get("down")), 0))

        settings_raw = ib.get("settings")
        if isinstance(settings_raw, str):
            try:
                doc = json.loads(settings_raw)
            except ValueError:
                continue
        elif isinstance(settings_raw, dict):
            doc = settings_raw
        else:
            continue

        raw_clients = doc.get("clients") if isinstance(doc, dict) else None
        if not isinstance(raw_clients, list):
            continue
        for cl in raw_clients:
            if not isinstance(cl, dict):
                continue
            email = str(cl.get("email") or "").strip()
            if not email:
                continue
            ident = (
                str(cl.get("id") or "").strip()
                or str(cl.get("password") or "").strip()
                or str(cl.get("auth") or "").strip()
            )
            up, down = stats_by_email.pop(email, (0, 0))
            out.append(
                RawClient(
                    email=email,
                    uuid=ident,
                    sub_id=str(cl.get("subId") or "").strip(),
                    enable=parse_bool(cl.get("enable"), True),
                    total_gb=parse_int(cl.get("totalGB")),
                    expiry_time=parse_int(cl.get("expiryTime")),
                    limit_ip=parse_int(cl.get("limitIp")),
                    limit_hwid=parse_int(cl.get("limitHwid")),
                    tg_id=parse_tg_id(cl.get("tgId")),
                    group_name=str(cl.get("group") or "").strip(),
                    comment=str(cl.get("comment") or "").strip(),
                    reset=parse_int(cl.get("reset")),
                    traffic_reset=str(cl.get("trafficReset") or "").strip(),
                    up=up,
                    down=down,
                )
            )
    return out


def _read_sub_hints_from_api(
    opener: urllib.request.OpenerDirector,
    base: str,
    headers: dict[str, str],
) -> SubHints:
    hints = SubHints()
    status, body = _http_request(opener, "POST", f"{base}/panel/api/setting/all", headers=headers, data=b"")
    if status != 200:
        return hints
    try:
        doc = json.loads(body.decode("utf-8", errors="replace"))
    except ValueError:
        return hints
    obj = doc.get("obj") if isinstance(doc, dict) and doc.get("success") else None
    if not isinstance(obj, dict):
        return hints
    if "subEnable" in obj:
        hints.sub_enable = "true" if parse_bool(obj.get("subEnable"), False) else "false"
    if obj.get("subPort"):
        hints.sub_port = str(obj["subPort"]).strip()
    if obj.get("subPath"):
        hints.sub_path = str(obj["subPath"]).strip()
    if obj.get("subDomain"):
        hints.sub_domain = str(obj["subDomain"]).strip()
    if obj.get("subURI"):
        hints.sub_uri = str(obj["subURI"]).strip()
    return hints


def load_from_api(
    base_url: str,
    *,
    token: str = "",
    username: str = "",
    password: str = "",
    totp: str = "",
    insecure: bool = False,
) -> tuple[list[RawClient], SubHints]:
    base = base_url.strip().rstrip("/")
    parsed = urllib.parse.urlparse(base)
    if parsed.scheme not in ("http", "https") or not parsed.netloc:
        raise ValueError(f"Некорректный URL панели 3x-ui: {base_url!r}")

    jar: http.cookiejar.CookieJar | None = None
    headers: dict[str, str] = {"Accept": "application/json", "X-Requested-With": "XMLHttpRequest"}
    logged_in_session = False

    if token:
        headers["Authorization"] = f"Bearer {token.strip()}"
        opener = _build_opener(insecure, None)
    else:
        if not username:
            raise ValueError("Для API-режима укажите --token (3x-ui v3) или --username и --password")
        jar = http.cookiejar.CookieJar()
        opener = _build_opener(insecure, jar)
        csrf = _fetch_csrf_token(opener, base)
        login_headers = {
            "Content-Type": "application/x-www-form-urlencoded",
            "Accept": "application/json",
            "X-Requested-With": "XMLHttpRequest",
        }
        if csrf:
            login_headers["X-CSRF-Token"] = csrf
        form: dict[str, str] = {"username": username, "password": password}
        if totp:
            form["twoFactorCode"] = totp.strip()
        form_bytes = urllib.parse.urlencode(form).encode("utf-8")
        status, body = _http_request(opener, "POST", f"{base}/login", headers=login_headers, data=form_bytes)
        if status != 200:
            raise RuntimeError(f"Ошибка входа в 3x-ui ({base}/login): HTTP {status}")
        try:
            doc = json.loads(body.decode("utf-8", errors="replace"))
        except ValueError as exc:
            raise RuntimeError(f"3x-ui вернул не JSON при входе: {exc}") from exc
        if not isinstance(doc, dict) or not doc.get("success"):
            msg = doc.get("msg") if isinstance(doc, dict) else ""
            raise RuntimeError(f"3x-ui отклонил вход: {msg or 'неверный логин, пароль или 2FA'}")
        logged_in_session = True
        # В 3x-ui v3 после входа сессия и CSRF-токен ротируются.
        if csrf:
            new_csrf = _fetch_csrf_token(opener, base)
            if new_csrf:
                headers["X-CSRF-Token"] = new_csrf

    try:
        # 1. Приоритет для 3x-ui v3: /panel/api/clients/list (актуальные UUID и subId).
        status, body = _http_request(opener, "GET", f"{base}/panel/api/clients/list", headers=headers)
        if status == 200:
            doc = json.loads(body.decode("utf-8", errors="replace"))
            if isinstance(doc, dict) and doc.get("success") and isinstance(doc.get("obj"), list):
                clients = _parse_api_v3_clients(doc["obj"])
                hints = _read_sub_hints_from_api(opener, base, headers)
                return clients, hints

        if status in (401, 403):
            raise RuntimeError(f"Нет доступа к API 3x-ui (HTTP {status}): проверьте права токена (нужен admin) или логин")

        # 2. Fallback для 3x-ui v2.x: /panel/api/inbounds/list.
        status, body = _http_request(opener, "GET", f"{base}/panel/api/inbounds/list", headers=headers)
        if status != 200:
            raise RuntimeError(
                f"Не удалось получить список клиентов из 3x-ui ({base}/panel/api/inbounds/list): HTTP {status}"
            )
        doc = json.loads(body.decode("utf-8", errors="replace"))
        if not isinstance(doc, dict) or not doc.get("success") or not isinstance(doc.get("obj"), list):
            msg = doc.get("msg") if isinstance(doc, dict) else ""
            raise RuntimeError(f"3x-ui вернул ошибку при чтении инбаундов: {msg or 'неожиданный формат ответа'}")

        clients = _parse_api_inbounds(doc["obj"])
        hints = _read_sub_hints_from_api(opener, base, headers)
        return clients, hints
    finally:
        if logged_in_session:
            _http_request(opener, "POST", f"{base}/logout", headers=headers, data=b"")


def write_private_json(path: str, payload: dict[str, Any]) -> None:
    text = json.dumps(payload, ensure_ascii=False, indent=2) + "\n"
    if path == "-":
        sys.stdout.write(text)
        return
    flags = os.O_WRONLY | os.O_CREAT | os.O_TRUNC
    fd = os.open(path, flags, 0o600)
    try:
        try:
            os.fchmod(fd, 0o600)
        except OSError:
            pass
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(text)
    except Exception:
        try:
            os.close(fd)
        except OSError:
            pass
        raise


def print_summary(stats: ExportStats, out_path: str, target_group: str) -> None:
    w = sys.stderr.write
    w(f"Выгружено пользователей: {stats.exported_users} (из {stats.raw_clients} записей 3x-ui)\n")
    w(f"Сохранено ссылок подписки (subId -> subToken): {stats.kept_sub_tokens}\n")
    if target_group:
        w(f"Целевая группа в vynel: {target_group}\n")
    if stats.merged_by_sub_id:
        w(f"Склеено записей по общему subId: {stats.merged_by_sub_id}\n")
    if stats.missing_or_invalid_sub_tokens:
        w(
            f"Без сохранённого subToken (пустой, <6 символов или дубль — vynel выдаст новый): "
            f"{stats.missing_or_invalid_sub_tokens}\n"
        )
    if stats.duplicate_sub_ids:
        w(f"Дубли ссылки подписки: {len(stats.duplicate_sub_ids)} (токен сохраняется у первой строки;\n")
        w("  перезапустите с --merge-by-subid, если это один человек на нескольких инбаундах):\n")
        for first, duplicate in stats.duplicate_sub_ids[:10]:
            w(f"  - строки после объединения: {first}, {duplicate}\n")
        if len(stats.duplicate_sub_ids) > 10:
            w(f"  ... и ещё {len(stats.duplicate_sub_ids) - 10}\n")
    if stats.negative_expiry_count:
        w(
            f"Клиентов с отложенным сроком (expiryTime < 0, активация при первом входе): "
            f"{stats.negative_expiry_count}\n"
        )
    if stats.skipped_bad_uuid:
        w(f"Пропущено записей с пустым/некорректным UUID: {len(stats.skipped_bad_uuid)}\n")

    h = stats.sub_hints
    if h.sub_port or h.sub_path or h.sub_domain:
        w("\nНастройки подписки в 3x-ui (выставьте те же в vynel, чтобы старые ссылки заработали):\n")
        if h.sub_domain:
            w(f"  sub.domain : {h.sub_domain}\n")
        if h.sub_port:
            w(f"  sub.port   : {h.sub_port}\n")
        if h.sub_path:
            w(f"  sub.prefix : {h.sub_path}\n")

    if out_path != "-":
        w(f"\nФайл сохранён: {out_path} (права 0600)\n")
        w("Дальше в vynel: «Пользователи» -> «Импорт» -> «Файл» (оставьте «Создавать отсутствующие группы» включённым).\n")


def parse_args(argv: list[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(
        description="Экспорт пользователей и ссылок подписки (subId) из 3x-ui в JSON-файл для импорта в vynel.",
    )
    p.add_argument(
        "db",
        nargs="?",
        default="",
        help=f"Путь к файлу SQLite x-ui.db (по умолчанию {DEFAULT_DB_PATH}, если не задан --url)",
    )
    p.add_argument("-o", "--output", default="users-3xui.json", help="Куда сохранить JSON (по умолчанию users-3xui.json; '-' = stdout)")
    p.add_argument("--group", default=DEFAULT_GROUP, help=f"Группа vynel для всех импортированных (по умолчанию {DEFAULT_GROUP!r}; '' = без группы)")
    p.add_argument("--keep-3x-groups", action="store_true", help="Дополнительно сохранять группы клиентов из 3x-ui v3 (clients.group_name)")
    p.add_argument("--merge-by-subid", action="store_true", help="Склеивать разных email с одинаковым subId в одного пользователя")
    p.add_argument(
        "--pending-expiry",
        choices=("note", "from-now", "ignore"),
        default="note",
        help="Как обрабатывать отрицательный expiryTime (после первого подключения): note (по умолчанию), from-now или ignore",
    )

    api = p.add_argument_group("Режим API 3x-ui (вместо локального x-ui.db)")
    api.add_argument("--url", default="", help="Базовый адрес панели 3x-ui, например https://panel.example.com:2053/secret")
    api.add_argument("--token", default="", help="API-токен 3x-ui v3 (scope admin) или переменная окружения XUI_TOKEN")
    api.add_argument("--username", default="", help="Логин панели 3x-ui (для v2 и v3 без токена)")
    api.add_argument("--password", default="", help="Пароль панели 3x-ui (лучше через переменную окружения XUI_PASSWORD или ввод с клавиатуры)")
    api.add_argument("--totp", default="", help="Одноразовый 2FA-код (если включена 2FA)")
    api.add_argument("--insecure", action="store_true", help="Не проверять TLS-сертификат панели 3x-ui (для самоподписанных сертификатов)")
    return p.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(sys.argv[1:] if argv is None else argv)

    try:
        if args.url:
            token = args.token or os.environ.get("XUI_TOKEN", "")
            password = args.password or os.environ.get("XUI_PASSWORD", "")
            if not token and args.username and not password:
                if sys.stdin.isatty():
                    password = getpass.getpass("Пароль 3x-ui: ")
                else:
                    raise ValueError("Не задан пароль (--password или XUI_PASSWORD)")
            raw_clients, hints = load_from_api(
                args.url,
                token=token,
                username=args.username,
                password=password,
                totp=args.totp,
                insecure=args.insecure,
            )
        else:
            db_path = args.db or DEFAULT_DB_PATH
            raw_clients, hints = load_from_sqlite(db_path)

        payload, stats = build_export(
            raw_clients,
            target_group=args.group,
            keep_3x_groups=args.keep_3x_groups,
            merge_by_subid=args.merge_by_subid,
            pending_expiry=args.pending_expiry,
            sub_hints=hints,
        )
        if stats.exported_users == 0:
            sys.stderr.write("Не найдено ни одного пользователя для экспорта.\n")
            return 1

        write_private_json(args.output, payload)
        print_summary(stats, args.output, args.group.strip())
        return 0
    except Exception as exc:
        sys.stderr.write(f"Ошибка: {exc}\n")
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
