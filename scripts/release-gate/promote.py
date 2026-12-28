#!/usr/bin/env python3
"""Nightly production promotion gate.

`plan` checks the Athens release window, current main, CI evidence, and release
ordering. `smoke` verifies and runs the exact pushed digest. `promote` rechecks
the same evidence inside the serialized promotion job, then moves `:latest` to
the tested digest without rebuilding it.

The script never contacts a transit provider. Only the promotion job may move
`:latest`.
"""

import argparse
import datetime
import json
import os
import re
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import zoneinfo


REPOSITORY = "angelospk/staseis-rt"
IMAGE = "ghcr.io/angelospk/athens-transit-rt"
CI_WORKFLOW = ".github/workflows/ci.yml"
PROMOTE_WORKFLOW = ".github/workflows/promote.yml"
PROMOTE_STEP_NAME = "Record production promotion"
REQUIRED_JOBS = ("test", "openapi")
ATHENS = zoneinfo.ZoneInfo("Europe/Athens")
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
DIGEST_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
LOCAL_IMAGE_ID_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
CI_WAIT_SECONDS = float(os.environ.get("PROMOTE_CI_WAIT_SECONDS", "300"))
CI_POLL_INTERVAL_SECONDS = float(os.environ.get("PROMOTE_CI_POLL_INTERVAL_SECONDS", "5"))


class PolicyError(RuntimeError):
    pass


class DockerError(RuntimeError):
    pass


def require(condition, message):
    if not condition:
        raise PolicyError(message)


def positive_int(value):
    return type(value) is int and value > 0


def validate_sha(value, label="SHA"):
    require(isinstance(value, str) and SHA_RE.fullmatch(value), f"invalid {label}")
    return value


def validate_digest(value, label="digest"):
    require(isinstance(value, str) and DIGEST_RE.fullmatch(value), f"invalid {label}")
    return value


def parse_time(value):
    require(isinstance(value, str) and value.strip(), "missing timestamp")
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        parsed = datetime.datetime.fromisoformat(text)
    except ValueError as error:
        raise PolicyError("invalid timestamp") from error
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=datetime.timezone.utc)
    return parsed.astimezone(datetime.timezone.utc)


def now_utc(value):
    if value is None:
        return datetime.datetime.now(datetime.timezone.utc)
    return parse_time(value)


def release_window_open(now):
    local = now.astimezone(ATHENS)
    return local.hour == 3, local


def format_local(local):
    return local.strftime("%Y-%m-%d %H:%M %Z")


class GitHub:
    def __init__(self, base_url, token, repository):
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.repository = repository

    def get(self, path, params=None):
        url = self.base_url + path
        if params:
            url += "?" + urllib.parse.urlencode(params)
        request = urllib.request.Request(url, headers={
            "Accept": "application/vnd.github+json",
            "Authorization": f"Bearer {self.token}",
            "User-Agent": "athens-transit-promote",
            "X-GitHub-Api-Version": "2022-11-28",
        })
        try:
            with urllib.request.urlopen(request, timeout=30) as response:
                body = response.read()
        except urllib.error.HTTPError as error:
            raise PolicyError(f"GitHub API HTTP {error.code} for {path}") from error
        except (urllib.error.URLError, TimeoutError, OSError) as error:
            raise PolicyError(f"GitHub API unavailable for {path}: {error}") from error
        try:
            return json.loads(body)
        except (UnicodeDecodeError, json.JSONDecodeError) as error:
            raise PolicyError(f"GitHub API returned invalid JSON for {path}") from error


def github_from_env():
    repository = os.environ.get("GITHUB_REPOSITORY", REPOSITORY)
    require(repository == REPOSITORY, "wrong repository")
    token = os.environ.get("GH_TOKEN", "")
    require(bool(token), "missing GH_TOKEN")
    base_url = os.environ.get("GITHUB_API_URL", "https://api.github.com")
    return GitHub(base_url, token, repository)


