"""AI review contracts distinguish private source, decisions, and publication."""
import json
import os
import subprocess
import unittest

from jsonschema import Draft202012Validator
from jsonschema.exceptions import ValidationError

from tests.test_contracts import API, ROOT, validator


PENDING = {
    "id": "review-1", "revision": 7, "item_id": "item-1", "field_key": "keyword",
    "raw_value": "Pending machine text", "corrected_value": None, "state": "needs_review",
    "media_id": None, "source_job_id": None, "effective_value": None, "confidence": 0.75,
    "model_id": "model-1", "reviewed_at": None,
}
REVIEWED_AT = "2026-11-27T00:00:00Z"


class AIReviewContractTests(unittest.TestCase):
    def reject(self, name, *values):
        for index, value in enumerate(values):
            with self.subTest(schema=name, case=index), self.assertRaises(ValidationError):
                validator(name).validate(value)

    def test_source_resources_are_complete_bounded_and_distinguish_pending_from_effective(self):
        validator("AIReview").validate(PENDING)
        validator("AIReview").validate({**PENDING, "id": "😀" * 128, "revision": 9007199254740991,
                                         "raw_value": "😀" * 10000, "confidence": None, "model_id": None})
        for field in PENDING:
            self.reject("AIReview", {key: value for key, value in PENDING.items() if key != field})
        for patch in [{"id": ""}, {"id": "😀" * 129}, {"item_id": ""}, {"field_key": "x" * 101},
                      {"raw_value": "😀" * 10001}, {"corrected_value": "x" * 10001},
                      {"revision": 0}, {"revision": 9007199254740992}, {"confidence": -0.01},
                      {"confidence": 1.01}, {"model_id": ""}, {"source_job_id": "x" * 129},
                      {"reviewed_at": "not-a-date"}, {"state": "unknown"}, {"extra": True}]:
            self.reject("AIReview", {**PENDING, **patch})
        for state in ["needs_review", "rejected"]:
            value = {**PENDING, "state": state, "reviewed_at": None if state == "needs_review" else REVIEWED_AT}
            validator("AIReview").validate(value)
            self.reject("AIReview", {**value, "effective_value": "not reviewed"})
        for state in ["accepted", "corrected"]:
            value = {**PENDING, "state": state, "reviewed_at": REVIEWED_AT, "effective_value": ""}
            if state == "corrected":
                value["corrected_value"] = ""
            validator("AIReview").validate(value)
            self.reject("AIReview", {**value, "effective_value": None}, {**value, "reviewed_at": None})
        self.reject("AIReview", {**PENDING, "state": "corrected", "reviewed_at": REVIEWED_AT, "effective_value": "corrected"})

    def test_real_http_fixture_responses_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPPagesExposeAuthorizedSourceAndScopedContinuations$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_CONTRACT "
        pages = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(3, len(pages))
        for page in pages:
            validator("AIReviewList").validate(page)
        self.assertEqual(["needs_review", "corrected", "rejected"], [page["data"][0]["state"] for page in pages])

    def test_real_http_decision_responses_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPDecisionUsesOriginalProofsAndFrozenReply$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_DECISION_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(["accepted", "corrected", "rejected"], [value["state"] for value in values])
        for value in values:
            validator("AIReview").validate(value)

    def test_curated_http_decisions_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPCuratedDecisionUsesOriginalItemProof$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_CURATED_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(["accepted", "corrected", "rejected"], [value["state"] for value in values])
        self.assertTrue(all(value["field_key"] == "title" for value in values))
        for value in values:
            validator("AIReview").validate(value)
        description = API["paths"]["/ai/reviews/{id}"]["patch"]["description"]
        for word in ("title", "brand", "model", "300", "Rejection"):
            self.assertIn(word, description)

    def test_classification_http_rejections_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPClassificationRejectPreservesOriginalProofs$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_CLASSIFICATION_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(["category", "tag"], [value["field_key"] for value in values])
        self.assertTrue(all(value["state"] == "rejected" and value["effective_value"] is None for value in values))
        for value in values:
            validator("AIReview").validate(value)
        description = API["paths"]["/ai/reviews/{id}"]["patch"]["description"]
        for phrase in ("Tag rejection", "does not remove", "Category rejection"):
            self.assertIn(phrase, description)

    def test_category_target_decisions_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPCategorySelectionUsesExactPathAndOriginalProofs$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_CATEGORY_TARGET_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(["accepted", "corrected"], [value["state"] for value in values])
        self.assertTrue(all(value["field_key"] == "category" for value in values))
        for value in values:
            validator("AIReview").validate(value)
        category = {"id": "leaf", "name": "Selected", "revision": 7}
        validator("ReviewInput").validate({"action": "accept", "item_revision": 1, "category_path": [category]})
        validator("ReviewInput").validate({"action": "correct", "item_revision": 1, "corrected_value": "Selected", "category_path": [category]})
        for path in ([], [category] * 1025, [{**category, "revision": 0}], [{**category, "name": ""}], [{**category, "extra": True}]):
            self.reject("ReviewInput", {"action": "accept", "item_revision": 1, "category_path": path})
        self.reject("ReviewInput", {"action": "reject", "item_revision": 1, "category_path": [category]})
        description = API["paths"]["/ai/reviews/{id}"]["patch"]["description"]
        for phrase in ("leaf-to-root", "Category identity, name and revision", "selected leaf name"):
            self.assertIn(phrase, description)

    def test_tag_target_decisions_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewHTTPTagSelectionUsesExactTargetAndOriginalProofs$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_HTTP_TAG_TARGET_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(["accepted", "corrected"], [value["state"] for value in values])
        self.assertTrue(all(value["field_key"] == "tag" for value in values))
        for value in values:
            validator("AIReview").validate(value)
        tag = {"id": "tag", "name": "Selected", "revision": 7}
        validator("ReviewInput").validate({"action": "accept", "item_revision": 1, "tag_target": tag})
        validator("ReviewInput").validate({"action": "correct", "item_revision": 1, "corrected_value": "Selected", "tag_target": tag})
        for target in (None, {**tag, "revision": 0}, {**tag, "name": ""}, {**tag, "extra": True}):
            self.reject("ReviewInput", {"action": "accept", "item_revision": 1, "tag_target": target})
        category = [{"id": "leaf", "name": "Category", "revision": 1}]
        self.reject("ReviewInput", {"action": "reject", "item_revision": 1, "tag_target": tag},
                    {"action": "accept", "item_revision": 1, "category_path": category, "tag_target": tag})
        description = API["paths"]["/ai/reviews/{id}"]["patch"]["description"]
        for phrase in ("tag_target", "without removing other memberships", "100 Tags"):
            self.assertIn(phrase, description)

    def test_review_decision_requires_original_item_revision_and_exact_correction_intent(self):
        for action in ("accept", "reject"):
            validator("ReviewInput").validate({"action": action, "item_revision": 7})
            self.reject("ReviewInput", {"action": action}, {"action": action, "item_revision": 7, "corrected_value": "unexpected"})
        validator("ReviewInput").validate({"action": "correct", "item_revision": 1, "corrected_value": "😀" * 10000})
        for patch in ({"item_revision": 0}, {"item_revision": 9007199254740992}, {"item_revision": 1.5},
                      {"corrected_value": ""}, {"corrected_value": "😀" * 10001}, {"corrected_value": None}, {"extra": True}):
            self.reject("ReviewInput", {"action": "correct", "item_revision": 1, "corrected_value": "valid", **patch})
        self.reject("ReviewInput", {"action": "correct", "item_revision": 1})
        operation = API["paths"]["/ai/reviews/{id}"]["patch"]
        self.assertEqual(131072, operation["x-max-body-bytes"])
        self.assertEqual(0, operation["x-max-query-bytes"])
        self.assertIn("If-Match", {entry["name"] for entry in operation["parameters"]})
        self.assertEqual("no-store", operation["responses"]["200"]["headers"]["Cache-Control"]["schema"]["const"])

    def test_exact_review_identity_shares_the_original_decision_contract(self):
        self.assertEqual({"patch"}, set(API["paths"]["/ai/reviews-by-identity"]))
        operation = API["paths"]["/ai/reviews-by-identity"]["patch"]
        original = API["paths"]["/ai/reviews/{id}"]["patch"]
        self.assertEqual("patch_ai_review_by_identity", operation["operationId"])
        self.assertEqual((131072, 16384), (operation["x-max-body-bytes"], operation["x-max-query-bytes"]))
        self.assertNotEqual([], operation.get("security", API["security"]))
        self.assertEqual(original["responses"], operation["responses"])
        self.assertEqual(original["requestBody"], operation["requestBody"])
        params = {p["name"]: p for p in operation["parameters"]}
        self.assertEqual({"id", "Origin", "X-CSRF-Token", "Idempotency-Key", "If-Match", "X-HomeBox-Client-Version"}, set(params))
        self.assertEqual(("query", True), (params["id"]["in"], params["id"]["required"]))
        headers = {p["name"]: p for p in original["parameters"] if p["in"] == "header"}
        self.assertEqual(headers, {name: value for name, value in params.items() if value["in"] == "header"})
        self.assertTrue(all(p["required"] for p in headers.values()))
        identity = Draft202012Validator(params["id"]["schema"])
        for value in ["legacy/review\x00😀", ".", "..", "😀" * 128]:
            identity.validate(value)
        for value in ["", "😀" * 129, None, 1]:
            with self.subTest(identity=value), self.assertRaises(ValidationError):
                identity.validate(value)
        for phrase in ("exact", "path", "idempotency", "completed session", "SQL", "not a list"):
            self.assertIn(phrase, operation["description"])

    def test_exact_review_http_responses_match_the_review_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestReviewIdentityHTTPDecidesExactRetainedIDs$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "REVIEW_IDENTITY_CONTRACT "
        values = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(16, len(values))
        self.assertEqual(16, len({value["id"] for value in values}))
        self.assertIn("legacy/review\x00😀", {value["id"] for value in values})
        self.assertTrue(all(value["state"] == "accepted" and value["revision"] == 2 for value in values))
        for value in values:
            validator("AIReview").validate(value)

    def test_live_list_has_required_continuation_and_protected_bodyless_filters(self):
        validator("AIReviewList").validate({"data": [], "next_cursor": None})
        validator("AIReviewList").validate({"data": [PENDING] * 100, "next_cursor": "x" * 2048})
        self.reject("AIReviewList", {"data": []}, {"data": [], "next_cursor": ""},
                    {"data": [], "next_cursor": "x" * 2049}, {"data": [PENDING] * 101, "next_cursor": None},
                    {"data": [], "next_cursor": None, "revision": 1})
        operation = API["paths"]["/ai/reviews"]["get"]
        parameters = {entry["name"]: entry for entry in operation["parameters"]}
        self.assertEqual({"state", "item_id", "limit", "cursor"}, set(parameters))
        self.assertEqual(50, parameters["limit"]["schema"]["default"])
        self.assertEqual(100, parameters["limit"]["schema"]["maximum"])
        self.assertEqual(2048, parameters["cursor"]["schema"]["maxLength"])
        self.assertEqual(0, operation["x-max-body-bytes"])
        self.assertEqual(16384, operation["x-max-query-bytes"])
        self.assertNotIn("ETag", operation["responses"]["200"]["headers"])
        self.assertEqual("no-store", operation["responses"]["200"]["headers"]["Cache-Control"]["schema"]["const"])
        self.assertNotIn("requestBody", operation)
        self.assertIn("503", operation["responses"])


if __name__ == "__main__":
    unittest.main()
