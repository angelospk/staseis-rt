#!/usr/bin/env python3
"""Acceptance tests for the nightly production promotion policy.

These tests use a local fake GitHub API and a fake Docker CLI. They never contact
GitHub, GHCR, a transit provider, or a production host.
"""

import json
import os
import pathlib
import re
import subprocess
import sys
import tempfile
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

ROOT = pathlib.Path(__file__).resolve().parents[2]
SCRIPT = pathlib.Path(__file__).with_name("promote.py")
REPO = "angelospk/staseis-rt"
IMAGE = "ghcr.io/angelospk/athens-transit-rt"
CI_WORKFLOW = ".github/workflows/ci.yml"
PROMOTE_WORKFLOW = ".github/workflows/promote.yml"
PROMOTE_STEP = "Record production promotion"

SHA = "a" * 40
OLD_SHA = "b" * 40
NEWER_SHA = "c" * 40
NEW_SHA = "d" * 40
DIGEST = "sha256:" + "1" * 64
PREVIOUS_DIGEST = "sha256:" + "2" * 64
WRONG_DIGEST = "sha256:" + "9" * 64

FAKE_DOCKER = r'''#!/usr/bin/env python3
import json, os, pathlib, sys

args = sys.argv[1:]
state = pathlib.Path(os.environ["FAKE_DOCKER_STATE"])
with (state / "calls").open("a") as out:
    out.write(" ".join(args) + "\n")
mode = set(filter(None, os.environ.get("MODE", "").split(",")))

if args[:3] == ["buildx", "imagetools", "inspect"]:
    ref = args[3]
    if ref.endswith(":latest"):
        latest = state / "latest_digest"
        if not latest.exists():
            sys.exit(1)
        digest = latest.read_text().strip()
    elif "@sha256:" in ref:
        digest = ref.split("@", 1)[1]
        if "manifest-mismatch" in mode:
            digest = "sha256:" + "8" * 64
    else:
        sys.exit(2)
    if ("verify-fails-once" in mode and ref.endswith(":latest") and
            (state / "created_once").exists() and not (state / "verify_failed").exists()):
        (state / "verify_failed").write_text("1")
        sys.exit(1)
    manifests = [
        {"platform": {"os": "linux", "architecture": "amd64"}},
        {"platform": {"os": "linux", "architecture": "arm64"}},
    ]
    if "missing-arm64" in mode:
        manifests = manifests[:1]
    print(json.dumps({"digest": digest, "manifests": manifests}))
elif args[:3] == ["buildx", "imagetools", "create"]:
    if "create-fails" in mode:
        sys.exit(1)
    target = args[args.index("--tag") + 1]
    source = [arg for arg in args if arg.startswith(os.environ["FAKE_DOCKER_IMAGE"] + "@")][0]
    digest = source.split("@", 1)[1]
    if target.endswith(":latest"):
        first_create = not (state / "mismatch_done").exists()
        if ({"create-mismatch", "restore-fails"} & mode) and first_create:
            digest = "sha256:" + "8" * 64
            (state / "mismatch_done").write_text("1")
        elif "restore-fails" in mode and not first_create:
            sys.exit(1)
        if "verify-fails-once" in mode and not (state / "created_once").exists():
            (state / "created_once").write_text("1")
        (state / "latest_digest").write_text(digest + "\n")
elif args[0] == "pull":
    if "pull-fails" in mode:
        sys.exit(1)
elif args[:2] == ["image", "inspect"]:
    fmt = args[args.index("--format") + 1]
    if "Labels" in fmt:
        print("wrong" if "label-mismatch" in mode else os.environ["FAKE_DOCKER_SHA"])
    elif "Id" in fmt:
        if "id-inspect-fails" in mode:
            sys.exit(1)
        print("sha256:" + "4" * 64)
    else:
        sys.exit(2)
elif args[0] == "run":
    if "smoke-fails" in mode:
        sys.exit(1)
    print("Usage of serve: -listen")
elif args[:2] == ["image", "rm"]:
    pass
else:
    sys.exit(2)
'''


