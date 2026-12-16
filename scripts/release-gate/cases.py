#!/usr/bin/env python3
"""Generate rejection fixtures for the existing deploy entry-point harness."""

import copy
import json
import pathlib
import sys

root = pathlib.Path(__file__).parent
ready = json.loads((root / "fixtures/ready.json").read_text())
output = pathlib.Path(sys.argv[1])
output.mkdir()
cases = {
    "other-green-sha": {"ci.sha": "1" * 40},
    "image-other-sha": {"image.sha": "1" * 40},
    "old-head": {"main_sha": "3" * 40},
    "ci-running": {"ci.status": "in_progress", "ci.conclusion": None},
    "ci-failing": {"ci.conclusion": "failure"},
    "ci-cancelled": {"ci.conclusion": "cancelled"},
    "ci-skipped": {"ci.conclusion": "skipped"},
    "ci-neutral": {"ci.conclusion": "neutral"},
    "ci-job-failing": {"ci.jobs.test": "failure"},
    "ci-job-skipped": {"ci.jobs.openapi": "skipped"},
    "ci-job-missing": {"ci.jobs": {"test": "success"}},
    "ci-old-run": {"latest_ci.id": 103},
    "ci-old-attempt": {"latest_ci.attempt": 2},
    "image-failing": {"image.conclusion": "failure"},
    "image-cancelled": {"image.conclusion": "cancelled"},
    "image-running": {"image.status": "in_progress"},
    "image-old-run": {"latest_image.id": 203},
    "image-old-attempt": {"latest_image.attempt": 2},
    "image-unbound-ci": {"image.ci.id": 101},
    "image-unbound-attempt": {"image.ci.attempt": 2},
    "wrong-repo": {"ci.repository": "someone/fork"},
    "wrong-workflow": {"ci.workflow": ".github/workflows/other.yml"},
    "pr-run": {"ci.event": "pull_request"},
    "tag-image": {"image.branch": "v1.0"},
    "manual-image": {"image.event": "workflow_dispatch"},
    "out-of-order": {"previous.ci_number": 13},
    "replay": {"previous.ci_number": 12},
    "digest-mismatch": {"smoke.digest": "sha256:" + "3" * 64},
    "digest-mutable-tag": {"image.digest": "latest"},
    "smoke-other-sha": {"smoke.sha": "1" * 40},
    "smoke-not-ready": {"smoke.result": "not-ready"},
    "stale-snapshot": {"captured_at": 1799999699},
    "future-snapshot": {"captured_at": 1800000001},
    "invalid-run-id": {"ci.id": True},
}
for name, changes in cases.items():
    evidence = copy.deepcopy(ready)
    for path, value in changes.items():
        parts = path.split(".")
        node = evidence
        for key in parts[:-1]:
            node = node[key]
        node[parts[-1]] = value
    (output / f"{name}.json").write_text(json.dumps(evidence))
for name, evidence in (("malformed", "{"), ("missing", "{}"), ("null", "null")):
    (output / f"{name}.json").write_text(evidence)
