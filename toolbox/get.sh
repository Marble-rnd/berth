# Source me (needs TARGETARCH, which BuildKit sets: `ARG TARGETARCH` in the Dockerfile stage).
# Same helper as custom-images' scripts/get.sh, reduced to what the overlay needs.
#   ARCH_GO         amd64 | arm64     crun, buildx
#   ARCH_UNAME      x86_64 | aarch64  docker, compose, slirp4netns
arch_names() {
  case "${TARGETARCH:?TARGETARCH is not set: add ARG TARGETARCH to the Dockerfile stage}" in
    amd64) ARCH_GO=amd64 ARCH_UNAME=x86_64 ;;
    arm64) ARCH_GO=arm64 ARCH_UNAME=aarch64 ;;
    *) echo "unsupported architecture: $TARGETARCH (amd64 and arm64 are built)" >&2; return 1 ;;
  esac
}

# pin NAME: the value of NAME_AMD64 or NAME_ARM64 for this build (a checksum). Empty when it is not set.
pin() {
  local v="${1}_${TARGETARCH^^}"
  printf '%s' "${!v:-}"
}

# get URL SHA256 [FILE]: download URL into the current directory and check its sha256. An empty SHA256 means "not pinned yet": refused unless
# STRICT_PINS=0 (to try a new version). The computed checksum is printed, to be pinned in versions.env.
get() {
  local f=${3:-$(basename "$1")}
  curl -fsSL --retry 3 -o "$f" "$1"
  if [ -n "${2:-}" ]; then
    echo "$2  $f" | sha256sum -c -
  else
    echo "UNPINNED $f sha256=$(sha256sum "$f" | cut -d' ' -f1)" >&2
    [ "${STRICT_PINS:-1}" = 0 ] || { echo "refusing an unpinned download of $f (build with STRICT_PINS=0 to allow it)" >&2; return 1; }
  fi
}

arch_names
