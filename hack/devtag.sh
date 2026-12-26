#!/usr/bin/env bash
# The tag of a local development build: dev-<commit>, plus a short hash of the uncommitted changes when the tree is dirty, so the same tag never
# names two different contents. Images (berth, berth-tools), the vendored chart's version and the marker in kubeman all use it.
#   hack/devtag.sh            prints e.g. dev-1a2b3c4 or dev-1a2b3c4-9f8e7d6c
set -euo pipefail
cd "$(dirname "$0")/.."
sha=$(git rev-parse --short=7 HEAD)
dirty=$( { git diff HEAD; git ls-files -o --exclude-standard -z | xargs -0 -r sha256sum; } | sha256sum | cut -c1-8)
if [ -z "$(git status --porcelain --untracked-files=normal -- . ':!.idea' | head -1)" ]; then
  echo "dev-$sha"
else
  echo "dev-$sha-$dirty"
fi
