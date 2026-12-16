#!/bin/bash
set -euo pipefail

scripts=${1:-$(cd "$(dirname "$0")" && pwd)}
gate=$(cd "$(dirname "$0")/../../scripts/release-gate" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"

# Run the installed scripts with an isolated lock and config and a short probe
# deadline. Docker and curl below only read or write the fixture directory.
for script in atrt-deploy-common.sh atrt-citybus-deploy atrt-thess-deploy; do
  sed -e "s|/usr/local/lib/atrt-deploy-common.sh|$tmp/atrt-deploy-common.sh|g" \
    -e "s|/run/lock/atrt-deploy.lock|$tmp/lock|g" \
    -e "s|/etc/atrt-|$tmp/atrt-|g" \
    -e "s|/var/lib/atrt-deploy|$tmp/state/deploy-state|g" \
    -e 's/READY_TIMEOUT=[0-9]*/READY_TIMEOUT=2/' \
    -e 's/sleep "[$]remaining"/sleep 0.1/' \
    -e 's/sleep 5/sleep 0.1/' \
    -e 's|^IMG=.*|IMG=${PROTOTYPE_IMAGE_REF:-ghcr.io/angelospk/athens-transit-rt:latest}|' \
    "$scripts/$script" >"$tmp/$script"
done
printf 'her,pat\n' >"$tmp/atrt-citybus.cities"

export PATH="$tmp/bin:$PATH" ATRT_MIN_AVAIL_MB=0 ATRT_MAX_LOAD=100000 DRY_RUN=0
export STATE="$tmp/state" PREVIOUS=sha256:111 CANDIDATE=sha256:222
export NAME MODE

cat >"$tmp/bin/docker" <<'FAKE'
#!/bin/bash
set -euo pipefail
cd "$STATE"
printf 'docker %s\n' "$*" >>calls
case "$1" in
  pull) ;;
  inspect|container)
    if [[ $1 == container ]]; then shift; fi
    case "$3" in
      '{{.Image}}') cat "$4/image";;
      '{{.State.Running}}') cat "$4/running";;
      *) exit 2;;
    esac
    ;;
  image)
    case "$5" in
      *:latest) cat latest;;
      ghcr.io/angelospk/athens-transit-rt@sha256:*)
        [[ $5 == "$PROTOTYPE_IMAGE_REF" ]]
        jq -er --arg digest "${5##*@}" '.[$digest]' registry.json
        ;;
      *:previous) cat "$5";;
      sha256:*) printf 'test-revision\n';;
      *) exit 2;;
    esac
    ;;
  tag) printf '%s\n' "$2" >"$3";;
  rename) mv -T "$2" "$3";;
  stop)
    printf 'false\n' >"$2/running"
    if [[ $MODE == stop-fails ]]; then exit 1; fi
    ;;
  start)
    [[ ! -d $NAME || $2 == "$NAME" ]]
    printf 'true\n' >"$2/running"
    ;;
  rm)
    if [[ $2 == -f ]]; then
      rm -rf "$3"
    else
      # Simulate a crash after readiness passed but before the backup is gone.
      if [[ $MODE == crash-before-rm && $2 == "$NAME-rollback" ]]; then kill -KILL 0; fi
      [[ $(cat "$2/running") == false ]]
      rm -r "$2"
    fi
    ;;
  run)
    # Fail if the previous instance or a candidate with this name still runs.
    [[ ! -d $NAME ]]
    if [[ -d $NAME-rollback ]]; then [[ $(cat "$NAME-rollback/running") == false ]]; fi
    mkdir "$NAME"
    printf 'true\n' >"$NAME/running"
    for arg; do
      case "$arg" in
        sha256:*) printf '%s\n' "$arg" >"$NAME/image";;
        *:latest) cp latest "$NAME/image";;
      esac
    done
    if [[ $MODE == launch-fails ]]; then
      printf 'false\n' >"$NAME/running"
      exit 1
    fi
    ;;
  ps) if [[ $(cat "$NAME/running") == true ]]; then printf 'container-id\n'; fi;;
  *) exit 2;;
esac
FAKE

cat >"$tmp/bin/curl" <<'FAKE'
#!/bin/bash
set -euo pipefail
cd "$STATE"
url=${!#}
case "$url" in
  *:8098/*) container=atrt-thess;;
  *:8103/*) container=atrt-citybus;;
  *) exit 2;;
esac
if [[ $(cat "$container/running") != true ]]; then exit 7; fi
image=$(cat "$container/image")
# Simulate a kill (timeout, OOM) of the deploy while it waits for the candidate.
if [[ $MODE == killed-in-wait && $container == "$NAME" && $image == "$CANDIDATE" ]]; then kill -KILL 0; fi
cold=false
# outage: upstream is down, so neither the candidate nor the previous image becomes ready.
if [[ $container == "$NAME" && ($image == "$CANDIDATE" || $MODE == outage) ]]; then
  case "$url" in
    */pat/*|*/v1/status)
      if [[ $MODE == never-ready || $MODE == outage || ! -e warm-probed ]]; then
        cold=true
        touch warm-probed
      fi
      ;;
  esac
