"""Exact Unit identifier discovery contracts, separate from merged search."""
import json
import os
import subprocess
import unittest

from jsonschema.exceptions import ValidationError

from tests.test_contracts import API, ROOT, validator


MATCH = {
    "unit_id": "unit-1", "item_id": "item-1", "item_name": "Retained Item",
    "item_status": "active", "unit_status": "stored", "location_id": None,
    "asset_code_match": False, "serial_number_match": True,
}


class UnitIdentifierSearchContractTests(unittest.TestCase):
    def reject(self, name, *values):
        for index, value in enumerate(values):
            with self.subTest(schema=name, case=index), self.assertRaises(ValidationError):
                validator(name).validate(value)

    def test_match_is_complete_bounded_and_never_contains_raw_identifier_fields(self):
        validator("UnitIdentifierMatch").validate(MATCH)
        validator("UnitIdentifierMatch").validate({**MATCH, "unit_id": "\x00" * 128, "item_id": "家" * 128,
                                                    "item_name": "😀" * 300, "item_status": "archived",
                                                    "unit_status": "disposed", "location_id": "a/b\x00",
                                                    "asset_code_match": True, "serial_number_match": True})
        for field in MATCH:
            self.reject("UnitIdentifierMatch", {key: value for key, value in MATCH.items() if key != field})
        for patch in [
            {"unit_id": ""}, {"unit_id": "😀" * 129}, {"item_id": ""}, {"item_id": "a" * 129},
            {"item_name": ""}, {"item_name": "😀" * 301}, {"item_status": "deleted"},
            {"unit_status": "active"}, {"location_id": ""}, {"location_id": "x" * 129},
            {"asset_code_match": None}, {"serial_number_match": None},
            {"asset_code_match": False, "serial_number_match": False},
            {"asset_code": "private"}, {"serial_number": "private"}, {"revision": 1},
        ]:
            self.reject("UnitIdentifierMatch", {**MATCH, **patch})

    def test_page_and_private_json_body_are_explicitly_bounded(self):
        validator("UnitIdentifierList").validate({"data": [], "next_cursor": None})
        validator("UnitIdentifierList").validate({"data": [MATCH] * 100, "next_cursor": "x" * 2048})
        self.reject("UnitIdentifierList", {"data": []}, {"data": [], "next_cursor": ""},
                    {"data": [], "next_cursor": "x" * 2049}, {"data": [MATCH] * 101, "next_cursor": None},
                    {"data": [], "next_cursor": None, "total": 0})
        validator("UnitIdentifierSearchInput").validate({"value": "  \x00serial  ", "limit": 100, "cursor": "opaque"})
        validator("UnitIdentifierSearchInput").validate({"value": "😀" * 10000})
        for value in [{}, {"value": ""}, {"value": "😀" * 10001}, {"value": None}, {"value": "x", "limit": 0},
                      {"value": "x", "limit": 101}, {"value": "x", "limit": 1.5}, {"value": "x", "cursor": ""},
                      {"value": "x", "cursor": "x" * 2049}, {"value": "x", "extra": True}]:
            self.reject("UnitIdentifierSearchInput", value)
        self.assertNotIn("get", API["paths"]["/search/unit-identifiers"])
        operation = API["paths"]["/search/unit-identifiers"]["post"]
        self.assertEqual("post_search_unit_identifiers", operation["operationId"])
        self.assertEqual(API["security"], operation.get("security", API["security"]))
        self.assertEqual("#/components/schemas/UnitIdentifierList", operation["responses"]["200"]["content"]["application/json"]["schema"]["$ref"])
        self.assertEqual("#/components/schemas/UnitIdentifierSearchInput", operation["requestBody"]["content"]["application/json"]["schema"]["$ref"])
        self.assertTrue(operation["requestBody"]["required"])
        parameters = {entry["name"]: entry for entry in operation["parameters"]}
        self.assertEqual({"Origin", "X-CSRF-Token", "Idempotency-Key", "X-HomeBox-Client-Version"}, set(parameters))
        self.assertTrue(all(entry["in"] == "header" and entry["required"] for entry in parameters.values()))
        self.assertEqual(131072, operation["x-max-body-bytes"])
        self.assertEqual(0, operation["x-max-query-bytes"])
        self.assertNotIn("ETag", operation["responses"]["200"]["headers"])
        self.assertEqual("no-store", operation["responses"]["200"]["headers"]["Cache-Control"]["schema"]["const"])
        for code in ["400", "401", "403", "413", "415", "422", "426", "429", "503"]:
            self.assertIn(code, operation["responses"])
        self.assertIn("/search", API["paths"])

    def test_actual_http_responses_validate_against_the_contract(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestUnitIdentifiersHTTPRealSourcesAndFreshSession$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        for marker, expected in [("UNIT_IDENTIFIER_HTTP_FULL_CONTRACT ", 2), ("UNIT_IDENTIFIER_HTTP_EMPTY_CONTRACT ", 0)]:
            pages = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
            self.assertEqual(1, len(pages))
            validator("UnitIdentifierList").validate(pages[0])
            self.assertEqual(expected, len(pages[0]["data"]))
            self.assertIsNone(pages[0]["next_cursor"])


if __name__ == "__main__":
    unittest.main()
