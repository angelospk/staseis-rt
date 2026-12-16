#!/usr/bin/env python3
"""Build once and record a shadow decision. Never publish or contact a transit provider."""

import argparse
import hashlib
import json
import os
import pathlib
import re
import subprocess
import tempfile


def docker(*args):
    return subprocess.run(
        ["docker", *args], check=True, stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT, text=True, timeout=600,
    ).stdout


def evaluate(sha, test, openapi):
    result = {
        "schema": 1,
        "candidate_sha": sha,
        "run": {key: os.environ.get(key) for key in (
            "GITHUB_REPOSITORY", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT", "GITHUB_REF",
        )},
        "ci_jobs": {"test": test, "openapi": openapi},
        "decision": "not-ready",
        "reasons": [],
        "build": None,
        "smoke": {"cli": "not-run", "service_readiness": "not-tested"},
        "publication": "none",
        "production_change": False,
    }
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        result["reasons"].append("invalid SHA")
        return result
    actual = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    result["checkout"] = {
        "sha": actual,
        "modified": bool(subprocess.check_output(
            ["git", "status", "--porcelain"], text=True).strip()),
    }
    if actual != sha:
        result["reasons"].append("checkout SHA differs from candidate")
        return result
    if (test, openapi) != ("success", "success"):
        result["reasons"].append("required jobs in this CI run did not succeed")
        return result
    try:
        with tempfile.TemporaryDirectory(prefix="release-shadow-") as temp:
            directory = pathlib.Path(temp)
            iid = directory / "image-id"
            archive = directory / "image.tar"
            # No tag, registry login, push, cache export or host deployment.
            docker("build", "--platform", "linux/amd64", "--iidfile", str(iid), "--build-arg", f"REVISION={sha}", ".")
            image_id = iid.read_text().strip()
            if not re.fullmatch(r"sha256:[0-9a-f]{64}", image_id):
                raise ValueError("invalid local image ID")
            try:
                docker("save", "--output", str(archive), image_id)
                with archive.open("rb") as source:
                    archive_digest = "sha256:" + hashlib.file_digest(source, "sha256").hexdigest()
                result["build"] = {
                    "sha": sha, "local_image_id": image_id,
                    "archive_sha256": archive_digest,
                    "registry_manifest_digest": None,
                    "platform": "linux/amd64",
                    "archive_retained": False,
                }
                # Run exactly the saved image, with no upstream or service access.
                result["smoke"]["cli"] = "failed"
                output = docker("run", "--rm", "--network", "none", "--read-only",
                                "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
                                image_id, "serve", "-h")
                if "Usage of serve:" not in output or "-listen" not in output:
                    raise ValueError("unexpected serve help output")
                result["smoke"]["cli"] = "passed"
            finally:
                docker("image", "rm", image_id)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        # Do not copy build output, environment or credentials to the artifact.
        result["reasons"].append(f"build/smoke failed: {type(error).__name__}")
        return result
    result["reasons"].extend([
        "CLI smoke does not prove service readiness for this image",
        "no registry manifest digest or CI-bound registry receipt",
        "no atomic main/latest-attempt/promotion-state recheck",
    ])
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sha", required=True)
    parser.add_argument("--test-result", required=True)
    parser.add_argument("--openapi-result", required=True)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    result = evaluate(args.sha, args.test_result, args.openapi_result)
    pathlib.Path(args.output).write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
    print(result["decision"])
    # A decision is data. not-ready must still be uploaded, not skipped by CI.


if __name__ == "__main__":
    main()
