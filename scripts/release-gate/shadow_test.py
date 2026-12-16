#!/usr/bin/env python3
"""Exercise the CI command with a local fake Docker, including failure paths."""

import json
import os
import pathlib
import subprocess
import tempfile
import unittest

SCRIPT = pathlib.Path(__file__).with_name("shadow.py").resolve()
SHA = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
IMAGE = "sha256:" + "4" * 64
FAKE = '''#!/usr/bin/env python3
import os, pathlib, sys
args = sys.argv[1:]
with open(os.environ["CALLS"], "a") as out:
    out.write(" ".join(args) + "\\n")
mode = os.environ["MODE"]
if args[0] == "build":
    if mode == "build-fails": sys.exit(1)
    pathlib.Path(args[args.index("--iidfile") + 1]).write_text("sha256:" + "4" * 64)
elif args[0] == "save":
    pathlib.Path(args[args.index("--output") + 1]).write_bytes(b"synthetic-image-archive")
elif args[0] == "run":
    if mode == "smoke-fails": sys.exit(1)
    print("Usage of serve: -listen")
elif args[:2] != ["image", "rm"]:
    sys.exit(2)
'''


class ShadowCommandTest(unittest.TestCase):
    def run_command(self, test="success", openapi="success", sha=SHA, mode="healthy"):
        with tempfile.TemporaryDirectory() as temp:
            root = pathlib.Path(temp)
            fake = root / "docker"
            fake.write_text(FAKE)
            fake.chmod(0o700)
            calls = root / "calls"
            output = root / "decision.json"
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                       CALLS=str(calls), MODE=mode)
            subprocess.run(["python3", str(SCRIPT), "--sha", sha,
                            "--test-result", test, "--openapi-result", openapi,
                            "--output", str(output)], env=env, check=True, capture_output=True)
            return json.loads(output.read_text()), calls.read_text() if calls.exists() else ""

    def test_records_same_image_but_does_not_authorize_promotion(self):
        result, calls = self.run_command()
        self.assertEqual(result["build"]["sha"], SHA)
        self.assertEqual(result["build"]["local_image_id"], IMAGE)
        self.assertEqual(result["smoke"]["cli"], "passed")
        self.assertEqual(result["decision"], "not-ready")
        self.assertEqual(result["publication"], "none")
        self.assertFalse(result["production_change"])
        self.assertIn("--network none", calls)
        self.assertIn(f"{IMAGE} serve -h", calls)
        self.assertIn(f"image rm {IMAGE}", calls)
        self.assertNotIn("push", calls)
        self.assertNotIn("login", calls)
        self.assertEqual(len(result["reasons"]), 3)

    def test_failed_cancelled_skipped_or_missing_jobs_never_build(self):
        for status in ("failure", "cancelled", "skipped", ""):
            for job in ("test", "openapi"):
                with self.subTest(status=status, job=job):
                    result, calls = self.run_command(**{job: status})
                    self.assertEqual(result["decision"], "not-ready")
                    self.assertEqual(calls, "")

    def test_other_sha_never_builds(self):
        result, calls = self.run_command(sha="3" * 40)
        self.assertEqual(result["reasons"], ["checkout SHA differs from candidate"])
        self.assertEqual(calls, "")

    def test_build_failure_still_produces_artifact(self):
        result, calls = self.run_command(mode="build-fails")
        self.assertIsNone(result["build"])
        self.assertEqual(result["decision"], "not-ready")
        self.assertNotIn("run ", calls)

    def test_smoke_failure_keeps_identity_and_cleans_image(self):
        result, calls = self.run_command(mode="smoke-fails")
        self.assertEqual(result["smoke"]["cli"], "failed")
        self.assertEqual(result["build"]["local_image_id"], IMAGE)
        self.assertEqual(result["decision"], "not-ready")
        self.assertIn(f"image rm {IMAGE}", calls)


if __name__ == "__main__":
    unittest.main()
