#!/usr/bin/env bash
# Make the tree that is published as the catalog artifact.
#
#   stage.sh <new directory> <version>
#
# The version is vX.Y.Z, or "dev" for a sandbox; "dev" takes the control plane
# of the latest release, because that image is published by release.yaml.
#
# In the repository the static-site library is a symlink in two charts. Flux
# leaves symlinks out of an artifact, so here they become files. The handbook
# is built into its chart, and the versions are filled in.
set -euo pipefail

out=${1:?name a new directory}
version=${2:?say which version: vX.Y.Z or dev}
root=$(cd "$(dirname "$0")/../.." && pwd)

if [ "$version" = dev ]; then
  chart_version=0.0.0-dev
  # Not git describe: on a pull request it finds no tag with the git 2.56.1 of
  # the runners, although the tags are there.
  control_plane=${CONTROL_PLANE:-$(git -C "$root" tag --merged HEAD --sort=v:refname --list 'v*' | tail -n 1)}
  if [ -z "$control_plane" ]; then
    echo "stage.sh: no release tag in the history; fetch the tags, or set CONTROL_PLANE" >&2
    exit 1
  fi
elif [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  chart_version=${version#v}
  control_plane=$version
else
  echo "stage.sh: $version is not vX.Y.Z" >&2
  exit 2
fi
if [ -e "$out" ]; then
  echo "stage.sh: $out exists; name a new directory" >&2
  exit 2
fi

mkdir -p "$(dirname "$out")"
cp -RL "$root/marketplace/repos/uncontained" "$out"
packages=$(cd "$out/packages" && pwd)

(cd "$root/handbook" && go run . -out "$packages/apps/uncontained-handbook/site")

for chart in "$packages"/apps/*/Chart.yaml "$packages/system/uncontained-rd/Chart.yaml"; do
  sed -i.orig "s/^version: .*/version: $chart_version/" "$chart"
done
sed -i.orig -e "s|\(ghcr.io/tym83/uncontained-apiserver\):dev|\1:$control_plane|" \
  -e "s|\(ghcr.io/tym83/uncontained-[a-z]*\):dev|\1:$version|" "$packages"/apps/*/values.yaml
find "$packages" -name '*.orig' -delete

echo "$out: uncontained $version, control plane $control_plane"
