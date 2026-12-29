#!/usr/bin/env python3
"""Opt-in local container smoke test using only disposable synthetic data.

Pass one local image, or two (previous then candidate) for a same-schema round trip.
Use --photo only with images supporting authenticated original reads.
This never uses the repository's data directory or an existing Compose project.
"""

import base64
import hashlib
import http.cookiejar
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import ssl
import stat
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


def local_image_id(image, env):
    result = run(["docker", "image", "inspect", "--format", "{{.Id}}", "--", image], env=env)
    identity = result.stdout.strip()
    expect(identity.startswith("sha256:") and len(identity) == 71, "expected one local image ID")
    return identity


def database_identity(data):
    info = (data / "homebox.sqlite").lstat()
    expect(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_uid == os.geteuid()
           and stat.S_IMODE(info.st_mode) == 0o600 and info.st_size > 0,
           "expected a private database owned by the service user on the data mount")
    return info.st_dev, info.st_ino


def check_mounts(mounts, data, tls):
    # Engines can report /tmp separately in HostConfig.Tmpfs. No additional
    # bind, volume or nested mount should shadow either operator directory.
    required = {"/data": (str(data), True), "/tls": (str(tls), False)}
    for mount in mounts:
        target = mount["Destination"]
        if target == "/tmp" and mount["Type"] == "tmpfs":
            continue
        expect(target in required and mount["Type"] == "bind", "unexpected container mount")
        source, writable = required.pop(target)
        expect(mount["Source"] == source and mount["RW"] is writable,
               f"unexpected source or access mode for {target}")
    expect(not required, "missing data or TLS bind mount")


def check_database(health, schema):
    expect(health["schema_version"] == schema and schema > 0, "schema changed; image-only rollback is not allowed")
    expect(health["integrity"] == "ok" and health["foreign_keys"] is True and health["journal_mode"] == "wal",
           "database preflight failed")


def reject_newer_schema(cli, env, data, schema):
    # Negative control on a separate disposable DB only. Never edit the ledger
    # of the installation carrying the inventory through the round trip.
    path = data / "future.sqlite"
    expect(not path.exists(), "expected a fresh negative-control path")
    database = ["--database", "/data/future.sqlite"]
    run([*cli, "db", "migrate", *database], env=env, timeout=120)
    db = sqlite3.connect(path.as_uri() + "?mode=rw", uri=True)
    try:
        db.execute("INSERT INTO schema_migrations(version,name,applied_at) VALUES(?, 'future', '2026')", (schema + 1,))
        db.commit()
    finally:
        db.close()
    result = run([*cli, "db", "check", *database], env=env, expected=None)
    expect(result.returncode != 0 and "database schema is newer" in result.stderr,
           "prior image did not reject a newer migration ledger")
    db = sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)
    try:
        latest = db.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0]
        expect(latest == schema + 1, "preflight changed the future schema version")
    finally:
        db.close()


def seed_photo(data):
    # Offline synthetic fixture only. The application—not the host path—sees
    # /data/homebox.sqlite. Do not rebind any existing object store.
    expect(data.name == ".gallerygo", "expected a disposable private workspace")
    device, inode = database_identity(data)
    directory = data / "homebox.sqlite.media"
    objects = directory / "objects"
    directory.mkdir(mode=0o700)
    objects.mkdir(mode=0o700)
    # Same synthetic 64x48 PNG as the browser preview fixture.
    png = base64.b64decode(
        "iVBORw0KGgoAAAANSUhEUgAAAEAAAAAwCAIAAAAuKetIAAAAS0lEQVR4nO3PMQ0AMAgAMHxMFyomY/LmAiVY4OFrUgONk3fVq78q"
        "BAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBASmGmnmQw96+knMAAAAAElFTkSuQmCC", validate=True)
    digest = hashlib.sha256(png).hexdigest()
    stamp = "2026-12-29T00:00:00Z"
    payload = {"id": "photo", "sha256": digest, "thumb_url": None, "width": 64, "height": 48,
               "thumb_sha256": None, "mime_type": "image/png", "bytes": len(png), "perceptual_hash": None}
    db = sqlite3.connect((data / "homebox.sqlite").as_uri() + "?mode=rw", uri=True)
    try:
        db.execute("PRAGMA foreign_keys=ON")
        db.execute("BEGIN IMMEDIATE")
        instance = db.execute("SELECT server_instance_id FROM sync_state WHERE singleton=1").fetchone()[0]
        binding = hashlib.sha256(b"/data/homebox.sqlite").hexdigest()
        for scope, role in ((directory, "root"), (objects, "objects")):
            marker = scope / ".homebox-owner"
            with marker.open("x", encoding="ascii") as stream:
                stream.write(f"homebox-media-v2\n{instance}\n{device}:{inode}\n{binding}\n{role}\n")
            marker.chmod(0o400)
        original = objects / ("sha256-" + digest)
        with original.open("xb") as stream:
            stream.write(png)
        original.chmod(0o400)
        db.execute("INSERT INTO media(id,storage_key,sha256,mime_type,width,height,bytes,created_at,verification) "
                   "VALUES('photo',?,?,'image/png',64,48,?,?,'verified')", (original.name, digest, len(png), stamp))
        db.execute("INSERT INTO projection_revisions(entity_type,entity_id,revision) VALUES('media','photo',1)")
        db.execute("INSERT INTO current_projections(entity_type,entity_id,entity_revision,payload_json,updated_at) "
                   "VALUES('media','photo',1,?,?)", (json.dumps(payload, separators=(",", ":")), stamp))
        db.commit()
    finally:
        db.close()
    return png


