#!/usr/bin/env bash
# Private nightly archive of the Athens GPS fix history (staseis-rt#264).
#
# The Athens server keeps history for 30 days / 500 MB (cmd/atrt/serve.go), pruning the
# oldest hours. This script runs on the mini PC and keeps every closed hour forever under
# ~/transit-archive/athens: it copies closed *.csv.gz files with --ignore-existing (never
# --delete) and re-syncs the .athens-v1 compatibility journal (which changes in place).
# Nothing is uploaded: the archive is private. A failure is pushed through ntfy after two
# consecutive failed runs.
#
# Install: deploy/history-archive/README.md
set -euo pipefail

SSH_HOST="${SSH_HOST:-a1}"
REMOTE="${REMOTE:-/var/lib/docker/volumes/atrt-state/_data/history}"
DEST="${DEST:-$HOME/transit-archive/athens}"
STATE="${STATE:-$HOME/.cache/athens-history-archive}"
LOG="${LOG:-$STATE/archive.log}"
RSYNC_PATH="${RSYNC_PATH:-sudo rsync}"

mkdir -p "$DEST" "$STATE" "$(dirname "$LOG")"
log() { printf '%s %s\n' "$(date '+%F %T')" "$*" >> "$LOG"; }

notify() {
  local msg=$1
  log "notify: $msg"
  # shellcheck disable=SC1090
  [ -r "$HOME/.config/claude-page/env" ] && . "$HOME/.config/claude-page/env"
  [ -n "${NTFY_TOPIC:-}" ] || return 0
  curl -fsS -m 15 -H "Title: Athens GPS history archive failed" -H "Priority: high" \
    -d "$msg" "https://ntfy.sh/$NTFY_TOPIC" >/dev/null 2>&1 || true
}

fail() {
  local msg=$1
  log "FAIL: $msg"
  local n=0
  [ -f "$STATE/consecutive-failures" ] && n=$(cat "$STATE/consecutive-failures" 2>/dev/null || echo 0)
  n=$((n + 1))
  echo "$n" > "$STATE/consecutive-failures"
  if [ "$n" -ge 2 ]; then
    notify "Athens GPS history archive failed $n times: $msg"
    echo 0 > "$STATE/consecutive-failures"
  fi
  exit 1
}

rsync_hours() {
  rsync -az --ignore-existing \
    --include='*.csv.gz' --exclude='*' \
    --rsync-path="$RSYNC_PATH" -e ssh "$SSH_HOST:$REMOTE/" "$DEST/"
}

# Journals change in place, so no --ignore-existing here. No --delete either: old journal
# files are kept as part of the archive.
rsync_journal() {
  rsync -az --include='.athens-v1/' --include='.athens-v1/**' --exclude='*' \
    --rsync-path="$RSYNC_PATH" -e ssh "$SSH_HOST:$REMOTE/" "$DEST/"
}

# Basenames of the closed hours still on the server. The server prunes old hours and the
# archive keeps every hour forever, so counts are not comparable; every remote hour must exist here.
remote_hours() {
  ssh -o BatchMode=yes "$SSH_HOST" "sudo -n sh -c 'cd \"$REMOTE\" && ls *.csv.gz 2>/dev/null'" | tr -d '\r'
}

main() {
  command -v rsync >/dev/null || fail "rsync not installed"

  log "start: $SSH_HOST:$REMOTE -> $DEST"
  rsync_hours || fail "rsync of closed hours failed"
  rsync_journal || fail "rsync of .athens-v1 journal failed"

  local files
  files=$(find "$DEST" -maxdepth 1 -name '*.csv.gz' | wc -l | tr -d ' ')
  [ "$files" -gt 0 ] || fail "no closed hours in destination"
  if ! find "$DEST" -maxdepth 1 -name '*.csv.gz' -print0 | xargs -0 -r -n 50 -P 8 gzip -t; then
    fail "gzip integrity check failed"
  fi

  local remote name remote_count
  remote=$(remote_hours) || fail "could not list remote closed hours"
  [ -n "$remote" ] || fail "no closed hours on remote"
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    [ -f "$DEST/$name" ] || fail "remote hour missing from local archive: $name"
  done <<< "$remote"
  remote_count=$(printf '%s\n' "$remote" | wc -l | tr -d ' ')
  local journal
  journal=$(find "$DEST/.athens-v1" -type f 2>/dev/null | wc -l | tr -d ' ')

  log "ok: hours=$files remote=$remote_count journal=$journal"
  echo 0 > "$STATE/consecutive-failures"
}

main "$@"
