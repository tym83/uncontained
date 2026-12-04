#!/usr/bin/env bash
# Patched copies of dependencies for the operating systems upstream does not
# build for (the BSDs, illumos, Plan 9). Each patched module has a directory
# ports/<module path with / as _>@<version>/ with a file MODULE naming the
# module and version and unified diffs (<name>.patch, one per system or
# topic, applied in name order) against the module as published. Builds for those systems use a go.work that replaces
# the modules with patched copies under .ports/; go.mod stays as it is.
#
#   hack/ports.sh prepare        copy and patch every module, write .ports/go.work
#   hack/ports.sh build GOOS/GOARCH [pkg...]   build with the patched modules
#   hack/ports.sh diff module@version [name]   refresh ports/<module>/<name>.patch
#                                              from .ports/ (one patch per system)
#   hack/ports.sh new module@version           start patching another module
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT=$PWD
OUT=$ROOT/.ports
MODCACHE=$(go env GOMODCACHE)

dirname_of() { echo "${1//\//_}"; }          # module@version -> ports dir name

pristine() { # module@version -> path in the module cache
  local m=${1%@*} v=${1#*@}
  go mod download "$m@$v" >/dev/null
  # The module cache escapes upper-case letters as !lower.
  local esc; esc=$(echo "$m" | sed -E 's/([A-Z])/!\L\1/g')
  echo "$MODCACHE/$esc@$v"
}

copy() { # module@version
  local src; src=$(pristine "$1")
  local dst=$OUT/$(dirname_of "$1")
  rm -rf "$dst"; mkdir -p "$dst"
  cp -R "$src/." "$dst/"; chmod -R u+w "$dst"
  # A module published without go.mod (+incompatible) needs one to be a
  # replacement; its requirements come from the main module.
  [ -f "$dst/go.mod" ] || printf 'module %s\n\ngo 1.21\n' "${1%@*}" > "$dst/go.mod"
  echo "$dst"
}

prepare() {
  mkdir -p "$OUT"
  {
    echo "go $(go mod edit -json | python3 -c 'import json,sys; print(json.load(sys.stdin)["Go"])')"
    echo "use $ROOT"
  } > "$OUT/go.work"
  for p in ports/*@*/; do
    [ -d "$p" ] || continue
    p=${p%/}
    local mv dst f
    mv=$(cat "$p/MODULE")
    dst=$(copy "$mv")
    for f in "$p"/*.patch; do
      [ -e "$f" ] || continue
      patch -s -p1 -d "$dst" < "$f"
    done
    # Unversioned, so that it also wins over a replace in go.mod.
    echo "replace ${mv%@*} => $dst" >> "$OUT/go.work"
  done
  cat "$OUT/go.work"
}

build() { # GOOS/GOARCH [pkg...]
  local t=$1; shift
  [ -f "$OUT/go.work" ] || prepare >/dev/null
  local pkgs=("$@"); [ ${#pkgs[@]} -gt 0 ] || pkgs=(./cmd/uncontained-apiserver)
  GOWORK=$OUT/go.work CGO_ENABLED=0 GOOS=${t%/*} GOARCH=${t#*/} go build -o "out/${t//\//-}/" "${pkgs[@]}"
}

diff_one() { # module@version [name]: refresh ports/<module>/<name>.patch
  local mv=$1 name=${2:-ports} src dir tmp f
  src=$(pristine "$mv")
  dir=ports/$(dirname_of "$mv")
  mkdir -p "$dir"
  tmp=$(mktemp -d)
  mkdir "$tmp/a" "$tmp/b"
  cp -R "$src/." "$tmp/a/"; chmod -R u+w "$tmp/a"
  # The go.mod that copy() generates for a module without one is not part
  # of any patch.
  [ -f "$tmp/a/go.mod" ] || printf 'module %s\n\ngo 1.21\n' "${mv%@*}" > "$tmp/a/go.mod"
  # The base is the module with the module's other patches applied, so
  # each patch (one per system or topic) stays separate.
  for f in "$dir"/*.patch; do
    [ -e "$f" ] && [ "$f" != "$dir/$name.patch" ] || continue
    patch -s -p1 -d "$tmp/a" < "$f"
  done
  cp -R "$OUT/$(dirname_of "$mv")/." "$tmp/b/"
  # git diff: no timestamps, and paths a/... b/... for patch -p1.
  (cd "$tmp" && git diff --no-index --no-color --src-prefix= --dst-prefix= a b > "$ROOT/$dir/$name.patch") || true
  [ -s "$dir/$name.patch" ] || rm -f "$dir/$name.patch"
  chmod -R u+w "$tmp"; rm -rf "$tmp"
  echo "$dir/$name.patch: $(grep -c '^[-+][^-+]' "$dir/$name.patch" 2>/dev/null || echo 0) changed lines"
}

new() { mkdir -p "ports/$(dirname_of "$1")"; echo "$1" > "ports/$(dirname_of "$1")/MODULE"; copy "$1"; }

cmd=${1:?prepare|build|diff|new}; shift
case $cmd in
  prepare) prepare ;;
  build) build "$@" ;;
  new) new "$1" ;;
  diff) diff_one "$@" ;;
esac
