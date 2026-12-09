# Issues

| ID | Area | Finding | Next step | Source |
|---|---|---|---|---|
| S-1 | chartlamp-server | PR #364 (`ci/self-hosted-runners`) green: final approach is the template's native postgres plus `--maxWorkers=4` (commit `eca6459`, run 48320176584 both shards success). Root cause of the shard collapse: 16-core template opened ~16 parallel TypeORM pools vs postgres' connection budget; hosted runners (4 cores) never exposed it. | Merge PR #364 when the owner approves; the merge triggers deploy-gcp on the class. | ChartLamp/chartlamp-server#364 |
| S-2 | template | Document-conversion toolchain and native chartlamp postgres are hand-installed template state with no provisioning script; a from-scratch template rebuild silently breaks chartlamp-server CI. | Add the install steps to a template-provision script or runbook procedure before the next template rebuild. | ChartLamp migration session 2026-12-09 |
| S-3 | config | ChartLamp repos have no org webhook recorded; workflow_job demand depends on per-repo hooks or the 30s poll. | Confirm which hooks deliver ChartLamp repos (`deploy/setup-github.sh` output) and add an org hook if more repos join the class. | ChartLamp migration session 2026-12-09 |
| S-4 | ~~dashboard~~ | RESOLVED 2026-12-09: legends fixed to `{{group_id}}` in `deploy/grafana-dashboard.json`; re-imported to the self-hosted Grafana at `http://192.168.0.157:3000` (dashboard uid `gh-runner-scaler`, version 4) and verified via API. | None. | ChartLamp onboarding 2026-12-09 |
