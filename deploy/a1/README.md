# Citybus on a1

The A1 host runs one citybus collector and two API slots. The collector is the only process that
calls `citybus.gr`. API slots load the shared static files and replay raw boards over a local Unix
socket. The gateway at `127.0.0.1:8103` sends traffic to the active slot.

## Install

Copy the `linux/arm64` `atrt` binary to `~/services/citybus/atrt`, copy the export token to
`~/services/citybus/export.token` with mode `600`, and copy the citybus state from `vps-atrt`.
The state must include each city's `static.json`, `health.json`, and `runs.json`. Do not copy a
running history writer while the old service is active.

Install the four user units in `~/.config/systemd/user/`, run `systemctl --user daemon-reload`,
then run:

```sh
mkdir -p ~/services/citybus/run
printf 'blue\n' > ~/services/citybus/active-slot
systemctl --user enable --now atrt-citybus-collector.service
systemctl --user enable --now atrt-citybus-api-blue.service
systemctl --user enable --now atrt-citybus-gateway.service
curl -fsS http://127.0.0.1:8103/readyz
```

## Deploy a new backend

Replace the binary atomically, then run `~/services/citybus/atrt-citybus-deploy green` when blue is
active, or `~/services/citybus/atrt-citybus-deploy blue` when green is active. The inactive slot must pass `/readyz` before the
active file changes. The old slot remains running for rollback. To roll back, write the old slot to
`active-slot` with a temporary file and `mv`.

Cloudflare must route `staseis-rt.haroldpoi.dev` to the A1 gateway port 8103 before this becomes
public. Keep the vps-atrt service stopped after the cutover so citybus.gr receives one poller only.
