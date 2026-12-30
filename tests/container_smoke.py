#!/usr/bin/env python3
"""Opt-in local container smoke test using only disposable synthetic data.

Pass one local image, or two (previous then candidate) for a same-schema round trip.
Use --browser --upload for a reviewed PNG upload instead of offline seeding.
Use --upload with two images for one authenticated API upload per image.
Use --photo only with images supporting authenticated original reads.
Use --recovery with an absolute trusted CLI path and one matching image.
Use --upgrade with a schema-34 image and cached Go dependencies for a schema-33 fixture.
This never uses the repository's data directory or an existing Compose project.
"""

import base64
import hashlib
import http.client
import http.cookiejar
import json
import os
from pathlib import Path
import re
import secrets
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


# Synthetic 64x48 and 2x3 images from the browser preview and capture fixtures.
PREVIOUS_PNG = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAEAAAAAwCAIAAAAuKetIAAAAS0lEQVR4nO3PMQ0AMAgAMHxMFyomY/LmAiVY4OFrUgONk3fVq78q"
    "BAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBASmGmnmQw96+knMAAAAAElFTkSuQmCC", validate=True)
CANDIDATE_PNG = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAIAAAADCAYAAAC56t6BAAAAHElEQVR4nAXBAQEAMAjAIHwyo9l8B5EcqnhhtB+Pawm7X97uPgAAAABJRU5ErkJggg==",
    validate=True)


def seed_photo(data):
    # Offline synthetic fixture only. The application—not the host path—sees
    # /data/homebox.sqlite. Do not rebind any existing object store.
    expect(data.name == "private-data", "expected a disposable private workspace")
    device, inode = database_identity(data)
    directory = data / "homebox.sqlite.media"
    objects = directory / "objects"
    directory.mkdir(mode=0o700)
    objects.mkdir(mode=0o700)
    png = PREVIOUS_PNG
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


def prepare_recovery(binary, root, source, *, uploaded):
    # Host maintenance only. Keep the key, GnuPG home, encrypted copy and
    # read-only checkpoint outside both service mounts.
    home, keys, destination = root / "gnupg", root / "keys", root / "copy"
    workspace = root / "restore" / ".homebox-recovery"
    for folder in (home, keys, destination, workspace.parent, workspace):
        folder.mkdir(mode=0o700)
    key = keys / "drill.key"
    key.touch(mode=0o600, exist_ok=False)
    key.write_text(secrets.token_hex(32), encoding="ascii")

    def offline(verb, *args):
        try:
            result = run([binary, "db", verb, *args, "--timeout", "15s"],
                         env={"GNUPGHOME": str(home)}, timeout=20)
            return json.loads(result.stdout)
        except (OSError, RuntimeError, subprocess.TimeoutExpired, ValueError):
            raise RuntimeError(f"private recovery fixture failed at db {verb}") from None

    def check_media(report):
        expect(report["original_references"] == 1 and report["owner_links"] == (3 if uploaded else 1)
               and report["thumbnail_references"] == int(uploaded), "unexpected recovery media claims")

    snapshot = offline("snapshot", "--database", source / "homebox.sqlite", "--confirm", "DATABASE_ONLY")
    expect(snapshot["media_rows"] == 1 and snapshot["pending_media_objects"] == 0, "unexpected snapshot")
    archive = offline("archive", "--snapshot", snapshot["snapshot_path"], "--objects", source / "homebox.sqlite.media/objects",
                      "--key-file", key, "--confirm", "ENCRYPT_PRIVATE_DATA")
    expect(archive["stream_round_trip"] is True, "archive readback failed")
    digest = archive["archive_sha256"]
    copied = offline("copy-archive", "--archive", archive["archive_path"], "--sha256", digest,
                     "--destination", destination, "--confirm", "COPY_CIPHERTEXT")
    expect(copied["copy_verified"] is True and copied["archive_sha256"] == digest, "handoff failed")
    # Move only this stopped synthetic installation, including its snapshot
    # and first ciphertext. Recover using the copy and original digest alone.
    (root / "offline").mkdir(mode=0o700)
    source.rename(root / "offline" / "private-data")
    report = offline("prepare-drill", "--docker", "--archive", destination / "recovery.tar.gpg", "--sha256", digest,
                     "--key-file", key, "--scratch", workspace, "--confirm", "PREPARE_WRITABLE_DRILL")
    expect(all(report[field] is True for field in ("archive_verified", "unencrypted_copy_staged",
               "writable_drill_prepared", "docker_media_binding")), "missing Docker drill proof")
    check_media(report)
    base = workspace / "recovered"
    marker = base / "homebox.sqlite.sha256"
    original_marker = marker.read_bytes()

    def verify_checkpoint():
        check_media(offline("verify-media", "--snapshot", base / "homebox.sqlite", "--objects", base / "objects"))
        expect(marker.read_bytes() == original_marker, "recovery checkpoint changed")

    verify_checkpoint()
    return base / "drill", verify_checkpoint


IMMUTABLE = "public, max-age=31536000, immutable"
JAVASCRIPT = ("text/javascript", "application/javascript")
PUBLIC_FILES = {"/index.html", "/manifest.webmanifest", "/favicon.svg", "/icons/homebox.svg",
                "/icons/homebox-180.png", "/icons/homebox-192.png", "/icons/homebox-512.png"}


def shell_entries(worker, build_id):
    # Read only the generator's JSON literal. Never execute downloaded code
    # or turn an arbitrary worker-provided URL into a request.
    prefix = b"const shellConfig = "
    configs = [line[len(prefix):] for line in worker.splitlines() if line.startswith(prefix)]
    expect(len(configs) == 1, "missing or ambiguous shell configuration")
    config = json.loads(configs[0])
    expect(config["cacheName"] == "homebox-shell-v1-" + build_id, "worker cache identity mismatch")
    entries = config["assets"]
    expect(isinstance(entries, list) and 0 < len(entries) <= 256, "unexpected shell resource count")
    paths = set()
    total = 0
    for entry in entries:
        path, size = entry["path"], entry["size"]
        expect(path in PUBLIC_FILES or re.fullmatch(r"/assets/[A-Za-z0-9][A-Za-z0-9_-]*-[A-Za-z0-9_-]{8,}\.(js|css|woff2|png|svg|webp|ico)", path),
               "unexpected shell resource path")
        expect(path not in paths and type(size) is int and 0 < size <= 4 * 1024 * 1024, "duplicate or oversized asset")
        expect(isinstance(entry["mime"], list) and entry["mime"], "missing asset MIME types")
        total += size
        paths.add(path)
    expect(PUBLIC_FILES <= paths and total <= 16 * 1024 * 1024, "missing or oversized public shell")
    return entries


