"""Negative controls for the disposable Compose smoke test, without a Docker daemon."""

import json
from pathlib import Path
import tempfile
import unittest

from tests.container_smoke import (
    PUBLIC_FILES, browser_item, browser_locations, browser_room_label, check_balances, check_mounts, check_replacement, check_shell_html, database_identity,
    check_link_page, check_upgrade, check_uploaded_set, owner_reset_delivery, photo_link, placed_unit, seed_photo, shared_barcode,
    shell_entries, uploaded_photo, verification_delay,
)


class OwnerResetTests(unittest.TestCase):
    def test_delivery_must_be_private_and_absent_from_command_output(self):
        from subprocess import CompletedProcess

        with tempfile.TemporaryDirectory() as directory:
            data = Path(directory)
            output = data / "owner-reset.txt"
            synthetic = "A" * 26
            output.touch(mode=0o600)
            output.write_text(synthetic + "\n")
            metadata = dict(username="fixture-owner", must_change_password=True, recovery_file="/data/owner-reset.txt")
            result = CompletedProcess([], 0, json.dumps(metadata), "")
            self.assertEqual(owner_reset_delivery(data, result), synthetic)
            for invalid in (CompletedProcess([], 0, result.stdout, synthetic),
                            CompletedProcess([], 0, json.dumps(dict(metadata, extra=synthetic)), ""),
                            CompletedProcess([], 0, json.dumps(dict(metadata, must_change_password=False)), "")):
                with self.assertRaises(AssertionError):
                    owner_reset_delivery(data, invalid)
            output.chmod(0o644)
            with self.assertRaises(AssertionError):
                owner_reset_delivery(data, result)
            output.chmod(0o600)
            (data / "alias").hardlink_to(output)
            with self.assertRaises(AssertionError):
                owner_reset_delivery(data, result)


class RoomLabelTests(unittest.TestCase):
    def test_requires_only_the_exact_local_room_url(self):
        origin = 'https://127.0.0.1:8443'
        label = origin + '/l/room'
        self.assertEqual(browser_room_label(label, origin, 'room'), label)
        for other in ('', 'https://outside.example/l/room', origin + '/u/room', origin + '/l/box',
                      label + '?extra=1', label + '#extra', label + '\n'):
            with self.subTest(other=other), self.assertRaisesRegex(AssertionError, 'unexpected room label'):
                browser_room_label(other, origin, 'room')


class UpgradeTests(unittest.TestCase):
    def test_requires_the_exact_transition_and_local_snapshot(self):
        report = dict(from_version=33, to_version=34, legacy_adopted=False,
                      backup_path="/data/migration-backups/migration-123.sqlite", backup_sha256="0" * 64)
        with tempfile.TemporaryDirectory() as root:
            data = Path(root)
            for change in (dict(from_version=0), dict(from_version=34), dict(to_version=35), dict(legacy_adopted=True),
                           dict(backup_path="/data/homebox.sqlite"), dict(backup_path="/data/migration-backups/../migration-123.sqlite")):
                with self.subTest(change=change), self.assertRaises(AssertionError):
                    check_upgrade(dict(report, **change), data, ())
            folder = data / "migration-backups"
            folder.mkdir(mode=0o700)
            (folder / "migration-123.sqlite").write_bytes(b"different snapshot")
            with self.assertRaisesRegex(AssertionError, "snapshot changed"):
                check_upgrade(report, data, ())


class VerificationDelayTests(unittest.TestCase):
    def test_only_bounded_throttled_reads_can_wait(self):
        for seconds in (1, 9, 10, 59, 60):
            self.assertEqual(verification_delay("GET", 429, str(seconds)), seconds)
        for value in (None, "", "0", "-1", "61", "1.5", "1, 2", "1\n"):
            with self.subTest(value=value), self.assertRaises(AssertionError):
                verification_delay("GET", 429, value)
        for method in ("POST", "PATCH", "DELETE"):
            self.assertIsNone(verification_delay(method, 429, "30"))
        for status in (200, 401, 403, 503):
            self.assertIsNone(verification_delay("GET", status, "30"))


class BalanceTests(unittest.TestCase):
    def test_consumption_changes_only_the_selected_balance_and_revision(self):
        expected = {"box": (1000, 2), "room": (375, 2)}
        box = dict(item_id="stock", location_id="box", quantity_base=1000, revision=2,
                   unit_code="kg", base_unit="g", scale_factor=1000)
        room = dict(box, location_id="room", quantity_base=375)
        check_balances(dict(data=[room, box], next_cursor=None), "stock", expected)
        for change in (dict(item_id="other"), dict(location_id="box"), dict(quantity_base=500),
                       dict(revision=1), dict(revision=3), dict(base_unit="kg"), dict(scale_factor=1)):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                check_balances(dict(data=[box, dict(room, **change)], next_cursor=None), "stock", expected)
        for rows in ([room], [box, room, room], [dict(box, revision=3), room], [dict(box, quantity_base=875), room]):
            with self.subTest(rows=rows), self.assertRaises(AssertionError):
                check_balances(dict(data=rows, next_cursor=None), "stock", expected)
        with self.assertRaises(AssertionError):
            check_balances(dict(data=[box, room], next_cursor="more"), "stock", expected)


