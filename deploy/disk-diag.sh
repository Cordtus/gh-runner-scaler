#!/usr/bin/env bash
# disk-diag.sh - diagnose why pool9 template clones take ~10 minutes.
# Run ON the nodev2 LXD host: sudo ./deploy/disk-diag.sh [pool]
# Read-only except the final timed write probe (one 1 GiB temp file, deleted).
set -euo pipefail
POOL="${1:-pool9}"

echo "===== 1. pool health (look for CKSUM/READ/WRITE errors, DEGRADED/UNAVAIL) ====="
zpool status -v "$POOL" || exit 1

echo
echo "===== 2. capacity + fragmentation (fragmentation > 60% on raidz hurts) ====="
zpool list -o name,size,alloc,free,fragmentation,capacity,health "$POOL"

echo
echo "===== 3. per-vdev latency (zpool iostat; look at 1m/5m wait + disk await) ====="
zpool iostat -v -y 5 3 "$POOL" || true

echo
echo "===== 4. member devices + SMART health ====="
for disk in $(zpool list -H -v "$POOL" | awk -v p="$POOL" '$1 == p {next} /^mirror|^raidz|^logs|^cache|^spares/ {next} $1 ~ /^(sd[a-z]+|nvme[0-9]+[a-z]*[0-9]*|dm-[0-9]+|-)$/ && $1 != "-" {print $1}' | sort -u); do
  dev="/dev/$disk"
  [[ -b "$dev" ]] || dev=$(lsblk -no pkname "/dev/$disk" 2>/dev/null | head -1 | sed 's|^|/dev/|')
  [[ -b "${dev:-}" ]] || continue
  echo "--- SMART $dev"
  smartctl -H -A -l error "$dev" 2>/dev/null | grep -E "SMART overall|Reallocated_Sector|Current_Pending|Offline_Uncorrectable|UDMA_CRC|Media_Wearout|Percentage Used|Temperature_Celsius" || echo "  (smartctl found nothing notable or is unavailable)"
done

echo
echo "===== 5. timed sync write probe (1 GiB, deleted after) ====="
probe="/${POOL}/disk-diag-probe.bin"
dd if=/dev/zero of="$probe" bs=1M count=1024 conv=fsync oflag=direct 2>&1 | tail -1
rm -f "$probe"
sync
echo "(compare: a healthy SATA SSD raidz writes this in well under 5s)"

echo
echo "===== 6. timed template clone probe (the actual scaler operation) ====="
snap=$(zfs list -H -t snapshot -o name -d 1 "${POOL}/lxd/containers/gh-runner-template" 2>/dev/null | head -1 || true)
if [[ -z "$snap" ]]; then
  echo "  no snapshot of gh-runner-template yet; taking one (read-only, kept)"
  zfs snapshot "${POOL}/lxd/containers/gh-runner-template@diag"
  snap="${POOL}/lxd/containers/gh-runner-template@diag"
fi
time zfs clone "$snap" "${POOL}/lxd/containers/disk-diag-clone"
time zfs destroy "${POOL}/lxd/containers/disk-diag-clone"
echo "(healthy pool: both under 1s; the scaler's 15m clone bound assumes the same)"

echo
echo "===== 7. kernel-level device latency (await > 20ms means the disk is the bottleneck) ====="
iostat -x 5 2 2>/dev/null | grep -E "^(Device|sd[a-z]+|nvme)" | tail -12 || echo "  (sysstat not installed: apt install sysstat)"
echo
echo "Verdict keys: READ/CKSUM errors in (1) => failing disk; high fragmentation in (2) => tune/rebuild;"
echo "await >> 20ms in (4)/(7) or slow probes in (5)/(6) => the pool itself is the bottleneck."
