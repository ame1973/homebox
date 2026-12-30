"""Validate CI security boundaries without accessing GitHub or the local source pack."""
import re
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[1]


class CIConfigurationTests(unittest.TestCase):
    def test_actions_are_pinned_and_pull_requests_have_no_write_permissions(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yml").read_text())
        self.assertEqual({"push", "pull_request"}, set(workflow["on"]))
        self.assertEqual({"contents": "read"}, workflow["permissions"])
        for job in workflow["jobs"].values():
            self.assertNotIn("permissions", job)
            for step in job["steps"]:
                if "uses" in step:
                    self.assertRegex(step["uses"], r"^[\w-]+/[\w-]+@[a-f0-9]{40}$")
                if step.get("uses", "").startswith("actions/checkout@"):
                    self.assertIs(False, step["with"]["persist-credentials"])
                if "run" in step:
                    self.assertNotIn("${{", step["run"])
                    self.assertFalse(re.search(r"\bdev/", step["run"]))

    def test_backend_checks_keep_the_full_fresh_race_suite_with_a_bounded_runtime(self):
        makefile = (ROOT / "Makefile").read_text()
        race_target = re.search(r"(?m)^test-go:\n((?:\t[^\n]+\n)+)", makefile)
        self.assertIsNotNone(race_target)
        store_patterns = [
            "^TestA", "^Test[B-F]", "^Test[G-L]", "^TestM", "^Test[N-R]", "^TestS",
            "^(Test[^A-S]|Test$|Example|Fuzz)",
        ]
        other_packages = (
            '@set -eu; all="$$(go -C server list ./...)"; '
            "printf '%s\\n' \"$$all\" | grep -qx 'homebox/internal/store'; "
            "packages=\"$$(printf '%s\\n' \"$$all\" | grep -vx 'homebox/internal/store')\"; "
            'test -n "$$packages"; go -C server test -race -p=1 -count=1 -timeout=20m $$packages'
        )
        store_prefix = "HOMEBOX_SYNC_SCALE_DEFER=1 go -C server test -race -p=1 -count=1 -timeout=20m "
        store_commands = [
            store_prefix + "-run '" + pattern.replace("$", "$$") + "' ./internal/store"
            for pattern in store_patterns
        ]
        scale_name = "TestCreateSyncSnapshotScaleFiveThousandItemsFifteenThousandMedia"
        scale_command = (
            "HOMEBOX_SYNC_SCALE_DEFER=0 go -C server test -race -p=1 -count=1 -timeout=20m "
            f"-run '^{scale_name}$$' ./internal/store"
        )
        self.assertEqual(
            [other_packages, *store_commands, scale_command],
            [line.removeprefix("\t") for line in race_target.group(1).splitlines()],
        )
        store_tests = list((ROOT / "server/internal/store").glob("*_test.go"))
        names = set()
        for path in store_tests:
            source = path.read_text()
            names.update(re.findall(r"(?m)^func ((?:Test|Fuzz|Example)[A-Za-z0-9_]*)\(", source))
            if path.name != "sync_snapshot_scale_test.go":
                self.assertNotIn("HOMEBOX_SYNC_SCALE_DEFER", source)
        names.discard("TestMain")
        self.assertGreater(len(names), 0)
        self.assertIn(scale_name, names)
        for name in names:
            self.assertEqual(1, sum(bool(re.search(pattern, name)) for pattern in store_patterns), name)
        scale_test = (ROOT / "server/internal/store/sync_snapshot_scale_test.go").read_text()
        self.assertIn('os.Getenv("HOMEBOX_SYNC_SCALE_DEFER") == "1"', scale_test)
        self.assertIn('t.Skip("the make race target runs this case in its dedicated scale phase")', scale_test)
        workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yml").read_text())
        self.assertEqual(180, workflow["jobs"]["backend"]["timeout-minutes"])
        self.assertEqual(20, workflow["jobs"]["frontend"]["timeout-minutes"])
        self.assertIn("check-backend: test-contracts test-go", makefile)
        pure_target = re.search(r"(?m)^test-go-pure:\n\t([^\n]+)$", makefile)
        self.assertIsNotNone(pure_target)
        self.assertEqual(
            "HOMEBOX_SYNC_SCALE_DEFER=0 CGO_ENABLED=0 go -C server test -count=1 -timeout=20m ./...",
            pure_target.group(1),
        )

    def test_daily_backend_check_selects_real_core_journeys_but_not_snapshot_scale(self):
        makefile = (ROOT / "Makefile").read_text()
        target = re.search(r"(?m)^test-go-core:\n((?:\t[^\n]+\n)+)", makefile)
        self.assertIsNotNone(target)
        recipe = target.group(1)
        self.assertIn("HOMEBOX_TEST_ARCHIVE_CLI=1", recipe)
        self.assertIn("HOMEBOX_TEST_SCHEMA33_DIR= ", recipe)
        self.assertIn("-race -p=1 -parallel=1 -count=1 -timeout=5m", recipe)
        selection = re.search(r"-run '([^']+)'", recipe)
        self.assertIsNotNone(selection)
        pattern = re.compile(selection.group(1))
        for package, journeys in {
            "cmd/homebox": ["TestArchiveEncryptedRoundTrip", "TestMigrateCheckAndRepeatedMigrate",
                            "TestLegacyMigrationAndSnapshotVerificationCommands", "TestDatabaseOnlySnapshotCommand",
                            "TestVerifyMediaRequiresSnapshotAndPrivateObjectDirectory"],
            "internal/httpapi": ["TestHoldingsHTTPAllThirteenOperationsThroughVerifiedTLSAndFreshSession",
                                 "TestBarcodeSearchHTTPThroughVerifiedTLS", "TestUnitIdentifiersHTTPThroughVerifiedTLS",
                                 "TestMediaContentThroughTLSAfterReopen", "TestMediaUploadHTTPFrozenReceiptsAfterReopen"],
            "internal/store": ["TestVerifyArchiveMediaCLI", "TestInventoryUpgradeFromSerialIndexPredecessor",
                               "TestChecksumChangesMissingEntriesAndNewerSchemasAreRejected",
                               "TestAllPendingMigrationsRollbackWithTheirChecksumRows",
                               "TestMediaUpgradePreservesLegacyClaimsSharedLinksCountersAndFrozenBytes",
                               "TestMediaUpgradeRejectsIgnoredBackfillAndLedgerWrites",
                               "TestMediaUpgradeRejectsInvalidLegacyAuthorityWithoutCommittingAnyPrefix"],
        }.items():
            self.assertIn("./" + package, recipe)
            tests = {name for path in (ROOT / "server" / package).glob("*_test.go")
                     for name in re.findall(r"(?m)^func (Test\w+)\(", path.read_text()) if pattern.search(name)}
            for name in journeys:
                self.assertIn(name, tests)
            self.assertNotIn("TestCreateSyncSnapshotScaleFiveThousandItemsFifteenThousandMedia", tests)

    def test_frontend_ci_keeps_browser_diagnostics_out_of_uploaded_evidence(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/ci.yml").read_text())
        steps = workflow["jobs"]["frontend"]["steps"]
        uploads = [step["with"]["path"] for step in steps if step.get("uses", "").startswith("actions/upload-artifact@")]
        self.assertEqual(["web/coverage/lcov.info"], uploads)
        self.assertIn("npm --prefix web run test:e2e -- --reporter=./scripts/ci-reporter.mjs",
                      [step.get("run") for step in steps])

    def test_frontend_dependencies_are_exact_and_have_no_lifecycle_scripts(self):
        import json
        package = json.loads((ROOT / "web/package.json").read_text())
        lock = json.loads((ROOT / "web/package-lock.json").read_text())
        for kind in ("dependencies", "devDependencies"):
            self.assertEqual(package[kind], lock["packages"][""][kind])
            for version in package[kind].values():
                self.assertRegex(version, r"^\d+\.\d+\.\d+$")
        for hook in ("preinstall", "install", "postinstall", "prepare"):
            self.assertNotIn(hook, package["scripts"])
        self.assertIn("--ignore-scripts", (ROOT / "Makefile").read_text())
