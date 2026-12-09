# 2026-12-09 — ChartLamp workflows onto the scaler

## Session context

ChartLamp client and server CI moved off GitHub-hosted runners onto the
scaler's `runner-class-chartlamp-deploy` class (PRs ChartLamp/chartlamp-client#214
and ChartLamp/chartlamp-server#364). Client CI is green on the scaler
(~1m46s vs ~4.5m hosted). Server CI went through six fix commits on
`ci/self-hosted-runners`.

## What happened

1. Nested-docker postgres service failed four ways on the LXC runner: comments
   inside the folded `options: >-` scalar passed raw to `docker create`
   (recurring trap, also hit in Cloud Build and the deploy-gcp continuation),
   server args misplaced in docker flags, tmpfs socket-dir denied to postgres
   uid 999 under nested-docker id mapping, and unix-socket AppArmor denial.
2. Final state on `ci/self-hosted-runners`: drop the `services:` block
   entirely. The runner template now runs a native postgres 16 (chartlamp
   superuser, TCP) and the workflow waits on `pg_isready` over 127.0.0.1:5432.
   The document-conversion toolchain is baked into the template, so the
   per-job apt step is gone.
3. Template state: snapshot `pre-ci-tools-2026-12-09` taken before the bake;
   template left stopped as the scaler requires (verified on nodev2).

## Scaler findings (all behavior, not defects)

- Demand tracker holds webhook-queued jobs until an `in_progress`/`completed`
  event, the 5m queue audit, or the 30m TTL clears them. With
  `max_auto_runners=2` the `needed` log line prints raw demand (5) while only
  2 runners can exist. Converges on its own.
- A stopped post-job container is deleted on the next pass; a still-running
  container with a deregistered runner waits out the 2-minute orphan grace and
  counts against max during that window. This matched the observed
  "a couple of minutes" delay before the next scale-up.
- These windows are now documented in `docs/runner-orchestration-runbook.md`
  under "Demand and teardown timing"; template state under "Template state
  beyond the runner archive".

## Next steps

- Watch server CI run 48318656754; merge PR #364 when green (issue S-1).
- Script the template toolchain + postgres provisioning (issue S-2).
- Confirm ChartLamp webhook delivery path (issue S-3).

## Addendum 14:40 UTC — dashboard legends and the server CI fix

- Server CI run on the native-postgres commit failed in both shards: every
  DB-backed test file died at exactly the 10s vitest hookTimeout with
  "Cannot initialize DataSource" cascades. Root cause: the runner template
  has 16 cores while hosted runners have 4, so default vitest worker
  parallelism opened ~16 concurrent TypeORM pools against one postgres and
  starved connections. Fix: `--maxWorkers=4` in build.yml (commit `eca6459`,
  run 48320176584). Both shards green on the re-run; PR #364 ready to merge.
- Grafana stat/time-series panels showed N identical tiles named after their
  metric (e.g. "total") because every runner-metrics and host-metrics stream
  carries a per-class `group_id` label and the panels used static legends;
  the demand panel referenced a nonexistent `{{runner_group}}`. Fixed
  legends in `deploy/grafana-dashboard.json` (panels 1, 24, 2, 25, 5, 22,
  23, 47) to `{{group_id}} <metric>`. Re-imported to the self-hosted Grafana
  at `http://192.168.0.157:3000` (uid `gh-runner-scaler`, version 4) and
  verified via the dashboard API.
- Dashboard v5: first re-import showed "no data" everywhere — the repo JSON
  ships datasource uid `loki` as a placeholder and the raw import skipped
  the `deploy/deploy-grafana-dashboard.sh` UID rewrite. Lesson: always
  rewrite the Loki datasource UID (here `p3y_3zDDz`) when importing by hand.
- Dashboard v6→v7: the "Runners by class" table (v6) was still more detail
  than wanted; one "Active Runners" stat (sum of `busy_runners` across all
  classes, instant `sum(last_over_time(...))`) replaced it. Panel 5
  ("Runner Capacity Over Time") remains the per-class detail view. The three
  other per-class stat panels stay deleted; lifecycle stats sit beside the
  new stat.

