# Runner orchestration runbook

## Normal state

- `gh-runner` is the hand-maintained management container (Docker + BuildKit host). The scaler never counts it as overflow and never touches it (`protected_containers`).
- `gh-runner-primary` is the permanent, always-running baseline, owned by the `cac` class and registered to the CAC-Group org. It is cloned from the template once and then repaired in place (started and re-registered) whenever its runner goes offline; it is never deleted. Cache garbage on it is pruned on the shared 24-hour prune stamp while it is idle. It is the ONLY persistent runner: every other class is served on demand.
- Overflow is one generic sequence shared by every GitHub target: `gh-runner-1`, `gh-runner-2`, ... Each clone gets a static IPv4 address matching its sequence (`gh-runner-2` -> `192.168.99.2`) on the `gh-runner` management container's bridge, is torn down 15 minutes after its last job, and mounts the shared cache volume named by its class's cache profile.
- All overflow runners register with the base labels (`self-hosted,linux,x64,nodev2,docker`) plus one legacy per-target label kept only so existing workflows keep routing; new workflows should use the base labels alone.
- `/var/lib/gh-runner-scaler/state/demand.json` survives daemon restarts and expires abandoned entries after 30 minutes.
- `/var/lib/gh-runner-scaler/runner-distributions/current-version` records the verified template version.
- The distribution timer checks daily; an unchanged version performs no download or LXD mutation.

## Demand and teardown timing

Know these windows before you read `journalctl` during a slow scale-up:

- **Demand paths.** Webhook `workflow_job` events queue and clear demand
  immediately; the poll loop (`poll_interval`, 30s) is the fallback. The queue
  audit (`queue_audit_interval`, 5m) replaces the tracker with GitHub's
  authoritative queued-job list, so webhook-missed completions self-heal within
  one audit. Entries also expire after `demand_ttl` (30m). A missed or
  disabled webhook only slows reaction time; it cannot strand demand.
- **`needed` in the log is raw demand.** `queued demand requires overflow`
  logs the pre-cap figure: with `max_auto_runners=2` and 5 queued jobs it
  prints `queued_jobs=5 needed=5` while still creating only 2 runners. This is
  not stale demand.
- **Post-job teardown windows.** A container that stopped after its job is torn
  down on the next pass (at most one `poll_interval` later). A container still
  running with no registered runner in the class's target inventory — the
  normal ephemeral post-job window, or a container owned by another class
  sharing the prefix — waits out the full `idle_timeout` (15 minutes on
  nodev2) before the orphan fallback tears it down, and counts against
  `max_auto_runners` during that window. The runner's own class refreshes the
  shared last-active stamp while its runner is busy, so a busy runner is
  never aged out by a sibling class.
- **Org webhook requirement.** Repo-level hooks deliver `workflow_job` events
  only for that repo. Classes serving many repos want one org webhook on
  `:9876`; the scaler rejects nothing else, so a missing org hook degrades
  every unhooked repo to the 30s poll.

## Template state beyond the runner archive

`refresh-runner-template.sh` swaps only the runner archive inside the template.
Template state installed manually persists across refreshes:

- `gh-runner-template` carries a document-conversion toolchain (ghostscript,
  qpdf, libreoffice-writer/calc, imagemagick + `magick` shim, libheif, and
  bubblewrap) for ChartLamp's sanitizer tests, and a native postgres 16 with a
  `chartlamp` superuser used by chartlamp-server test shards over TCP.
- Snapshot `pre-ci-tools-2026-12-09` on nodev2 restores the pre-toolchain
  state.
- Recreating the template from scratch loses this state. Re-install the
  toolchain and postgres before pointing any class at a fresh template; server
  CI fails without them (its workflow no longer apt-installs the toolchain).

## Deploy

From the repository checkout on nodev2:

```bash
sudo ./deploy/deploy-runner-observability.sh
```

This is the one deploy entry point: it rebuilds and installs the daemon and
systemd units, refreshes the verified runner distribution, prepares the
template for bounded log delivery, and verifies the service endpoints. It
does **not** touch `/etc/gh-runner-scaler/config.toml` — the live config is
host-local and operator-owned; edit it on the host and restart
`gh-runner-scaler.service` to change the pool shape.

The deployment builds and installs the daemon, systemd units, refreshes the
verified runner distribution before restarting the scaler, clears inherited
template logs, and verifies the service endpoints.

## Verify

```bash
systemctl status gh-runner-scaler.service
systemctl status gh-runner-distribution-refresh.timer
systemctl status gh-runner-distribution-refresh.service
curl -fsS http://127.0.0.1:9876/statusz | jq .
lxc list 'gh-runner-*'
cat /var/lib/gh-runner-scaler/runner-distributions/current-version
journalctl -u gh-runner-scaler.service --since '-15 min'
```

With no queued jobs, only `gh-runner-primary` should remain (plus the protected
management containers `gh-runner` and the stopped templates). Dispatch one
base-labelled job and confirm it lands on `gh-runner-primary` immediately; a
burst spawns `gh-runner-1`, `gh-runner-2`, ... which disappear 15 minutes after
their last job.

## Failure handling and rollback

A metadata, download, checksum, or template-install failure leaves the prior
verified archive and template `current` link in place. Inspect:

```bash
journalctl -u gh-runner-distribution-refresh.service -n 100
systemctl reset-failed gh-runner-distribution-refresh.service
systemctl start gh-runner-distribution-refresh.service
```

To roll back, stop the template, repoint
`/home/runner/actions-runner/current` inside it to one of the two retained
version directories, stop the template again, and restart the scaler. Never
change a live busy runner.