def ci_jobs(test="success", openapi="success", drop=None):
    jobs = [
        {"name": "test", "status": "completed", "conclusion": test, "steps": []},
        {"name": "openapi", "status": "completed", "conclusion": openapi, "steps": []},
    ]
    if drop:
        jobs = [job for job in jobs if job["name"] != drop]
    return {"total_count": len(jobs), "jobs": jobs}


def workflow_run(run_id, number, sha, workflow, event, branch="main", attempt=1,
                 status="completed", conclusion="success", created_at="2026-12-18T00:30:00Z"):
    return {
        "id": run_id,
        "run_number": number,
        "run_attempt": attempt,
        "head_sha": sha,
        "head_branch": branch,
        "event": event,
        "status": status,
        "conclusion": conclusion,
        "path": workflow,
        "created_at": created_at,
        "run_started_at": created_at,
        "repository": {"full_name": REPO},
        "html_url": f"https://github.com/{REPO}/actions/runs/{run_id}",
    }


def promotion_jobs(promoted=True):
    return {
        "total_count": 1,
        "jobs": [{
            "name": "promote",
            "status": "completed",
            "conclusion": "success",
            "steps": [{
                "name": PROMOTE_STEP,
                "status": "completed",
                "conclusion": "success" if promoted else "skipped",
            }],
        }],
    }


class State:
    def __init__(self):
        self.main_sha = SHA
        self.ci_runs = []
        self.promote_runs = []
        self.jobs = {}
        self.compare = {}
        self.requests = []
        self.ci_polls = 0
        self.complete_ci_after = None
        self.advance_main_after = None

    def add_ci_run(self, sha=SHA, *, run_id=100, number=12, attempt=1,
                   status="completed", conclusion="success", event="push",
                   branch="main", path=CI_WORKFLOW, jobs=None,
                   created_at="2026-12-18T00:30:00Z"):
        run = workflow_run(run_id, number, sha, path, event, branch, attempt,
                           status, conclusion, created_at)
        self.ci_runs.append(run)
        self.jobs[(run_id, attempt)] = jobs or ci_jobs()
        return run

    def add_promote_run(self, sha=SHA, *, run_id=200, number=20, event="schedule",
                        attempt=1, conclusion="success", promoted=True,
                        created_at="2026-12-18T01:05:00Z", path=PROMOTE_WORKFLOW):
        run = workflow_run(run_id, number, sha, path, event, "main", attempt,
                           "completed", conclusion, created_at)
        self.promote_runs.append(run)
        self.jobs[(run_id, attempt)] = promotion_jobs(promoted)
        return run


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_json(self, status, data):
        body = json.dumps(data).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        state = self.server.state
        parsed = urlparse(self.path)
        path = parsed.path
        state.requests.append((path, parsed.query))
        query = parse_qs(parsed.query)
        page = int(query.get("page", ["1"])[0])
        per_page = int(query.get("per_page", ["30"])[0])
        start = (page - 1) * per_page
        if path == f"/repos/{REPO}/commits/main":
            return self.send_json(200, {"sha": state.main_sha})
        if path == f"/repos/{REPO}/actions/workflows/ci.yml/runs":
            state.ci_polls += 1
            if state.complete_ci_after is not None and state.ci_polls > state.complete_ci_after:
                for run in state.ci_runs:
                    run["status"] = "completed"
                    run["conclusion"] = "success"
            if state.advance_main_after is not None and state.ci_polls > state.advance_main_after:
                state.main_sha = NEW_SHA
            runs = state.ci_runs[start:start + per_page]
            return self.send_json(200, {"total_count": len(state.ci_runs), "workflow_runs": runs})
        if path == f"/repos/{REPO}/actions/workflows/promote.yml/runs":
            runs = state.promote_runs[start:start + per_page]
            return self.send_json(200, {"total_count": len(state.promote_runs), "workflow_runs": runs})
        match = re.fullmatch(
            rf"/repos/{re.escape(REPO)}/actions/runs/(\d+)/attempts/(\d+)/jobs", path)
        if match:
            key = (int(match.group(1)), int(match.group(2)))
            if key not in state.jobs:
                return self.send_json(404, {"message": "jobs not found"})
            return self.send_json(200, state.jobs[key])
        match = re.fullmatch(
            rf"/repos/{re.escape(REPO)}/compare/([0-9a-f]{{40}})\.\.\.([0-9a-f]{{40}})", path)
        if match:
            key = (match.group(1), match.group(2))
            if key not in state.compare:
                return self.send_json(404, {"message": "compare not found"})
            return self.send_json(200, {"status": state.compare[key]})
        return self.send_json(404, {"message": "not found"})