fi
printf 'probe %s %s cold=%s\n' "$image" "$url" "$cold" >>calls
case "$url" in
  */v1/status)
    if [[ $cold == true ]]; then printf '{"ok":false}\n'; else printf '{"ok":true}\n'; fi
    ;;
  */v1/cities)
    printf '{"cities":[{"id":"her","ready":true},{"id":"pat","ready":true}]}\n'
    ;;
  */v1/vehicles/tiles/9/0/0)
    [[ " $* " == *' --head '* ]]
    if [[ $cold == true ]]; then printf '503'; exit 22; fi
    printf '200'
    ;;
  *) exit 2;;
esac
FAKE
chmod +x "$tmp/bin/docker" "$tmp/bin/curl"

fail() {
  printf 'FAIL %s %s: %s\n' "$NAME" "$MODE" "$1" >&2
  cat "$STATE/output" "$STATE/calls" >&2
  exit 1
}

setup() {
  rm -rf "$STATE"
  mkdir -p "$STATE/$NAME"
  : >"$STATE/calls"
  printf '%s\n' "$PREVIOUS" >"$STATE/$NAME/image"
  printf 'true\n' >"$STATE/$NAME/running"
  printf 'original configuration\n' >"$STATE/$NAME/config"
  printf '%s\n' "$CANDIDATE" >"$STATE/latest"
  jq --arg id "$CANDIDATE" '{(.image.digest): $id}' "$gate/fixtures/ready.json" >"$STATE/registry.json"
}

# Own process group, so a simulated kill stops only the deploy.
deploy() { (setsid -w bash "$tmp/$NAME-deploy" >"$STATE/output" 2>&1) 2>/dev/null; }

failed_mark() {
  local digest _
  [[ -f $STATE/deploy-state/$NAME.failed ]] || return 1
  read -r digest _ <"$STATE/deploy-state/$NAME.failed"
  printf '%s\n' "$digest"
}

assert_running() {
  [[ -f $STATE/$NAME/image && $(cat "$STATE/$NAME/image") == "$1" &&
    $(cat "$STATE/$NAME/running") == true && ! -e $STATE/$NAME-rollback ]] ||
    fail "expected $NAME to run $1 with no rollback container"
}

