"""Negative controls for the disposable Compose smoke test, without a Docker daemon."""

from pathlib import Path
import tempfile
import unittest

from tests.container_smoke import check_mounts, database_identity, seed_photo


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