class FakeGitHub:
    def __init__(self):
        self.state = State()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.state = self.state
        self.thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.thread.start()

    @property
    def url(self):
        return f"http://127.0.0.1:{self.server.server_port}"

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join(timeout=5)


class FakeDocker:
    def __init__(self, sha=SHA, latest=PREVIOUS_DIGEST, mode=""):
        self.temp = tempfile.TemporaryDirectory()
        self.root = pathlib.Path(self.temp.name)
        self.state = self.root / "state"
        self.state.mkdir()
        (self.state / "latest_digest").write_text(latest + "\n")
        self.calls_path = self.state / "calls"
        self.calls_path.write_text("")
        script = self.root / "docker"
        script.write_text(FAKE_DOCKER)
        script.chmod(0o700)
        self.env = {
            "PATH": str(self.root) + os.pathsep + os.environ["PATH"],
            "FAKE_DOCKER_STATE": str(self.state),
            "FAKE_DOCKER_SHA": sha,
            "FAKE_DOCKER_IMAGE": IMAGE,
            "MODE": mode,
        }

    @property
    def latest_digest(self):
        return (self.state / "latest_digest").read_text().strip()

    @property
    def calls(self):
        return self.calls_path.read_text().splitlines()

    def close(self):
        self.temp.cleanup()


class PromoteTestBase(unittest.TestCase):
    def setUp(self):
        self.gh = FakeGitHub()
        self.addCleanup(self.gh.close)
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = pathlib.Path(self.temp.name)
        self.output = self.root / "output"
        self.action_output = self.root / "action_output"
        self.summary = self.root / "summary"
        self.output.write_text("")
        self.action_output.write_text("")
        self.summary.write_text("")

    def base_env(self, *, event="schedule", ref="refs/heads/main",
                 input_sha="", input_reason="", input_emergency="", docker=None):
        env = dict(os.environ)
        env.pop("GH_TOKEN", None)
        env.update({
            "GITHUB_API_URL": self.gh.url,
            "GH_TOKEN": "test-token",
            "GITHUB_REPOSITORY": REPO,
            "GITHUB_EVENT_NAME": event,
            "GITHUB_REF": ref,
            "PROMOTE_INPUT_SHA": input_sha,
            "PROMOTE_INPUT_REASON": input_reason,
            "PROMOTE_INPUT_EMERGENCY": input_emergency,
            "GITHUB_STEP_SUMMARY": str(self.summary),
            "PROMOTE_CI_WAIT_SECONDS": "0",
            "PROMOTE_CI_POLL_INTERVAL_SECONDS": "0",
        })
        if docker:
            env.update(docker.env)
        return env

    def run_plan(self, now, *, event="schedule", ref="refs/heads/main",
                 input_sha="", input_reason="", input_emergency="outage", docker=None, check=True):
        self.output.write_text("")
        self.summary.write_text("")
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), "plan", "--now", now, "--output", str(self.output)],
            env=self.base_env(event=event, ref=ref, input_sha=input_sha,
                              input_reason=input_reason, input_emergency=input_emergency, docker=docker),
            text=True, capture_output=True)
        if check and proc.returncode != 0:
            self.fail(f"plan failed rc={proc.returncode}\nstdout:\n{proc.stdout}\nstderr:\n{proc.stderr}")
        return proc, parse_output(self.output)

    def run_smoke(self, sha=SHA, digest=DIGEST, docker=None):
        docker = docker or FakeDocker(sha=sha)
        self.addCleanup(docker.close)
        return subprocess.run(
            [sys.executable, str(SCRIPT), "smoke", "--sha", sha, "--digest", digest],
            env=self.base_env(docker=docker), text=True, capture_output=True)

    def run_promote(self, now, *, sha=SHA, digest=DIGEST, ci_run_id=100,
                    ci_attempt=1, ci_number=12, event="schedule",
                    ref="refs/heads/main", input_reason="", input_emergency="outage", docker=None):
        docker = docker or FakeDocker(sha=sha)
        self.addCleanup(docker.close)
        self.action_output.write_text("")
        env = self.base_env(event=event, ref=ref, input_reason=input_reason,
                            input_emergency=input_emergency, docker=docker)
        env["GITHUB_OUTPUT"] = str(self.action_output)
        return subprocess.run(
            [sys.executable, str(SCRIPT), "promote", "--now", now,
             "--sha", sha, "--digest", digest, "--ci-run-id", str(ci_run_id),
             "--ci-attempt", str(ci_attempt), "--ci-number", str(ci_number)],
            env=env, text=True, capture_output=True)