def fetch_main_sha(gh):
    data = gh.get(f"/repos/{gh.repository}/commits/main")
    require(isinstance(data, dict), "invalid main commit response")
    return validate_sha(data.get("sha"), "main SHA")


def fetch_jobs(gh, run_id, attempt):
    require(positive_int(run_id) and positive_int(attempt), "invalid run identity")
    jobs = []
    page = 1
    while True:
        data = gh.get(
            f"/repos/{gh.repository}/actions/runs/{run_id}/attempts/{attempt}/jobs",
            {"per_page": 100, "page": page},
        )
        require(isinstance(data, dict) and isinstance(data.get("jobs"), list),
                "invalid jobs response")
        jobs.extend(data["jobs"])
        total = data.get("total_count")
        require(type(total) is int and total >= 0, "invalid jobs total")
        if len(jobs) >= total or not data["jobs"]:
            break
        page += 1
        require(page <= 10, "too many job pages")
    return jobs


def validate_workflow_run(run, gh, workflow, event, branch, sha=None):
    require(isinstance(run, dict), "invalid workflow run")
    repository = run.get("repository")
    require(isinstance(repository, dict) and repository.get("full_name") == gh.repository,
            "wrong workflow run repository")
    require(run.get("path") == workflow, "wrong workflow producer")
    require(run.get("event") == event, "wrong workflow event")
    require(run.get("head_branch") == branch, "wrong workflow branch")
    if sha is not None:
        require(run.get("head_sha") == sha, "workflow run tested/built another SHA")
    else:
        validate_sha(run.get("head_sha"), "workflow run SHA")
    require(positive_int(run.get("id")) and positive_int(run.get("run_attempt")) and
            positive_int(run.get("run_number")), "invalid workflow run identity")
    require(run.get("status") == "completed" and run.get("conclusion") == "success",
            "workflow run is not completed/success")
    return run


def fetch_ci(gh, sha, *, wait=True):
    deadline = time.monotonic() + (CI_WAIT_SECONDS if wait else 0)
    while True:
        data = gh.get(
            f"/repos/{gh.repository}/actions/workflows/ci.yml/runs",
            {"head_sha": sha, "branch": "main", "event": "push", "per_page": 100},
        )
        require(isinstance(data, dict) and isinstance(data.get("workflow_runs"), list),
                "invalid CI runs response")
        runs = [run for run in data["workflow_runs"]
                if isinstance(run, dict) and run.get("path") == CI_WORKFLOW]
        require(runs, f"no ci.yml run found for {sha}")
        latest = max(runs, key=lambda run: (
            run.get("run_number") if type(run.get("run_number")) is int else -1,
            run.get("id") if type(run.get("id")) is int else -1,
        ))
        if latest.get("status") == "completed":
            validate_workflow_run(latest, gh, CI_WORKFLOW, "push", "main", sha)
            jobs = fetch_jobs(gh, latest["id"], latest["run_attempt"])
            results = {}
            for job in jobs:
                if not isinstance(job, dict):
                    raise PolicyError("invalid CI job")
                name = job.get("name")
                if name not in REQUIRED_JOBS:
                    continue
                if job.get("run_attempt") is not None:
                    require(job.get("run_attempt") == latest["run_attempt"],
                            "CI job belongs to another attempt")
                require(job.get("status") == "completed" and
                        job.get("conclusion") == "success",
                        f"required CI job {name} did not succeed")
                results[name] = "success"
            missing = [name for name in REQUIRED_JOBS if name not in results]
            require(not missing, f"required CI job missing: {', '.join(missing)}")
            return {
                "id": latest["id"],
                "attempt": latest["run_attempt"],
                "number": latest["run_number"],
                "sha": sha,
                "jobs": results,
            }
        if time.monotonic() >= deadline:
            validate_workflow_run(latest, gh, CI_WORKFLOW, "push", "main", sha)
        time.sleep(CI_POLL_INTERVAL_SECONDS)


