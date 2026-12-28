#!/usr/bin/env python3
"""Exercise each binary with only a temporary database and loopback traffic."""
import argparse
from contextlib import closing, contextmanager, nullcontext
import filecmp
import hashlib
import http.client
from http.cookies import SimpleCookie
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import re
import secrets
import socket
import sqlite3
import subprocess
import tempfile
import threading
import time


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, value):
        if self.headers.get("Authorization") != "Bearer " + self.server.token:
            return self.send_error(401)
        body = json.dumps(value).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path != "/v1/models":
            return self.send_error(404)
        self.reply({"object": "list", "data": [{"id": "fixture-model", "object": "model"}]})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path != "/v1/chat/completions" or body.get("model") != "fixture-model":
            return self.send_error(400)
        self.reply({"id": "chatcmpl-fixture", "object": "chat.completion", "model": "fixture-model",
                    "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"},
                                 "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}})


@contextmanager
def loopback_provider():
    with HTTPServer(("127.0.0.1", 0), Provider) as server:
        server.token = secrets.token_hex(24)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            yield server
        finally:
            server.shutdown()
            thread.join()


def check_records(request, env, upstream, account, key, password, history, legacy_usage_order):
    admin = env["GATEWAY_ADMIN_HOST"]
    headers = {"Origin": "https://" + admin}

    def manage(path, data=None, expected=200, method="GET", cookies=None):
        return json.loads(request(admin, "/admin/api/" + path, expected, method=method,
                                  data=data, headers=headers, cookies=cookies))

    def login(secret, temporary):
        cookies = SimpleCookie()
        result = manage("auth/login", {"username": account["username"], "password": secret},
                        method="POST", cookies=cookies)
        require(result["username"] == account["username"] and result["must_change_password"] == temporary,
                "Administrator identity or password state changed")
        headers["Cookie"] = "; ".join(f"{k}={v.value}" for k, v in cookies.items())
        headers["X-CSRF-Token"] = cookies["gw_admin_csrf"].value

    if history is None:
        login(account["temporary_password"], True)
        manage("auth/change-password", {"current_password": account["temporary_password"],
                                        "new_password": password}, method="POST")
    else:
        # Check the original post-change session before issuing any fresh cookies.
        headers["Cookie"] = account["original_cookie"]
        session = manage("auth/session")
        require(session["username"] == account["username"] and session["must_change_password"] is False,
                "Original administrator session changed")
    headers = {"Origin": "https://" + admin}
    login(password, False)
    if history is None:
        account["original_cookie"] = headers["Cookie"]
        base = "http://" + env["GATEWAY_TRUSTED_LOOPBACK_UPSTREAMS"] + "/v1"
        provider = manage("providers", {"name": "fixture", "protocol": "openai", "base_url": base,
                                        "api_key": upstream.token, "auto_sync": False}, 201, "POST")
        require(not provider["sync_error"] and len(provider["models"]) == 1, "Discovery failed")
        route = manage("routes", {"provider_model_id": provider["models"][0]["id"], "route_alias": "direct",
                                  "enabled": True, "public_visible": True}, 201, "POST")
        manage("model-groups", {"name": "group", "route_ids": [route["id"]], "public_visible": True},
               201, "POST")
        manage("settings", {"timeouts": {"connect": 17}, "retention": {"metadata_days": 47}}, method="PATCH")
        history = set()

    settings = manage("settings")
    require(settings["timeouts"]["connect"] == 17 and settings["retention"]["metadata_days"] == 47,
            "Settings changed")
    require({r["id"] for r in manage("requests")["items"]} == history, "Request history changed")
    auth = {"Authorization": "Bearer " + key}
    api = env["GATEWAY_API_HOST"]
    models = json.loads(request(api, "/v1/models", headers=auth))
    require({m["id"] for m in models["data"]} == {"direct", "group"}, "Route or group missing")
    chat = {"model": "group", "messages": [{"role": "user", "content": "test"}]}
    reply = json.loads(request(api, "/v1/chat/completions", method="POST", data=chat, headers=auth))
    require(reply["choices"][0]["message"]["content"] == "ok", "Wrong upstream reply")
    # Chat can flush the reply before the final usage and route have been committed.
    deadline = time.monotonic() + 5
    while True:
        logs = manage("requests")["items"]
        if len(logs) > len(history) and all(r["success"] for r in logs):
            break
        require(time.monotonic() < deadline, "Request log did not complete")
        time.sleep(.05)
    ids = {r["id"] for r in logs}
    require(history < ids and len(ids) == len(history) + 1 and all(
        r["model"] == "group" and r["route"] == "direct" and r["provider"] == "fixture"
        and r["key_name"] == "before-upgrade" and r["input_tokens"] == 3 and r["output_tokens"] == 1
        for r in logs), "Incorrect request history")
    if legacy_usage_order:
        require(all(r["usage_raw"]["total_tokens"] == 4 for r in logs), "Incorrect stored usage")
        if history:
            require(sum(r["id"] in history and r.get("audio_input_tokens") == 2
                        and r.get("audio_duration_seconds") == 12.5 for r in logs) == 1,
                    "Missing historical audio usage")
    return ids


def exercise(previous, current, previous_username=None, *, allow_same_version=False, check_data=False,
             legacy_usage_order=False):
    require(not legacy_usage_order or check_data, "--legacy-usage-order requires --check-data")
    if allow_same_version:
        require(not filecmp.cmp(previous, current, shallow=False), "Provide two distinct binaries")
    provider = loopback_provider() if check_data else nullcontext()
    with tempfile.TemporaryDirectory(prefix="gateway-rehearsal-") as tmp, provider as upstream:
        root = Path(tmp)
        db = root / "fixture.db"
        snapshot = root / "before.db"
        env = {
            "HOME": tmp, "PATH": os.defpath, "GATEWAY_DB": str(db),
            "GATEWAY_API_HOST": "api.example.invalid",
            "GATEWAY_ADMIN_HOST": "admin.example.invalid",
        }
        history = None
        if check_data:
            env["GATEWAY_TRUSTED_LOOPBACK_UPSTREAMS"] = f"127.0.0.1:{upstream.server_port}"
            password = secrets.token_hex(16) + "Aa1!"

        def cli(binary, *args, output=False):
            result = subprocess.run([binary, *args], cwd=root, env=env,
                                    stdout=subprocess.PIPE if output else subprocess.DEVNULL,
                                    stderr=subprocess.PIPE, timeout=45)
            require(result.returncode == 0, f"{binary.name} {args[0]} failed")
            if output:
                return result.stdout.decode().strip()

        def state():
            with closing(sqlite3.connect(db)) as connection:
                require(connection.execute("PRAGMA integrity_check").fetchone() == ("ok",),
                        "Invalid test database")
                require(not connection.execute("PRAGMA foreign_key_check").fetchall(),
                        "Broken test references")
                if legacy_usage_order:
                    columns = [r[1] for r in connection.execute("PRAGMA table_info(request_logs)")]
                    require(columns[-3:] == ["usage_json", "audio_input_tokens", "audio_duration_ms"],
                            "Expected historical request log column order")
                tables = connection.execute("SELECT name,sql FROM sqlite_schema WHERE type='table' ORDER BY name").fetchall()
                users = connection.execute("SELECT username FROM admin ORDER BY id").fetchall()
                keys = connection.execute("SELECT name,enabled FROM downstream_keys ORDER BY id").fetchall()
                return tables, users, keys

        def run(binary):
            nonlocal history
            version = cli(binary, "version", output=True).split()[0]
            with socket.socket() as probe:
                probe.bind(("127.0.0.1", 0))
                port = probe.getsockname()[1]
            env["GATEWAY_LISTEN"] = f"127.0.0.1:{port}"
            proc = subprocess.Popen([binary, "serve"], cwd=root, env=env,
                                    stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

            def request(host, path, expected=200, *, method="GET", data=None, headers=None, cookies=None):
                conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
                try:
                    fields = {"Host": host, **(headers or {})}
                    if data is not None:
                        fields["Content-Type"] = "application/json"
                    conn.request(method, path, json.dumps(data) if data is not None else None, fields)
                    resp = conn.getresponse()
                    body = resp.read()
                    require(resp.status == expected, f"{path} status {resp.status}")
                    if cookies is not None:
                        for value in resp.headers.get_all("Set-Cookie", []):
                            cookies.load(value)
                    return body
                finally:
                    conn.close()

            try:
                deadline = time.monotonic() + 20
                while True:
                    require(proc.poll() is None, f"{version} exited before readiness")
                    try:
                        health = json.loads(request("127.0.0.1", "/health"))
                        break
                    except OSError:
                        require(time.monotonic() < deadline, f"{version} readiness timeout")
                        time.sleep(.075)
                require(health.get("status") == "ok" and health.get("version") == version,
                        "Wrong health response")
                request(env["GATEWAY_API_HOST"], "/v1/models", 401)
                admin = env["GATEWAY_ADMIN_HOST"]
                request(admin, "/admin/api/auth/session", 401)
                html = request(admin, "/")
                assets = sorted(set(re.findall(rb'/[A-Za-z0-9_/-]+/index-[\w-]+\.(?:js|css)', html)))
                require(len(assets) == 2, "Expected JS and CSS references in the embedded page")
                digest = hashlib.sha256(html)
                for path in assets:
                    data = request(admin, path.decode())
                    require(len(data) > 1000 and not data.lstrip().startswith(b"<"), "Missing asset")
                    digest.update(data)
                print(version, "ready, anonymous access checks passed, console", digest.hexdigest()[:12])
                if check_data:
                    history = check_records(request, env, upstream, account, key, password, history,
                                            legacy_usage_order)
                    print("Account, session, settings, provider, route, group, key and history passed:", len(history))
                return version, digest.digest()
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=25)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()
                require(proc.returncode == 0, f"{version} did not shut down cleanly")

        if previous_username is not None:
            env["GATEWAY_ADMIN_USERNAME"] = previous_username
        init = cli(previous, "init", output=check_data)
        env.pop("GATEWAY_ADMIN_USERNAME", None)
        if legacy_usage_order:
            # Recreate a database predating audio accounting. The next old-binary
            # open adds the missing columns after usage_json, as on an upgrade.
            require(sqlite3.sqlite_version_info >= (3, 35, 0), "Legacy fixture needs SQLite 3.35+")
            with closing(sqlite3.connect(db)) as conn, conn:
                require(conn.execute("SELECT max(version) FROM schema_migrations").fetchone() == (11,)
                        and conn.execute("SELECT count(*) FROM request_logs").fetchone() == (0,),
                        "Expected a fresh schema 11 fixture")
                conn.execute("ALTER TABLE request_logs DROP COLUMN audio_input_tokens")
                conn.execute("ALTER TABLE request_logs DROP COLUMN audio_duration_ms")
        created = cli(previous, "key", "create", "before-upgrade", output=check_data)
        if check_data:
            account, key = json.loads(init), json.loads(created)["secret"]
        old_site = run(previous)
        old_history = history
        if legacy_usage_order:
            with closing(sqlite3.connect(db)) as conn, conn:
                seeded = conn.execute("UPDATE request_logs SET audio_input_tokens=2, audio_duration_ms=12500 "
                                      "WHERE id=?", (next(iter(old_history)),))
                require(seeded.rowcount == 1, "Missing historical request")
        old_state = state()
        require(len(old_state[1]) == 1 and old_state[2] == [("before-upgrade", 1)],
                "Fixture initialization failed")
        if previous_username is not None:
            require(old_state[1] == [(previous_username,)], "Previous build ignored the requested username")
        cli(previous, "backup", snapshot)
        new_site = run(current)
        require(allow_same_version or new_site[0] != old_site[0], "Provide two distinct builds")
        require(state()[1:] == old_state[1:], "Upgrade changed seed records")
        if check_data:
            require(run(current) == new_site, "Restart changed the upgraded UI or version")
        cli(current, "key", "create", "after-upgrade")
        require(len(state()[2]) == 2, "Missing post-upgrade fixture")
        cli(previous, "restore", snapshot)
        history = old_history
        require(run(previous) == old_site, "Rollback did not restore the previous UI and version")
        require(state() == old_state, "Rollback did not restore schema and seed data")
        print("PASS: isolated upgrade, backup restore and rollback")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("previous", type=Path)
    parser.add_argument("current", type=Path)
    parser.add_argument("--previous-username", help="Use only with a previous build supporting custom usernames")
    parser.add_argument("--allow-same-version", action="store_true",
                        help="Permit matching version strings for byte-distinct local binaries")
    parser.add_argument("--check-data", action="store_true",
                        help="Exercise stored credentials, sessions, routing, settings, history and restart on loopback")
    parser.add_argument("--legacy-usage-order", action="store_true",
                        help="With --check-data, simulate schema 11 with usage_json before audio columns (SQLite 3.35+)")
    args = parser.parse_args()
    exercise(args.previous.resolve(strict=True), args.current.resolve(strict=True), args.previous_username,
             allow_same_version=args.allow_same_version, check_data=args.check_data,
             legacy_usage_order=args.legacy_usage_order)