def parse_output(path):
    result = {}
    for line in path.read_text().splitlines():
        if "=" in line:
            key, value = line.split("=", 1)
            result[key] = value
    return result


class WindowAndScheduleTest(PromoteTestBase):
    def setUp(self):
        super().setUp()
        self.gh.state.add_ci_run(sha=SHA)

    def test_winter_cron_only_runs_in_athens_0300_hour(self):
        _, out = self.run_plan("2026-12-18T00:07:00Z")
        self.assertEqual(out.get("action"), "skip")
        self.assertIn("02:07", self.summary.read_text())

        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "build")
        self.assertEqual(out.get("sha"), SHA)
        self.assertEqual(out.get("tags"), f"{IMAGE}:sha-{SHA[:7]}")
        self.assertEqual(out.get("ci_run_id"), "100")
        self.assertEqual(out.get("ci_attempt"), "1")
        self.assertEqual(out.get("ci_number"), "12")

    def test_summer_cron_only_runs_in_athens_0300_hour(self):
        _, out = self.run_plan("2026-07-15T00:07:00Z")
        self.assertEqual(out.get("action"), "build")

        _, out = self.run_plan("2026-07-15T01:07:00Z")
        self.assertEqual(out.get("action"), "skip")
        self.assertIn("04:07", self.summary.read_text())

    def test_spring_forward_misses_the_window_and_reports_it(self):
        for now, local in (("2026-03-29T00:07:00Z", "02:07"),
                           ("2026-03-29T01:07:00Z", "04:07")):
            with self.subTest(now=now):
                proc, out = self.run_plan(now)
                self.assertEqual(proc.returncode, 0)
                self.assertEqual(out.get("action"), "skip")
                self.assertIn(local, self.summary.read_text())
                self.assertIn("03:00-04:00", self.summary.read_text())

    def test_fall_back_runs_twice_but_only_one_scheduled_promotion_succeeds(self):
        _, out = self.run_plan("2026-10-25T00:07:00Z")
        self.assertEqual(out.get("action"), "build")
        self.gh.state.add_promote_run(
            sha=SHA, run_id=300, number=30, event="schedule",
            created_at="2026-10-25T00:12:00Z", promoted=True)

        _, out = self.run_plan("2026-10-25T01:07:00Z")
        self.assertEqual(out.get("action"), "skip")
        self.assertIn("already", self.summary.read_text().lower())

    def test_earlier_successful_skip_run_does_not_count_as_promotion(self):
        self.gh.state.add_promote_run(
            sha=SHA, run_id=301, number=31, event="schedule",
            created_at="2026-12-18T00:07:00Z", promoted=False)
        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "build")

    def test_prior_scheduled_promotion_same_athens_date_suppresses_second_run(self):
        self.gh.state.add_promote_run(
            sha=OLD_SHA, run_id=302, number=32, event="schedule",
            created_at="2026-12-18T01:05:00Z", promoted=True)
        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "skip")

    def test_same_sha_already_promoted_skips_without_rebuild(self):
        self.gh.state.add_promote_run(
            sha=SHA, run_id=303, number=33, event="schedule",
            created_at="2026-12-17T01:05:00Z", promoted=True)
        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "skip")
        self.assertIn("already", self.summary.read_text().lower())

    def test_older_promotion_beyond_first_api_page_still_skips_same_sha(self):
        for i in range(110):
            self.gh.state.add_promote_run(
                sha=SHA, run_id=1000 + i, number=100 + i, event="schedule",
                created_at="2026-12-15T00:07:00Z", promoted=False)
        self.gh.state.add_promote_run(
            sha=SHA, run_id=999, number=99, event="schedule",
            created_at="2026-10-01T01:05:00Z", promoted=True)
        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "skip")
        self.assertIn("already", self.summary.read_text().lower())