def list_promote_runs(gh):
    runs = []
    seen = set()
    fetched = 0
    page = 1
    while True:
        data = gh.get(
            f"/repos/{gh.repository}/actions/workflows/promote.yml/runs",
            {"branch": "main", "per_page": 100, "page": page},
        )
        require(isinstance(data, dict) and isinstance(data.get("workflow_runs"), list),
                "invalid promote runs response")
        total = data.get("total_count")
        require(type(total) is int and total >= 0, "invalid promote runs total")
        page_items = data["workflow_runs"]
        fetched += len(page_items)
        for run in page_items:
            if not isinstance(run, dict):
                raise PolicyError("invalid promote workflow run")
            if run.get("path") != PROMOTE_WORKFLOW:
                continue
            if run.get("event") not in ("schedule", "workflow_dispatch"):
                continue
            if run.get("head_branch") != "main":
                continue
            if run.get("status") != "completed" or run.get("conclusion") != "success":
                continue
            validate_workflow_run(run, gh, PROMOTE_WORKFLOW, run.get("event"), "main")
            if run["id"] in seen:
                continue
            seen.add(run["id"])
            run = dict(run)
            run["_time"] = parse_time(run.get("run_started_at") or run.get("created_at"))
            runs.append(run)
        if fetched >= total or len(page_items) < 100:
            break
        require(page < 100, "too many promote workflow run pages")
        page += 1
    runs.sort(key=lambda run: (run["_time"], run["run_number"], run["id"]), reverse=True)
    return runs


def promotion_step_succeeded(gh, run, cache):
    key = (run["id"], run["run_attempt"])
    if key in cache:
        return cache[key]
    jobs = fetch_jobs(gh, key[0], key[1])
    succeeded = False
    for job in jobs:
        if not isinstance(job, dict):
            raise PolicyError("invalid promote job")
        if job.get("status") != "completed" or job.get("conclusion") != "success":
            continue
        for step in job.get("steps") or []:
            if (isinstance(step, dict) and step.get("name") == PROMOTE_STEP_NAME and
                    step.get("status") == "completed" and step.get("conclusion") == "success"):
                succeeded = True
                break
        if succeeded:
            break
    cache[key] = succeeded
    return succeeded


def scheduled_promotion_today(runs, local, gh, cache):
    today = local.date()
    for run in runs:
        if run.get("event") != "schedule":
            continue
        if run["_time"].astimezone(ATHENS).date() != today:
            continue
        if promotion_step_succeeded(gh, run, cache):
            return run
    return None


def latest_promotion(runs, gh, cache):
    for run in runs:
        if promotion_step_succeeded(gh, run, cache):
            return run
    return None


def compare_status(gh, base, head):
    validate_sha(base, "previous promotion SHA")
    validate_sha(head, "candidate SHA")
    data = gh.get(f"/repos/{gh.repository}/compare/{base}...{head}")
    require(isinstance(data, dict) and isinstance(data.get("status"), str),
            "invalid compare response")
    return data["status"]


def ensure_candidate_newer(gh, previous, sha):
    if previous is None:
        return
    previous_sha = validate_sha(previous.get("head_sha"), "previous promotion SHA")
    if previous_sha == sha:
        return
    status = compare_status(gh, previous_sha, sha)
    require(status == "ahead",
            f"stale release: candidate {sha[:12]} is not ahead of previous promotion "
            f"{previous_sha[:12]} (compare status {status})")


def docker_run(args, timeout=600):
    try:
        result = subprocess.run(
            ["docker", *args], check=True, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, text=True, timeout=timeout,
        )
    except (OSError, subprocess.SubprocessError) as error:
        output = ""
        if isinstance(error, subprocess.CalledProcessError) and error.stdout:
            output = f": {error.stdout.strip()[:500]}"
        raise DockerError(f"docker {args[0]} failed: {type(error).__name__}{output}") from error
    return result.stdout


