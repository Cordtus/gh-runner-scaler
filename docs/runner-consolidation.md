# Runner consolidation

Status: proposed 2026-12-05. Not implemented.

## Current

- `gh-runner` is a static container with two per-repo runner users:
  `runner-the-clearooor` and `runner-cacmin`.
- `gh-runner-scaler` creates ephemeral runners from `gh-runner-template` for
  four classes: `cac-group`, `gh-runner-scaler`, `chartlamp-deploy`, and the
  disabled `axionic` class.
- Every class uses the same template and the same cache profile set.
- The template has no `lxc` client. The static `gh-runner` has one.

## Problem

The per-repo static runners duplicate the generic runner. The scaler already
supports one template with cache profiles. Separate classes only help when
isolation or resources differ.

## Proposal

1. Keep one generic class with labels `self-hosted,linux,x64,nodev2`. Add
   `deploy-nodev2` to the same runner.
2. Keep the shared cache profiles for npm, yarn, pip, and toolcache.
3. Split a class only for a measured need: Docker/Buildx isolation, browser
   bundles, or a different toolchain.
4. Keep `lxc` and the LXD client certificate out of the generic template. Keep
   one deploy-specific runner or class with the `lxc` client, the client
   certificate, and the Caddy root. Route `deploy-nodev2` jobs there. The Caddy
   root alone grants no LXD access.
5. Retire the static `runner-the-clearooor` and `runner-cacmin` users after the
   deploy class passes both workflows.

## Open

- Confirm the chartlamp deploy path. It may use SSH, not `lxc`.
- Measure cache hit rates before merging classes.
