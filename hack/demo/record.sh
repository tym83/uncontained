#!/usr/bin/env bash
# Record a demo script as an asciinema cast, a GIF and plain text in
# docs/casts/. usage: hack/demo/record.sh NAME (runs hack/demo/NAME.sh)
set -euo pipefail
cd "$(dirname "$0")/../.."
n=$1; out=docs/casts/$n
asciinema rec -q --overwrite --cols 140 --rows 36 -c "bash hack/demo/$n.sh" "$out.cast"
agg --cols 140 --rows 36 --font-size 14 "$out.cast" "$out.gif" >/dev/null
python3 - "$out.cast" > "$out.txt" <<'PY'
import json, re, sys
text = ""
with open(sys.argv[1]) as f:
    next(f)
    for line in f:
        ev = json.loads(line)
        if ev[1] == "o":
            text += ev[2]
text = re.sub(r"\x1b\[[0-9;?]*[A-Za-z]", "", text).replace("\r", "")
print(text)
PY
ls -la "$out".*
