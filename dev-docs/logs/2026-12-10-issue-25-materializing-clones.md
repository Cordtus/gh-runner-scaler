# 2026-12-10 — gh-runner-scaler issue #25: overflow clone churn

Investigation and fix for
[Cordtus/gh-runner-scaler#25](https://github.com/Cordtus/gh-runner-scaler/issues/25)
(overflow clones churn: template copy exceeds the 5-min bound, then every
runner class tears the stopped clone down before it starts). Branch
`fix/issue-25-materializing-clones`.

## Root causes found

1. `internal/engine/reconciler.go` scale-down loop: a container whose status
   was `stopped` was scaled down as "container stopped (job complete)" on
   status alone, with no check of the runner's registration/job state for the
   reconciling class and no check of the pool's provisioning state. With a
   shared generic prefix, every class's pass saw the same stopped,
   never-provisioned overflow clone and each ran `scale_down` on it
   (13 "scaled down with cleanup errors" in ~5 min on nodev2).
2. The 5-min `CloneFromTemplate` bound (PR #18) expires fail-closed and
   leaves the half-materialized clone behind; the next pass re-cloned a fresh
   index on top of it (concurrent slow copies), and nothing ever adopted the
   finished copy.
3. The per-prefix shared store from #24 is correct in `wireRunnerGroups`; the
   empty per-class-id dirs on the live host are stale leftovers from the
   pre-#24 naming (tracked as dev-docs/issues.md S-5).

## Fix

- Engine: a stopped container the pool never provisioned (no last-active
  state) is classified as `materializing`, never "job complete". Later passes
  adopt it (start + register) when overflow demand persists, or delete it
  cleanly once no create op is running; fresh clones are held while a
  materializing clone is unresolved, so the churn loop cannot restart.
- Shared store: new `MarkMaterializing`/`GetMaterializing`/`ClearMaterializing`
  on `iface.StateStore` (fsstate `<name>.materializing` files). A clone is
  marked before the copy starts; a class with demand re-stamps it each pass,
  which keeps demand-less sibling classes from deleting it underneath the
  adopter; the mark ages out (15 min) for clean deletion.
- LXD provider: NIC fixes (clear template-inherited volatile MAC, enforce
  managed network, pin static address) extracted to `ensureCloneNIC` and
  re-applied before every `StartContainer`, so an adopted copy — whose
  provisioning never reached the NIC step — can boot. A MAC generated for the
  clone's own first boot is kept (no churn on baseline restarts).
- `wireGroupStates` extracted in `cmd/scaler/main.go` with a regression test
  locking one state store per prefix.

## Verification

`gofmt -l .` clean; `go vet ./...` clean; `go test ./...` all pass (new tests:
engine materializing adoption/deletion/mark-grace/sibling, post-job fast path,
`wireGroupStates` sharing, fsstate mark round trip); `go build` OK. Not
deployed — nodev2 deploy is the maintainer's (needs owner sudo).
