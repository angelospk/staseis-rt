# Shared live collector design

This document describes the zero-gap deployment plan for the 28 citybus.gr cities. It does not
change the production deployment by itself.

## Decision

Use one collector and two API slots behind a local reverse proxy.

```text
users → cloudflared → gateway → blue API
                         └────→ green API
                              ↕ Unix socket
                         citybus collector → citybus.gr
```

The collector owns tokens, pacing, in-flight limits, rotation, retries, and raw board events. An
API slot owns the static model, derived sightings, placement, and HTTP responses. The API slots do
not poll citybus.gr. This keeps upstream load constant during a deploy and lets a new slot rebuild
its live state by replaying boards.

The collector must not hold a copy of every city model. Raw board events are the stable seam between
versions. Derived sightings can change with a model version and must be rebuilt by the API slot.

## Interface

The current implementation uses `--citybus-collector-socket` and `--citybus-source-socket`. The
local Unix socket sends an initial bounded replay snapshot, then NDJSON board events. A reader that
falls behind disconnects and reconnects for a fresh snapshot.

The socket is local-only and has filesystem permissions. Its protocol has a boot identifier and a
per-city sequence number.

## Consistency rules

1. The collector stamps each board with `At` and `Seq`.
2. The API applies boards in sequence order and ignores a sequence it already applied.
3. The collector retains about ten minutes of raw boards with a 10 MB cap.
4. A slow reader that falls behind gets a reset response. It never blocks the collector.
5. Replay updates live state and in-memory health and runs for the API response. It never writes
   history or state files a second time.
6. A status event carries the last board time. A reader can distinguish “no bus” from “not ready”.
7. Live data older than the existing 120 second limit is stale and must not be reported as current.

## Deployment

1. Keep the collector on a separately pinned image.
2. Start the idle API slot and wait for its readiness check.
3. Switch nginx to the ready slot and keep the old slot warm for a ten-minute soak.
4. Roll back by switching nginx back during the soak.
5. Stop the old slot after the soak. Only one API slot holds the writer lock for history and stats.

The readiness check must require a loaded model, a completed replay, and a recent collector status.
It must not require a successful upstream request at that exact moment. An upstream outage must not
prevent rollback to a previously working slot.

## Resource and safety limits

The current small VPS has limited free RAM and already uses swap. Two complete polling processes
would double upstream traffic and are unsafe. The collector plus one extra API slot is the intended
overlap. Measure memory during rehearsal. If available memory falls below 100 MB or swap-in stays
high, move citybus to the larger A1 host before enabling blue-green deployment.

The design covers citybus first. Athens and Thessaloniki have separate polling paths and need the
same treatment before the whole backend can claim zero-gap deploys.

## Implementation phases

1. Add the in-process board log and replay tests. Done in PR #313.
2. Add the collector Unix socket, API follower, readiness endpoint, and atomic gateway. Done in
   the current production rehearsal on A1.
3. Keep the old vps-atrt citybus timer stopped and move the history-release timer to A1.
4. Run repeated deploy and rollback tests, then keep the slot script as the normal release path.

The A1 cutover passed the first acceptance slice. Both API slots returned `/readyz`, the gateway
returned a live tile before and after a blue/green switch, the public hostname returned 200 from
the MacBook, and the old citybus poller was stopped. The next release should repeat ten slot
switches and record upstream request counts before claiming the full zero-gap target.
