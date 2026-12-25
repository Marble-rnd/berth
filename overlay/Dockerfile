# berth-tools: what berth adds to any image at the start of a lease, instead of baking it into the image. Rootless Docker (engine, CLI, compose,
# buildx, crun), the helpers rootless needs, and berth's start scripts. FROM scratch, all static, so the same files run on glibc and musl images.
# Build context is this directory:  docker build -t berth-tools overlay/   (add --build-arg STRICT_PINS=0 to try a new version: see versions.env)
# Contract and layout: docs/overlay.md. Licences and sources of every component: share/licenses/NOTICE inside the image.

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS base

# --- upstream binaries, checksummed
FROM base AS fetch
ARG TARGETARCH
ARG STRICT_PINS=1
RUN apk add --no-cache bash curl ca-certificates-bundle
COPY get.sh /usr/local/lib/get.sh
WORKDIR /dl
RUN --mount=type=bind,source=versions.env,target=/v/versions.env <<'EOF'
#!/bin/bash
set -euo pipefail
  . /v/versions.env; . /usr/local/lib/get.sh
  d=https://download.docker.com/linux/static/stable/${ARCH_UNAME}
  get "$d/docker-${DOCKER_VERSION}.tgz" "$(pin DOCKER_SHA256)"
  get "$d/docker-rootless-extras-${DOCKER_VERSION}.tgz" "$(pin ROOTLESS_EXTRAS_SHA256)"
  get "https://github.com/containers/crun/releases/download/${CRUN_VERSION}/crun-${CRUN_VERSION}-linux-${ARCH_GO}" "$(pin CRUN_SHA256)" crun
  get "https://github.com/docker/compose/releases/download/v${COMPOSE_VERSION}/docker-compose-linux-${ARCH_UNAME}" "$(pin COMPOSE_SHA256)" docker-compose
  get "https://github.com/docker/buildx/releases/download/${BUILDX_VERSION}/buildx-${BUILDX_VERSION}.linux-${ARCH_GO}" "$(pin BUILDX_SHA256)" docker-buildx
  get "https://github.com/rootless-containers/slirp4netns/releases/download/${SLIRP4NETNS_VERSION}/slirp4netns-${ARCH_UNAME}" "$(pin SLIRP4NETNS_SHA256)" slirp4netns
  mkdir -p /out/bin /out/libexec /out/cli-plugins
  tar xzf "docker-${DOCKER_VERSION}.tgz" && tar xzf "docker-rootless-extras-${DOCKER_VERSION}.tgz"
  install -m0755 docker/docker /out/bin/docker
  # the daemon side, not for a person: no ctr (23 MB)
  for f in dockerd containerd containerd-shim-runc-v2 docker-init docker-proxy runc; do install -m0755 "docker/$f" "/out/libexec/$f"; done
  install -m0755 docker-rootless-extras/rootlesskit docker-rootless-extras/dockerd-rootless.sh /out/libexec/
  install -m0755 crun slirp4netns /out/libexec/
  install -m0755 docker-compose docker-buildx /out/cli-plugins/
EOF

# --- small static pieces upstream does not ship statically
FROM base AS shadow
ARG TARGETARCH
RUN apk add --no-cache bash build-base curl xz linux-headers libcap-dev libcap-static autoconf automake libtool gettext-dev bison flex pkgconf
COPY get.sh /usr/local/lib/get.sh
WORKDIR /src
# newuidmap and newgidmap from shadow: rootlesskit needs them to map a range of ids; static, no setuid (the init container gives them file capabilities)
RUN --mount=type=bind,source=versions.env,target=/v/versions.env <<'EOF'
#!/bin/bash
set -euo pipefail
  . /v/versions.env; . /usr/local/lib/get.sh
  get "https://github.com/shadow-maint/shadow/releases/download/${SHADOW_VERSION}/shadow-${SHADOW_VERSION}.tar.xz" "$SHADOW_SHA256"
  tar xf "shadow-${SHADOW_VERSION}.tar.xz" && cd "shadow-${SHADOW_VERSION}"
  ./configure --disable-nls --disable-shared --enable-static --without-libpam --without-selinux --without-audit --without-acl --without-attr \
    --without-su --without-tcb --without-bcrypt --without-yescrypt --without-libbsd LDFLAGS="-static" >/tmp/configure.log 2>&1 || { tail -30 /tmp/configure.log; exit 1; }
  make -C lib -j"$(nproc)" >/tmp/make-lib.log 2>&1 || { tail -30 /tmp/make-lib.log; exit 1; }
  make -C src -j"$(nproc)" newuidmap newgidmap LDFLAGS="-all-static" >/tmp/make-src.log 2>&1 || { tail -30 /tmp/make-src.log; exit 1; }
  install -D src/newuidmap /out/newuidmap && install -D src/newgidmap /out/newgidmap && strip /out/newuidmap /out/newgidmap
EOF