def check_shell_html(html, worker, entries):
    # The generated entry must reference the same worker and only verified files.
    text = html.decode("utf-8")
    expect(re.findall(r'<meta name="homebox-shell-worker" content="([^"]+)"', text) == [worker],
           "HTML worker does not match deployed build")
    paths = {entry["path"] for entry in entries}
    sources = re.findall(r'(?:src|href)="([^"]+)"', text)
    expect(set(sources) <= paths and "/manifest.webmanifest" in sources
           and any(path.endswith(".css") for path in sources)
           and re.search(r'<script type="module" [^>]*src="/assets/[^"/]+\.js"', text),
           "missing or unverified HTML entry resource")


def verify_shell(port, ca, item_id, build_id):
    # One verified loopback connection without a cookie jar, proxy or redirects.
    connection = http.client.HTTPSConnection("127.0.0.1", port, context=ca, timeout=8)
    deadline = time.monotonic() + 30

    def get(path, mime, cache, limit, status=200):
        expect(time.monotonic() < deadline, "shell verification timed out")
        connection.request("GET", path)
        with connection.getresponse() as response:
            expect(response.status == status and response.headers.get_content_type() in mime,
                   "unexpected shell status or content type")
            expect(response.getheader("Cache-Control") == cache and response.getheader("Set-Cookie") is None
                   and response.getheader("X-Content-Type-Options") == "nosniff"
                   and response.getheader("Strict-Transport-Security") == "max-age=31536000",
                   "unexpected public response policy")
            body = response.read(limit + 1)
            expect(0 < len(body) <= limit, "empty or oversized shell response")
            return body

    try:
        expect(re.fullmatch(r"[a-f0-9]{24}", build_id), "invalid web build ID")
        worker = f"/pwa-worker-{build_id}.js"
        descriptor = get("/pwa-version.json", ("application/json",), "no-store", 256)
        expect(json.loads(descriptor) == {"worker": worker}, "public and authenticated build IDs disagree")
        entries = shell_entries(get(worker, JAVASCRIPT, IMMUTABLE, 1024 * 1024), build_id)
        html = None
        for entry in entries:
            path = entry["path"]
            index = path == "/index.html"
            cache = "no-store" if index else IMMUTABLE if path.startswith("/assets/") else "no-cache"
            raw = get("/" if index else path, entry["mime"], cache, entry["size"])
            expect(len(raw) == entry["size"] and hashlib.sha256(raw).hexdigest() == entry["sha256"],
                   "served resource does not match worker digest or length")
            if index:
                html = raw
        check_shell_html(html, worker, entries)
        for path in ("/login", "/scan", f"/items/{item_id}/holdings"):
            expect(get(path, ("text/html",), "no-store", len(html)) == html, "deep link returned different HTML")
        get("/web-build.json", ("application/json",), "no-store", 1024, 404)
        get("/api/v1/system/version", ("application/json",), "no-store", 1024, 401)
        print(f"PASS: HTTPS shell, deep links, paired worker and {len(entries)} verified public resources")
    finally:
        connection.close()


def verification_delay(method, status, retry_after):
    if method != "GET" or status != 429:
        return None
    expect(re.fullmatch(r"[1-9]|[1-5][0-9]|60", retry_after or ""), "invalid verification Retry-After")
    return int(retry_after)


def browser_room_label(output, origin, room_id):
    expect(output == f"{origin}/l/{room_id}", "unexpected room label from browser")
    return output


def browser_item(page):
    rows = page["data"]
    expect(page["next_cursor"] is None and len(rows) == 1, "expected one browser-created Item")
    item = rows[0]
    expect(item["name"] == "Fixture item" and item["status"] == "active" and item["tracking_mode"] == "quantity"
           and item["unit_code"] == "kg" and item["base_unit"] == "g" and item["scale_factor"] == 1000
           and item["revision"] == 2, "unexpected Item after the initial receipt")
    return item


def check_balances(page, item_id, expected):
    """Compare the complete fixture by location, including independent Stock revisions."""
    rows = page["data"]
    expect(page["next_cursor"] is None and len(rows) == len(expected), "incomplete Stock balances")
    expect(all(row["item_id"] == item_id and row["unit_code"] == "kg" and row["base_unit"] == "g"
               and row["scale_factor"] == 1000 for row in rows), "unexpected Stock owner or measurement")
    expect({row["location_id"]: (row["quantity_base"], row["revision"]) for row in rows} == expected,
           "unexpected Stock balances or revisions")


def shared_barcode(value, stock, camera, stock_id, camera_id):
    expect(stock_id != camera_id and stock["id"] != camera["id"], "shared barcode identities must differ")
    for row, owner in ((stock, stock_id), (camera, camera_id)):
        expect(row["id"] and row["item_id"] == owner and row["revision"] == 1 and row["symbology"] == "UPC_A"
               and row["raw_value"] == row["normalized_value"] == value, "unexpected shared barcode")
    return {"value": value, "stockBarcode": stock["id"], "cameraBarcode": camera["id"], "camera": camera_id}


def check_replacement(units, matches, expected_unit, codes):
    expect(units["next_cursor"] is None and units["data"] == [expected_unit], "unexpected Unit after image switch")
    expected = [{"item_id": row["item_id"], "barcode_id": row["id"], "symbology": row["symbology"],
                 "normalized_value": row["normalized_value"]} for row in codes]
    expect(matches["next_cursor"] is None and len(matches["matches"]) == 2
           and all(row in matches["matches"] for row in expected), "shared barcode matches changed after image switch")


