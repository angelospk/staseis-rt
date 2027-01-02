# transit-health

Hourly live-feed monitor for Staseis, deployed on `oracle-vm` as the user unit `transit-health.service`
(timer `transit-health.timer`). It checks `/v2/vehicles` for Athens/Thessaloniki and the z9 vehicle
tiles for the citybus.gr cities, stores per-city anomaly hit/miss counters in
`~/.local/state/transit-health/state.json`, appends one line per run to
`~/.local/state/transit-health/health.log`, and sends an ntfy notification when an anomaly becomes
new or recovered.

## Rules

- `empty`: vehicle count below the city's floor. Floors can differ by day type:
  `{weekday, weekend}` (Ioannina 2/0, so its tiny Saturday fleet of 0-1 buses never alerts;
  Heraklion/Larissa/Patras 3/2, Volos 2/2; Athens 100 and Thessaloniki 30 every day).
- **Greek public holidays** (fixed dates and movable Orthodox Easter holidays: Clean Monday,
  Good Friday, Easter Sunday/Monday, Whit Monday): the count-based `empty` check is skipped
  because small fleets legitimately run reduced or no service. HTTP errors, stale feed
  timestamps, `stale`/`down` sources, stale positions and missing positions are still checked.
- `collector` (citybus only): checks `/readyz` so a stopped collector or upstream outage is
  still caught on holidays, when the empty-fleet count exemption otherwise hides it. The
  citybus follower marks its collector stream stale after 120 s without board events.
- Other rules unchanged: `error`, `feed_old` (> 300 s), `source`, `no_position`, `stale`,
  `no_direction` (Athens/Thessaloniki).
- An anomaly must hit `persistRuns` (2) consecutive hourly runs to become active and miss two
  runs to recover, so short dips do not page.

## Tests

```sh
node --test deploy/transit-health/transit-health.test.mjs
```

CI runs the same command. The tests cover the holiday calendar, Athens time/day context,
weekday/weekend floors, step hysteresis and message formatting.

## Deploy to oracle-vm

```sh
scp deploy/transit-health/transit-health.mjs oracle-vm:transit-health/transit-health.mjs.new
scp deploy/transit-health/transit-health.test.mjs oracle-vm:transit-health/transit-health.test.mjs.new
ssh oracle-vm 'set -e
  cp ~/transit-health/transit-health.mjs ~/transit-health/transit-health.mjs.bak-$(date +%Y%m%dT%H%M%SZ)
  mv ~/transit-health/transit-health.mjs.new ~/transit-health/transit-health.mjs
  mv ~/transit-health/transit-health.test.mjs.new ~/transit-health/transit-health.test.mjs
  node --test ~/transit-health/transit-health.test.mjs
  node ~/transit-health/transit-health.mjs --dry-run --state /tmp/transit-health-dry
  systemctl --user list-timers transit-health.timer
  journalctl --user -u transit-health.service --no-pager -n 5'
```

The service file lives in `~/.config/systemd/user/transit-health.service` and reads
`~/.config/transit-health/env` (`NTFY_TOPIC=...`). Check the next hourly run's line in
`~/.local/state/transit-health/health.log` and `journalctl --user -u transit-health.service`.
