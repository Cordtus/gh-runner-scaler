#!/usr/bin/env bash
set -euo pipefail

template=${1:-gh-runner-template}
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

status="$(/snap/bin/lxc info "$template" 2>&1 | awk '/^Status:/ {print $2}')"
if [[ "${status}" != "STOPPED" ]]; then
  echo "refusing to mutate template $template: lxc info reports status '${status:-<no Status line>}'" >&2
  echo "--- lxc info head (for diagnosis) ---" >&2
  /snap/bin/lxc info "$template" 2>&1 | head -5 >&2
  exit 1
fi

/snap/bin/lxc start "$template"
trap '/snap/bin/lxc stop "$template" --force >/dev/null 2>&1 || true' EXIT
LXC_BIN=/snap/bin/lxc "${script_dir}/wait-for-lxc-ready.sh" "$template"
/snap/bin/lxc exec "$template" -- bash -ceu '
systemctl disable --now promtail.service 2>/dev/null || true
rm -rf /home/runner/_diag/* /home/runner/_work/*
install -d -m 0755 /var/lib/promtail /etc/gh-runner-observability
printf "%s\n" "[Unit]" "Description=Promtail log shipper for the current ephemeral runner" "After=network-online.target" "" "[Service]" "Type=simple" "ExecStart=/usr/local/bin/promtail -config.file=/etc/gh-runner-observability/promtail.yml" "Restart=no" "" "[Install]" "WantedBy=multi-user.target" > /etc/systemd/system/promtail.service
# A freshly started container may not have systemd on the bus yet; the unit
# file above is installed either way and a failed reload only delays it.
timeout 60 bash -c "until systemctl is-system-running >/dev/null 2>&1; do sleep 2; done" || true
systemctl daemon-reload 2>/dev/null || true
systemctl disable promtail.service 2>/dev/null || true
'
/snap/bin/lxc stop "$template"
trap - EXIT
echo "prepared stopped template $template for managed runner observability"
