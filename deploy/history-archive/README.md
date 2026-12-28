# Athens GPS history archive (staseis-rt#264)

The Athens server keeps GPS fix history only 30 days (`--history-days 30`, `--history-max-mb 500`).
This private archive keeps every closed hour on the mini PC forever:

- `~/transit-archive/athens/YYYY-MM-DDTHH.csv.gz`: closed hours copied from
  `a1:/var/lib/docker/volumes/atrt-state/_data/history/` with `rsync --ignore-existing` (never
  `--delete`; the server remains the source and prunes its own old hours).
- `~/transit-archive/athens/.athens-v1/`: the Athens compatibility journal, re-synced in place
  without `--ignore-existing` and without `--delete` (it can change; old journal files are kept;
  `QUALITY.md`, "Athens fix history").
- Nothing is uploaded; the archive is private to the mini PC.

About 13 MB/day compressed. `athens-history-archive.sh` checks `gzip -t` over the archive and
that every closed hour still on the server exists locally (the archive keeps hours the server
has already pruned, so totals are not compared). Two consecutive failures send an
`ntfy` push (topic from `~/.config/claude-page/env`, `NTFY_TOPIC`; ignored when unset).

## Install (mini PC, user `harold`)

Preconditions: `ssh a1` works without a password and `sudo -n rsync` is allowed on `a1`.

```sh
install -m 755 ~/athens-transit-rt/deploy/history-archive/athens-history-archive.sh ~/.local/bin/athens-history-archive.sh
install -d ~/.config/systemd/user
install -m 644 ~/athens-transit-rt/deploy/history-archive/athens-history-archive.{service,timer} \
  ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now athens-history-archive.timer
systemctl --user start athens-history-archive.service   # first run now
systemctl --user list-timers athens-history-archive.timer
```

## Check

```sh
journalctl --user -u athens-history-archive --no-pager -n 30
tail -5 ~/.cache/athens-history-archive/archive.log
ls ~/transit-archive/athens/*.csv.gz | wc -l
find ~/transit-archive/athens -maxdepth 1 -name '*.csv.gz' -print0 | xargs -0 -n 50 -P 8 gzip -t
```

A second run must copy no new closed hours (only hours that closed on the server since the last
run). Override `SSH_HOST`, `REMOTE`, `DEST`, `STATE` or `LOG` with environment variables for a
dry/test copy.