class PlanPolicyTest(PromoteTestBase):
    def test_in_progress_ci_is_rechecked_until_success(self):
        self.gh.state.add_ci_run(sha=SHA, status="in_progress", conclusion=None)
        self.gh.state.complete_ci_after = 1
        env = self.base_env()
        env["PROMOTE_CI_WAIT_SECONDS"] = "1"
        env["PROMOTE_CI_POLL_INTERVAL_SECONDS"] = "0"
        self.output.write_text("")
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), "plan", "--now", "2026-12-18T01:07:00Z",
             "--output", str(self.output)], env=env, text=True, capture_output=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(parse_output(self.output).get("action"), "build")
        self.assertEqual(self.gh.state.ci_polls, 2)

    def test_main_advance_during_ci_wait_is_rejected(self):
        self.gh.state.add_ci_run(sha=SHA, status="in_progress", conclusion=None)
        self.gh.state.complete_ci_after = 1
        self.gh.state.advance_main_after = 1
        env = self.base_env()
        env["PROMOTE_CI_WAIT_SECONDS"] = "1"
        env["PROMOTE_CI_POLL_INTERVAL_SECONDS"] = "0"
        proc = subprocess.run(
            [sys.executable, str(SCRIPT), "plan", "--now", "2026-12-18T01:07:00Z",
             "--output", str(self.output)], env=env, text=True, capture_output=True)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("changed while waiting", proc.stderr)

    def test_missing_failed_or_in_progress_ci_rejects(self):
        for label, kwargs in (
            ("failed", dict(conclusion="failure")),
            ("cancelled", dict(conclusion="cancelled")),
            ("running", dict(status="in_progress", conclusion=None)),
            ("skipped", dict(conclusion="skipped")),
        ):
            with self.subTest(label=label):
                self.setUp()
                self.gh.state.add_ci_run(sha=SHA, **kwargs)
                proc, out = self.run_plan("2026-12-18T01:07:00Z", check=False)
                self.assertNotEqual(proc.returncode, 0)
                self.assertNotEqual(out.get("action"), "build")

    def test_missing_required_job_rejects(self):
        self.gh.state.ci_runs.clear()
        self.gh.state.jobs.clear()
        self.gh.state.add_ci_run(sha=SHA, jobs=ci_jobs(drop="openapi"))
        proc, _ = self.run_plan("2026-12-18T01:07:00Z", check=False)
        self.assertNotEqual(proc.returncode, 0)

    def test_failed_required_job_and_failed_newer_run_reject(self):
        self.gh.state.add_ci_run(sha=SHA, jobs=ci_jobs(test="failure"))
        proc, _ = self.run_plan("2026-12-18T01:07:00Z", check=False)
        self.assertNotEqual(proc.returncode, 0)

        self.setUp()
        self.gh.state.add_ci_run(sha=SHA, run_id=99, number=11)
        self.gh.state.add_ci_run(sha=SHA, run_id=101, number=13, conclusion="failure")
        proc, _ = self.run_plan("2026-12-18T01:07:00Z", check=False)
        self.assertNotEqual(proc.returncode, 0)

    def test_ci_for_other_sha_or_wrong_branch_or_event_rejects(self):
        for kwargs in (
            dict(sha=OLD_SHA),
            dict(branch="feature"),
            dict(event="workflow_dispatch"),
            dict(path=".github/workflows/other.yml"),
        ):
            with self.subTest(kwargs=kwargs):
                self.setUp()
                self.gh.state.add_ci_run(**kwargs)
                proc, _ = self.run_plan("2026-12-18T01:07:00Z", check=False)
                self.assertNotEqual(proc.returncode, 0)

    def test_manual_requires_current_main_sha_reason_and_main_ref(self):
        self.gh.state.add_ci_run(sha=SHA)
        proc, out = self.run_plan(
            "2026-12-18T12:00:00Z", event="workflow_dispatch",
            input_sha=SHA, input_reason="outage fix")
        self.assertEqual(proc.returncode, 0)
        self.assertEqual(out.get("action"), "build")

        for kwargs in (
            dict(input_sha="", input_reason="outage fix"),
            dict(input_sha="not-a-sha", input_reason="outage fix"),
            dict(input_sha=OLD_SHA, input_reason="old sha"),
            dict(input_sha=SHA, input_reason="   "),
            dict(input_sha=SHA, input_reason="test run", input_emergency="test"),
            dict(input_sha=SHA, input_reason="outage fix", ref="refs/heads/feature"),
        ):
            with self.subTest(kwargs=kwargs):
                proc, _ = self.run_plan(
                    "2026-12-18T12:00:00Z", event="workflow_dispatch", check=False, **kwargs)
                self.assertNotEqual(proc.returncode, 0)

    def test_manual_does_not_bypass_failing_ci(self):
        self.gh.state.add_ci_run(sha=SHA, conclusion="failure")
        proc, _ = self.run_plan(
            "2026-12-18T12:00:00Z", event="workflow_dispatch",
            input_sha=SHA, input_reason="hotfix", check=False)
        self.assertNotEqual(proc.returncode, 0)

    def test_stale_or_diverged_candidate_rejects(self):
        self.gh.state.add_ci_run(sha=SHA)
        self.gh.state.add_promote_run(sha=NEWER_SHA, run_id=310, number=40,
                                      created_at="2026-12-17T01:05:00Z", promoted=True)
        self.gh.state.compare[(NEWER_SHA, SHA)] = "behind"
        proc, _ = self.run_plan("2026-12-18T01:07:00Z", check=False)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("stale", (proc.stdout + proc.stderr).lower())

    def test_candidate_ahead_of_previous_promotion_builds(self):
        self.gh.state.add_ci_run(sha=SHA)
        self.gh.state.add_promote_run(sha=OLD_SHA, run_id=311, number=41,
                                      created_at="2026-12-17T01:05:00Z", promoted=True)
        self.gh.state.compare[(OLD_SHA, SHA)] = "ahead"
        _, out = self.run_plan("2026-12-18T01:07:00Z")
        self.assertEqual(out.get("action"), "build")


