#!/usr/bin/env bash
# prepare-runner-template-rust.sh - build the rust runner template from the
# current generalized template. Run on the runner host.
#
# Usage: sudo ./deploy/prepare-runner-template-rust.sh [source-template]
# Result: stopped container gh-runner-template-rust with:
#   - everything the generalized template has (copied)
#   - rustup with the current `stable` toolchain + rustfmt/clippy
#   - the 1.74.0 toolchain + wasm32-unknown-unknown target (CosmWasm pin,
#     cw-gas-test's rust-toolchain.toml)
#   - a prewarmed cargo registry (migrated into the shared cache volume on
#     the first runner start by the cache-profile symlink logic)
set -euo pipefail

SRC="${1:-gh-runner-template}"
DST="gh-runner-template-rust"

if lxc list --format csv | grep -q "^$DST,"; then
  echo "refusing: $DST already exists"
  exit 1
fi

echo "== copying $SRC -> $DST"
lxc copy "$SRC" "$DST" --instance-only
lxc start "$DST"
for i in $(seq 1 40); do
  lxc exec "$DST" -- true 2>/dev/null && break
  sleep 3
done
lxc exec "$DST" -- true

echo "== installing rust toolchains"
lxc exec "$DST" -- su - runner -c '
  set -e
  curl https://sh.rustup.rs -sSf | sh -s -- -y --profile minimal --default-toolchain stable
  . "$HOME/.cargo/env"
  rustup component add rustfmt clippy
  rustup toolchain install 1.74.0 --profile minimal --target wasm32-unknown-unknown
  # prewarm the registry index so the first job does not eat the network
  cargo new /tmp/prewarm >/dev/null 2>&1
  cd /tmp/prewarm && echo "anyhow = \"1\"" >> Cargo.toml && cargo build -q 2>/dev/null || true
  cd / && rm -rf /tmp/prewarm
'

echo "== versions baked:"
lxc exec "$DST" -- su - runner -c '. "$HOME/.cargo/env"; rustup toolchain list; cargo --version'

echo "== stopping template"
lxc stop "$DST"
echo "== done: $DST (stopped, ready as a [[runner_classes]] template)"