def inspect_manifest(reference):
    output = docker_run(["buildx", "imagetools", "inspect", reference,
                         "--format", "{{json .Manifest}}"])
    try:
        manifest = json.loads(output)
    except json.JSONDecodeError as error:
        raise DockerError("invalid imagetools manifest JSON") from error
    require(isinstance(manifest, dict), "invalid imagetools manifest")
    digest = validate_digest(manifest.get("digest"), "manifest digest")
    platforms = set()
    for entry in manifest.get("manifests") or []:
        if not isinstance(entry, dict):
            continue
        platform = entry.get("platform")
        if not isinstance(platform, dict):
            continue
        os_name = platform.get("os")
        arch = platform.get("architecture")
        if (isinstance(os_name, str) and isinstance(arch, str) and
                os_name not in ("", "unknown") and arch not in ("", "unknown")):
            platforms.add(f"{os_name}/{arch}")
    return digest, platforms


def smoke_digest(sha, digest):
    validate_sha(sha)
    validate_digest(digest)
    reference = f"{IMAGE}@{digest}"
    manifest_digest, platforms = inspect_manifest(reference)
    require(manifest_digest == digest,
            f"manifest digest {manifest_digest} does not match tested digest {digest}")
    required = {"linux/amd64", "linux/arm64"}
    missing = sorted(required - platforms)
    require(not missing, f"image is missing platforms: {', '.join(missing)}")
    cleanup_needed = False
    image_id = ""
    primary_error = None
    try:
        cleanup_needed = True
        docker_run(["pull", reference], timeout=600)
        image_id = docker_run(["image", "inspect", "--format", "{{.Id}}", reference]).strip()
        require(bool(LOCAL_IMAGE_ID_RE.fullmatch(image_id)), "invalid pulled local image ID")
        label = docker_run([
            "image", "inspect", "--format",
            '{{index .Config.Labels "org.opencontainers.image.revision"}}', reference,
        ]).strip()
        require(label == sha, "image revision label does not match candidate SHA")
        output = docker_run([
            "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges", reference, "serve", "-h",
        ], timeout=120)
        require("Usage of serve:" in output and "-listen" in output,
                "unexpected serve help output")
    except Exception as error:
        primary_error = error
    finally:
        if cleanup_needed:
            target = image_id if LOCAL_IMAGE_ID_RE.fullmatch(image_id) else reference
            try:
                docker_run(["image", "rm", target], timeout=120)
            except DockerError as cleanup_error:
                if primary_error is None:
                    primary_error = PolicyError(f"failed to remove smoke image: {cleanup_error}")
    if primary_error is not None:
        raise primary_error


def write_outputs(path, values):
    if not path:
        return
    with open(path, "a", encoding="utf-8") as out:
        for key, value in values.items():
            out.write(f"{key}={str(value).replace(chr(10), ' ')}\n")


def write_summary(text):
    print(text)
    path = os.environ.get("GITHUB_STEP_SUMMARY")
    if path:
        with open(path, "a", encoding="utf-8") as out:
            out.write(text + "\n")


def skip_result(output_path, reason):
    write_summary(f"skip: {reason}")
    write_outputs(output_path, {"action": "skip", "reason": reason})
    return {"action": "skip", "reason": reason}