class SmokeTest(PromoteTestBase):
    def test_smoke_checks_platforms_label_digest_and_cleans_up(self):
        docker = FakeDocker(mode="")
        proc = self.run_smoke(docker=docker)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        calls = "\n".join(docker.calls)
        self.assertIn(f"buildx imagetools inspect {IMAGE}@{DIGEST}", calls)
        self.assertIn(f"pull {IMAGE}@{DIGEST}", calls)
        self.assertIn(f"--network none", calls)
        self.assertIn(f"{IMAGE}@{DIGEST} serve -h", calls)
        self.assertIn("image rm sha256:" + "4" * 64, calls)
        self.assertNotIn("latest", calls)

    def test_missing_architecture_or_digest_mismatch_rejects_before_pull(self):
        for mode in ("missing-arm64", "manifest-mismatch"):
            with self.subTest(mode=mode):
                docker = FakeDocker(mode=mode)
                proc = self.run_smoke(docker=docker)
                self.assertNotEqual(proc.returncode, 0)
                calls = "\n".join(docker.calls)
                self.assertNotIn("pull ", calls)
                self.assertNotIn(" run ", calls)

    def test_pull_failure_rejects_and_attempts_reference_cleanup(self):
        docker = FakeDocker(mode="pull-fails")
        proc = self.run_smoke(docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        calls = "\n".join(docker.calls)
        self.assertIn(f"image rm {IMAGE}@{DIGEST}", calls)
        self.assertNotIn(" run ", calls)

    def test_smoke_or_label_failure_rejects_and_removes_image(self):
        for mode in ("smoke-fails", "label-mismatch"):
            with self.subTest(mode=mode):
                docker = FakeDocker(mode=mode)
                proc = self.run_smoke(docker=docker)
                self.assertNotEqual(proc.returncode, 0)
                self.assertIn("image rm sha256:" + "4" * 64, "\n".join(docker.calls))

    def test_pull_then_id_inspect_failure_removes_image_by_reference(self):
        docker = FakeDocker(mode="id-inspect-fails")
        proc = self.run_smoke(docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        calls = "\n".join(docker.calls)
        self.assertIn(f"image rm {IMAGE}@{DIGEST}", calls)
        self.assertNotIn(" run ", calls)


class PromoteFinalTest(PromoteTestBase):
    def setUp(self):
        super().setUp()
        self.gh.state.add_ci_run(sha=SHA)

    def test_promotes_exact_tested_digest_and_verifies_latest(self):
        docker = FakeDocker()
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        create = f"buildx imagetools create --tag {IMAGE}:latest {IMAGE}@{DIGEST}"
        self.assertIn(create, docker.calls)
        self.assertEqual(docker.latest_digest, DIGEST)

    def test_unchanged_latest_digest_does_not_write(self):
        docker = FakeDocker(latest=DIGEST)
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))
        self.assertEqual(parse_output(self.action_output).get("action"), "skip")

    def test_create_with_wrong_digest_restores_previous_and_fails(self):
        docker = FakeDocker(mode="create-mismatch")
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        calls = "\n".join(docker.calls)
        self.assertIn(f"buildx imagetools create --tag {IMAGE}:latest {IMAGE}@{DIGEST}", calls)
        self.assertIn(f"buildx imagetools create --tag {IMAGE}:latest {IMAGE}@{PREVIOUS_DIGEST}", calls)
        self.assertEqual(docker.latest_digest, PREVIOUS_DIGEST)
        self.assertEqual(parse_output(self.action_output).get("action"), None)

    def test_post_create_inspect_failure_restores_previous_and_fails(self):
        docker = FakeDocker(mode="verify-fails-once")
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        calls = "\n".join(docker.calls)
        self.assertIn(f"buildx imagetools create --tag {IMAGE}:latest {IMAGE}@{PREVIOUS_DIGEST}", calls)
        self.assertEqual(docker.latest_digest, PREVIOUS_DIGEST)
        self.assertEqual(parse_output(self.action_output).get("action"), None)

    def test_failed_restore_reports_failure_and_no_promote_action(self):
        docker = FakeDocker(mode="restore-fails")
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertIn("restore failed", (proc.stdout + proc.stderr).lower())
        self.assertEqual(parse_output(self.action_output).get("action"), None)

    def test_promote_action_output_only_after_registry_write(self):
        docker = FakeDocker()
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(parse_output(self.action_output).get("action"), "promote")

    def test_main_change_during_build_prevents_publication(self):
        docker = FakeDocker()
        self.gh.state.main_sha = NEW_SHA
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))

    def test_ci_attempt_change_or_failure_during_build_prevents_publication(self):
        docker = FakeDocker()
        self.gh.state.ci_runs.clear()
        self.gh.state.add_ci_run(sha=SHA, attempt=2)
        proc = self.run_promote("2026-12-18T01:10:00Z", ci_attempt=1, docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))

        self.setUp()
        self.gh.state.ci_runs.clear()
        self.gh.state.add_ci_run(sha=SHA, jobs=ci_jobs(openapi="failure"))
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))

    def test_window_closed_during_build_prevents_scheduled_publication(self):
        docker = FakeDocker()
        proc = self.run_promote("2026-12-18T02:00:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))

    def test_manual_hotfix_bypasses_window_with_reason(self):
        docker = FakeDocker()
        proc = self.run_promote(
            "2026-12-18T12:00:00Z", event="workflow_dispatch",
            input_reason="outage fix", docker=docker)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn(f"buildx imagetools create --tag {IMAGE}:latest {IMAGE}@{DIGEST}",
                      docker.calls)

    def test_manual_hotfix_without_reason_or_with_non_main_ref_prevents_publication(self):
        for kwargs in (
            dict(event="workflow_dispatch", input_reason=""),
            dict(event="workflow_dispatch", input_reason="x", ref="refs/heads/feature"),
        ):
            with self.subTest(kwargs=kwargs):
                docker = FakeDocker()
                proc = self.run_promote(
                    "2026-12-18T12:00:00Z", docker=docker, **kwargs)
                self.assertNotEqual(proc.returncode, 0)
                self.assertFalse(any("imagetools create" in call for call in docker.calls))

    def test_second_scheduled_promotion_same_day_prevents_publication(self):
        docker = FakeDocker()
        self.gh.state.add_promote_run(
            sha=OLD_SHA, run_id=330, number=60, event="schedule",
            created_at="2026-12-18T01:05:00Z", promoted=True)
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))

    def test_stale_release_prevents_publication(self):
        docker = FakeDocker()
        self.gh.state.add_promote_run(sha=NEWER_SHA, run_id=320, number=50,
                                      created_at="2026-12-17T01:05:00Z", promoted=True)
        self.gh.state.compare[(NEWER_SHA, SHA)] = "diverged"
        proc = self.run_promote("2026-12-18T01:10:00Z", docker=docker)
        self.assertNotEqual(proc.returncode, 0)
        self.assertFalse(any("imagetools create" in call for call in docker.calls))


