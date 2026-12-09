# Feature state

| Feature | Contract | Status | Last touched |
|---|---|---|---|
| Demand-driven scaling daemon | Webhook + poll demand drives ephemeral LXC runner scale up/down | verified | 2026-12-09 |
| ChartLamp runner class | `runner-class-chartlamp-deploy` class in `deploy/nodev2.config.toml` serves chartlamp-client and chartlamp-server CI on nodev2 | verified | 2026-12-09 |
| Template toolchain bake | Document-conversion toolchain + native chartlamp postgres 16 inside `gh-runner-template` (snapshot `pre-ci-tools-2026-12-09`) | implemented | 2026-12-09 |
| Client CI on scaler | chartlamp-client build.yml on self-hosted chartlamp class | verified | 2026-12-09 |
| Server CI on scaler | chartlamp-server build.yml + deploy-gcp.yml on self-hosted chartlamp class (native template postgres) | in-progress | 2026-12-09 |
