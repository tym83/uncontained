# Cast r5-01-chrome: Google Chrome as a Program. Its open tabs are the state; the Run
# moves from a MacBook to a Windows machine and a macOS machine.
. "$(dirname "$0")/lib.sh"
S=${MAC_AGENT_DIR:?}
tabs() { kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | python3 -c 'import json,sys; d=json.load(sys.stdin); print("saved on", d["machine"], "("+d["os"]+")"); [print("  ", t["url"]) for t in d["tabs"]]'; }
p "kubectl get machines -o custom-columns=NAME:.metadata.name,OS:.status.os,CAPABILITIES:.status.capabilities | grep -E 'NAME|chrome'"
p "kubectl get program chrome -o jsonpath='{.spec}' | python3 -m json.tool"
p "kubectl get run chrome-0 -o wide"
say "open one more tab in Chrome on the MacBook"
PORT=$(head -1 $S/apps/chrome/chrome/DevToolsActivePort)
p "curl -s -X PUT 'http://127.0.0.1:$PORT/json/new?https://github.com/tym83/uncontained' | grep -m1 '\"url\"'"
PAUSE=0 p "sleep 12; kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | python3 -m json.tool"
for m in ${MOVES:-gh-windows gh-macos}; do
  p "kubectl uncontained move chrome-0 --to $m"
  PAUSE=0 p "until kubectl get run chrome-0 -o jsonpath='{.status.machine}' | grep -q $m; do sleep 2; done; sleep 20; kubectl get run chrome-0 -o wide"
  p "kubectl uncontained output chrome-0 | grep -E 'restoring|opened'"
  p "kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | python3 -m json.tool"
done
p "kubectl get run chrome-0 -o jsonpath='{range .status.history[*]}{.since}  {.os}/{.machine}  ({.reason}){\"\\n\"}{end}'"