def placed_unit(page, item_id, box_id, serial, *, revision=1):
    rows = page["data"]
    expect(page["next_cursor"] is None and len(rows) == 1, "expected one stored Unit")
    unit = rows[0]
    expect(unit["id"] and unit["asset_code"] and unit["serial_number"] == serial
           and unit["item_id"] == item_id and unit["location_id"] == box_id
           and unit["status"] == "stored" and unit["revision"] == revision, "unexpected Unit placement")
    return unit


def check_upload(media, revision, size):
    expect(re.fullmatch(r"[A-Za-z0-9_-]{1,128}", media["id"]) and media["id"] != "photo"
           and media["revision"] == revision and media["verification"] == "verified" and media["mime_type"] == "image/png"
           and (media["width"], media["height"]) == size and 0 < media["bytes"] <= 32 * 1024 * 1024
           and re.fullmatch(r"[a-f0-9]{64}", media["sha256"]), "unexpected uploaded photo")


def uploaded_photo(page):
    expect(page["next_cursor"] is None and len(page["data"]) == 1, "expected one uploaded photo")
    media = page["data"][0]
    check_upload(media, 2, (64, 48))
    return media


def check_uploaded_set(page, uploads):
    expected = {media["id"]: dict(media, revision=2) for media, _ in uploads}
    expect(len(expected) == len(uploads) == len({media["sha256"] for media, _ in uploads})
           and len(page["data"]) == len(expected) and page["next_cursor"] is None
           and {row["id"]: row for row in page["data"]} == expected, "uploaded photo set changed")


def photo_link(page, item_id, media_revision, digest, media_id="photo"):
    expect(page["next_cursor"] is None and len(page["data"]) == 1, "unexpected photo membership")
    row = page["data"][0]
    expect(row["id"] and row["revision"] == 1 and row["owner_type"] == "item" and row["owner_id"] == item_id
           and row["media_id"] == row["media"]["id"] == media_id and row["media"]["revision"] == media_revision + 1
           and row["media"]["sha256"] == digest and row["is_cover"] is False and row["sort_order"] == 0
           and row["description"] == "", "unexpected photo or Item link")
    return row


def check_link_page(page, expected):
    by_id = {row["id"]: row for row in expected}
    expect(page["next_cursor"] is None and len(page["data"]) == len(expected) == len(by_id)
           and all(by_id) and {row["id"]: row for row in page["data"]} == by_id,
           "unexpected shared photo membership")


def browser_locations(page):
    """Resolve the browser-created pair independently without exporting browser state."""
    rows = page["data"]
    expect(page["next_cursor"] is None and len(rows) == 2, "expected only the two reviewed locations")
    by_code = {row["code"]: row for row in rows}
    expect(set(by_code) == {"ROOM", "BOX"}, "unexpected location codes")
    room, box = by_code["ROOM"], by_code["BOX"]
    expect(room["name"] == "Fixture room" and room["kind"] == "room" and room["parent_id"] is None
           and box["name"] == "Fixture box" and box["kind"] == "box" and box["parent_id"] == room["id"]
           and box["id"] != room["id"] and room["status"] == box["status"] == "active",
           "unexpected browser location hierarchy")
    return room, box


def schema33_inventory(path):
    db = sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)
    try:
        expect(db.execute("SELECT max(version) FROM schema_migrations").fetchone() == (33,), "expected schema 33")
        rows = db.execute("""SELECT room.id, box.id, s.item_id, u.item_id, u.id, u.asset_code
            FROM locations room JOIN locations box ON box.parent_id=room.id
            JOIN stock_balances s ON s.location_id=box.id JOIN item_units u ON u.location_id=box.id
            WHERE room.code='ROOM' AND box.code='BOX' AND s.quantity_base=1500 AND u.serial_number='0007-Camera'""").fetchall()
        expect(len(rows) == 1 and all(rows[0]), "unexpected schema-33 inventory")
        return rows[0]
    finally:
        db.close()


def prepare_upgrade(root, data, cli, env):
    fixture = root / "schema33"
    run(["go", "-C", str(ROOT / "server"), "test", "-mod=readonly", "-p=1", "-parallel=1", "-count=1",
         "-timeout=90s", "-run", "^TestInventoryUpgradeFromSerialIndexPredecessor$", "./internal/store"],
        env=dict(env, HOMEBOX_TEST_SCHEMA33_DIR=str(fixture), GOMAXPROCS="2", GOTOOLCHAIN="local", GOPROXY="off"), timeout=120)
    source, = fixture.glob("migration-*.sqlite")
    expected = schema33_inventory(source)
    with source.open("rb") as src, (data / "homebox.sqlite").open("xb") as dest:
        os.fchmod(dest.fileno(), 0o600)
        shutil.copyfileobj(src, dest)
    identity = database_identity(data)
    refused = run(cli, env=env, expected=None)
    expect(refused.returncode != 0 and "explicit database migration is required" in refused.stderr,
           "serving did not require explicit migration")
    expect(schema33_inventory(data / "homebox.sqlite") == expected, "serve changed the old inventory")
    return identity, expected


def check_upgrade(report, data, expected):
    expect(report["from_version"] == 33 and report["to_version"] == 34 and report["legacy_adopted"] is False,
           "expected a checksummed schema 33 to 34 upgrade")
    path = report["backup_path"]
    expect(re.fullmatch(r"/data/migration-backups/migration-[0-9]+\.sqlite", path), "unexpected migration snapshot path")
    snapshot = data / "migration-backups" / Path(path).name
    expect(hashlib.sha256(snapshot.read_bytes()).hexdigest() == report["backup_sha256"]
           and schema33_inventory(snapshot) == expected, "migration snapshot changed")