def plan(gh, now, event, ref, input_sha, input_reason, input_emergency, output_path):
    require(ref == "refs/heads/main", "workflow must run from refs/heads/main")
    require(event in ("schedule", "workflow_dispatch"), "unsupported workflow event")
    window_open, local = release_window_open(now)
    if event == "schedule":
        if not window_open:
            reason = (f"outside 03:00-04:00 Europe/Athens release window "
                      f"(now {format_local(local)})")
            return skip_result(output_path, reason)
    else:
        input_sha = (input_sha or "").strip()
        require(bool(SHA_RE.fullmatch(input_sha)),
                "manual promotion requires an explicit full 40-character main SHA")
        require(bool((input_reason or "").strip()),
                "manual promotion requires a non-empty reason")
        require(input_emergency in ("outage", "security"),
                "manual promotion requires emergency type outage or security")
    promote_runs = list_promote_runs(gh)
    cache = {}
    if event == "schedule":
        previous_today = scheduled_promotion_today(promote_runs, local, gh, cache)
        if previous_today is not None:
            return skip_result(
                output_path,
                f"scheduled promotion already succeeded today "
                f"({local.date().isoformat()}, run {previous_today['id']})",
            )
    main_sha = fetch_main_sha(gh)
    if event == "workflow_dispatch":
        require(input_sha == main_sha,
                "manual promotion SHA is not the current main HEAD")
        sha = input_sha
    else:
        sha = main_sha
    latest = latest_promotion(promote_runs, gh, cache)
    if latest is not None and latest.get("head_sha") == sha:
        return skip_result(
            output_path,
            f"SHA {sha[:12]} was already promoted by run {latest['id']}; no rebuild",
        )
    ensure_candidate_newer(gh, latest, sha)
    ci = fetch_ci(gh, sha)
    require(fetch_main_sha(gh) == sha, "main SHA changed while waiting for CI")
    write_summary(
        f"plan: build {sha} from ci run {ci['id']} attempt {ci['attempt']} "
        f"(number {ci['number']})"
    )
    values = {
        "action": "build",
        "sha": sha,
        "tags": f"{IMAGE}:sha-{sha[:7]}",
        "ci_run_id": str(ci["id"]),
        "ci_attempt": str(ci["attempt"]),
        "ci_number": str(ci["number"]),
    }
    write_outputs(output_path, values)
    return values


def promote(gh, now, event, ref, input_reason, input_emergency, sha, digest,
            ci_run_id, ci_attempt, ci_number):
    require(ref == "refs/heads/main", "workflow must run from refs/heads/main")
    require(event in ("schedule", "workflow_dispatch"), "unsupported workflow event")
    validate_sha(sha)
    validate_digest(digest)
    require(positive_int(ci_run_id) and positive_int(ci_attempt) and positive_int(ci_number),
            "invalid CI identity")
    window_open, local = release_window_open(now)
    if event == "schedule":
        require(window_open, f"release window closed before promotion (now {format_local(local)})")
    else:
        require(bool((input_reason or "").strip()),
                "manual promotion requires a non-empty reason")
        require(input_emergency in ("outage", "security"),
                "manual promotion requires emergency type outage or security")
    main_sha = fetch_main_sha(gh)
    require(main_sha == sha, "main SHA changed during build")
    ci = fetch_ci(gh, sha, wait=False)
    require((ci["id"], ci["attempt"], ci["number"]) ==
            (ci_run_id, ci_attempt, ci_number),
            "CI run/attempt changed during build")
    promote_runs = list_promote_runs(gh)
    cache = {}
    if event == "schedule":
        previous_today = scheduled_promotion_today(promote_runs, local, gh, cache)
        if previous_today is not None:
            raise PolicyError(
                f"scheduled promotion already succeeded today (run {previous_today['id']})")
    latest = latest_promotion(promote_runs, gh, cache)
    if latest is not None and latest.get("head_sha") == sha:
        write_summary(f"skip: SHA {sha[:12]} was already promoted by run {latest['id']}; "
                      "latest unchanged")
        return {"action": "skip"}
    ensure_candidate_newer(gh, latest, sha)

    previous_digest, _ = inspect_manifest(f"{IMAGE}:latest")
    if previous_digest == digest:
        write_summary(f"latest already points to {digest}; no registry write")
        return {"action": "skip"}
    docker_run(["buildx", "imagetools", "create", "--tag", f"{IMAGE}:latest",
                f"{IMAGE}@{digest}"])
    verify_error = None
    try:
        new_digest, _ = inspect_manifest(f"{IMAGE}:latest")
        if new_digest != digest:
            verify_error = PolicyError(
                f"promoted latest digest {new_digest} does not match tested digest {digest}"
            )
    except (PolicyError, DockerError) as error:
        verify_error = PolicyError(f"failed to verify promoted latest digest: {error}")
    if verify_error is not None:
        restore_error = None
        try:
            docker_run(["buildx", "imagetools", "create", "--tag", f"{IMAGE}:latest",
                        f"{IMAGE}@{previous_digest}"])
            restored_digest, _ = inspect_manifest(f"{IMAGE}:latest")
            if restored_digest != previous_digest:
                restore_error = PolicyError(
                    f"restored latest digest {restored_digest} does not match previous digest "
                    f"{previous_digest}"
                )
        except (PolicyError, DockerError) as error:
            restore_error = error
        suffix = f"; restore failed: {restore_error}" if restore_error else ""
        raise PolicyError(f"{verify_error}{suffix}")
    write_summary(f"promoted {IMAGE}:latest -> {digest} (sha {sha}, previous {previous_digest})")
    return {"action": "promote", "sha": sha, "digest": digest}