class SharedBarcodeTests(unittest.TestCase):
    def test_shared_code_keeps_two_independent_item_and_row_identities(self):
        value = "036000291452"
        stock = dict(id="a", item_id="item", revision=1, symbology="UPC_A", raw_value=value, normalized_value=value)
        camera = dict(stock, id="b", item_id="camera")
        self.assertEqual(shared_barcode(value, stock, camera, "item", "camera"),
                         dict(value=value, stockBarcode="a", cameraBarcode="b", camera="camera"))
        for change in (dict(id=""), dict(id="a"), dict(item_id="item"), dict(revision=2), dict(symbology="OTHER"),
                       dict(raw_value=value[1:]), dict(normalized_value=value[1:])):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                shared_barcode(value, stock, dict(camera, **change), "item", "camera")
        with self.assertRaises(AssertionError):
            shared_barcode(value, stock, dict(camera, item_id="item"), "item", "item")


class ImageReplacementTests(unittest.TestCase):
    def test_only_complete_original_matches_and_exact_moved_unit_survive(self):
        unit = dict(id="unit", item_id="camera", location_id="room", revision=2, serial_number="0007-Camera",
                    asset_code="AST-unit", notes="", status="stored")
        units = dict(data=[unit], next_cursor=None)
        stock = dict(id="a", item_id="stock", symbology="UPC_A", normalized_value="036000291452")
        codes = [stock, dict(stock, id="b", item_id="camera")]
        a = dict(barcode_id="a", item_id="stock", symbology="UPC_A", normalized_value="036000291452")
        b = dict(a, barcode_id="b", item_id="camera")
        matches = dict(matches=[b, a], next_cursor=None)
        check_replacement(units, matches, unit, codes)
        for change in (dict(revision=1), dict(location_id="box"), dict(id="other"), dict(item_id="stock"),
                       dict(asset_code="other"), dict(serial_number="7-Camera")):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                check_replacement(dict(units, data=[dict(unit, **change)]), matches, unit, codes)
        for rows in ([a], [a, a], [a, b, b], [a, dict(b, barcode_id="a")], [a, dict(b, item_id="stock")],
                     [a, dict(b, normalized_value="36000291452")]):
            with self.subTest(rows=rows), self.assertRaises(AssertionError):
                check_replacement(units, dict(matches, matches=rows), unit, codes)
        with self.assertRaises(AssertionError):
            check_replacement(dict(units, next_cursor="more"), matches, unit, codes)
        with self.assertRaises(AssertionError):
            check_replacement(units, dict(matches, next_cursor="more"), unit, codes)


class UnitPlacementTests(unittest.TestCase):
    def test_single_placement_keeps_exact_serial_and_box(self):
        unit = dict(id="unit", item_id="camera", location_id="box", status="stored", revision=1,
                    asset_code="AST-unit", serial_number="0007-Camera")
        page = dict(data=[unit], next_cursor=None)
        self.assertEqual(placed_unit(page, "camera", "box", "0007-Camera"), unit)
        for change in (dict(id=""), dict(asset_code=""), dict(serial_number="7-Camera"), dict(item_id="other"),
                       dict(location_id="room"), dict(status="lost"), dict(revision=2)):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                placed_unit(dict(page, data=[dict(unit, **change)]), "camera", "box", "0007-Camera")
        for invalid in (dict(page, data=[]), dict(page, data=[unit, unit]), dict(page, next_cursor="more")):
            with self.assertRaises(AssertionError):
                placed_unit(invalid, "camera", "box", "0007-Camera")


class BrowserItemTests(unittest.TestCase):
    def test_only_one_reviewed_quantity_item_after_receipt(self):
        item = dict(id="item", name="Fixture item", status="active", tracking_mode="quantity",
                    unit_code="kg", base_unit="g", scale_factor=1000, revision=2)
        page = dict(data=[item], next_cursor=None)
        self.assertEqual(browser_item(page), item)
        for change in (dict(revision=1), dict(revision=3), dict(tracking_mode="individual"), dict(status="archived"),
                       dict(unit_code="lb"), dict(base_unit="oz"), dict(scale_factor=1)):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                browser_item(dict(page, data=[dict(item, **change)]))
        for invalid in (dict(page, data=[]), dict(page, data=[item, item]), dict(page, next_cursor="more")):
            with self.assertRaises(AssertionError):
                browser_item(invalid)


