#!/usr/bin/env bash
# Prefer the kind node image in hack/kind-node: it makes this permanent. This script is for a cluster that already exists.
# kind nodes cannot start hostUsers:false pods out of the box: inside the node container /sys is read-only and has
# kind's fake DMI files mounted over it, and the kernel refuses a fresh sysfs mount from a user namespace unless an
# existing sysfs is writable and not overmounted. This makes /sys plain on every node. Not persistent: re-run after
# a node (container) restart.  Usage: kind-userns-fix.sh [cluster-name]
set -euo pipefail
cluster="${1:-berth}"
for node in $(kind get nodes --name "$cluster"); do
  docker exec "$node" sh -c '
    mount -o remount,rw /sys
    for f in product_uuid product_name; do umount /sys/devices/virtual/dmi/id/$f 2>/dev/null || true; umount /sys/devices/virtual/dmi/id/$f 2>/dev/null || true; done'
  echo "fixed /sys on $node"
done
