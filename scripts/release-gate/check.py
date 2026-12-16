#!/usr/bin/env python3
"""Offline policy prototype. Reads trusted fixture evidence; never contacts GitHub/Docker."""

import argparse
import json
import re
import sys
import time

REPOSITORY = "angelospk/staseis-rt"
IMAGE = "ghcr.io/angelospk/athens-transit-rt"


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def positive_int(value):
    return type(value) is int and value > 0


def check(evidence, now):
    require(evidence["repository"] == REPOSITORY, "wrong repository")
    captured = evidence["captured_at"]
    require(type(captured) is int and 0 <= now - captured <= 300, "stale evidence")
    sha = evidence["candidate_sha"]
    require(isinstance(sha, str) and re.fullmatch(r"[0-9a-f]{40}", sha), "invalid SHA")
    require(sha == evidence["main_sha"], "candidate is no longer main HEAD")

    ci = evidence["ci"]
    image = evidence["image"]
    for run, workflow in ((ci, ".github/workflows/ci.yml"), (image, ".github/workflows/image.yml")):
        require(run["repository"] == REPOSITORY and run["workflow"] == workflow, "wrong producer")
        require(run["event"] == "push" and run["branch"] == "main", "not a main push")
        require(run["sha"] == sha, "run tested/built another SHA")
        require(run["status"] == "completed" and run["conclusion"] == "success", "run not successful")
        require(all(positive_int(run[k]) for k in ("id", "attempt", "number")), "invalid run identity")

    ci_identity = {key: ci[key] for key in ("id", "attempt", "number")}
    image_identity = {key: image[key] for key in ("id", "attempt", "number")}
    require(ci_identity == evidence["latest_ci"], "superseded CI run/attempt")
    require(image_identity == evidence["latest_image"], "superseded image run/attempt")
    require(image["ci"] == ci_identity, "image is not bound to this CI attempt")
    require(ci["jobs"] == {"test": "success", "openapi": "success"}, "required CI jobs missing or not successful")

    previous = evidence["previous"]
    require(positive_int(previous["ci_number"]) and ci["number"] > previous["ci_number"], "out-of-order/replayed promotion")
    digest = image["digest"]
    require(isinstance(digest, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", digest), "invalid digest")
    smoke = evidence["smoke"]
    require(smoke == {"sha": sha, "digest": digest, "result": "ready"}, "digest smoke is not ready")
    return f"{IMAGE}@{digest}"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("evidence", help="normalized offline JSON fixture, NOT raw GitHub API data")
    parser.add_argument("--now", type=int, default=None, help="fixture clock (offline tests only)")
    args = parser.parse_args()
    try:
        with open(args.evidence, encoding="utf-8") as source:
            evidence = json.load(source)
        approved = check(evidence, int(time.time()) if args.now is None else args.now)
    except (OSError, ValueError, KeyError, TypeError) as error:
        # Never emit an image reference on failure. Callers must also check exit status.
        print(f"not-ready: {type(error).__name__}: {error}", file=sys.stderr)
        return 1
    print(approved)
    return 0


if __name__ == "__main__":
    sys.exit(main())