def main(image, candidate=None, *, photo=False):
    if os.geteuid() <= 0 or os.getegid() <= 0:
        raise RuntimeError("run the smoke test as a non-root user and group")
    project = "homebox-smoke-" + uuid.uuid4().hex
    with tempfile.TemporaryDirectory(prefix="homebox-container-smoke-") as directory:
        root = Path(directory)
        data, tls = root / (".gallerygo" if photo else "data"), root / "tls"
        data.mkdir(mode=0o700)
        tls.mkdir(mode=0o700)
        env = os.environ.copy()
        for key in list(env):
            if key.startswith("HOMEBOX_") or key.startswith("COMPOSE_"):
                env.pop(key)
        env["COMPOSE_DISABLE_ENV_FILE"] = "1"
        previous = local_image_id(image, env)
        if candidate is not None:
            candidate = local_image_id(candidate, env)
            expect(candidate != previous, "the two local images must be distinct")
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

        def select(identity):
            override.write_text(json.dumps({"services": {"homebox": {
                "image": identity, "pull_policy": "never",
                "healthcheck": {"interval": "1s", "start_period": "1s"},
            }}}))

        select(previous)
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
            cli = [*compose, "run", "--rm", "-T", "--no-deps", "--pull", "never", "homebox"]
            database = ["--database", "/data/homebox.sqlite"]
            migrated = json.loads(run([*cli, "db", "migrate", *database], env=env, timeout=120).stdout)
            schema = migrated["migration"]["to_version"]
            check_database(migrated["database"], schema)
            original_db = database_identity(data)
            png = seed_photo(data) if photo else None

            def verify_storage(details):
                check_mounts(details["Mounts"], data, tls)
                expect(database_identity(data) == original_db, "mounted database identity changed")

            if candidate is not None:
                reject_newer_schema(cli, env, data, schema)
                print("PASS: prior image rejected a synthetic newer ledger without downgrading it")
            run([*cli, "auth", "bootstrap", *database, "--output", "/data/bootstrap.token"], env=env)
            token = (data / "bootstrap.token").read_text().strip()
            expect(bool(token), "bootstrap token was not created")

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

            def start(identity):
                nonlocal container_id
                run([*compose, "up", "--no-build", "--pull", "never", "--force-recreate", "--no-deps", "-d", "homebox"], env=env, timeout=90)
                current = run([*compose, "ps", "--quiet", "homebox"], env=env).stdout.strip()
                expect(bool(current) and "\n" not in current and current != container_id, "expected a new test container")
                container_id = current
                wait_healthy()
                details = inspect()
                verify_storage(details)
                expect(details["Image"] == identity, "unexpected image after replacement")
                host = details["HostConfig"]
                expect(details["Config"]["User"] == f"{os.geteuid()}:{os.getegid()}", "unexpected container identity")
                expect(host["ReadonlyRootfs"] and "ALL" in host["CapDrop"], "container filesystem or capabilities are not restricted")
                expect("no-new-privileges:true" in host["SecurityOpt"], "no-new-privileges was not enabled")
                binding = host["PortBindings"]["8443/tcp"]
                expect(len(binding) == 1 and binding[0]["HostIp"] == "127.0.0.1" and binding[0]["HostPort"] == str(port), "port was not bound to loopback")

            start(previous)
            health_failure = run(["docker", "exec", container_id, "/healthcheck", origin, "/tls/missing.pem"], env=env, expected=None)
            expect(health_failure.returncode != 0, "health check accepted missing trust material")
            def expect_locked():
                locked = run([*cli, "db", "check", *database], env=env, expected=None)
                expect(locked.returncode != 0 and "database is already owned" in locked.stderr,
                       "offline database check did not report the owner lock")

            expect_locked()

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
                    if path == content and expected_status == 200:
                        expect(response.headers.get("Content-Type") == "image/png" and
                               response.headers.get("Content-Length") == str(len(png)) and raw == png,
                               "unexpected original bytes or type")
                        expect(response.headers.get("Cache-Control") == "no-store" and
                               response.headers.get("X-Content-Type-Options") == "nosniff" and
                               response.headers.get("Cross-Origin-Resource-Policy") == "same-origin",
                               "private photo response policy changed")
                        return response.headers.get("ETag")
                    return json.loads(raw) if raw else None

            content = "/api/v1/media/photo/content"
            membership = "/api/v1/media/photo/links"

            def require_anonymous_rejection():
                request("GET", "/api/v1/items", expected_status=401)
                if photo:
                    request("GET", content, expected_status=401)
                    request("GET", membership, expected_status=401)

            require_anonymous_rejection()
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

            def verify_photo():
                links = request("GET", membership)
                expect(links["next_cursor"] is None and len(links["data"]) == 1, "unexpected photo membership")
                row = links["data"][0]
                expect(row["id"] == link["id"] and row["revision"] == link["revision"]
                       and row["owner_type"] == "item" and row["owner_id"] == item["id"]
                       and row["media_id"] == "photo" and row["media"]["revision"] == media["revision"] + 1
                       and row["media"]["sha256"] == hashlib.sha256(png).hexdigest(),
                       "photo or Item link changed")
                expect(request("GET", content) == json.dumps(str(row["media"]["revision"])), "photo revision mismatch")

            if photo:
                current = request("GET", f"/api/v1/items/{item['id']}")
                media = request("GET", "/api/v1/media/photo")
                link = request("POST", membership, payload={"item_id": item["id"], "owner_revision": current["revision"]},
                               csrf=csrf, revision=media["revision"])
                request("GET", content, request_origin="https://example.invalid", expected_status=403)
                verify_photo()
            run([*compose, "restart", "homebox"], env=env, timeout=90)
            wait_healthy()
            verify_storage(inspect())
            if photo:
                verify_photo()

            def verify_holdings(expected):
                current = request("GET", f"/api/v1/items/{item['id']}")
                expect(current["name"] == "Fixture item", "item did not persist")
                expect(request("GET", f"/api/v1/locations/{box['id']}")["parent_id"] == room["id"], "location did not persist")
                balances = request("GET", f"/api/v1/inventory?item_id={item['id']}")["data"]
                expect(len(balances) == len(expected) and all(row["item_id"] == item["id"] for row in balances)
                       and {row["location_id"]: row["quantity_base"] for row in balances} == expected,
                       "unexpected balances after restart or replacement")
                return current["revision"]

            original = {box["id"]: 1500}
            original_revision = verify_holdings(original)
            print("PASS: explicit migration, non-root private HTTPS, session, CSRF/origin, nested inventory and restart")

            def replace(identity):
                select(identity)
                expect_locked()
                run(["docker", "stop", "--time", "15", container_id], env=env, timeout=30)
                expect(inspect()["State"]["ExitCode"] == 0, "unclean server shutdown")
                # Never migrate an existing database in this same-schema drill.
                checked = run([*cli, "db", "check", *database], env=env)
                check_database(json.loads(checked.stdout), schema)
                start(identity)
                cookies.clear()
                require_anonymous_rejection()
                request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-new-password"})
                if photo:
                    verify_photo()
                return request("GET", "/api/v1/auth/csrf")["token"]

            if candidate is not None:
                csrf = replace(candidate)
                revision = verify_holdings(original)
                request("POST", "/api/v1/stock/transfer", payload={
                    "item_id": item["id"], "source_location_id": box["id"],
                    "target_location_id": room["id"], "quantity_base": 500,
                }, csrf=csrf, revision=revision)
                moved = {box["id"]: 1000, room["id"]: 500}
                changed = verify_holdings(moved)
                expect(changed > revision, "transfer did not advance the Item revision")
                replace(previous)
                expect(verify_holdings(moved) == changed, "rollback lost the candidate Item revision")
                print(f"PASS: distinct local images, schema {schema}, offline checks, transfer and image-only rollback")
            else:
                replace(previous)
                expect(verify_holdings(original) == original_revision, "recreation changed the Item revision")
                print("PASS: same-image recreation, offline database check and fresh login with persistent inventory")
                print("NOT VERIFIED: image upgrade or rollback")
            print("PASS: expected writable data and read-only TLS bind mounts, same private database inode")
            if photo:
                print("PASS: synthetic private PNG and Item link persisted; anonymous and cross-origin reads rejected")
            else:
                print("NOT VERIFIED: private photo persistence (use --photo with a compatible image)")
            print("NOT VERIFIED: schema changes, other Docker hosts, external HTTPS, upload, backup/restore and physical devices")
        finally:
            if container_id:
                run(["docker", "stop", "--time", "15", container_id], env=env, timeout=30, expected=None)
                run(["docker", "rm", container_id], env=env, timeout=30, expected=None)
            # Only the random project created by this test is cleaned up.
            run([*compose, "down"], env=env, timeout=60, expected=None)


if __name__ == "__main__":
    args = sys.argv[1:]
    photo = args[:1] == ["--photo"]
    if photo:
        args = args[1:]
    if len(args) not in (1, 2) or any(arg.startswith("-") for arg in args):
        raise SystemExit("usage: python tests/container_smoke.py [--photo] LOCAL_IMAGE [LOCAL_CANDIDATE]")
    main(*args, photo=photo)
