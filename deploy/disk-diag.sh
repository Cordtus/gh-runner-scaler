#!/usr/bin/env bash
# disk-diag.sh - diagnose why pool9 template clones take ~10 minutes.
# Run ON the nodev2 LXD host: sudo ./deploy/disk-diag.sh [pool]
# Read-only except the final timed write probe (one 1 GiB temp file, deleted)
# and one timed ZFS clone (created, destroyed). Every section is non-fatal.
set -uo pipefail
POOL="${1:-pool9}"

echo "===== 1. pool health (look for CKSUM/READ/WRITE errors, DEGRADED/UNAVAIL) ====="
zpool status -v "$POOL" 2>&1 | head -30

echo
echo "===== 2. capacity, fragmentation, mountpoint, dataset flags ====="
zpool list -o name,size,alloc,free,fragmentation,capacity,health "$POOL" 2>&1
zfs get -H -o property,value mountpoint,compression,encryption,used "$POOL" 2>/dev/null
echo "-- LXD storage backends --"
lxc storage list 2>/dev/null || echo "  (lxc storage list failed)"
echo "-- zfs.clone_copy / driver (false clone_copy means every copy is a byte-copy) --"
lxc info 2>/dev/null | grep -iE "zfs|clone_copy|driver" | head -6

echo
echo "===== 3. member devices + SMART health ====="
zpool list -H -v "$POOL" 2>/dev/null | awk -v p="$POOL" '
  $1 == p {next}
  /^mirror|^raidz|^logs|^cache|^spares/ {next}
  $1 ~ /^(sd[a-z]+|nvme[0-9]+[a-z]*[0-9]*|-)$/ {print $1}' | sort -u |
while read -r disk; do
  dev="/dev/$disk"
  [[ -b "$dev" ]] || dev=$(lsblk -no pkname "/dev/$disk" 2>/dev/null | head -1 | sed 's|^|/dev/|')
  [[ -b "${dev:-}" ]] || continue
  echo "--- SMART $dev"
  smartctl -H -A -l error "$dev" 2>/dev/null | grep -E "SMART overall|Reallocated_Sector|Current_Pending|Offline_Uncorrectable|UDMA_CRC|Media_Wearout|Percentage Used|Temperature_Celsius" || echo "  (nothing notable or smartctl unavailable)"
done

echo
echo "===== 4. timed sync write probe (1 GiB, deleted after) ====="
# LXD-managed pools mount at /var/snap/lxd/common/mnt/<pool> (snap) or
# /var/lib/lxd/storage-pools/<pool> (deb); the ZFS mountpoint property is 'legacy'.
mp=$(findmnt -n -o TARGET -S "$POOL" 2>/dev/null | head -1)
[[ -z "$mp" ]] && mp=$(find /var/snap/lxd/common/mnt /var/lib/lxd/storage-pools -maxdepth 1 -type d -name "$POOL" 2>/dev/null | head -1)
if [[ -n "$mp" && -w "$mp" ]]; then
  probe="$mp/disk-diag-probe.bin"
  dd if=/dev/zero of="$probe" bs=1M count=1024 conv=fsync 2>&1 | tail -1
  rm -f "$probe"; sync
  echo "(healthy NVMe: this is seconds; compare against the clone time below)"
else
  echo "  skipped: no writable mount found for $pool-label '$POOL' (legacy mountpoint, LXD-managed)"
  echo "  write speed is secondary anyway: section 5's clone probe is the operation that matters"
fi

echo
echo "===== 5. THE decisive probe: a real LXD template copy (stopped, deleted after) ====="
if lxc list --format csv -c n | grep -q "^scaler-probe,$"; then
  lxc delete --force scaler-probe
fi
time lxc copy gh-runner-template scaler-probe --instance-only
lxc start scaler-probe && lxc stop scaler-probe -N 30 || true
time lxc delete --force scaler-probe
echo "(healthy ZFS: the copy is 1-2s. If this takes minutes, LXD is byte-copying;"
echo " check compression/encryption/clone_copy in section 2, not the disk.)"

echo
echo "===== 6. kernel device latency (await >> 5ms on NVMe = hot queue, not disk fault) ====="
iostat -x 5 2 2>/dev/null | grep -E "^(Device|sd[a-z]+|nvme)" | tail -10 || echo "  (sysstat not installed: apt install sysstat)"
