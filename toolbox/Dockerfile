# berth-toolbox: the tools a lease can ask for (berth up IMAGE --tools git,uv,...), added to ANY image at the start of a lease. One directory per tool under
# /tools/<name>; the pod mounts the ones the lease asked for at /opt/berth-tools/<name> (an image volume with a subPath each), so a lease sees only its own.
# Every tool runs on glibc and on musl images, without anything from the image: the programs that need libraries (git, curl, ssh, rsync) are the Alpine
# (musl) builds copied out with their libraries and the musl loader and made relocatable (scripts/bundle.sh); the rest are static binaries.
# Build context is this directory:  docker build -t berth-toolbox toolbox/   (add --build-arg STRICT_PINS=0 to try a new version: see versions.env)
# Contract and layout: docs/toolbox.md. Licences and sources: share/licenses/NOTICE inside the image.

FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS base

# --- static downloads, checksummed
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
  case "$TARGETARCH" in amd64) UVARCH=x86_64 ;; arm64) UVARCH=aarch64 ;; esac
  get "https://github.com/jqlang/jq/releases/download/jq-${JQ_VERSION}/jq-linux-${ARCH_GO}" "$(pin JQ_SHA256)" jq
  get "https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_${ARCH_GO}" "$(pin YQ_SHA256)" yq
  get "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-${UVARCH}-unknown-linux-musl.tar.gz" "$(pin UV_SHA256)" uv.tgz
  get "https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_${ARCH_GO}.tar.gz" "$(pin GH_SHA256)" gh.tgz
  get "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${ARCH_GO}/kubectl" "$(pin KUBECTL_SHA256)" kubectl
  get "https://github.com/nvm-sh/nvm/archive/refs/tags/${NVM_VERSION}.tar.gz" "${NVM_SHA256}" nvm.tgz
  mkdir -p /out/jq/bin /out/yq/bin /out/uv/bin /out/gh/bin /out/kubectl/bin /out/nvm/share
  install -m0755 jq /out/jq/bin/jq
  install -m0755 yq /out/yq/bin/yq
  install -m0755 kubectl /out/kubectl/bin/kubectl
  tar xzf uv.tgz && install -m0755 "uv-${UVARCH}-unknown-linux-musl/uv" "uv-${UVARCH}-unknown-linux-musl/uvx" /out/uv/bin/
  tar xzf gh.tgz && install -m0755 "gh_${GH_VERSION}_linux_${ARCH_GO}/bin/gh" /out/gh/bin/gh
  tar xzf nvm.tgz && d="nvm-${NVM_VERSION#v}" && mkdir -p /out/nvm/share/nvm && install -m0644 "$d/nvm.sh" "$d/LICENSE.md" /out/nvm/share/nvm/ && install -m0755 "$d/nvm-exec" /out/nvm/share/nvm/
EOF

# --- the programs that come from Alpine, made relocatable
FROM base AS apk
ARG STRICT_PINS=1
RUN --mount=type=bind,source=versions.env,target=/v/versions.env <<'EOF'
#!/bin/sh
set -eu
  . /v/versions.env
  apk add --no-cache patchelf musl-utils libstdc++ libgcc \
    "git=${GIT_APK}" "curl=${CURL_APK}" "openssh-client-default=${OPENSSH_APK}" "rsync=${RSYNC_APK}"
EOF
COPY scripts/bundle.sh /usr/local/bin/bundle.sh
RUN mkdir -p /out/share/licenses && sh /usr/local/bin/bundle.sh \
 && apk list --installed 2>/dev/null | cut -d' ' -f1 | sort > /out/share/licenses/alpine-packages.txt && test -s /out/share/licenses/alpine-packages.txt

# --- the one glibc library node needs that a bare Debian lacks: libatomic (Node's official builds link it; debian:13 does not ship it)
FROM public.ecr.aws/docker/library/debian:13@sha256:db311a288aef4e4e0a3c2c1de9a948150774c7a16ac449fc117c899faff8902c AS glibc
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends libatomic1 >/dev/null \
 && mkdir -p /out/nvm/lib-glibc /out/share/licenses && cp -L "$(find /usr/lib -name libatomic.so.1 | head -1)" /out/nvm/lib-glibc/libatomic.so.1 \
 && dpkg-query -W libatomic1 > /out/share/licenses/debian-packages.txt && test -s /out/nvm/lib-glibc/libatomic.so.1

# --- assemble /tools: per-tool directories with their wrappers and environment fragments
FROM base AS assemble
COPY --from=fetch /out /tools
COPY --from=apk /out /tools
COPY --from=glibc /out /tools
COPY wrappers/git /tools/git/bin/git
COPY wrappers/curl /tools/curl/bin/curl
COPY wrappers/scp wrappers/sftp /tools/ssh/bin/
COPY scripts/nvm /tools/nvm/bin/nvm
COPY env/ /tmp/env/
RUN set -eu; for t in /tmp/env/*.sh; do n=$(basename "$t" .sh); [ -d "/tools/$n" ] && install -m0644 "$t" "/tools/$n/env.sh"; done; \
    chmod 0755 /tools/git/bin/git /tools/curl/bin/curl /tools/ssh/bin/scp /tools/ssh/bin/sftp /tools/nvm/bin/nvm; \
    ls /tools
COPY NOTICE /tools/NOTICE
COPY licenses /tools/licenses

FROM scratch
LABEL org.opencontainers.image.source="https://github.com/Marble-rnd/berth" \
      org.opencontainers.image.description="berth-toolbox: git, curl, ssh, rsync, jq, yq, nvm, uv, gh and kubectl, mounted into a lease on request" \
      org.opencontainers.image.licenses="Apache-2.0 AND GPL-2.0-only AND GPL-2.0-or-later AND MIT AND BSD-2-Clause AND BSD-3-Clause AND ISC AND curl"
COPY --from=assemble /tools /tools
