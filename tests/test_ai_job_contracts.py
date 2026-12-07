"""AI job status is a private live diagnostic, not a worker or write proof."""
import json
import os
import subprocess
import unittest

from jsonschema.exceptions import ValidationError

from tests.test_contracts import API, ROOT, validator


INSTANT = "2026-11-27T00:00:00.123456789Z"
JOB = {
    "id": "job-1", "kind": "ocr", "status": "pending", "item_id": "item-1",
    "media_id": None, "model_id": None, "model_revision": None, "content_sha256": None,
    "attempts": 0, "priority": 0, "available_at": INSTANT, "lease_expires_at": None,
    "created_at": INSTANT, "updated_at": INSTANT, "has_error_message": False,
}


class AIJobStatusContractTests(unittest.TestCase):
    def reject(self, name, *values):
        for index, value in enumerate(values):
            with self.subTest(schema=name, case=index), self.assertRaises(ValidationError):
                validator(name).validate(value)

    def test_job_status_requires_complete_redacted_source_without_a_revision(self):
        validator("AIJobStatus").validate(JOB)
        validator("AIJobStatus").validate({**JOB, "id": "😀" * 128, "kind": "embedding", "status": "leased",
                                           "item_id": None, "media_id": "media-1", "model_id": "model\x00家",
                                           "model_revision": "rev/😀", "content_sha256": "a" * 64,
                                           "attempts": 9007199254740991, "priority": 31,
                                           "lease_expires_at": INSTANT, "has_error_message": True})
        validator("AIJobStatus").validate({**JOB, "priority": -9007199254740991})
        for field in JOB:
            self.reject("AIJobStatus", {key: value for key, value in JOB.items() if key != field})
        for patch in [
            {"id": ""}, {"id": "😀" * 129}, {"kind": "other"}, {"status": "other"},
            {"item_id": None, "media_id": None}, {"item_id": ""}, {"media_id": "x" * 129},
            {"model_id": ""}, {"model_revision": "x" * 129}, {"content_sha256": "A" * 64},
            {"content_sha256": "a" * 63}, {"attempts": -1}, {"attempts": 9007199254740992},
            {"priority": -9007199254740992}, {"priority": 9007199254740992}, {"priority": 1.5},
            {"available_at": "2026"}, {"available_at": "0000-01-01T00:00:00Z"},
            {"created_at": "2026-02-30T00:00:00Z"}, {"updated_at": "2026-11-27T00:00:00.1234567890Z"},
            {"lease_expires_at": "bad"}, {"has_error_message": None}, {"revision": 1},
            {"error_message": "private"}, {"lease_owner": "private"}, {"params_hash": "private"},
        ]:
            self.reject("AIJobStatus", {**JOB, **patch})

    def test_live_list_is_bounded_bodyless_and_not_a_resource_etag(self):
        validator("AIJobList").validate({"data": [], "next_cursor": None})
        validator("AIJobList").validate({"data": [JOB] * 100, "next_cursor": "x" * 2048})
        self.reject("AIJobList", {"data": []}, {"data": [], "next_cursor": ""},
                    {"data": [], "next_cursor": "x" * 2049},
                    {"data": [JOB] * 101, "next_cursor": None},
                    {"data": [], "next_cursor": None, "revision": 1})
        operation = API["paths"]["/ai/jobs"]["get"]
        self.assertEqual("get_ai_jobs", operation["operationId"])
        self.assertEqual("#/components/schemas/AIJobList", operation["responses"]["200"]["content"]["application/json"]["schema"]["$ref"])
        parameters = {entry["name"]: entry for entry in operation["parameters"]}
        self.assertEqual({"status", "limit", "cursor"}, set(parameters))
        self.assertEqual(50, parameters["limit"]["schema"]["default"])
        self.assertEqual(100, parameters["limit"]["schema"]["maximum"])
        self.assertEqual(2048, parameters["cursor"]["schema"]["maxLength"])
        self.assertEqual({"pending", "leased", "retry_wait", "completed", "failed", "cancelled"}, set(parameters["status"]["schema"]["enum"]))
        self.assertEqual(0, operation["x-max-body-bytes"])
        self.assertEqual(16384, operation["x-max-query-bytes"])
        self.assertNotIn("ETag", operation["responses"]["200"]["headers"])
        self.assertEqual("no-store", operation["responses"]["200"]["headers"]["Cache-Control"]["schema"]["const"])
        self.assertNotIn("requestBody", operation)
        self.assertIn("503", operation["responses"])
        self.assertIn("post", API["paths"]["/ai/jobs"])

    def test_real_http_job_pages_match_the_status_contract(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestAIJobHTTPPagesExposeStatusAndScopedContinuations$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        marker = "AI_JOB_HTTP_CONTRACT "
        pages = [json.loads(line.split(marker, 1)[1]) for line in result.stdout.splitlines() if marker in line]
        self.assertEqual(3, len(pages))
        self.assertEqual(["pending", "leased", "failed"], [page["data"][0]["status"] for page in pages])
        for page in pages:
            validator("AIJobList").validate(page)
        self.assertIsNone(pages[1]["data"][0]["item_id"])
        self.assertEqual("model\x00家", pages[1]["data"][0]["model_id"])
        self.assertTrue(pages[1]["data"][0]["has_error_message"])


if __name__ == "__main__":
    unittest.main()
