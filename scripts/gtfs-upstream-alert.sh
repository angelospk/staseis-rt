#!/usr/bin/env bash
set -euo pipefail

title='GTFS: data.gov.gr blocked GitHub runners'
run_url=${RUN_URL:-unknown}
primary=${PRIMARY_STATUS:-unknown}
secondary=${SECONDARY_STATUS:-unknown}

body=$(cat <<EOF
The GTFS preflight could not reach the data.gov.gr CKAN API from the build runner.

- ubuntu-24.04 build runner: HTTP $primary
- ubuntu-22.04 diagnostic runner: HTTP $secondary
- Run: $run_url

The build was skipped. No old GTFS data was used.
EOF
)

existing=$(gh issue list --state open --search "\"$title\" in:title" \
  --json number,title --jq ".[] | select(.title == \"$title\") | .number")
numbers=()
if [[ -n "$existing" ]]; then
  mapfile -t numbers <<< "$existing"
fi
if ((${#numbers[@]} > 0)); then
  # Keep one quiet issue open. The run URL and statuses remain in the job log.
  for duplicate in "${numbers[@]:1}"; do
    gh issue close "$duplicate" --reason completed --comment "Closed duplicate upstream-block alert."
  done
  exit 0
else
  gh label create upstream --color 0e8a16 --description 'External data source' >/dev/null 2>&1 || true
  gh issue create --title "$title" --body "$body" --label upstream
fi
