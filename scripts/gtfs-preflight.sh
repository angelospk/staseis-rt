#!/usr/bin/env bash
set -u

# Probe the CKAN API before the GTFS build. A failed probe is a result, not a
# shell failure, so the workflow can classify an upstream block and skip the
# build without reporting a repository test failure.
url=${1:-https://data.gov.gr/api/3/action/package_show?id=fb049bb1-aea6-4443-95fa-8b941dd6a057}
runner=${RUNNER_NAME:-unknown}
error_file=$(mktemp)
body_file=$(mktemp)
trap 'rm -f "$error_file" "$body_file"' EXIT
status=$(curl --silent --show-error --location \
  --connect-timeout 5 --max-time 20 \
  --user-agent 'athens-transit-rt/1.0 (+https://github.com/angelospk/athens-transit-rt)' \
  --output "$body_file" --write-out '%{http_code}' "$url" 2>"$error_file") || status=000

reachable=false
if [[ "$status" =~ ^2[0-9][0-9]$ ]]; then
  if jq -e '.success == true' "$body_file" >/dev/null 2>&1; then
    reachable=true
  else
    status="$status-invalid-body"
  fi
fi

echo "GTFS preflight: runner=$runner status=$status reachable=$reachable"
if [[ -s "$error_file" ]]; then
  echo "GTFS preflight transport error: $(tr '\n' ' ' < "$error_file")"
fi

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  {
    echo "reachable=$reachable"
    echo "status=$status"
  } >> "$GITHUB_OUTPUT"
fi