FROM base AS iproute2
ARG TARGETARCH
RUN apk add --no-cache bash build-base curl xz linux-headers libmnl-dev libmnl-static bison flex pkgconf libcap-dev libcap-static bsd-compat-headers
COPY get.sh /usr/local/lib/get.sh
WORKDIR /src
# a real `ip` with tuntap: busybox's has none, and rootlesskit needs `ip tuntap add` for its slirp4netns network
RUN --mount=type=bind,source=versions.env,target=/v/versions.env <<'EOF'
#!/bin/bash
set -euo pipefail
  . /v/versions.env; . /usr/local/lib/get.sh
  get "https://mirrors.edge.kernel.org/pub/linux/utils/net/iproute2/iproute2-${IPROUTE2_VERSION}.tar.xz" "$IPROUTE2_SHA256"
  tar xf "iproute2-${IPROUTE2_VERSION}.tar.xz" && cd "iproute2-${IPROUTE2_VERSION}"
  ./configure >/tmp/cfg.log 2>&1 || { tail -20 /tmp/cfg.log; exit 1; }
  make -k -j"$(nproc)" SUBDIRS="lib ip" SHARED_LIBS=n LDFLAGS=-static CCOPTS="-O2 -D_GNU_SOURCE -include endian.h -include sys/types.h -include stdint.h" >/tmp/make.log 2>&1 || true
  test -x ip/ip || { tail -25 /tmp/make.log; exit 1; }
  strip ip/ip && install -D ip/ip /out/ip
EOF

FROM base AS iptables
ARG TARGETARCH
RUN apk add --no-cache bash build-base curl xz linux-headers libmnl-dev libmnl-static libnftnl-dev bison flex pkgconf autoconf automake libtool
COPY get.sh /usr/local/lib/get.sh
WORKDIR /src
# dockerd's bridge network needs iptables (legacy: it needs the netfilter modules in the node kernel; checked on kind and on AL2023 6.18)
RUN --mount=type=bind,source=versions.env,target=/v/versions.env <<'EOF'
#!/bin/bash
set -euo pipefail
  . /v/versions.env; . /usr/local/lib/get.sh
  get "https://www.netfilter.org/pub/iptables/iptables-${IPTABLES_VERSION}.tar.xz" "$IPTABLES_SHA256"
  tar xf "iptables-${IPTABLES_VERSION}.tar.xz" && cd "iptables-${IPTABLES_VERSION}"
  ./configure --disable-shared --enable-static --disable-nftables --disable-devel --disable-nfsynproxy --disable-bpf-compiler >/tmp/cfg.log 2>&1 || { tail -20 /tmp/cfg.log; exit 1; }
  make -j"$(nproc)" LDFLAGS=-all-static CFLAGS="-O2 -D_GNU_SOURCE -D__UAPI_DEF_ETHHDR=0" >/tmp/make.log 2>&1 || { tail -25 /tmp/make.log; exit 1; }
  strip iptables/xtables-legacy-multi && install -D iptables/xtables-legacy-multi /out/xtables-legacy-multi
EOF

FROM base AS berthc
RUN apk add --no-cache build-base linux-headers libcap-dev libcap-static
COPY src /src
# berth's own: sudo (carries file capabilities iff the lease may use it) and berthcap (sets them, in an init container with no libcap-utils)
RUN mkdir -p /out && gcc -static -O2 -o /out/sudo /src/sudo.c && gcc -static -O2 -o /out/berthcap /src/berthcap.c -lcap && strip /out/sudo /out/berthcap

# --- busybox for the places with no tools (this container and the user's image), and a CA bundle (minimal images have none; dockerd needs one)
FROM base AS apk
RUN apk add --no-cache busybox-static ca-certificates-bundle libcap-static libmnl-static \
 && mkdir -p /out/etc/ssl /out/share/licenses \
 && cp /bin/busybox.static /out/busybox && cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/ \
 && apk list --installed 2>/dev/null | grep -E '^(busybox-static|ca-certificates-bundle|libcap-static|libmnl-static|musl)-[0-9]' | cut -d' ' -f1 | sort > /out/share/licenses/alpine-packages.txt \
 && test -s /out/share/licenses/alpine-packages.txt

# --- the bundle: bin is what a person finds on PATH, libexec is what the daemon and the init containers use, cli-plugins is found by the docker CLI
FROM base AS assemble
COPY --from=fetch /out /bundle
COPY --from=shadow /out/newuidmap /out/newgidmap /bundle/libexec/
COPY --from=iproute2 /out/ip /bundle/libexec/ip
COPY --from=iptables /out/xtables-legacy-multi /bundle/libexec/xtables-legacy-multi
COPY --from=berthc /out/sudo /bundle/bin/sudo
COPY --from=berthc /out/berthcap /bundle/libexec/berthcap
COPY --from=apk /out/busybox /bundle/libexec/busybox
COPY --from=apk /out/etc /bundle/etc
COPY --from=apk /out/share /bundle/share
COPY scripts/berth-session /bundle/bin/berth-session
COPY scripts/berth-init scripts/berth-prepare scripts/berth-overlay /bundle/libexec/
COPY scripts/daemon.json /bundle/etc/daemon.json
COPY NOTICE /bundle/share/licenses/NOTICE
COPY licenses /bundle/share/licenses/texts
RUN for n in iptables ip6tables iptables-save iptables-restore ip6tables-save ip6tables-restore; do ln -s xtables-legacy-multi "/bundle/libexec/$n"; done \
 && chmod 0755 /bundle/bin/* /bundle/libexec/* /bundle/cli-plugins/* \
 && chmod 0644 /bundle/etc/daemon.json /bundle/etc/ssl/ca-certificates.crt /bundle/share/licenses/NOTICE

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/Marble-rnd/berth" \
      org.opencontainers.image.description="berth-tools: rootless Docker and berth's start scripts, added to any image at the start of a lease" \
      org.opencontainers.image.licenses="Apache-2.0 AND GPL-2.0-only AND GPL-2.0-or-later AND MPL-2.0 AND BSD-3-Clause AND MIT"
COPY --from=assemble /bundle /bundle
