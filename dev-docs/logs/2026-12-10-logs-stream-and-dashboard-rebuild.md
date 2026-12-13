# 2026-12-10 — Loki logs stream and full metric coverage

Follow-up to `2026-12-10-grafana-dashboard-alignment.md` after the operator
asked why `Active Runners` read 1 while several runners were clearly working,
and asked for every metric on the dashboard with the issue tables replaced by
one level-filterable log panel.

## Why `Active Runners` read 1

Panel 1 summed `busy_runners`, which is GitHub's `busy` flag per runner, not a
container count. Two effects made it read low:

1. A runner is only busy while a job is assigned to it. Online-idle,
   provisioning, starting, and stopped pool containers never count. The
   capacity panel showed those as separate series, so the two panels disagreed
   on the word "active".
2. The stat row had the overlapping `gridPos` defect from the previous pass
   (panels 1 and 3 both at x0 y0 in the deployed version 4), so the value the
   operator read under one title could be another panel's value.

There was no evidence of a metrics undercount: `buildRunnerMetrics` copies
`Busy` straight from the GitHub runner inventory, and per-class streams do not
double count a runner that appears in one target inventory. Renamed the stat to
`Busy Runners` with an explicit description.

## Change

- **Loki stream rename**: `service="issue-events"` (warn/error only) becomes
  `service="logs"` with a `level` stream label, one stream per level. The
  daemon pushes retained `LogEntry` lines, deduped by the new persisted
  `logs_seen.json` cache. Entries use push-time Loki timestamps, so delivery
  can never hit an out-of-order rejection; the panel renders each line with its
  event time via `line_format`. `domain.IssueEvent`, `buildIssueEvent`, and
  `deriveIssueReason` were deleted; `MetricsBackend.PushIssueEvents` became
  `PushLogs`.
- **Backfill guard**: `selectLogEntries` drops entries older than one hour
  behind the newest retained entry, and one push delivers at most 1000 lines.
  A first run after deploy therefore cannot exceed Loki's request size with a
  full 20k-line store.
- **Host metrics once per (prefix, cache pool)**: classes sharing a prefix
  (generic pool) saw the same host-wide container counts and each pushed them.
  The collector now skips a pool already pushed in the same pass and
  `HostMetrics` carries a `prefix` JSON field and Loki label (S-6). Two cache
  pools on one prefix still produce two pushes, so the dashboard provisioning
  stat sums them.
- **Provisioning is pool-wide**: `provisioning_runners` moved from
  `RunnerMetrics` to `HostMetrics`. Per class it compared the shared prefix's
  running containers against that class's own target inventory, so every
  sibling class counted the same registered containers as provisioning
  (roughly 5x inflation on the live 6-class generic pool). The collector now
  unions the online runner names of every class target per prefix before it
  pushes the host snapshot. The management container and template share the
  prefix, so container counts and provisioning now require a numeric suffix
  (`domain.TrailingIndex`).
- **Baseline outside the prefix**: the online check no longer sits behind the
  prefix test, so a `baseline_name` outside the container prefix still reports
  online (config permits it).
- **Dashboard rebuilt** (`deploy/grafana-dashboard.json`): eight instant stats
  (busy, online, provisioning, queue depth, oldest queued, utilization, cache
  used %, stale inventory); timeseries for every runner-count field,
  demand/baseline, wait aggregates, lifecycle reuse (reused % and jobs per
  lifecycle), lifecycle sample counts, containers, and cache pool;
  runner-distribution/inventory table; workflow tables; and one full-width
  `Daemon Logs` panel with a `Log level` variable (`All`, `Info`, `Warn`,
  `Error`). The issue-count, recent-issue, and inventory-error tables are gone.

Omitted from panels: `window_start`/`window_end` (lifecycle metadata, not
metrics) and the per-runner `runners` array — both stay in the JSON payload.

## Verification

`gofmt -l .` clean, `go vet ./...` clean, `go test ./...` passes (new tests:
`PushLogs` level streams, host metrics once per shared prefix with union
provisioning and management-container exclusion, baseline outside the prefix,
per-pool host pushes, log batch cap, `selectLogEntries` backlog and
delivery-failure filtering; updated log-delivery, `buildRunnerMetrics`, and
per-group metrics tests). `go build` OK. Dashboard JSON validates and the
deploy-script test passes. The dashboard was not imported, and the nodev2
binary was not rebuilt: both need a host with the Grafana token and root
(S-7, S-8).