class WorkflowContractTest(unittest.TestCase):
    def test_image_workflows_never_publish_latest_and_use_reusable_build(self):
        image = (ROOT / ".github/workflows/image.yml").read_text()
        build = (ROOT / ".github/workflows/build-image.yml").read_text()
        self.assertNotIn("type=raw,value=latest", image)
        self.assertNotIn("type=semver", image)
        self.assertNotIn("docker/build-push-action", image)
        self.assertIn("./.github/workflows/build-image.yml", image)
        self.assertNotIn("branches: [main]", image)
        self.assertIn("workflow_call", build)
        self.assertIn("ref: ${{ inputs.sha }}", build)
        self.assertIn("REVISION=${{ inputs.sha }}", build)
        self.assertIn("linux/amd64,linux/arm64", build)
        self.assertIn("digest", build)

    def test_promote_workflow_owns_latest_with_window_serialization_and_rechecks(self):
        promote = (ROOT / ".github/workflows/promote.yml").read_text()
        self.assertRegex(promote, r"7 0,1 \* \* \*")
        self.assertIn("workflow_dispatch", promote)
        self.assertIn("cancel-in-progress: false", promote)
        self.assertIn("./.github/workflows/build-image.yml", promote)
        self.assertIn("id: promote", promote)
        self.assertIn(PROMOTE_STEP, promote)
        self.assertIn("steps.promote.outputs.action == 'promote'", promote)
        self.assertIn("promote.py promote", promote)
        self.assertIn("actions: read", promote)
        self.assertIn("packages: write", promote)
        self.assertNotIn("pull_request_target", promote)

    def test_ci_checkouts_drop_persisted_credentials(self):
        ci = (ROOT / ".github/workflows/ci.yml").read_text()
        checkouts = re.findall(r"^( *)- uses: actions/checkout@[^\n]+\n((?:\1  .*\n)*)", ci, re.M)
        self.assertGreaterEqual(len(checkouts), 3)
        for _, block in checkouts:
            self.assertIn("persist-credentials: false", block)


if __name__ == "__main__":
    unittest.main()