for NAME in atrt-thess atrt-citybus; do
  MODE=healthy
  setup
  deploy || fail 'healthy deploy returned an error'
  assert_running "$CANDIDATE"
  [[ ! -e $STATE/$NAME/config ]] || fail 'old container still exists'
  [[ $(cat "$STATE/$NAME:previous") == "$PREVIOUS" ]] || fail 'previous image digest was not retained'
  grep -q '^ok:' "$STATE/output" || fail 'deploy never reported readiness'
  grep -q "probe $CANDIDATE .* cold=true" "$STATE/calls" || fail 'missed the cold response'
  grep -q "probe $CANDIDATE .*\(pat/.*\|status\) cold=false" "$STATE/calls" ||
    fail 'accepted the candidate before its live poll'
  printf 'PASS %s healthy candidate\n' "$NAME"

  for MODE in never-ready launch-fails; do
    setup
    if deploy; then fail 'failed deploy returned success'; fi
    assert_running "$PREVIOUS"
    [[ -f $STATE/$NAME/config ]] || fail 'rollback lost the original configuration'
    [[ $(failed_mark) == "$CANDIDATE" ]] || fail 'failed candidate was not marked by digest'
    grep -q '^rollback ready:' "$STATE/output" || fail 'rollback readiness was not verified'
    grep -q "probe $PREVIOUS .*\(pat/.*\|status\) cold=false" "$STATE/calls" ||
      fail 'rollback did not probe the previous image'

    : >"$STATE/calls"
    deploy || fail 'timer run with the same failed candidate returned an error'
    assert_running "$PREVIOUS"
    if grep -Eq '^docker (run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'retried the failed candidate'; fi

    # The skip must still bring a stopped container back.
    printf 'false\n' >"$STATE/$NAME/running"
    deploy || fail 'timer run with a stopped container returned an error'
    assert_running "$PREVIOUS"
    if grep -q '^docker run ' "$STATE/calls"; then fail 'retried the failed candidate'; fi
    printf 'PASS %s %s rollback and timer skip\n' "$NAME" "$MODE"
  done

  MODE=same-image
  setup
  printf '%s\n' "$PREVIOUS" >"$STATE/latest"
  deploy || fail 'same image returned an error'
  assert_running "$PREVIOUS"
  if grep -Eq '^docker (run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'same image restarted'; fi
  printf 'PASS %s same image\n' "$NAME"

  MODE=launch-fails
  setup
  printf '%s\n' "$PREVIOUS" >"$STATE/latest"
  printf 'false\n' >"$STATE/$NAME/running"
  if deploy; then fail 'failed replacement of stopped same-image container returned success'; fi
  assert_running "$PREVIOUS"
  [[ -f $STATE/$NAME/config ]] || fail 'stopped same-image container lost its configuration'
  if failed_mark >/dev/null; then fail 'marked the running image as failed'; fi
  printf 'false\n' >"$STATE/$NAME/running"
  MODE=healthy
  : >"$STATE/calls"
  deploy || fail 'later run could not restart the stopped same-image container'
  assert_running "$PREVIOUS"
  grep -q '^docker run ' "$STATE/calls" || fail 'later run did not restart the stopped container'
  printf 'PASS %s stopped same-image rollback, no failed mark\n' "$NAME"

  MODE=outage
  setup
  if deploy; then fail 'deploy during an upstream outage returned success'; fi
  assert_running "$PREVIOUS"
  if failed_mark >/dev/null; then fail 'marked a candidate failed when the rollback was not ready either'; fi
  MODE=healthy
  deploy || fail 'retry after the outage failed'
  assert_running "$CANDIDATE"
  printf 'PASS %s upstream outage: no failed mark, retried later\n' "$NAME"

  MODE=expired-mark
  setup
  mkdir -p "$STATE/deploy-state"
  printf '%s %s\n' "$CANDIDATE" "$(($(date +%s) - 7 * 3600))" >"$STATE/deploy-state/$NAME.failed"
  deploy || fail 'retry of an expired failed mark returned an error'
  assert_running "$CANDIDATE"
  printf 'PASS %s failed mark expires\n' "$NAME"

  MODE=killed-in-wait
  setup
  for round in 1 2; do
    MODE=killed-in-wait
    if deploy; then fail "killed deploy $round returned success"; fi
    [[ -d $STATE/$NAME-rollback ]] || fail "killed deploy $round left no rollback container"
    MODE=healthy
    deploy || fail "recovery $round failed"
    assert_running "$PREVIOUS"
  done
  [[ $(failed_mark) == "$CANDIDATE" ]] || fail 'two interrupted attempts did not quarantine the candidate'
  MODE=killed-in-wait
  : >"$STATE/calls"
  deploy || fail 'timer run after quarantine returned an error'
  assert_running "$PREVIOUS"
  if grep -Eq '^docker (run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'retried an interrupted candidate a third time'; fi
  printf 'PASS %s interrupted twice: candidate quarantined\n' "$NAME"

  MODE=crash-before-rm
  setup
  if deploy; then fail 'crashed deploy returned success'; fi
  [[ -d $STATE/$NAME-rollback ]] || fail 'crash left no rollback container'
  MODE=healthy
  deploy || fail 'recovery after a crash before rm failed'
  assert_running "$CANDIDATE"
  printf 'PASS %s crash after readiness keeps the new container\n' "$NAME"

  MODE=stop-fails
  setup
  if deploy; then fail 'stop failure returned success'; fi
  assert_running "$PREVIOUS"
  if grep -q '^docker run ' "$STATE/calls"; then fail 'started a candidate after a stop failure'; fi
  printf 'PASS %s stop failure recovery\n' "$NAME"

  MODE=interrupted
  setup
  mv "$STATE/$NAME" "$STATE/$NAME-rollback"
  printf 'false\n' >"$STATE/$NAME-rollback/running"
  mkdir "$STATE/$NAME"
  printf '%s\n' "$CANDIDATE" >"$STATE/$NAME/image"
  printf 'true\n' >"$STATE/$NAME/running"
  ATRT_MIN_AVAIL_MB=1000000000 deploy || fail 'interrupted deploy could not restore the previous image'
  assert_running "$PREVIOUS"
  [[ -f $STATE/$NAME/config ]] || fail 'recovery lost the original configuration'
  printf 'PASS %s interrupted deploy recovery on a busy host\n' "$NAME"
done

MODE=busy-host
setup
ATRT_MIN_AVAIL_MB=1000000000 deploy || fail 'busy host returned an error'
assert_running "$PREVIOUS"
if grep -Eq '^docker (pull|run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'deployed on a busy host'; fi
printf 'PASS busy host skips a new deploy\n'

