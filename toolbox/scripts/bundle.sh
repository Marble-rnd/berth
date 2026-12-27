#!/bin/sh
# Runs in the Alpine builder. Copies git, curl, ssh and rsync out of Alpine with the libraries they need and the musl loader, and makes every ELF file
# relocatable: its interpreter is the loader *inside the same tool directory* at the fixed path the pod mounts it at (/opt/berth-tools/<tool>/lib/ld-musl-*),
# and its rpath is $ORIGIN-relative. So a tool runs on any image (glibc or musl, any distribution) without touching the image's own libc.
#   bundle.sh   (no arguments; writes /out/<tool>/...)
set -eu
ARCH=$(uname -m)                       # x86_64 | aarch64
LD=ld-musl-$ARCH.so.1
ROOT=/opt/berth-tools                  # where the pod mounts each tool: /opt/berth-tools/<tool> (the interpreter path below depends on it)
OUT=/out

is_elf() { [ "$(od -An -tx1 -N4 "$1" 2>/dev/null | tr -d ' \n')" = 7f454c46 ]; }

# up PATH: "../" for every directory level in PATH (a file at bin/git needs ../ to reach lib/)
up() { d=$(dirname "$1"); r=""; while [ "$d" != "." ] && [ "$d" != "/" ]; do r="$r../"; d=$(dirname "$d"); done; printf '%s' "$r"; }

# libs TOOL SRC: copy the shared libraries SRC needs into /out/TOOL/lib, each with rpath $ORIGIN, and the musl loader once
libs() {
  t=$1; src=$2
  mkdir -p "$OUT/$t/lib"
  [ -e "$OUT/$t/lib/$LD" ] || install -m0755 "/lib/$LD" "$OUT/$t/lib/$LD"
  ldd "$src" 2>/dev/null | awk '/=>/ && $3 ~ /^\// {print $3}' | while read -r l; do
    b=$(basename "$l")
    case "$b" in libc.musl-*|ld-musl-*) continue ;; esac
    [ -e "$OUT/$t/lib/$b" ] && continue
    install -m0755 "$l" "$OUT/$t/lib/$b"
    patchelf --set-rpath '$ORIGIN' "$OUT/$t/lib/$b"
  done
}

# put TOOL SRC DEST: install SRC as /out/TOOL/DEST; an ELF file also gets its libraries and is made relocatable
put() {
  t=$1; src=$2; dest=$3
  install -D -m0755 "$src" "$OUT/$t/$dest"
  if is_elf "$src"; then
    libs "$t" "$src"
    patchelf --set-interpreter "$ROOT/$t/lib/$LD" --set-rpath "\$ORIGIN/$(up "$dest")lib" "$OUT/$t/$dest"
  fi
}

# --- git: the wrapper (bin/git) finds libexec/git-core and the templates; the real files live under libexec/git-core
for f in /usr/libexec/git-core/*; do
  [ -d "$f" ] && continue
  n=$(basename "$f")
  # git-core holds dozens of hard links to one binary: keep one copy and symlink the others (a link is run under its own name, which is what git dispatches on)
  if [ "$n" != git ] && [ "$f" -ef /usr/libexec/git-core/git ]; then mkdir -p "$OUT/git/libexec/git-core"; ln -s git "$OUT/git/libexec/git-core/$n"; continue; fi
  put git "$f" "libexec/git-core/$n"
done
for d in /usr/libexec/git-core/*/; do [ -d "$d" ] && mkdir -p "$OUT/git/libexec/git-core" && cp -a "$d" "$OUT/git/libexec/git-core/"; done
mkdir -p "$OUT/git/share/git-core" && cp -a /usr/share/git-core/templates "$OUT/git/share/git-core/"

# --- curl
put curl /usr/bin/curl libexec/curl

# --- openssh client (ssh and friends are used by their own names; scp and sftp need a wrapper that tells them where ssh is)
for b in ssh ssh-keygen ssh-add ssh-agent ssh-keyscan; do [ -e "/usr/bin/$b" ] && put ssh "/usr/bin/$b" "bin/$b"; done
for b in scp sftp; do [ -e "/usr/bin/$b" ] && put ssh "/usr/bin/$b" "libexec/$b"; done

# --- rsync
put rsync /usr/bin/rsync bin/rsync

# a loader and libstdc++/libgcc for node: the unofficial musl builds of Node (what nvm installs on Alpine) link them dynamically and Alpine's base has neither
mkdir -p "$OUT/nvm/lib"
for l in libstdc++.so.6 libgcc_s.so.1; do install -m0755 "/usr/lib/$l" "$OUT/nvm/lib/$l"; done
