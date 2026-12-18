#!/usr/bin/env python3
"""Opt-in local container smoke test using only disposable synthetic data.

Build an image separately, then pass its unique local tag as the sole argument.
This never uses the repository's data directory or an existing Compose project.
"""

import http.cookiejar
import json
import os
from pathlib import Path
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parents[1]


def run(args, *, env, timeout=60, expected=0):
    result = subprocess.run(args, env=env, capture_output=True, text=True, timeout=timeout, check=False)
    if expected is not None and result.returncode != expected:
        raise RuntimeError(f"{args[0]} operation returned {result.returncode}, expected {expected}: {result.stderr[-1500:]}")
    return result


def expect(value, message):
    if not value:
        raise AssertionError(message)


def main(image):
    if os.geteuid() <= 0 or os.getegid() <= 0:
        raise RuntimeError("run the smoke test as a non-root user and group")
    project = "homebox-smoke-" + uuid.uuid4().hex
    with tempfile.TemporaryDirectory(prefix="homebox-container-smoke-") as directory:
        root = Path(directory)
        data, tls = root / "data", root / "tls"
        data.mkdir(mode=0o700)
        tls.mkdir(mode=0o700)
        env = os.environ.copy()
        for key in list(env):
            if key.startswith("HOMEBOX_") or key.startswith("COMPOSE_"):
                env.pop(key)
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        origin = f"https://127.0.0.1:{port}"
        env.update({
            "HOMEBOX_UID": str(os.geteuid()), "HOMEBOX_GID": str(os.getegid()),
            "HOMEBOX_DATA_DIR": str(data), "HOMEBOX_TLS_DIR": str(tls),
            "HOMEBOX_BIND_IP": "127.0.0.1", "HOMEBOX_PORT": str(port),
            "HOMEBOX_PUBLIC_ORIGIN": origin,
        })
        run([
            "openssl", "req", "-x509", "-newkey", "rsa:2048", "-noenc", "-days", "1",
            "-keyout", str(tls / "key.pem"), "-out", str(tls / "fullchain.pem"),
            "-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1",
            "-addext", "basicConstraints=critical,CA:TRUE",
        ], env=env)
        os.chmod(tls / "key.pem", 0o600)
        shutil.copyfile(tls / "fullchain.pem", tls / "ca.pem")
        override = root / "override.json"
        override.write_text(json.dumps({"services": {"homebox": {"image": image, "pull_policy": "never", "healthcheck": {"interval": "1s", "start_period": "1s"}}}}))
        compose = ["docker", "compose", "-p", project, "-f", str(ROOT / "compose.yaml"), "-f", str(override)]
        run([*compose, "config", "-q"], env=env)
        existing = run([*compose, "ps", "--all", "--quiet"], env=env).stdout.strip()
        expect(not existing, "the disposable Compose project already exists")
        container_id = None
        try:
            first = run([*compose, "run", "--rm", "-T", "--no-deps", "homebox"], env=env, expected=None)
            expect(first.returncode != 0 and not (data / "homebox.sqlite").exists(), "serving created an unmigrated database")
            root_run = run([*compose, "run", "--rm", "-T", "--no-deps", "--user", "0:0", "homebox", "serve", "--require-non-root"], env=env, expected=None)
            expect(root_run.returncode != 0 and "non-root" in root_run.stderr, "root serving was not rejected")
            run([*compose, "run", "--rm", "-T", "--no-deps", "homebox", "db", "migrate", "--database", "/data/homebox.sqlite"], env=env, timeout=120)
            run([*compose, "run", "--rm", "-T", "--no-deps", "homebox", "auth", "bootstrap", "--database", "/data/homebox.sqlite", "--output", "/data/bootstrap.token"], env=env)
            token = (data / "bootstrap.token").read_text().strip()
            expect(bool(token), "bootstrap token was not created")
            run([*compose, "up", "--no-build", "--no-deps", "-d", "homebox"], env=env, timeout=90)
            container_id = run([*compose, "ps", "--quiet", "homebox"], env=env).stdout.strip()
            expect(bool(container_id) and "\n" not in container_id, "expected one test container")

            def inspect():
                result = run(["docker", "inspect", container_id], env=env)
                return json.loads(result.stdout)[0]

            def wait_healthy():
                deadline = time.monotonic() + 60
                while time.monotonic() < deadline:
                    state = inspect()["State"]
                    if state.get("Health", {}).get("Status") == "healthy":
                        return
                    if not state.get("Running"):
                        raise RuntimeError("test container exited before becoming healthy")
                    time.sleep(0.5)
                raise RuntimeError("test container did not become healthy")

            wait_healthy()
            details = inspect()
            host = details["HostConfig"]
            expect(details["Config"]["User"] == f"{os.geteuid()}:{os.getegid()}", "unexpected container identity")
            expect(host["ReadonlyRootfs"] and "ALL" in host["CapDrop"], "container filesystem or capabilities are not restricted")
            expect("no-new-privileges:true" in host["SecurityOpt"], "no-new-privileges was not enabled")
            binding = host["PortBindings"]["8443/tcp"]
            expect(len(binding) == 1 and binding[0]["HostIp"] == "127.0.0.1" and binding[0]["HostPort"] == str(port), "port was not bound to loopback")
            health_failure = run(["docker", "exec", container_id, "/healthcheck", origin, "/tls/missing.pem"], env=env, expected=None)
            expect(health_failure.returncode != 0, "health check accepted missing trust material")
            locked = run([*compose, "run", "--rm", "-T", "--no-deps", "homebox", "db", "check", "--database", "/data/homebox.sqlite"], env=env, expected=None)
            expect(locked.returncode != 0, "offline database access did not honor the server lock")

            ca = ssl.create_default_context(cafile=str(tls / "ca.pem"))
            cookies = http.cookiejar.CookieJar()
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=ca), urllib.request.HTTPCookieProcessor(cookies))

            def request(method, path, *, payload=None, csrf=None, revision=None, request_origin=origin, expected_status=200):
                headers = {"Origin": request_origin}
                body = None
                if payload is not None:
                    body = json.dumps(payload).encode()
                    headers["Content-Type"] = "application/json"
                if csrf is not None:
                    headers.update({"X-CSRF-Token": csrf, "Idempotency-Key": str(uuid.uuid4()), "X-HomeBox-Client-Version": "0.1.0-dev"})
                if revision is not None:
                    headers["If-Match"] = json.dumps(str(revision))
                req = urllib.request.Request(origin + path, data=body, headers=headers, method=method)
                try:
                    response = opener.open(req, timeout=8)
                except urllib.error.HTTPError as error:
                    response = error
                with response:
                    raw = response.read()
                    expect(response.status == expected_status, f"{method} {path} returned {response.status}, expected {expected_status}")
                    return json.loads(raw) if raw else None

            request("GET", "/api/v1/items", expected_status=401)
            request("POST", "/api/v1/auth/setup", payload={"bootstrap_token": token, "username": "fixture-owner", "password": "fixture-initial-password"})
            request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-initial-password"})
            csrf = request("GET", "/api/v1/auth/csrf")["token"]
            request("POST", "/api/v1/auth/password", payload={"old_password": "fixture-initial-password", "new_password": "fixture-new-password"}, csrf=csrf)
            request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-new-password"})
            csrf = request("GET", "/api/v1/auth/csrf")["token"]
            request("POST", "/api/v1/locations", payload={"name": "Rejected", "code": "BAD"}, csrf=csrf, request_origin="https://example.invalid", expected_status=403)
            room = request("POST", "/api/v1/locations", payload={"name": "Fixture room", "code": "ROOM"}, csrf=csrf)
            box = request("POST", "/api/v1/locations", payload={"name": "Fixture box", "code": "BOX", "parent_id": room["id"]}, csrf=csrf, revision=room["revision"])
            item = request("POST", "/api/v1/items", payload={"name": "Fixture item", "tracking_mode": "quantity", "unit_code": "kg", "base_unit": "g", "scale_factor": 1000}, csrf=csrf)
            request("POST", "/api/v1/stock/receive", payload={"item_id": item["id"], "target_location_id": box["id"], "quantity_base": 1500}, csrf=csrf, revision=item["revision"])
            run([*compose, "restart", "homebox"], env=env, timeout=90)
            wait_healthy()
            expect(request("GET", f"/api/v1/items/{item['id']}")["name"] == "Fixture item", "item did not persist across restart")
            expect(request("GET", f"/api/v1/locations/{box['id']}")["parent_id"] == room["id"], "location did not persist across restart")
            balances = request("GET", f"/api/v1/inventory?item_id={item['id']}")["data"]
            expect(len(balances) == 1 and balances[0]["location_id"] == box["id"] and balances[0]["quantity_base"] == 1500, "stock did not persist across restart")
            print("PASS: explicit migration, non-root private HTTPS, session, CSRF/origin, nested inventory and restart")
            print("NOT VERIFIED: real QNAP filesystem, trusted client deployment, media, backup/restore, upgrade and physical devices")
        finally:
            if container_id:
                run(["docker", "stop", "--time", "15", container_id], env=env, timeout=30, expected=None)
                run(["docker", "rm", container_id], env=env, timeout=30, expected=None)
            # Only the random project created by this test is cleaned up.
            run([*compose, "down"], env=env, timeout=60, expected=None)


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: python tests/container_smoke.py LOCAL_IMAGE_TAG")
    main(sys.argv[1])