MODE=thess-first
setup
mkdir "$STATE/atrt-thess"
printf '%s\n' "$PREVIOUS" >"$STATE/atrt-thess/image"
printf 'true\n' >"$STATE/atrt-thess/running"
deploy || fail 'citybus rejected its deferred deploy'
assert_running "$PREVIOUS"
if grep -Eq '^docker (run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'citybus deployed before Thessaloniki'; fi
printf 'PASS citybus waits for Thessaloniki\n'

MODE=thess-mid-deploy
setup
mkdir "$STATE/atrt-thess" "$STATE/atrt-thess-rollback"
printf '%s\n' "$CANDIDATE" >"$STATE/atrt-thess/image"
printf 'true\n' >"$STATE/atrt-thess/running"
printf '%s\n' "$PREVIOUS" >"$STATE/atrt-thess-rollback/image"
printf 'false\n' >"$STATE/atrt-thess-rollback/running"
deploy || fail 'citybus rejected its deferred deploy'
assert_running "$PREVIOUS"
if grep -Eq '^docker (run|start|stop|rename|rm) ' "$STATE/calls"; then fail 'citybus deployed while Thessaloniki was mid-deploy'; fi
printf 'PASS citybus waits while Thessaloniki has a rollback container\n'

# Offline gate prototype only. The sed above adds digest injection to the COPY
# of the common script, never the installed or repository production entry point.
# No raw GitHub response is trusted by this prototype: all evidence is synthetic.
gate_deploy() {
  local approved
  if ! approved=$(python3 "$gate/check.py" "$1" --now 1800000000 2>"$STATE/gate-error"); then
    [[ -z $approved ]] || fail 'rejected gate emitted an image reference'
    return 1
  fi
  PROTOTYPE_IMAGE_REF="$approved" deploy
}

python3 "$gate/cases.py" "$tmp/rejections"
for NAME in atrt-thess atrt-citybus; do
  # Reproduce today's fail-open boundary: deploy does not read CI evidence.
  MODE=healthy
  setup
  if python3 "$gate/check.py" "$tmp/rejections/ci-failing.json" --now 1800000000 >"$STATE/approval" 2>"$STATE/gate-error"; then
    fail 'negative control fixture was not rejected'
  fi
  deploy || fail 'baseline deploy failed'
  assert_running "$CANDIDATE"
  printf 'PASS %s baseline fail-open: failed CI does not gate latest\n' "$NAME"

  for evidence in "$tmp/rejections/"*.json "$tmp/absent.json"; do
    MODE=healthy
    setup
    if gate_deploy "$evidence"; then fail "gate accepted $evidence"; fi
    assert_running "$PREVIOUS"
    [[ -f $STATE/$NAME/config ]] || fail 'gate rejection lost original configuration'
    [[ ! -s $STATE/calls ]] || fail 'gate rejection reached Docker or readiness probes'
    printf 'PASS %s gate fail-closed: %s\n' "$NAME" "$(basename "$evidence" .json)"
  done

  for MODE in healthy never-ready launch-fails outage; do
    setup
    # Mutable latest is now the WRONG image; the approved digest must win.
    printf '%s\n' "$PREVIOUS" >"$STATE/latest"
    if gate_deploy "$gate/fixtures/ready.json"; then
      [[ $MODE == healthy ]] || fail 'unhealthy gated replacement returned success'
      assert_running "$CANDIDATE"
      grep -q '^ok:' "$STATE/output" || fail 'gated replacement never became ready'
    else
      [[ $MODE != healthy ]] || fail 'ready gate could not replace the image'
      assert_running "$PREVIOUS"
      [[ -f $STATE/$NAME/config ]] || fail 'gated rollback lost original configuration'
      if [[ $MODE == outage ]]; then
        grep -q '^rollback failed' "$STATE/output" || fail 'upstream outage was reported healthy'
        if failed_mark >/dev/null; then fail 'outage quarantined candidate without a healthy rollback'; fi
      else
        grep -q '^rollback ready:' "$STATE/output" || fail 'gated rollback readiness not checked'
        [[ $(failed_mark) == "$CANDIDATE" ]] || fail 'gated failure not quarantined'
      fi
    fi
    grep -q '^docker pull -q ghcr.io/angelospk/athens-transit-rt@sha256:' "$STATE/calls" ||
      fail 'gate did not pin the pulled registry digest'
    grep -q "^docker run .* $CANDIDATE serve " "$STATE/calls" || fail 'launch did not pin the local image ID'
    if grep -q '^docker stop .*rollback' "$STATE/calls"; then
      printf 'PASS %s gated %s: stop/replace has a gap; rollback is separate\n' "$NAME" "$MODE"
    else
      fail 'expected the actual stop/replace entry point'
    fi
  done
done
