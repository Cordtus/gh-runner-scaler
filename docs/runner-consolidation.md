# Runner consolidation

Status: done and deployed 2026-12-05.

## Final state

- `gh-runner-scaler` runs on nodev2. It clones `gh-runner-template` per class.
- `gh-runner-template` has the Caddy root. It has no `lxc` client and no LXD
  client certificate, so a clone cannot manage LXD.
- The static `gh-runner` container keeps one runner,
  `nodev2-the-clearooor-1`. It has the `lxc` client, the client certificate, and
  the Caddy root. It serves `deploy-nodev2` jobs only.
- The `cac-group` class owns the baseline `gh-runner-primary`. The baseline is
  registered to the CAC-Group org and serves `[self-hosted, linux, x64]`.
- Ten classes remain: `cac-group`, `cac-group-cacminbot`, `cordtus-cosmoclerk`,
  `cordtus-gist-manager`, `cordtus-grpcwebexplorer`, `cordtus-stickerbot`,
  `gh-runner-scaler`, `the-clearooor`, `qmkui`, `the-downloadooor`, and
  `chartlamp-deploy`.
- Removed classes: `cordtus-bmntpoolslist` (no workflows),
  `cordtus-the-queriooor` (runs on `ubuntu-latest`), and `node`,
  `node-foundry`, `node-browser` (archived `Cordtus/poolbet`).

## Why per-repo classes remain

GitHub has no account-level self-hosted runners for personal accounts. Each
`Cordtus/*` repository needs its own registration. The scaler keeps one class
per repo, but all classes share one template and one cache profile set.

`cac-group/cacmin-bot` also gets a repo-scoped class: org runner groups do not
serve public repositories (jobs queue forever), and the owner rejected the
public-repos grant on the group. Repo-scoped runners serve their repo directly
without the group gate. The class matches plain `[self-hosted, linux, x64]` so
the repo's workflows need no label changes.

`cordtus-mintlifier` was considered after the 2026-12-05 consolidation dropped
the org-wide `cordtus` class it used to match, but the repo is archived on
GitHub (read-only, no Actions), so it cannot run workflows and needs no class.
Every active `Cordtus/*` class repo needs its own webhook — demand is
webhook-driven only.

## Why the deploy runner stays separate

The `lxc` client plus a client certificate can manage every container on
nodev2. A generic runner must not hold that power. Keep the deploy runner
dedicated and route `deploy-nodev2` jobs to it.

## Verify

- Deployed `3849d72` on nodev2 with `update-server.sh`. The service reconciled.
- `gh-runner-primary` is online as a `CAC-Group` org runner with
  `runner-class-cac` labels. The stale `Cordtus/poolbet` registration (978) is
  removed.
- `lxc list 'gh-runner-*'` shows only the baseline when the queue is empty.
- Dispatch a `runner-class-cac` job. The scaler creates a clone, then removes it
  after the idle timeout.
- Dispatch a `deploy-nodev2` job. The static `gh-runner` picks it up.

## Open

- Confirm the chartlamp deploy path. It may use SSH, not `lxc`.
- Measure cache hit rates before merging the remaining classes.
