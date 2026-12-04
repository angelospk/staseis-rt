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
| `motis-tunnel.service` | vps-atrt `/etc/systemd/system/` | `127.0.0.1:18080` -> a1 `127.0.0.1:8080`, key in `/etc/motis-tunnel/` |
| `motis-tunnel.user.service` | mini PC `~/.config/systemd/user/motis-tunnel.service` | the same tunnel for Athens, key in `~/.config/motis-tunnel/` |

## Data flow

1. Each staseis-rt server serves its planner input as GTFS at `GET /internal/plan-gtfs.zip`
   (citybus: `/{city}/internal/plan-gtfs.zip`), only with `Authorization: Bearer <token>`; else 404.
   The token is `/etc/atrt/export.token` on the hosts (root:65532 0640, mounted read-only into the
   container, flag `--export-token-file`) and `/etc/motis/export.token` on a1 (root:motis 0640).
2. `motis-refresh` fetches them over the public URLs (transit, transit-thess, staseis-rt), keeps
   the last good zip of a city when a fetch fails, and imports only when a feed changed
   (`--force` imports anyway). The OSM cut (`/var/lib/motis/osm/cities.osm.pbf`) is rebuilt from
   Geofabrik when older than 30 days.
3. A new import goes to `/var/lib/motis/builds/<stamp>`; `current` moves to it, MOTIS restarts, and
   a plan request must answer within 120 s, else `current` moves back. The last 2 builds stay.

Dataset tags are the city codes (`athens`, `thess`, `her`, ...); MOTIS ids are `<tag>_<id>`, so a
tag never holds `_`.

## The tunnel

On a1, user `motistunnel` (shell `nologin`) has one `authorized_keys` line per host:

```
restrict,port-forwarding,permitopen="127.0.0.1:8080" ssh-ed25519 AAAA... motistunnel@<host>
```

The key can forward to MOTIS only: a shell or any other forward is refused. The hosts pin a1's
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
sudo systemctl daemon-reload
sudo systemctl enable --now motis.service motis-refresh.timer
```

Logs go to the journal (`journalctl -u motis -u motis-refresh`), rotated by journald; the import
log directory is deleted after each import.

## Checks

```sh
systemctl is-active motis motis-refresh.timer                  # a1
journalctl -u motis-refresh -n 30                              # a1: last refresh
curl -s "127.0.0.1:18080/api/v6/plan?fromPlace=35.3387,25.1442&toPlace=35.3190,25.1030" | head -c 200   # a host
```
