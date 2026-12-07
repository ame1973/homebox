"""Model registry claims are not a verified model manifest or write proof."""
import json
import os
import subprocess
import unittest

from jsonschema.exceptions import ValidationError

from tests.test_contracts import API, ROOT, validator


MODEL = {
    "model_key": "model/家\x00😀", "model_id": "model-1", "model_revision": "revision-1",
    "preprocess_version": "prep-1", "dimension": 512, "sha256": "a" * 64, "active": True,
}


class AIModelRegistryContractTests(unittest.TestCase):
    def reject(self, name, *values):
        for index, value in enumerate(values):
            with self.subTest(schema=name, case=index), self.assertRaises(ValidationError):
                validator(name).validate(value)

    def test_source_is_complete_bounded_and_does_not_invent_a_manifest(self):
        validator("AIModelSource").validate(MODEL)
        validator("AIModelSource").validate({**MODEL, "model_key": "😀" * 256, "model_id": "家" * 128,
                                               "model_revision": "😀" * 128, "dimension": 4096, "active": False})
        for field in MODEL:
            self.reject("AIModelSource", {key: value for key, value in MODEL.items() if key != field})
        for patch in [
            {"model_key": ""}, {"model_key": "😀" * 257}, {"model_id": ""}, {"model_id": "家" * 129},
            {"model_revision": ""}, {"model_revision": 1}, {"preprocess_version": ""},
            {"preprocess_version": "x" * 129}, {"dimension": 0}, {"dimension": 4097}, {"dimension": 1.5},
            {"sha256": "A" * 64}, {"sha256": "a" * 63}, {"active": None}, {"active": 1},
            {"revision": 1}, {"manifest_version": 1}, {"assets": []}, {"normalization": "l2"},
            {"verified": True}, {"path": "/private"},
        ]:
            self.reject("AIModelSource", {**MODEL, **patch})

    def test_registry_is_complete_bounded_and_separate_from_manifest(self):
        operation = API["paths"]["/ai/models"]["get"]
        manifest = API["paths"]["/ai/models/manifest"]["get"]
        self.assertEqual("get_ai_models", operation["operationId"])
        self.assertEqual("#/components/schemas/AIModelRegistry", operation["responses"]["200"]["content"]["application/json"]["schema"]["$ref"])
        self.assertEqual("#/components/schemas/AIModelManifest", manifest["responses"]["200"]["content"]["application/json"]["schema"]["$ref"])
        validator("AIModelRegistry").validate({"data": []})
        validator("AIModelRegistry").validate({"data": [MODEL] * 500})
        self.reject("AIModelRegistry", {}, {"data": None}, {"data": [MODEL] * 501},
                    {"data": [], "next_cursor": None}, {"data": [], "manifest_version": 1})
        self.assertEqual(0, operation["x-max-body-bytes"])
        self.assertEqual(0, operation["x-max-query-bytes"])
        self.assertNotIn("requestBody", operation)
        self.assertNotIn("parameters", operation)
        self.assertNotIn("ETag", operation["responses"]["200"]["headers"])
        self.assertEqual("no-store", operation["responses"]["200"]["headers"]["Cache-Control"]["schema"]["const"])
        self.assertIn("503", operation["responses"])

    def test_actual_http_registry_and_empty_response_match_schema(self):
        result = subprocess.run(
            ["go", "-C", "server", "test", "./internal/httpapi", "-run",
             "^TestAIModelsHTTPReturns(ActualRegistryWithoutManifest|ExplicitEmptyRegistry)$", "-count=1", "-v"],
            cwd=ROOT, env={**os.environ, "CGO_ENABLED": "0"}, capture_output=True,
            text=True, check=True, timeout=300,
        )
        full_marker, empty_marker = "AI_MODELS_HTTP_CONTRACT ", "AI_MODELS_HTTP_EMPTY_CONTRACT "
        full = [json.loads(line.split(full_marker, 1)[1]) for line in result.stdout.splitlines() if full_marker in line]
        empty = [json.loads(line.split(empty_marker, 1)[1]) for line in result.stdout.splitlines() if empty_marker in line]
        self.assertEqual((1, 1), (len(full), len(empty)))
        for value in full + empty:
            validator("AIModelRegistry").validate(value)
        self.assertEqual([], empty[0]["data"])
        self.assertEqual(["a", "model/家\x00😀", "😀" * 256], [model["model_key"] for model in full[0]["data"]])
        self.assertFalse(full[0]["data"][-1]["active"])


if __name__ == "__main__":
    unittest.main()
