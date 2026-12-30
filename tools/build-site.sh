#!/usr/bin/env bash
# Build the site: the lab under lab/ and the handbook under handbook/. GitHub
# Pages and the image of the lab both serve this directory.
#
#   tools/build-site.sh <directory>
set -euo pipefail

out=${1:?name the output directory}
root=$(cd "$(dirname "$0")/.." && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)

"$root/web/build.sh" "$out" lab
(cd "$root/handbook" && go run . -out "$out/handbook")
cat > "$out/index.html" <<'HTML'
<!doctype html>
<html lang="en">
<meta charset="utf-8">
<title>Lab and handbook</title>
<meta http-equiv="refresh" content="0; url=lab/">
<p><a href="lab/">Lab</a>, <a href="handbook/">handbook</a></p>
</html>
HTML