def cli_plan(args):
    now = now_utc(args.now)
    gh = github_from_env()
    output = args.output or os.environ.get("GITHUB_OUTPUT", "")
    result = plan(
        gh, now,
        os.environ.get("GITHUB_EVENT_NAME", ""),
        os.environ.get("GITHUB_REF", ""),
        os.environ.get("PROMOTE_INPUT_SHA", ""),
        os.environ.get("PROMOTE_INPUT_REASON", ""),
        os.environ.get("PROMOTE_INPUT_EMERGENCY", ""),
        output,
    )
    return 0


def cli_smoke(args):
    smoke_digest(args.sha, args.digest)
    write_summary(f"smoke: {IMAGE}@{args.digest} ready for {args.sha}")
    return 0


def cli_promote(args):
    now = now_utc(args.now)
    gh = github_from_env()
    result = promote(
        gh, now,
        os.environ.get("GITHUB_EVENT_NAME", ""),
        os.environ.get("GITHUB_REF", ""),
        os.environ.get("PROMOTE_INPUT_REASON", ""),
        os.environ.get("PROMOTE_INPUT_EMERGENCY", ""),
        args.sha, args.digest, args.ci_run_id, args.ci_attempt, args.ci_number,
    )
    write_outputs(os.environ.get("GITHUB_OUTPUT", ""), {"action": result["action"]})
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    subparsers = parser.add_subparsers(dest="command", required=True)

    plan_parser = subparsers.add_parser("plan", help="check whether to build a candidate")
    plan_parser.add_argument("--now", help="UTC ISO time for offline tests")
    plan_parser.add_argument("--output", help="GITHUB_OUTPUT file")
    plan_parser.set_defaults(func=cli_plan)

    smoke_parser = subparsers.add_parser("smoke", help="verify and run a pushed digest")
    smoke_parser.add_argument("--sha", required=True)
    smoke_parser.add_argument("--digest", required=True)
    smoke_parser.set_defaults(func=cli_smoke)

    promote_parser = subparsers.add_parser("promote", help="promote a tested digest to latest")
    promote_parser.add_argument("--now", help="UTC ISO time for offline tests")
    promote_parser.add_argument("--sha", required=True)
    promote_parser.add_argument("--digest", required=True)
    promote_parser.add_argument("--ci-run-id", required=True, type=int)
    promote_parser.add_argument("--ci-attempt", required=True, type=int)
    promote_parser.add_argument("--ci-number", required=True, type=int)
    promote_parser.set_defaults(func=cli_promote)

    args = parser.parse_args()
    try:
        return args.func(args)
    except (PolicyError, DockerError) as error:
        print(f"not-ready: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