class PhotoLinkTests(unittest.TestCase):
    def test_rollback_requires_both_distinct_uploaded_originals(self):
        first = dict(id="previous", revision=1, sha256="a" * 64, bytes=128)
        second = dict(id="candidate", revision=1, sha256="b" * 64, bytes=80)
        uploads = [(first, {}), (second, {})]
        previous, candidate = dict(first, revision=2), dict(second, revision=2)
        page = dict(data=[candidate, previous], next_cursor=None)
        check_uploaded_set(page, uploads)
        for rows in ([previous], [previous, previous], [previous, second], [previous, dict(candidate, bytes=81)],
                     [previous, dict(candidate, sha256=previous["sha256"])], [candidate, previous, previous]):
            with self.subTest(rows=rows), self.assertRaises(AssertionError):
                check_uploaded_set(dict(page, data=rows), uploads)
        with self.assertRaises(AssertionError):
            check_uploaded_set(dict(page, next_cursor="more"), uploads)
        duplicate = dict(second, sha256=first["sha256"])
        with self.assertRaises(AssertionError):
            check_uploaded_set(dict(page, data=[previous, dict(duplicate, revision=2)]), [(first, {}), (duplicate, {})])

    def test_only_one_verified_upload_can_supply_the_content_path(self):
        media = dict(id="upload-1", revision=2, sha256="a" * 64, width=64, height=48,
                     verification="verified", mime_type="image/png", bytes=128)
        page = dict(data=[media], next_cursor=None)
        self.assertEqual(uploaded_photo(page), media)
        for change in (dict(id="photo"), dict(id="../other"), dict(revision=1), dict(verification="unverified"),
                       dict(sha256="wrong"), dict(width=48), dict(height=64), dict(mime_type="image/jpeg"),
                       dict(bytes=0), dict(bytes=32 * 1024 * 1024 + 1)):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                uploaded_photo(dict(page, data=[dict(media, **change)]))
        for invalid in (dict(page, data=[]), dict(page, data=[media, media]), dict(page, next_cursor="more")):
            with self.assertRaises(AssertionError):
                uploaded_photo(invalid)

    def test_uploaded_link_cannot_fall_back_to_the_seeded_identity(self):
        media = dict(id="upload-1", revision=2, sha256="digest")
        link = dict(id="link", revision=1, media_id=media["id"], media=media, owner_type="item", owner_id="item",
                    is_cover=False, sort_order=0, description="")
        page = dict(data=[link], next_cursor=None)
        self.assertEqual(photo_link(page, "item", 1, "digest", media["id"]), link)
        with self.assertRaises(AssertionError):
            photo_link(page, "item", 1, "digest")

    def test_recovered_shared_membership_requires_all_exact_link_views(self):
        media = dict(id="shared", revision=4, sha256="digest")
        rows = [dict(id=f"link-{kind}", revision=1, media_id="shared", media=media, owner_type=kind,
                     owner_id=f"owner-{kind}", description=kind, is_cover=kind == "unit", sort_order=index)
                for index, kind in enumerate(("item", "unit", "location"))]
        page = dict(data=list(reversed(rows)), next_cursor=None)
        check_link_page(page, rows)
        check_link_page(dict(data=[], next_cursor=None), [])
        for invalid in (dict(page, data=rows[:-1]), dict(page, data=[rows[0], rows[1], rows[1]]),
                        dict(page, next_cursor="more")):
            with self.assertRaises(AssertionError):
                check_link_page(invalid, rows)
        for change in (dict(id="replacement"), dict(owner_id="other"), dict(owner_type="location"),
                       dict(revision=2), dict(media=dict(media, revision=3)), dict(media=dict(media, sha256="other")),
                       dict(description="other"), dict(is_cover=False), dict(sort_order=0)):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                check_link_page(dict(page, data=[rows[0], dict(rows[1], **change), rows[2]]), rows)

    def test_exact_first_attachment_only(self):
        media = dict(id="photo", revision=2, sha256="digest")
        link = dict(id="link", revision=1, media_id="photo", media=media, owner_type="item", owner_id="item",
                    is_cover=False, sort_order=0, description="")
        page = dict(data=[link], next_cursor=None)
        self.assertEqual(photo_link(page, "item", 1, "digest"), link)
        for change in (dict(id=""), dict(revision=2), dict(owner_type="unit"), dict(owner_id="other"),
                       dict(media_id="other"), dict(media=dict(media, id="other")), dict(media=dict(media, revision=1)),
                       dict(media=dict(media, sha256="other")), dict(is_cover=True), dict(sort_order=1), dict(description="other")):
            with self.subTest(change=change), self.assertRaises(AssertionError):
                photo_link(dict(page, data=[dict(link, **change)]), "item", 1, "digest")
        for invalid in (dict(page, data=[]), dict(page, data=[link, link]), dict(page, next_cursor="more")):
            with self.assertRaises(AssertionError):
                photo_link(invalid, "item", 1, "digest")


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
            data = root / "private-data"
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
