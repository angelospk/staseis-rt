#!/usr/bin/env bash
set -u

# Probe the CKAN API before the GTFS build. Transient responses get the same
# bounded retries as the Go client. Permanent responses remain visible failures.
url=${1:-https://data.gov.gr/api/3/action/package_show?id=fb049bb1-aea6-4443-95fa-8b941dd6a057}
runner=${RUNNER_NAME:-unknown}
error_file=$(mktemp)
body_file=$(mktemp)
trap 'rm -f "$error_file" "$body_file"' EXIT

reachable=false
retryable=false
status=000
for attempt in 1 2 3; do
  status=$(curl --silent --show-error --location \
    --connect-timeout 5 --max-time 20 \
    --user-agent 'athens-transit-rt/1.0 (+https://github.com/angelospk/athens-transit-rt)' \
    --output "$body_file" --write-out '%{http_code}' "$url" 2>"$error_file") || status=000
  if [[ "$status" =~ ^2[0-9][0-9]$ ]]; then
    retryable=false
    if jq -e '.success == true' "$body_file" >/dev/null 2>&1; then
      reachable=true
    else
      status="$status-invalid-body"
    fi
    break
  fi
  if [[ "$status" == 000 || "$status" == 403 || "$status" == 429 || "$status" =~ ^5[0-9][0-9]$ ]]; then
    retryable=true
    if (( attempt < 3 )); then
      sleep "$attempt"
      continue
    fi
  else
    retryable=false
  fi
  break
done

echo "GTFS preflight: runner=$runner status=$status reachable=$reachable retryable=$retryable"
if [[ -s "$error_file" ]]; then
  echo "GTFS preflight transport error: $(tr '\n' ' ' < "$error_file")"
fi

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  {
    echo "reachable=$reachable"
    echo "status=$status"
    echo "retryable=$retryable"
  } >> "$GITHUB_OUTPUT"
fi