def verify_upgraded_inventory(request, expected, quantity, revision):
    room, box, stock, camera, unit_id, asset_code = expected
    request("POST", "/api/v1/auth/login", payload={"username": "家中管理員", "password": "new correct horse battery staple"})
    csrf = request("GET", "/api/v1/auth/csrf")["token"]
    parent = request("GET", f"/api/v1/locations/{room}")
    child = request("GET", f"/api/v1/locations/{box}")
    expect(parent["id"] == room and parent["code"] == "ROOM" and parent["parent_id"] is None
           and child["id"] == box and child["code"] == "BOX" and child["parent_id"] == room, "upgraded hierarchy changed")
    unit = placed_unit(request("GET", f"/api/v1/items/{camera}/units"), camera, box, "0007-Camera")
    expect(unit["id"] == unit_id and unit["asset_code"] == asset_code, "upgraded Unit identity changed")
    matches = request("POST", "/api/v1/search/unit-identifiers", csrf=csrf, payload={"value": "0007-Camera"})
    expect(matches["next_cursor"] is None and len(matches["data"]) == 1, "expected one upgraded serial match")
    match = matches["data"][0]
    expect(match["unit_id"] == unit_id and match["item_id"] == camera and match["location_id"] == box
           and match["serial_number_match"] is True, "serial lookup did not resolve the retained Unit")
    check_balances(request("GET", f"/api/v1/inventory?item_id={stock}"), stock, {box: (quantity, revision)})
    owner = request("GET", f"/api/v1/items/{stock}")
    expect(owner["id"] == stock and owner["name"] == "Flour" and owner["revision"] == revision + 1,
           "unexpected upgraded Item or revision")
    return csrf, owner


def owner_reset_delivery(data, result):
    path = data / "owner-reset.txt"
    info = path.lstat()
    expect(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_uid == os.geteuid()
           and stat.S_IMODE(info.st_mode) == 0o600 and info.st_size == 27,
           "invalid private reset delivery")
    value = path.read_bytes()
    expect(re.fullmatch(rb"[A-Z2-7]{26}\n", value), "invalid temporary password format")
    temporary = value[:-1].decode("ascii")
    expect(temporary not in result.stdout and temporary not in result.stderr, "reset exposed its private delivery")
    metadata = json.loads(result.stdout)
    expect(metadata["username"] == "fixture-owner" and metadata["must_change_password"] is True
           and metadata["recovery_file"] == "/data/owner-reset.txt", "unexpected reset metadata")
    return temporary


