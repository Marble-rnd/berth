#!/usr/bin/env bash
# Copies the local chart into a kubeman worktree as vendor/charts/berth, stamped like a release but with the dev tag, so the chart's default image
# tags (provisioner and berth-tools follow appVersion) point at the dev images that `make dev-push` pushed. It commits nothing: a person reviews the
# diff and opens the PR; merging deploys (Argo CD syncs marble-workers).
#   hack/vendor-to-kubeman.sh [kubeman-worktree]     default: ../kubeman-workers
# It only adds and overwrites files. A file that the old vendored copy has and the new chart does not (a renamed or removed template) is listed at the
# end for a person to delete: this script never deletes anything.
# Local-first mode only: the vendored copy then matches no release. The marker file .berth-source records which berth commit it came from.
set -euo pipefail
cd "$(dirname "$0")/.."
K=${1:-../kubeman-workers}
[ -d "$K/vendor/charts" ] || { echo "$K is not a kubeman worktree (no vendor/charts)" >&2; exit 2; }
TAG=$(hack/devtag.sh)
T=$(mktemp -d)
helm package charts/berth --version "0.1.0-$TAG" --app-version "$TAG" --destination "$T" >/dev/null
mkdir -p "$T/new"
tar xzf "$T"/berth-*.tgz -C "$T/new"
mkdir -p "$K/vendor/charts/berth"
# files only in the old copy, found before overwriting
( cd "$K/vendor/charts/berth" && find . -type f ! -name .berth-source | sort ) > "$T/old.list"
( cd "$T/new/berth" && find . -type f | sort ) > "$T/new.list"
comm -23 "$T/old.list" "$T/new.list" > "$T/stale.list"
cp -a "$T/new/berth/." "$K/vendor/charts/berth/"
cat > "$K/vendor/charts/berth/.berth-source" <<M
# Written by berth hack/vendor-to-kubeman.sh. A local-first development copy of the chart, not a release.
berth-commit: $(git rev-parse HEAD)
berth-tree: $([ -z "$(git status --porcelain --untracked-files=normal -- . ':!.idea' | head -1)" ] && echo clean || echo "dirty (uncommitted changes)")
dev-tag: $TAG
vendored: $(date -u +%Y-%m-%dT%H:%MZ)
images: ghcr.io/marble-rnd/berth:$TAG and ghcr.io/marble-rnd/berth-tools:$TAG and ghcr.io/marble-rnd/berth-toolbox:$TAG (x86 only, from make dev-push)
M
echo "vendored $TAG into $K/vendor/charts/berth"
if [ -s "$T/stale.list" ]; then
  echo "STALE: these files are in the old vendored copy but not in the new chart; delete them (git -C $K rm ...):"
  sed "s#^\./#  vendor/charts/berth/#" "$T/stale.list"
fi
# validate: the whole kubeman build, then the chart with the berth Application's own values
if [ -f "$K/system-apps/berth/application.yaml" ]; then
  kubectl kustomize "$K/system-apps/" > "$T/all.yaml"
  if grep -q placeholder "$T/all.yaml"; then echo "placeholders left in the kustomize build" >&2; exit 1; fi
  yq 'select(.kind=="Application" and .metadata.name=="berth") | .spec.source.helm.valuesObject' "$T/all.yaml" > "$T/values.yaml"
  helm template berth "$K/vendor/charts/berth" -n berth-system -f "$T/values.yaml" > "$T/render.yaml"
  echo "kustomize build ok; chart renders: $(grep -c '^kind:' "$T/render.yaml") objects"
fi
# the chart's default image tags are the dev tag: a merge before the images exist would leave the cluster pulling nothing
for img in berth berth-tools berth-toolbox; do
  if ! docker buildx imagetools inspect "ghcr.io/marble-rnd/$img:$TAG" >/dev/null 2>&1; then
    echo "WARNING: ghcr.io/marble-rnd/$img:$TAG is not pushed yet. Run make dev-push before this PR is merged." >&2
  fi
done
case "$TAG" in dev-*-*) echo "WARNING: the berth tree is dirty, so $TAG names uncommitted changes. Commit first, then make dev-push and make dev-vendor, so the tag is dev-<commit>." >&2;; esac
echo "next: review 'git -C $K diff --stat', commit on a branch, open the PR (marble-workers is synced live by Argo CD)"
