# shellcheck shell=bash
# Shared by atrt-thess-deploy and atrt-citybus-deploy on vps-atrt (#185).
# The shared lock serializes deploys and rollbacks. New deploys skip a busy host.
# Env: ATRT_MIN_AVAIL_MB (250), ATRT_MAX_LOAD (4), DRY_RUN=1 (log what a deploy would do; no container is touched,
# but the pull still updates the local image).
# State in $STATE_DIR (one line per file):
#   <svc>.failed  "<image ID> <epoch>": the timer skips that ID for FAILED_TTL seconds.
#   <svc>.attempt "<image ID> <interrupts> <started|ready>": the replacement in progress.
# After correcting a host or config failure, remove <svc>.failed to retry at once.
IMG=ghcr.io/angelospk/athens-transit-rt:latest
LOCK=/run/lock/atrt-deploy.lock
STATE_DIR=/var/lib/atrt-deploy
# Readiness needs upstream data, so a failed mark must not block an image for good.
FAILED_TTL=21600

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

container_running() {
  [[ $(docker container inspect --format '{{.State.Running}}' "$1" 2>/dev/null || true) == true ]]
}

# write_state FILE WORDS...: replace a state file in one step.
write_state() {
  printf '%s\n' "${*:2}" >"$STATE_DIR/$1.tmp" && mv -f "$STATE_DIR/$1.tmp" "$STATE_DIR/$1"
}

mark_failed() {
  write_state "$NAME.failed" "$1" "$(date +%s)"
  echo "marked $NAME image $1 failed for $FAILED_TTL s"
}

# is_failed ID: true while ID has an unexpired failed mark.
is_failed() {
  local digest at
  [[ -f $STATE_DIR/$NAME.failed ]] || return 1
  read -r digest at <"$STATE_DIR/$NAME.failed" || true
  [[ $digest == "$1" ]] || return 1
  if (( $(date +%s) - ${at:-0} < FAILED_TTL )); then return 0; fi
  echo "failed mark for $NAME on $1 expired; retrying"
  rm -f "$STATE_DIR/$NAME.failed"
  return 1
}

# read_attempt: set attempt_id, attempt_count, attempt_phase (empty when no attempt).
read_attempt() {
  attempt_id='' attempt_count=0 attempt_phase=''
  if [[ -f $STATE_DIR/$NAME.attempt ]]; then
    read -r attempt_id attempt_count attempt_phase <"$STATE_DIR/$NAME.attempt" || true
  fi
}

clear_attempt() { rm -f "$STATE_DIR/$NAME.attempt"; }

# recover_interrupted: a deploy stopped before it removed $backup.
recover_interrupted() {
  local previous current
  read_attempt
  previous=$(container_image "$backup")
  current=$(container_image "$NAME")
  # Readiness passed before the interruption: keep the new container.
  if [[ $attempt_phase == ready && -n $current && $current == "$attempt_id" ]] && container_running "$NAME"; then
    echo "keeping $NAME on $current; removing the backup left by an interrupted cleanup"
    if [[ ${DRY_RUN:-} == 1 ]]; then return 0; fi
    # set -e is off under "||": keep the ready record if the rm fails.
    docker rm "$backup" >/dev/null || return 1
    clear_attempt
    return 0
  fi
  echo "recovering the previous $NAME after an interrupted deploy"
  if [[ ${DRY_RUN:-} == 1 ]]; then return 0; fi
  if [[ -z $attempt_id ]]; then attempt_id=$current; fi
  # A same-image restart is never counted against the image.
  if [[ -n $attempt_id && $attempt_id != "$previous" ]]; then
    attempt_count=$((attempt_count + 1))
    if (( attempt_count >= 2 )); then
      echo "$NAME was interrupted $attempt_count times on $attempt_id" >&2
      mark_failed "$attempt_id"
      clear_attempt
    else
      write_state "$NAME.attempt" "$attempt_id" "$attempt_count" started
    fi
  fi
  restore_previous
}

prepare_deploy() {
  deploy_lock
  command -v jq >/dev/null || { echo "jq is required for readiness checks" >&2; exit 1; }
  mkdir -p "$STATE_DIR"
  backup="$NAME-rollback"
  # Recover the interrupted replacement even if it is keeping the host busy.
  if [[ -n $(container_image "$backup") ]]; then
    recover_interrupted || exit 1
    exit 0
  fi
  host_check
  old=$(container_image "$NAME")
  pull
  new=$(docker image inspect --format '{{.Id}}' "$IMG")
  rev=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$new")
  if [[ $old != "$new" ]] && is_failed "$new"; then
    echo "skip: $NAME already failed on $new (rev $rev)"
    if [[ -n $old ]] && ! container_running "$NAME" && [[ ${DRY_RUN:-} != 1 ]]; then
      echo "starting the stopped $NAME on $old"
      docker start "$NAME" >/dev/null
    fi
    exit 0
  fi
  if [[ $old == "$new" ]] && container_running "$NAME"; then
    echo "up to date: $NAME on rev $rev"
    exit 0
  fi
}

deploy_image() {
  if [[ ${DRY_RUN:-} == 1 ]]; then echo "dry run: would deploy $NAME (rev $rev)"; return; fi
  echo "deploying $NAME (rev $rev)"
  if [[ -n $old ]]; then
    if [[ $old != "$new" ]]; then
      # Persist the attempt before the previous container stops, so an
      # interrupted deploy is counted (recover_interrupted).
      read_attempt
      if [[ $attempt_id != "$new" ]]; then attempt_count=0; fi
      write_state "$NAME.attempt" "$new" "$attempt_count" started
    fi
    docker tag "$old" "$NAME:previous"
    # Keep the actual container so rollback uses its original ports,
    # mounts, environment and arguments.
    docker rename "$NAME" "$backup"
    if ! docker stop "$backup" >/dev/null; then
      clear_attempt
      restore_previous || return 1
      return 1
    fi
  fi

  if start_container "$new" && wait_ready; then
    if [[ -n $old ]]; then
      # Record success first: an interruption before the rm keeps this container.
      write_state "$NAME.attempt" "$new" 0 ready
      docker rm "$backup" >/dev/null
    fi
    clear_attempt
    echo "ok: $NAME ready on rev $rev"
    return 0
  fi

  echo "start or readiness check failed for $NAME (rev $rev); rolling back" >&2
  # The attempt stays recorded through the rollback: an interruption here still counts against $new.
  if ! restore_previous; then
    clear_attempt
    # Neither image became ready: upstream or host trouble, not the candidate.
    echo "not marking $new failed: the previous image is not ready either" >&2
    return 1
  fi
  clear_attempt
  # Only a different image that failed where the previous one works is marked.
  if [[ $old != "$new" ]]; then mark_failed "$new"; fi
  # The deploy failed even when the previous image is serving again.
  return 1
}
