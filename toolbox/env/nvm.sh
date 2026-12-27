# berth tool nvm: environment (sourced by berth-session and by the login-shell profile snippet; POSIX sh, idempotent).
# The versions live in the home ($HOME/.nvm), so they persist with --home and are gone with an ephemeral home.
NVM_DIR=${NVM_DIR:-$HOME/.nvm}; export NVM_DIR
NVM_SYMLINK_CURRENT=true; export NVM_SYMLINK_CURRENT
if mkdir -p "$NVM_DIR" 2>/dev/null; then
  # `nvm exec` and `nvm run` look for nvm-exec in $NVM_DIR
  [ -e "$NVM_DIR/nvm-exec" ] || ln -s /opt/berth-tools/nvm/share/nvm/nvm-exec "$NVM_DIR/nvm-exec" 2>/dev/null
fi
case ":$PATH:" in *":$NVM_DIR/current/bin:"*) ;; *) PATH="$NVM_DIR/current/bin:$PATH" ;; esac
export PATH
# Alpine: the official Node binaries need glibc, so nvm (which knows Alpine from /etc/alpine-release) asks for the unofficial musl builds, and those need
# libstdc++ and libgcc, which the Alpine base image does not have: the tool brings them, found through LD_LIBRARY_PATH only when the image lacks its own.
if [ -f /etc/alpine-release ]; then
  : "${NVM_NODEJS_ORG_MIRROR:=https://unofficial-builds.nodejs.org/download/release}"; export NVM_NODEJS_ORG_MIRROR
  if [ ! -e /usr/lib/libstdc++.so.6 ]; then
    case ":${LD_LIBRARY_PATH:-}:" in *":/opt/berth-tools/nvm/lib:"*) ;; *) LD_LIBRARY_PATH="/opt/berth-tools/nvm/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"; export LD_LIBRARY_PATH ;; esac
  fi
fi
# glibc images: the official Node builds link libatomic, which a bare Debian lacks (a glibc build of it comes with the tool; nothing else is in that directory)
if [ ! -f /etc/alpine-release ]; then
  _berth_a=
  for _berth_f in /usr/lib/*-linux-gnu/libatomic.so.1 /lib/*-linux-gnu/libatomic.so.1 /usr/lib64/libatomic.so.1 /usr/lib/libatomic.so.1; do [ -e "$_berth_f" ] && { _berth_a=1; break; }; done
  if [ -z "$_berth_a" ]; then
    case ":${LD_LIBRARY_PATH:-}:" in *":/opt/berth-tools/nvm/lib-glibc:"*) ;; *) LD_LIBRARY_PATH="/opt/berth-tools/nvm/lib-glibc${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"; export LD_LIBRARY_PATH ;; esac
  fi
  unset _berth_a _berth_f
fi
