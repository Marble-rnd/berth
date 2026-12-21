# kind node image without the DMI bind mounts over /sys.
#
# The stock kind entrypoint bind-mounts fake files over
# /sys/class/dmi/id/product_{name,uuid} and /sys/devices/virtual/dmi/id/product_uuid.
# Those overmounts make the node's /sys "not fully visible", so runc cannot mount
# a fresh sysfs inside a user namespace and every pod with hostUsers: false fails:
#   error mounting "sysfs" to rootfs at "/sys": operation not permitted
# Berth pods use hostUsers: false.
#
# Only the three `mount -o ro,bind` lines are removed. The /kind/product_* files
# are still created, because a containerd createContainer hook copies them into
# every container. Side effect: the node itself reports the host's real DMI
# product_uuid, so nodes on one host share it (kind issue #1027); harmless here.
ARG KIND_NODE_VERSION=v1.37.0
FROM kindest/node:${KIND_NODE_VERSION}
RUN sed -i -E 's|^([[:space:]]*)mount -o ro,bind /kind/product_.*$|\1true # bind mount removed: breaks userns sysfs mounts|' /usr/local/bin/entrypoint \
 && test "$(grep -c 'bind mount removed' /usr/local/bin/entrypoint)" = 3 \
 && ! grep -E 'mount -o ro,bind /kind/product_' /usr/local/bin/entrypoint \
 && bash -n /usr/local/bin/entrypoint