def main(image, candidate=None, *, photo=False, recovery=None, shell=False, browser=False, upload=False, upgrade=False,
         owner_reset=False):
    if owner_reset:
        expect(not (candidate or photo or recovery or browser or upload or upgrade), "owner reset requires one local image")
        photo = True
    if upgrade:
        expect(not (candidate or photo or recovery or browser or upload), "upgrade requires one image and inventory only")
    pair_upload = upload and candidate is not None
    if upload:
        expect((browser or pair_upload) and not photo, "upload requires a browser or two images, without --photo")
        photo = browser  # The image pair tracks two separate API uploads below.
    if browser:
        expect(candidate is None, "browser verification requires a single matching image")
    if recovery is not None:
        expect(candidate is None and Path(recovery).is_absolute() and os.access(recovery, os.X_OK),
               "recovery requires an absolute trusted CLI path and one matching image")
        photo = True
    if os.geteuid() <= 0 or os.getegid() <= 0:
        raise RuntimeError("run the smoke test as a non-root user and group")
    project = "homebox-smoke-" + uuid.uuid4().hex
    with tempfile.TemporaryDirectory(prefix="homebox-container-smoke-") as directory:
        root = Path(directory)
        data, tls = root / ("private-data" if photo else "data"), root / "tls"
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
            "HOMEBOX_PUBLIC_ORIGIN": origin, "HOMEBOX_MEDIA_UPLOADS": "true" if upload else "false",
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
            if upgrade:
                original_db, retained = prepare_upgrade(root, data, cli, env)
            migrated = json.loads(run([*cli, "db", "migrate", *database], env=env, timeout=120).stdout)
            schema = migrated["migration"]["to_version"]
            check_database(migrated["database"], schema)
            mounted_db = database_identity(data)
            if upgrade:
                expect(mounted_db == original_db, "upgrade replaced the mounted database")
                check_upgrade(migrated["migration"], data, retained)
                snapshot = migrated["migration"]["backup_path"]
                verified = run([*cli, "db", "verify-snapshot", "--snapshot", snapshot], env=env)
                expect(json.loads(verified.stdout) == {"verified": True}, "snapshot verification failed")
                check_database(json.loads(run([*cli, "db", "check", *database], env=env).stdout), 34)
                print("PASS: old schema refused at startup, offline 33 to 34 upgrade and verified database snapshot")
            png = seed_photo(data) if photo and not upload else None

            def verify_storage(details):
                check_mounts(details["Mounts"], data, tls)
                expect(database_identity(data) == mounted_db, "mounted database identity changed")

            if candidate is not None:
                reject_newer_schema(cli, env, data, schema)
                print("PASS: prior image rejected a synthetic newer ledger without downgrading it")
            if not upgrade:
                delivery = run([*cli, "auth", "bootstrap", *database, "--output", "/data/bootstrap.token"], env=env)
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

            read_wait_available = browser

            def request(method, path, *, payload=None, csrf=None, revision=None, request_origin=origin, expected_status=200,
                        upload_png=None, original=None):
                nonlocal read_wait_available
                headers = {"Origin": request_origin}
                body = None
                if upload_png is not None:
                    headers["Content-Type"] = "multipart/form-data; boundary=homebox-fixture"
                    body = (b'--homebox-fixture\r\nContent-Disposition: form-data; name="file"; filename="image.png"\r\n'
                            b'Content-Type: image/png\r\n\r\n' + upload_png + b'\r\n--homebox-fixture--\r\n')
                elif payload is not None:
                    body = json.dumps(payload).encode()
                    headers["Content-Type"] = "application/json"
                if csrf is not None:
                    headers.update({"X-CSRF-Token": csrf, "Idempotency-Key": str(uuid.uuid4()), "X-HomeBox-Client-Version": "0.1.0-dev"})
                if revision is not None:
                    headers["If-Match"] = json.dumps(str(revision))
                req = urllib.request.Request(origin + path, data=body, headers=headers, method=method)
                while True:
                    try:
                        response = opener.open(req, timeout=8)
                        break
                    except urllib.error.HTTPError as error:
                        response = error
                    if not read_wait_available or method != "GET" or response.status != 429:
                        break
                    with response:
                        delay = verification_delay(method, response.status, response.headers.get("Retry-After"))
                    read_wait_available = False
                    print(f"HTTP 429: waiting {delay}s before repeating one verification GET")
                    time.sleep(delay)
                with response:
                    raw = response.read()
                    expect(response.status == expected_status,
                           f"{method} request returned {response.status}, expected {expected_status}")
                    if upload_png is not None:
                        expect(response.headers.get("ETag") == '"1"' and response.headers.get("Cache-Control") == "no-store",
                               "unexpected upload receipt headers")
                    if (path == content or original is not None) and expected_status == 200:
                        size, sha = (original["bytes"], original["sha256"]) if original else (byte_count, digest)
                        expect(response.headers.get("Content-Type") == "image/png" and
                               response.headers.get("Content-Length") == str(size) and len(raw) == size
                               and hashlib.sha256(raw).hexdigest() == sha and (upload or raw == png),
                               "unexpected original bytes or type")
                        expect(response.headers.get("Cache-Control") == "no-store" and
                               response.headers.get("X-Content-Type-Options") == "nosniff" and
                               response.headers.get("Cross-Origin-Resource-Policy") == "same-origin",
                               "private photo response policy changed")
                        return response.headers.get("ETag")
                    return json.loads(raw) if raw else None

            content = "/api/v1/media/photo/content"
            membership = "/api/v1/media/photo/links"

            uploads = []

            def verify_uploads():
                check_uploaded_set(request("GET", "/api/v1/media"), uploads)
                for saved, attached in uploads:
                    base = f"/api/v1/media/{saved['id']}"
                    row = photo_link(request("GET", base + "/links"), attached["owner_id"], 1,
                                     saved["sha256"], saved["id"])
                    expect(row["id"] == attached["id"], "uploaded link identity changed")
                    request("GET", base + "/content", request_origin="https://example.invalid", expected_status=403)
                    expect(request("GET", base + "/content", original=saved) == '"2"', "uploaded revision changed")

            def upload_and_attach(owner_id, pixels, dimensions, token):
                owner = request("GET", f"/api/v1/items/{owner_id}")
                saved = request("POST", "/api/v1/media", csrf=token, upload_png=pixels)
                check_upload(saved, 1, dimensions)
                path = f"/api/v1/media/{saved['id']}/links"
                empty = request("GET", path)
                expect(empty["data"] == [] and empty["next_cursor"] is None, "implicit upload link")
                attached = request("POST", path, csrf=token, revision=saved["revision"],
                                   payload={"item_id": owner_id, "owner_revision": owner["revision"]})
                expect(attached["owner_id"] == owner_id and attached["media_id"] == saved["id"]
                       and attached["revision"] == 1, "unexpected upload link")
                expect(request("GET", f"/api/v1/items/{owner_id}")["revision"] == owner["revision"] + 1,
                       "upload link did not advance the Item once")
                uploads.append((saved, attached))
                verify_uploads()

            def require_anonymous_rejection():
                request("GET", "/api/v1/items", expected_status=401)
                for saved, _ in uploads:
                    request("GET", f"/api/v1/media/{saved['id']}/content", expected_status=401)
                    request("GET", f"/api/v1/media/{saved['id']}/links", expected_status=401)
                if photo:
                    request("GET", content, expected_status=401)
                    request("GET", membership, expected_status=401)

            def browser_check(**fixture):
                fixture.update(port=port, certificate=(tls / "ca.pem").read_text())
                browser_env = {key: env[key] for key in ("HOME", "PATH", "PLAYWRIGHT_BROWSERS_PATH") if key in env}
                result = subprocess.run(["node", str(ROOT / "web/tests/container-browser.mjs")],
                                        input=json.dumps(fixture), capture_output=True, text=True,
                                        timeout=60, check=False, env=browser_env)
                if result.returncode:
                    diagnostic = result.stderr.strip()
                    if not re.fullmatch(r"Container browser failed at [a-z ]{1,40}", diagnostic):
                        diagnostic = "Container browser failed; check locked Node, dependencies and Chromium"
                    raise RuntimeError(diagnostic)
                if fixture.get("consume") is True:
                    return browser_room_label(result.stdout, origin, fixture["room"])
                expect(not result.stdout, "unexpected browser output")

            def restart_service():
                run([*compose, "restart", "homebox"], env=env, timeout=90)
                wait_healthy()
                verify_storage(inspect())

            require_anonymous_rejection()
            if upgrade:
                csrf, owner = verify_upgraded_inventory(request, retained, 1500, 1)
                request("POST", "/api/v1/stock/consume", csrf=csrf, revision=owner["revision"], payload={
                    "item_id": owner["id"], "source_location_id": retained[1], "quantity_base": 125,
                })
                restart_service()
                cookies.clear()
                require_anonymous_rejection()
                verify_upgraded_inventory(request, retained, 1375, 2)
                version = request("GET", "/api/v1/system/version")
                expect(version["schema_version"] == schema, "unexpected schema after restart")
                if shell:
                    verify_shell(port, ca, owner["id"], version["web_build_id"])
                check_upgrade(migrated["migration"], data, retained)
                print("PASS: HTTPS login, retained serial and hierarchy, 125 g consumption, 1375 g after restart")
                print("NOT VERIFIED: historical image, downgrade, media, off-host recovery, external trust or cutover")
                return
            if browser:
                browser_check(setup={"token": token, "expires": json.loads(delivery.stdout)["expires_at"]})
                print("PASS: Chromium HTTPS setup, restricted initial session and mandatory password rotation")
            else:
                request("POST", "/api/v1/auth/setup", payload={"bootstrap_token": token, "username": "fixture-owner", "password": "fixture-initial-password"})
                request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-initial-password"})
                csrf = request("GET", "/api/v1/auth/csrf")["token"]
                request("POST", "/api/v1/auth/password", payload={"old_password": "fixture-initial-password", "new_password": "fixture-new-password"}, csrf=csrf)
            request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-new-password"})
            csrf = request("GET", "/api/v1/auth/csrf")["token"]
            request("POST", "/api/v1/locations", payload={"name": "Rejected", "code": "BAD"}, csrf=csrf, request_origin="https://example.invalid", expected_status=403)
            if browser:
                room, box = browser_locations(request("GET", "/api/v1/locations/tree"))
                print("PASS: reviewed browser room and child box, parent revision and independent hierarchy read")
                item = browser_item(request("GET", "/api/v1/items"))
                print("PASS: browser Item creation and reviewed 1500 g receipt with independent Item revision check")
            else:
                room = request("POST", "/api/v1/locations", payload={"name": "Fixture room", "code": "ROOM"}, csrf=csrf)
                box = request("POST", "/api/v1/locations", payload={"name": "Fixture box", "code": "BOX", "parent_id": room["id"]}, csrf=csrf, revision=room["revision"])
                item = request("POST", "/api/v1/items", payload={"name": "Fixture item", "tracking_mode": "quantity", "unit_code": "kg", "base_unit": "g", "scale_factor": 1000}, csrf=csrf)
                request("POST", "/api/v1/stock/receive", payload={"item_id": item["id"], "target_location_id": box["id"], "quantity_base": 1500}, csrf=csrf, revision=item["revision"])

            if pair_upload:
                upload_and_attach(item["id"], PREVIOUS_PNG, (64, 48), csrf)

            def read_link():
                return photo_link(request("GET", membership), item["id"], 1, digest, media_id)

            shared_links = []

            def verify_photo():
                if shared_links:
                    check_link_page(request("GET", membership), shared_links)
                    for row in shared_links:
                        path = f"/api/v1/media/links?owner_type={row['owner_type']}&owner_id={row['owner_id']}"
                        check_link_page(request("GET", path), [row])
                    # A Unit attachment must not create a link on its parent Item.
                    check_link_page(request("GET", f"/api/v1/media/links?owner_type=item&owner_id={camera['id']}"), [])
                    expected_revision = 4
                else:
                    row = read_link()
                    expect(row["id"] == link["id"] and row["revision"] == link["revision"], "photo link changed")
                    expected_revision = row["media"]["revision"]
                expect(request("GET", content) == json.dumps(str(expected_revision)), "photo revision mismatch")

            if photo:
                if browser:
                    # Start the photo journey in a fresh request window after the Stock receipt.
                    restart_service()
                current = request("GET", f"/api/v1/items/{item['id']}")
                if upload:
                    empty = request("GET", "/api/v1/media")
                    expect(not empty["data"] and empty["next_cursor"] is None, "upload must start without Media")
                    browser_check(item=item["id"], revision=current["revision"], transfer=False, attach={"upload": True})
                    media = uploaded_photo(request("GET", "/api/v1/media"))
                    media_id, digest, byte_count = media["id"], media["sha256"], media["bytes"]
                    content = f"/api/v1/media/{media_id}/content"
                    membership = f"/api/v1/media/{media_id}/links"
                    link = read_link()
                else:
                    media_id, digest, byte_count = "photo", hashlib.sha256(png).hexdigest(), len(png)
                    media = request("GET", "/api/v1/media/photo")
                    expect(media["revision"] == 1 and media["sha256"] == digest, "unexpected seeded photo")
                if browser and not upload:
                    expect(current["revision"] == item["revision"], "unexpected attachment sources after restart")
                    empty = request("GET", membership)
                    expect(empty["data"] == [] and empty["next_cursor"] is None, "photo already linked")
                    browser_check(item=item["id"], revision=current["revision"], transfer=False,
                                  attach={"revision": media["revision"], "digest": digest})
                    link = read_link()
                elif not browser:
                    link = request("POST", membership, payload={"item_id": item["id"], "owner_revision": current["revision"]},
                                   csrf=csrf, revision=media["revision"])
                request("GET", content, request_origin="https://example.invalid", expected_status=403)
                verify_photo()
                expect(request("GET", f"/api/v1/items/{item['id']}")["revision"] == current["revision"] + 1,
                       "attachment did not advance the Item once")
                if upload:
                    print("PASS: Chromium capture review, HTTPS upload and separate Item link without offline seeding")
                elif browser:
                    print("PASS: explicit Chromium preview, cancelled review and single confirmed Item attachment")

            def check_shell():
                if shell:
                    version = request("GET", "/api/v1/system/version")
                    expect(version["schema_version"] == schema, "web version reported unexpected schema")
                    verify_shell(port, ca, item["id"], version["web_build_id"])

            def restart():
                restart_service()
                check_shell()
                if photo:
                    verify_photo()
                if pair_upload:
                    verify_uploads()

            restart()

            def verify_holdings(expected):
                current = request("GET", f"/api/v1/items/{item['id']}")
                expect(current["name"] == "Fixture item", "item did not persist")
                if browser:
                    saved_room, saved_box = browser_locations(request("GET", "/api/v1/locations/tree"))
                    expect((saved_room["id"], saved_box["id"]) == (room["id"], box["id"]), "location identities changed")
                else:
                    expect(request("GET", f"/api/v1/locations/{box['id']}")["parent_id"] == room["id"], "location did not persist")
                balances = request("GET", f"/api/v1/inventory?item_id={item['id']}")
                check_balances(balances, item["id"], expected)
                return current["revision"]

            original = {box["id"]: (1500, 1)}
            original_revision = verify_holdings(original)
            print("PASS: explicit migration, non-root private HTTPS, session, CSRF/origin, nested inventory and restart")

            if browser or candidate is not None:
                serial = "0007-Camera"
                if browser:
                    browser_check(placeSerial=serial, box=box["id"])
                else:
                    created = request("POST", "/api/v1/items", payload={"name": "Fixture camera"}, csrf=csrf)
                    request("POST", f"/api/v1/items/{created['id']}/units", csrf=csrf, revision=created["revision"],
                            payload={"location_id": box["id"], "serial_number": serial})
                cameras = request("GET", "/api/v1/items?q=camera")
                expect(cameras["next_cursor"] is None and len(cameras["data"]) == 1, "expected one camera Item")
                camera = cameras["data"][0]
                expect(camera["name"] == "Fixture camera" and camera["tracking_mode"] == "individual"
                       and camera["id"] != item["id"] and camera["revision"] == 2, "unexpected camera Item")
                units = f"/api/v1/items/{camera['id']}/units"
                unit = placed_unit(request("GET", units), camera["id"], box["id"], serial)
                if browser:
                    print("PASS: reviewed individual Item and Unit placement with independent box and serial check")

                # Register two independent rows through the authenticated API before moving the database.
                value = "036000291452"

                def register(owner, proof):
                    return request("POST", f"/api/v1/items/{owner}/barcodes", csrf=csrf, revision=proof,
                                   payload={"symbology": "UPC_A", "raw_value": value})

                stock_code = register(item["id"], original_revision)
                camera_code = register(camera["id"], camera["revision"])
                shared = shared_barcode(value, stock_code, camera_code, item["id"], camera["id"])
                registered = verify_holdings(original)
                expect(registered == original_revision + 1, "unexpected Stock Item revision after barcode registration")
                original_revision = registered

            if upload and recovery is not None:
                # Share the browser upload without replacing its original Item link.
                # Attaching to the Unit also advances its location ancestry, so read
                # the box proof only after the Unit command has completed.
                final_media = dict(media, revision=4)
                shared_links.append(dict(link, media=final_media))
                for kind, field, resource, owner_id in (
                    ("unit", "item_unit_id", "units", unit["id"]),
                    ("location", "location_id", "locations", box["id"]),
                ):
                    path = f"/api/v1/{resource}/{owner_id}"
                    owner = request("GET", path)
                    expect(owner["id"] == owner_id, "unexpected shared photo owner")
                    metadata = dict(description=f"Fixture {kind}", sort_order=len(shared_links), is_cover=kind == "unit")
                    attached = request("POST", membership, csrf=csrf, revision=1 + len(shared_links),
                                       payload={field: owner_id, "owner_revision": owner["revision"], **metadata})
                    expected = dict(id=attached["id"], revision=1, media_id=media_id,
                                    owner_type=kind, owner_id=owner_id, **metadata)
                    expect(attached == expected, "unexpected shared link receipt")
                    shared_links.append(dict(expected, media=final_media))
                    expect(request("GET", path)["revision"] == owner["revision"] + 1,
                           "shared attachment did not advance its owner once")
                unit = dict(unit, revision=unit["revision"] + 1)
                verify_photo()

            if candidate is not None:
                def verify_identities(expected_unit):
                    matches = request("GET", f"/api/v1/search/barcodes?value={value}&symbology=UPC_A")
                    check_replacement(request("GET", units), matches, expected_unit, (stock_code, camera_code))

                verify_identities(unit)

            def stop():
                expect_locked()
                run(["docker", "stop", "--time", "15", container_id], env=env, timeout=30)
                expect(inspect()["State"]["ExitCode"] == 0, "unclean server shutdown")

            def replace(identity, *, restore=False):
                nonlocal data, mounted_db
                select(identity)
                stop()
                verify_checkpoint = None
                if restore:
                    data, verify_checkpoint = prepare_recovery(recovery, root, data, uploaded=upload)
                    env["HOMEBOX_DATA_DIR"] = str(data)
                    recovered_db = database_identity(data)
                    expect(recovered_db != mounted_db, "recovery reused the source database")
                    mounted_db = recovered_db
                # Never migrate an existing database in this same-schema drill.
                checked = run([*cli, "db", "check", *database], env=env)
                check_database(json.loads(checked.stdout), schema)
                start(identity)
                if restore:
                    expect(any(cookie.name == "homebox_session" for cookie in cookies), "missing pre-backup session")
                    require_anonymous_rejection()
                cookies.clear()
                require_anonymous_rejection()
                request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": "fixture-new-password"})
                if photo:
                    request("GET", content, request_origin="https://example.invalid", expected_status=403)
                    verify_photo()
                if pair_upload:
                    verify_uploads()
                check_shell()
                return request("GET", "/api/v1/auth/csrf")["token"], verify_checkpoint

            def browser_holdings(transfer, item_revision):
                fixture = {"transfer": transfer, "item": item["id"], "box": box["id"],
                           "room": room["id"], "revision": item_revision}
                if photo:
                    fixture["photo"] = {"link": link["id"], "digest": digest, "id": media_id}
                browser_check(**fixture)

            if candidate is not None or recovery is not None or browser:
                csrf, checkpoint = replace(candidate or previous, restore=recovery is not None)
                revision = verify_holdings(original)
                expect(revision == original_revision, "replacement changed the Item revision")
                if candidate is not None:
                    verify_identities(unit)
                    moved_unit = dict(unit, location_id=room["id"], revision=unit["revision"] + 1)
                    result = request("POST", f"/api/v1/units/{unit['id']}/move", csrf=csrf, revision=unit["revision"],
                                     payload={"target_location_id": room["id"]})
                    expect(result == moved_unit, "candidate did not move the original Unit exactly once")
                    if pair_upload:
                        upload_and_attach(camera["id"], CANDIDATE_PNG, (2, 3), csrf)
                if browser:
                    browser_holdings(True, revision)
                else:
                    request("POST", "/api/v1/stock/transfer", payload={
                        "item_id": item["id"], "source_location_id": box["id"],
                        "target_location_id": room["id"], "quantity_base": 500,
                    }, csrf=csrf, revision=revision)
                moved = {box["id"]: (1000, 2), room["id"]: (500, 1)}
                changed = verify_holdings(moved)
                expect(changed > revision, "transfer did not advance the Item revision")
                if recovery is not None or browser:
                    restart()
                    # The desktop checks share a peer with shell and independent API verification.
                    # Pace the third fresh login into the next one-minute request window.
                    barcode_not_before = time.monotonic() + 61
                    expect(verify_holdings(moved) == changed, "transfer lost on restart")
                    if browser:
                        browser_holdings(False, changed)
                        print("PASS: fresh Chromium logins, reviewed mobile transfer, desktop text search and balances after restart")
                        expect(placed_unit(request("GET", units), camera["id"], box["id"], serial, revision=unit["revision"]) == unit,
                               "Unit changed after replacement or restart")
                        browser_check(lookupUnit=unit)
                        print("PASS: exact desktop serial lookup and original Unit identity and placement after restart")
                        time.sleep(max(0, barcode_not_before - time.monotonic()))
                        label = browser_check(item=item["id"], transfer=False, shared=shared, consume=True,
                                              room=room["id"], revision=changed)
                        consumed = {box["id"]: (1000, 2), room["id"]: (375, 2)}
                        expect(verify_holdings(consumed) == changed + 1, "unexpected Item revision after consumption")
                        print("PASS: exact shared UPC-A, rejected overdraw and one reviewed 125 g room consumption")
                        restart()
                        expect(verify_holdings(consumed) == changed + 1, "consumption lost or repeated on restart")
                        browser_check(item=item["id"], transfer=False, shared=shared, consume=False,
                                      room=room["id"], box=box["id"], roomLabel=label)
                        print("PASS: original room QR after fresh login, external URL rejected and 375 g direct stock")
                        print("PASS: fresh barcode lookup after restart, 1000 g in the box and 375 g in the room")
                        if photo:
                            print("PASS: explicit Item photo decode, digest, cross-tab logout and 401 in both browsers")
                    if recovery is not None:
                        stop()
                        checkpoint()
                        if shared_links:
                            print("PASS: one uploaded photo, thumbnail and exact Item, Unit and Location links after recovery and restart")
                        print("PASS: local encrypted copy, Docker drill, old session rejection, fresh login, transfer, restart and unchanged checkpoint")
                    print("NOT VERIFIED: image upgrade or rollback")
                else:
                    verify_identities(moved_unit)
                    replace(previous)
                    expect(verify_holdings(moved) == changed, "rollback lost the candidate Item revision")
                    verify_identities(moved_unit)
                    print(f"PASS: distinct local images, schema {schema}, offline checks, transfer and image-only rollback")
                    print("PASS: candidate Unit move, exact serial, asset code and both shared UPC-A identities after rollback")
            else:
                replace(previous)
                expect(verify_holdings(original) == original_revision, "recreation changed the Item revision")
                print("PASS: same-image recreation, offline database check and fresh login with persistent inventory")
                if owner_reset:
                    reset = [*cli, "auth", "reset-password", *database, "--output", "/data/owner-reset.txt",
                             "--confirm", "RESET_PASSWORD"]
                    output = data / "owner-reset.txt"
                    locked = run(reset, env=env, expected=None)
                    expect(locked.returncode != 0 and "database is already owned" in locked.stderr
                           and not output.exists(), "owner reset did not respect the running service lock")
                    expect(verify_holdings(original) == original_revision, "locked reset changed inventory access")
                    stop()
                    result = run(reset, env=env, expected=None)
                    expect(result.returncode == 0, "offline reset failed")
                    temporary = owner_reset_delivery(data, result)
                    start(previous)
                    # Keep the pre-reset session until the server itself refuses it.
                    expect(any(cookie.name == "homebox_session" for cookie in cookies), "missing pre-reset session")
                    require_anonymous_rejection()
                    request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": temporary})
                    for path in (f"/api/v1/inventory?item_id={item['id']}", content, membership):
                        denied = request("GET", path, expected_status=403)
                        expect(denied["error"]["code"] == "PASSWORD_CHANGE_REQUIRED", "expected mandatory rotation")
                    replacement = secrets.token_hex(24)
                    request("POST", "/api/v1/auth/password", csrf=request("GET", "/api/v1/auth/csrf")["token"],
                            payload={"old_password": temporary, "new_password": replacement})
                    require_anonymous_rejection()
                    request("POST", "/api/v1/auth/login", payload={"username": "fixture-owner", "password": replacement})
                    output.unlink()
                    verify_photo()
                    expect(verify_holdings(original) == original_revision, "reset changed retained inventory")
                    restart()
                    expect(verify_holdings(original) == original_revision, "post-reset inventory changed on restart")
                    print("PASS: locked reset refused, offline owner reset, HTTPS rotation and unchanged Stock and private PNG")
                print("NOT VERIFIED: image upgrade or rollback")
            print("PASS: expected writable data and read-only TLS bind mounts, stable database inode per installation")
            if pair_upload:
                expect(len(uploads) == 2, "expected both upload generations")
                print("PASS: HTTPS uploads from both images, separate Item links, digests and access checks after rollback")
            elif photo:
                print("PASS: synthetic private PNG and Item link persisted; anonymous and cross-origin reads rejected")
            else:
                print("NOT VERIFIED: private photo persistence (use --photo with a compatible image)")
            if recovery is None:
                print("NOT VERIFIED: encrypted recovery (use --recovery with a matching host CLI)")
            if not upload:
                print("NOT VERIFIED: upload (use --browser --upload with a compatible image)")
            print("NOT VERIFIED: schema changes, other Docker hosts, external HTTPS, off-host recovery, cutover and physical devices")
        finally:
            if container_id:
                run(["docker", "stop", "--time", "15", container_id], env=env, timeout=30, expected=None)
                run(["docker", "rm", container_id], env=env, timeout=30, expected=None)
            # Only the random project created by this test is cleaned up.
            run([*compose, "down"], env=env, timeout=60, expected=None)


