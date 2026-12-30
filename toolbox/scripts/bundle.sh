#!/bin/sh
# Runs in the Alpine builder. Copies git, curl, ssh, rsync, bash, zsh, nano, vim and htop out of Alpine with the libraries they need and the musl loader, and makes every ELF file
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

# putso TOOL SRC DEST: a shared object that a program loads itself (a zsh module): installed under /out/TOOL/DEST with its libraries, rpath pointing at the tool's lib/
putso() {
  t=$1; src=$2; dest=$3
  install -D -m0755 "$src" "$OUT/$t/$dest"
  libs "$t" "$src"
  patchelf --set-rpath "\$ORIGIN/$(up "$dest")lib" "$OUT/$t/$dest"
}

# terminfo TOOL: the terminal descriptions a shell or editor needs when the image has no terminfo database (a bare Alpine has none): a short list, found in Alpine's
# ncurses-terminfo, copied under /out/TOOL/share/terminfo (the wrappers add that directory to TERMINFO_DIRS, after the image's own)
terminfo() {
  t=$1
  for n in xterm xterm-256color xterm-color xterm-16color xterm-direct xterm-kitty screen screen-256color tmux tmux-256color linux vt100 vt220 ansi dumb rxvt rxvt-256color alacritty foot wezterm st-256color; do
    f=$(find /usr/share/terminfo /etc/terminfo -path "*/$n" \( -type f -o -type l \) 2>/dev/null | head -1)
    [ -n "$f" ] || continue
    d="$OUT/$t/share/terminfo/$(basename "$(dirname "$f")")"
    mkdir -p "$d" && cp -L "$f" "$d/$n"
  done
  [ -e "$OUT/$t/share/terminfo/x/xterm-256color" ] || { echo "bundle.sh: no terminfo for xterm-256color" >&2; exit 1; }
}

# --- bash: a login shell and the scripts' interpreter; readline and ncurses come along
put bash /bin/bash libexec/bash
terminfo bash

# --- zsh: the binary, its modules (loaded with dlopen: each gets its libraries and an rpath to the tool's lib/) and its functions (completion, prompts)
put zsh /bin/zsh libexec/zsh
zv=$(ls /usr/lib/zsh)
find "/usr/lib/zsh/$zv" -name '*.so' | while read -r m; do
  rel=${m#/usr/lib/zsh/$zv/}
  putso zsh "$m" "lib/zsh/$zv/$rel"
done
mkdir -p "$OUT/zsh/share/zsh" && cp -a "/usr/share/zsh/$zv" "$OUT/zsh/share/zsh/"
terminfo zsh

# --- nano: the binary and its syntax files (a separate Alpine package)
put nano /usr/bin/nano libexec/nano
mkdir -p "$OUT/nano/share/nano" && cp /usr/share/nano/*.nanorc "$OUT/nano/share/nano/"
terminfo nano

# --- vim: the binary (vi, view and ex are links to it: vim decides what it is from its name) and the runtime files it needs for syntax, indent and file types,
# without the documentation, tutor, translations, spelling and printing files, which are most of the size
put vim /usr/bin/vim libexec/vim
for n in vi view ex; do ln -s vim "$OUT/vim/libexec/$n"; done
vv=$(ls /usr/share/vim)
mkdir -p "$OUT/vim/share/vim/$vv" "$OUT/vim/share/licenses"
for f in "/usr/share/vim/$vv"/*; do
  case "$(basename "$f")" in doc|tutor|lang|spell|print|tools|bitmaps) continue ;; esac
  cp -a "$f" "$OUT/vim/share/vim/$vv/"
done
cp "/usr/share/vim/$vv/doc/uganda.txt" "$OUT/vim/share/licenses/vim-license.txt"
terminfo vim

# --- htop: one binary and ncurses; it reads /proc (in a lease: the lease's own processes), and needs a terminal description
put htop /usr/bin/htop libexec/htop
terminfo htop

# a loader and libstdc++/libgcc for node: the unofficial musl builds of Node (what nvm installs on Alpine) link them dynamically and Alpine's base has neither
mkdir -p "$OUT/nvm/lib"
for l in libstdc++.so.6 libgcc_s.so.1; do install -m0755 "/usr/lib/$l" "$OUT/nvm/lib/$l"; done
