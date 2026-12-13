# Feature state

| Feature | Contract | Status | Last touched |
|---|---|---|---|
| Materializing clone handling | Clones whose template copy outlives the 5-min bound carry a `.materializing` stamp in the shared per-prefix state store; later passes adopt (start+register) them under demand or delete them cleanly after the mark ages out. Stopped containers without provisioning state are never "job complete"-scaled-down. | implemented (PR pending) | 2026-12-10 |
| Demand-driven scaling daemon | Webhook + poll demand drives ephemeral LXC runner scale up/down | verified | 2026-12-09 |
| ChartLamp runner class | `runner-class-chartlamp-deploy` class in `deploy/nodev2.config.toml` serves chartlamp-client and chartlamp-server CI on nodev2 | verified | 2026-12-09 |
| Template toolchain bake | Document-conversion toolchain + native chartlamp postgres 16 inside `gh-runner-template` (snapshot `pre-ci-tools-2026-12-09`) | implemented | 2026-12-09 |
| Client CI on scaler | chartlamp-client build.yml on self-hosted chartlamp class | verified | 2026-12-09 |
| Server CI on scaler | chartlamp-server build.yml + deploy-gcp.yml on self-hosted chartlamp class (native template postgres) | in-progress | 2026-12-09 |
| Grafana dashboard baseline | `deploy/grafana-dashboard.json` exposes every Loki metric field plus a level-filterable logs panel; imported per deployment by `deploy/deploy-grafana-dashboard.sh` | implemented | 2026-12-10 |
| Daemon logs stream | Retained daemon log lines pushed to Loki `service="logs"` once each, labelled by level, deduped across restarts | implemented | 2026-12-10 |
