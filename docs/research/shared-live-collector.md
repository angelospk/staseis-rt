# Shared live collector design

This document describes the zero-gap deployment plan for the 28 citybus.gr cities. It does not
change the production deployment by itself.

## Decision

Use one collector and two API slots behind a local reverse proxy.

```text
users → cloudflared → nginx → blue API
                         └→ green API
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

The future `internal/citybus/collector` module will expose a small source interface:

```go
type Source interface {
    Follow(ctx context.Context, city string, after Cursor, apply func(Event) error) error
    Refresh(city, stop string, pri Priority)
    SetPlan(ctx context.Context, city string, p Plan) error
    Fetch(ctx context.Context, city, path string, pri Priority) ([]byte, error)
}
```

The local adapter keeps the current in-process behaviour. The remote adapter uses NDJSON over a
Unix socket. The socket is local-only and has filesystem permissions. Its protocol is additive and
has a boot identifier plus a per-city sequence number.

## Consistency rules

1. The collector stamps each board with `At` and `Seq`.
2. The API applies boards in sequence order and ignores a sequence it already applied.
3. The collector retains about ten minutes of raw boards with a 10 MB cap.
4. A slow reader that falls behind gets a reset response. It never blocks the collector.
5. Replay applies live state only. It does not write history, health, or runs a second time.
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

1. Add the in-process board log and replay tests. This is the current slice.
2. Put the current upstream client and rotation behind the local `Source` adapter.
3. Add the collector process, Unix socket protocol, writer lock, and collector health status.
4. Add nginx slots and a second cloudflared connector in a private rehearsal.
5. Run repeated deploy and rollback tests, then enable the production slot script.

Acceptance requires no duplicate upstream requests, no failed requests during ten deploys and ten
rollbacks, rollback under two seconds during the soak, matching bus IDs at the switch, and no
sustained swap-in.
