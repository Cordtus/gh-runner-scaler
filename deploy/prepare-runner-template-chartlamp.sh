#!/usr/bin/env bash
# prepare-runner-template-chartlamp.sh - build the chartlamp runner template
# from the current generalized template. Run on the runner host.
#
# Usage: sudo ./deploy/prepare-runner-template-chartlamp.sh [source-template]
# Requires: CHARTLAMP_PG_PASSWORD in the environment — the baked `chartlamp`
# postgres role password that chartlamp-server CI authenticates with.
# Result: stopped container gh-runner-template-chartlamp with:
#   - everything the generalized template has (copied)
#   - native postgresql-15 (server enabled at boot); nested-docker postgres is
#     unusable on LXC runners: AppArmor denies the unix-socket bind
#   - role `chartlamp` (password auth over TCP; CI waits `pg_isready -h
#     127.0.0.1 -U chartlamp`, then TypeORM connects over 127.0.0.1)
#   - the document-conversion toolchain: LibreOffice (writer/calc), ImageMagick,
#     Ghostscript, poppler-utils, fonts-noto-color-emoji
set -euo pipefail

SRC="${1:-gh-runner-template}"
DST="gh-runner-template-chartlamp"

if [[ -z "${CHARTLAMP_PG_PASSWORD:-}" ]]; then
  echo "refusing: CHARTLAMP_PG_PASSWORD is not set (the baked chartlamp role password)"
  exit 1
fi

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

echo "== installing postgres and the document-conversion toolchain"
lxc exec "$DST" -- env DEBIAN_FRONTEND=noninteractive bash -c '
  set -e
  apt-get update -q
  apt-get install -yq postgresql libreoffice-writer libreoffice-calc \
    imagemagick ghostscript poppler-utils fonts-noto-color-emoji
  systemctl enable postgresql
'

echo "== creating the chartlamp role"
lxc exec "$DST" -- su - postgres -c "
  psql -v ON_ERROR_STOP=1 --set=pw=\"$CHARTLAMP_PG_PASSWORD\" <<'SQL'
SELECT format('CREATE ROLE chartlamp LOGIN PASSWORD %L', :'pw')
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'chartlamp') \gexec
ALTER ROLE chartlamp LOGIN PASSWORD :'pw';
SQL
"

echo "== verifying postgres accepts TCP password auth"
lxc exec "$DST" -- bash -c "PGPASSWORD='$CHARTLAMP_PG_PASSWORD' pg_isready -h 127.0.0.1 -U chartlamp" \
  || lxc exec "$DST" -- bash -c "PGPASSWORD='$CHARTLAMP_PG_PASSWORD' psql -h 127.0.0.1 -U chartlamp -d postgres -c 'SELECT 1'"

echo "== stopping template"
lxc stop "$DST"
echo "== done: $DST (stopped, ready as a [[runner_classes]] template)"
