"""Negative controls for the disposable Compose smoke test, without a Docker daemon."""

import json
from pathlib import Path
import tempfile
import unittest

from tests.container_smoke import PUBLIC_FILES, browser_locations, check_mounts, check_shell_html, database_identity, seed_photo, shell_entries


class BrowserLocationTests(unittest.TestCase):
    def test_exact_reviewed_hierarchy_in_either_order(self):
        room = dict(id="root", parent_id=None, name="Fixture room", code="ROOM", kind="room", status="active")
        box = dict(id="child", parent_id="root", name="Fixture box", code="BOX", kind="box", status="active")
        for rows in ([box, room], [room, box]):
            self.assertEqual(browser_locations(dict(data=rows, next_cursor=None)), (room, box))
        for rows in ([room], [room, box, box], [room, room], [room, dict(box, id="root")],
                     [room, dict(box, parent_id=None)], [dict(room, parent_id="child"), box],
                     [room, dict(box, kind="other")], [room, dict(box, status="archived")]):
            with self.subTest(rows=rows), self.assertRaises(AssertionError):
                browser_locations(dict(data=rows, next_cursor=None))
        with self.assertRaises(AssertionError):
            browser_locations(dict(data=[room, box], next_cursor="more"))


class ContainerShellTests(unittest.TestCase):
    def test_only_bounded_public_worker_paths(self):
        def config(entries):
            data = {"assets": entries, "cacheName": "homebox-shell-v1-test"}
            return b"const shellConfig = " + json.dumps(data).encode()

        base = [{"path": path, "size": 20, "mime": ["text/plain"]} for path in sorted(PUBLIC_FILES)]
        self.assertEqual(shell_entries(config(base), "test"), base)
        for path in ("/api/v1/items", "/media/photo", "//example.invalid/a.js", "/assets/../private.js",
                     "/assets/app-abcd1234.js?query", "/index.html"):
            with self.subTest(path=path), self.assertRaises(AssertionError):
                shell_entries(config([*base, dict(base[0], path=path)]), "test")
        for entries in (base[:-1], [dict(row, size=4 * 1024 * 1024) for row in base], base * 40):
            with self.assertRaises(AssertionError):
                shell_entries(config(entries), "test")
        with self.assertRaises(AssertionError):
            shell_entries(config(base), "different")

    def test_entry_must_match_worker_and_verified_resources(self):
        html = (b'<meta name="homebox-shell-worker" content="/worker.js" />'
                b'<link rel="manifest" href="/manifest.webmanifest" />'
                b'<link rel="stylesheet" href="/assets/style-abcd1234.css" />'
                b'<script type="module" crossorigin src="/assets/index-abcd1234.js"></script>')
        entries = [{"path": path} for path in ("/manifest.webmanifest", "/assets/style-abcd1234.css", "/assets/index-abcd1234.js")]
        check_shell_html(html, "/worker.js", entries)
        with self.assertRaises(AssertionError):
            check_shell_html(html, "/different.js", entries)
        with self.assertRaises(AssertionError):
            check_shell_html(html, "/worker.js", entries[:-1])


class ContainerMountTests(unittest.TestCase):
    def test_exact_bind_mounts_with_optional_tmpfs(self):
        data = {"Type": "bind", "Destination": "/data", "Source": "/fixture/data", "RW": True}
        tls = {"Type": "bind", "Destination": "/tls", "Source": "/fixture/tls", "RW": False}
        tmp = {"Type": "tmpfs", "Destination": "/tmp"}
        for mounts in ([data, tls], [tls, tmp, data]):
            check_mounts(mounts, Path(data["Source"]), Path(tls["Source"]))
        for case, mounts in {
            "missing TLS": [data],
            "wrong source": [data, dict(tls, Source=data["Source"])],
            "read-only data": [dict(data, RW=False), tls],
            "writable TLS": [data, dict(tls, RW=True)],
            "named volume": [dict(data, Type="volume"), tls],
            "duplicate": [data, data, tls],
            "shadowed database": [data, tls, dict(data, Destination="/data/homebox.sqlite")],
            "host temp directory": [data, tls, dict(data, Destination="/tmp")],
        }.items():
            with self.subTest(case=case), self.assertRaises(AssertionError):
                check_mounts(mounts, Path(data["Source"]), Path(tls["Source"]))

    def test_photo_fixture_never_adopts_existing_storage(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name)
            with self.assertRaises(AssertionError):
                seed_photo(root)
            data = root / ".gallerygo"
            data.mkdir(mode=0o700)
            db = data / "homebox.sqlite"
            db.write_bytes(b"fixture")
            db.chmod(0o600)
            existing = data / "homebox.sqlite.media"
            existing.mkdir(mode=0o700)
            marker = existing / ".homebox-owner"
            marker.write_bytes(b"untouched")
            with self.assertRaises(FileExistsError):
                seed_photo(data)
            self.assertEqual(list(existing.iterdir()), [marker])
            self.assertEqual(marker.read_bytes(), b"untouched")
            self.assertEqual(db.read_bytes(), b"fixture")

    def test_database_must_remain_private_and_identifiable(self):
        with tempfile.TemporaryDirectory() as name:
            data = Path(name)
            db = data / "homebox.sqlite"
            db.write_bytes(b"fixture")
            db.chmod(0o600)
            identity = database_identity(data)
            db.chmod(0o640)
            with self.assertRaises(AssertionError):
                database_identity(data)
            db.chmod(0o600)
            previous = db.rename(data / "original")
            db.write_bytes(b"fixture")
            db.chmod(0o600)
            self.assertNotEqual(database_identity(data), identity)
            db.rename(data / "replacement")
            db.symlink_to(previous)
            with self.assertRaises(AssertionError):
                database_identity(data)