if __name__ == "__main__":
    args = sys.argv[1:]
    shell = args[:1] == ["--shell"]
    if shell:
        args = args[1:]
    owner_reset = args[:1] == ["--owner-reset"]
    if owner_reset:
        args = args[1:]
    upgrade = args[:1] == ["--upgrade"]
    if upgrade:
        args = args[1:]
    browser = args[:1] == ["--browser"]
    if browser:
        args = args[1:]
    upload = args[:1] == ["--upload"]
    if upload:
        args = args[1:]
    recovery = None
    if args[:1] == ["--recovery"] and len(args) == 3:
        recovery, args = args[1], args[2:]
    photo = args[:1] == ["--photo"]
    if photo:
        args = args[1:]
    if (len(args) not in (1, 2) or any(arg.startswith("-") for arg in args)
            or owner_reset and (len(args) != 1 or upgrade or browser or photo or upload or recovery is not None)
            or upgrade and (len(args) != 1 or browser or photo or upload or recovery is not None)
            or upload and (photo or len(args) != (1 if browser else 2))):
        raise SystemExit("usage: python tests/container_smoke.py [--shell] ([--browser] [--photo] LOCAL_IMAGE [LOCAL_CANDIDATE]"
                         " | --owner-reset LOCAL_IMAGE | --upgrade LOCAL_IMAGE"
                         " | [--browser] --recovery ABSOLUTE_CLI LOCAL_IMAGE | --browser --upload [--recovery ABSOLUTE_CLI] LOCAL_IMAGE"
                         " | --upload PREVIOUS_LOCAL_IMAGE CANDIDATE_LOCAL_IMAGE)")
    main(*args, photo=photo, recovery=recovery, shell=shell, browser=browser, upload=upload, upgrade=upgrade,
         owner_reset=owner_reset)
