# 2026-12-10 — Grafana dashboard aligned to the current metrics contract

> Superseded by `2026-12-10-logs-stream-and-dashboard-rebuild.md`, which
> rebuilds the panel set (eight stats, lifecycle reuse panel, logs panel) and
> replaces the issue tables. Keep this entry for the overlap and
> stale-inventory findings only.

Started from `main` fast-forwarded to `origin/main` `7aaa730` (PR #26 merge).

## Findings

1. The stat row had a layout defect: panels 1 (`Active Runners`) and 3
   (`Avg Queue Wait`) shared `gridPos` x0 y0 w3, so `Avg Queue Wait` covered
   `Active Runners`. Introduced by the #S-4 legend fix pass.
2. `README.md` promised the dashboard distinguishes stale runner inventory
   (`runner_inventory_stale`, `runner_inventory_age_s`,
   `runner_inventory_at`, `runner_inventory_error`), but no panel exposed any
   of them. Only the `listing runners:` issue-event table existed.
3. Every other dashboard field matched the current payload:
   `runner-metrics` (`busy_runners`, `available_online_runners`,
   `provisioning_runners`, `auto_runners`, `total_runners`, `queued_jobs`,
   `overflow_runners`, `baseline_online`), `lifecycle-metrics`,
   `host-metrics` (`cache_pool_used_gb`, `cache_pool_total_gb`,
   `runner_containers_running`, `runner_containers_stopped`),
   `workflow-metrics`, and `issue-events`. No renames or removals since the
   last dashboard change (`843b068`); metric fields are stable.

## Change

- Six stats now fill the 24-column row (`w4` at x0, 4, 8, 12, 16, 20); the
  overlap is gone.
- New panel 48 `Stale Runner Inventory` (id 48, x20 y0 w4): sums
  `runner_inventory_stale` as 1/0 per `group_id`, red at 1. Uses the same
  `label_format` pattern as the existing `baseline_online` series because Loki
  cannot `unwrap` a boolean directly.
- `README.md` dashboard bullet list documents the stale-inventory indicator.

## Verification

`jq -e . deploy/grafana-dashboard.json` OK; panel grid checked for overlap
(stat row 24/24 columns, no duplicate `gridPos`); `deploy/tests/deploy-grafana-dashboard_test.sh`
passes. No Go change, so no test run was needed.

Not imported to the self-hosted Grafana at `http://192.168.0.157:3000`: no
service-account token on this dev box. Import with
`deploy/deploy-grafana-dashboard.sh` from a host that holds the token.

## Open

- `runner_inventory_at` and `runner_inventory_error` remain log/JSON-only. The
  stat shows trust state, the `listing runners:` table shows the error text.
- Classes that share one container prefix (generic pool) each emit the same
  container counts under their own `group_id`, so `Managed Runner Containers`
  repeats values per class. Fixing this needs the prefix in the host-metrics
  payload; left as a finding, tracked in `issues.md` S-6.
