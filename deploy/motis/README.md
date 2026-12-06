# MOTIS on a1 (#207)

MOTIS 2 is the trip planner behind `/v2/plan` for the citybus cities, and the shadow planner for
Athens and Thessaloniki (plan C, research: `docs/research/2026-12-04-motis-spike.md`). It runs on
the Oracle host `a1` (130.61.23.26, arm64). It is never public: it listens on 127.0.0.1:8080 and
the staseis-rt hosts reach it through an SSH tunnel.

## Pieces

| File | Where | What |
|---|---|---|
| `motis.service` | a1 `/etc/systemd/system/` | `motis server` as user `motis` on 127.0.0.1:8080, data `/var/lib/motis/current/data`, MemoryMax 3G |
| `motis-refresh` | a1 `/usr/local/bin/` | fetch every city's GTFS, import, swap `current`, restart, health check, roll back |
| `motis-refresh.service`, `.timer` | a1 | the refresh at 04:45 and 16:45 Athens time (and 10 min after boot) |
| `motis-refresh.sudoers` | a1 `/etc/sudoers.d/motis-refresh` | lets `motis` restart `motis.service`, nothing else |
| `sshd-motistunnel.conf` | a1 `/etc/ssh/sshd_config.d/50-motistunnel.conf` | user `motistunnel`: local forwards only, no session |
| `motis-tunnel.service` | vps-atrt `/etc/systemd/system/` | `127.0.0.1:18080` -> a1 `127.0.0.1:8080`, key in `/etc/motis-tunnel/` |
| `motis-tunnel.user.service` | mini PC `~/.config/systemd/user/motis-tunnel.service` | the same tunnel for Athens, key in `~/.config/motis-tunnel/` |

## Data flow

Needs a staseis-rt release with the export (#206) on every host, run with `--export-token-file`.
Before you enable the timer, fetch every export with the token (Athens, Thessaloniki and each
citybus city) and check that each answers 200 with a zip.

1. Each staseis-rt server serves its planner input as GTFS at `GET /internal/plan-gtfs.zip`
   (citybus: `/{city}/internal/plan-gtfs.zip`), only with `Authorization: Bearer <token>`; else 404.
   The token is `/etc/atrt/export.token` on the hosts (root:65532 0640, mounted read-only into the
   container, flag `--export-token-file`) and `/etc/motis/export.token` on a1 (root:motis 0640).
2. `motis-refresh` (one run at a time, a lock file) fetches them over the public URLs (transit,
   transit-thess, staseis-rt). The token never follows a redirect. A zip replaces the last good
   one of its city only when it opens and holds stops, trips and stop_times. It imports when a
   feed changed or a new day began (`--force` imports anyway). The OSM cut
   (`/var/lib/motis/osm/cities.osm.pbf`) is rebuilt from Geofabrik when older than 30 days or when
   a city's stops leave its boxes.
3. A new import goes to `/var/lib/motis/builds/<stamp>`; `current` moves to it and MOTIS restarts.
   Within 180 s MOTIS must find a ride at 10:00 tomorrow in Athens and in Heraklion, else `current`
   moves back. The last 2 good builds stay; interrupted imports are deleted.

Dataset tags are the city codes (`athens`, `thess`, `her`, ...); MOTIS ids are `<tag>_<id>`, so a
tag never holds `_`.

## The tunnel

On a1, user `motistunnel` (shell `nologin`) has one `authorized_keys` line per host:

```
restrict,port-forwarding,permitopen="127.0.0.1:8080" ssh-ed25519 AAAA... motistunnel@<host>
```

With `sshd-motistunnel.conf` the key can open one local forward to MOTIS only: a shell, a command,
a remote (`-R`) or Unix socket forward, or any other target is refused. The hosts pin a1's
host key in their own `known_hosts` (`StrictHostKeyChecking=yes`). The containers run with
`--network host`, so they use `--motis-url http://127.0.0.1:18080`.

## Install (a1)

```sh
sudo useradd --system --home /var/lib/motis --shell /usr/sbin/nologin motis
sudo useradd --create-home --shell /usr/sbin/nologin motistunnel
# binary: motis-linux-arm64.tar.bz2 of the release into /opt/motis/<version>, symlink /opt/motis/current
sudo install -m 0755 motis-refresh /usr/local/bin/
sudo install -m 0644 motis.service motis-refresh.service motis-refresh.timer /etc/systemd/system/
sudo install -m 0440 motis-refresh.sudoers /etc/sudoers.d/motis-refresh && sudo visudo -c
sudo install -m 0644 sshd-motistunnel.conf /etc/ssh/sshd_config.d/50-motistunnel.conf
sudo sshd -t && sudo systemctl reload ssh
sudo systemctl daemon-reload
sudo systemctl enable motis.service                # starts once current/ exists
sudo systemctl enable --now motis-refresh.timer     # after the exports answer (see Data flow)
```

Logs go to the journal (`journalctl -u motis -u motis-refresh`), rotated by journald; the import
log directory is deleted after each import.

## Checks

```sh
systemctl is-active motis motis-refresh.timer                  # a1
journalctl -u motis-refresh -n 30                              # a1: last refresh
curl -s "127.0.0.1:18080/api/v6/plan?fromPlace=35.3387,25.1442&toPlace=35.3190,25.1030" | head -c 200   # a host
```
