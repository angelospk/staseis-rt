# shellcheck shell=bash
# Shared by atrt-thess-deploy and atrt-citybus-deploy on vps-atrt (#185).
# The shared lock serializes deploys and rollbacks. New deploys skip a busy host.
# Env: ATRT_MIN_AVAIL_MB (250), ATRT_MAX_LOAD (4), DRY_RUN=1 (log what a deploy would do; no container is touched,
# but the pull still updates the local image).
# After correcting a host or config failure, remove the service's :failed tag
# (e.g. docker image rm atrt-thess:failed) to allow its timer to try the same ID.
IMG=ghcr.io/angelospk/athens-transit-rt:latest
LOCK=/run/lock/atrt-deploy.lock

# deploy_lock: wait up to 10 min for the other deploy (its health check can take that long).
deploy_lock() {
  exec 9>"$LOCK"
  if ! flock -w 600 9; then
    echo "skip: another atrt deploy holds $LOCK"
    exit 0
  fi
}

# host_check: a start on a host in swap thrash made the maps go dark for 20-30 min (2026-11-13).
# Skip; the timer tries again in 10 min.
host_check() {
  local avail load
  avail=$(awk '/^MemAvailable:/{print int($2/1024)}' /proc/meminfo)
  load=$(cut -d' ' -f1 /proc/loadavg)
  if [ "$avail" -lt "${ATRT_MIN_AVAIL_MB:-250}" ] || awk -v l="$load" -v m="${ATRT_MAX_LOAD:-4}" 'BEGIN{exit !(l>m)}'; then
    echo "skip: host busy (MemAvailable ${avail} MB, load1 $load); the next timer run tries again"
    exit 0
  fi
}

# pull: a pull hung for 44 min on 2026-11-13 (ghcr i/o timeout).
pull() {
  if ! timeout 300 docker pull -q "$IMG" >/dev/null; then
    echo "docker pull failed or took over 300 s" >&2
    exit 1
  fi
}

# The curl budget is shared by every probe in a readiness check.
probe() {
  local remaining=$(($1 - SECONDS))
  shift
  if (( remaining <= 0 )); then return 1; fi
  if (( remaining > 5 )); then remaining=5; fi
  curl -fs --max-time "$remaining" "$@"
}

thess_ready() {
  # With scheduled service, ok requires a successful poll. It also allows a
  # loaded timetable when there are no lines to poll.
  probe "$1" http://127.0.0.1:8098/v1/status | jq -e '.ok == true' >/dev/null
}

wait_ready() {
  local deadline=$((SECONDS + READY_TIMEOUT)) remaining
  while (( SECONDS < deadline )); do
    if service_ready "$deadline"; then return 0; fi
    remaining=$((deadline - SECONDS))
    if (( remaining <= 0 )); then break; fi
    if (( remaining > 5 )); then remaining=5; fi
    sleep "$remaining"
  done
  return 1
}

container_image() {
  docker container inspect --format '{{.Image}}' "$1" 2>/dev/null || true
}

remove_candidate() {
  if [[ -n $(container_image "$NAME") ]]; then
    docker stop "$NAME" >/dev/null && docker rm "$NAME" >/dev/null
  fi
}

restore_previous() {
  local previous
  previous=$(container_image "$backup")
  remove_candidate || return 1
  if [[ -z $previous ]]; then
    echo "no previous container to restore for $NAME" >&2
    return 1
  fi
  # Start before renaming so a failed start leaves the backup available to the timer.
  if docker start "$backup" >/dev/null && docker rename "$backup" "$NAME" && wait_ready; then
    echo "rollback ready: $NAME on $previous"
    return 0
  fi
  echo "rollback failed for $NAME on $previous" >&2
  return 1
}

prepare_deploy() {
  deploy_lock
  command -v jq >/dev/null || { echo "jq is required for readiness checks" >&2; exit 1; }
  backup="$NAME-rollback"
  # Recover the interrupted replacement even if it is keeping the host busy.
  if [[ -n $(container_image "$backup") ]]; then
    echo "recovering the previous $NAME after an interrupted deploy"
    if [[ ${DRY_RUN:-} != 1 ]]; then restore_previous; fi
    exit 0
  fi
  host_check
  old=$(container_image "$NAME")
  pull
  new=$(docker image inspect --format '{{.Id}}' "$IMG")
  rev=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$new")
  local failed
  failed=$(docker image inspect --format '{{.Id}}' "$NAME:failed" 2>/dev/null || true)
  if [[ $new == "$failed" ]]; then
    echo "skip: $NAME already failed on $new (rev $rev)"
    exit 0
  fi
  if [[ $old == "$new" && $(docker container inspect --format '{{.State.Running}}' "$NAME") == true ]]; then
    echo "up to date: $NAME on rev $rev"
    exit 0
  fi
}

deploy_image() {
  if [[ ${DRY_RUN:-} == 1 ]]; then echo "dry run: would deploy $NAME (rev $rev)"; return; fi
  echo "deploying $NAME (rev $rev)"
  if [[ -n $old && $old != "$new" ]]; then
    docker tag "$old" "$NAME:previous"
    # Keep the actual container so rollback uses its original ports,
    # mounts, environment and arguments.
    docker rename "$NAME" "$backup"
    if ! docker stop "$backup" >/dev/null; then
      restore_previous || return 1
      return 1
    fi
  else
    remove_candidate
  fi

  if start_container "$new" && wait_ready; then
    if [[ -n $old && $old != "$new" ]]; then docker rm "$backup" >/dev/null; fi
    echo "ok: $NAME ready on rev $rev"
    return 0
  fi

  echo "start or readiness check failed for $NAME (rev $rev); rolling back" >&2
  if ! docker tag "$new" "$NAME:failed"; then
    echo "could not mark the failed image $new for $NAME" >&2
  fi
  restore_previous || return 1
  # The deploy failed even when the previous image is serving again.
  return 1
}
