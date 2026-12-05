#!/usr/bin/env bash
# Inside the Android emulator job: Google Chrome as a Program moves from
# the Linux runner (headless Chrome) to Chrome on the emulator and back,
# with the same tabs. On the phone, tabs are opened by intents from the
# app and read over the DevTools protocol through adbd, which the agent
# Chrome is reached through adbd over Wireless debugging: the app pairs with
# a code this script reads from the screen and passes to the app, as the
# user types it. Leaves the cast
# r5-02-chrome-android, screenshots and logs in e2e/.
#   hack/android-chrome-e2e.sh APK BIN-DIR
set -euo pipefail
APK=$1; BIN=$(cd "$2" && pwd)
mkdir -p e2e; E=$(cd e2e && pwd); W=$(mktemp -d)
PKG=dev.uncontained.agent
export PATH=$BIN:$PATH
"$BIN/uncontained-apiserver" --data-dir "$W/data" --embedded-etcd-dir "$W/etcd" --secure-port 16443 \
  --embedded-etcd-port 12379 --tls-san 10.0.2.2 >"$E/apiserver.log" 2>&1 &
export KUBECONFIG=$W/data/admin.kubeconfig
for i in $(seq 1 120); do [ -f "$KUBECONFIG" ] && kubectl get ns uncontained-system >/dev/null 2>&1 && break; sleep 1; done

# Chrome on the emulator: no first-run screens.
adb shell pm path com.android.chrome
adb shell 'echo "_ --disable-fre --no-default-browser-check --no-first-run" > /data/local/tmp/chrome-command-line'
adb shell am set-debug-app --persistent com.android.chrome
# Chrome asks for notifications on its first pages: answer it in advance.
adb shell pm grant com.android.chrome android.permission.POST_NOTIFICATIONS || true
adb shell am start -W -a android.intent.action.VIEW -d about:blank com.android.chrome >/dev/null
sleep 5

# The app, joined by a deep link, with "Display over other apps" granted.
adb install -r "$APK"
adb shell pm grant $PKG android.permission.POST_NOTIFICATIONS || true
adb shell appops set $PKG SYSTEM_ALERT_WINDOW allow
adb shell dumpsys deviceidle whitelist +$PKG
LINK=$("$BIN/kubectl-uncontained" join pixel-emulator --server https://10.0.2.2:16443)
adb shell "am start -W -a android.intent.action.VIEW -d '$LINK' $PKG"
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=True machine/pixel-emulator --timeout=180s || {
  adb logcat -d -s uncontained-agent:V uncontained:V | tail -50; exit 1; }
kubectl get machine pixel-emulator -o jsonpath='{.status.capabilities}{"\n"}'

# Pair the app with Wireless debugging, as a user would with the code.
. hack/android-ui.sh
P=$(wireless_debugging_on)
read -r CODE PAIR < <(pairing_code app)
echo "pairing the app: code $CODE, pairing port $PAIR, Wireless debugging port $P"
adb shell am broadcast -n $PKG/.PairCommandReceiver --es code "$CODE" --es pair_port "$PAIR" --es connect_port "$P"
for i in $(seq 60); do
  kubectl get machine pixel-emulator -o jsonpath='{.status.capabilities}' | grep -q 'google-chrome@[0-9]*"' && break
  sleep 2
done
adb logcat -d -s uncontained:V | grep -E 'pair|adb check' || true
adb exec-out screencap -p > "$E/app-paired.png" || true
adb shell input keyevent KEYCODE_HOME

# The runner: an agent with headless Chrome.
(umask 077; "$BIN/kubectl-uncontained" join runner --server https://127.0.0.1:16443 > "$W/runner.join")
"$BIN/uncontained-agent" -join-file "$W/runner.join" \
  -state-dir "$W/runner" >"$E/runner-agent.log" 2>&1 &
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=True machine/runner --timeout=60s

cat > "$W/chrome.yaml" <<YAML
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: chrome}
spec:
  replicas: 1
  restartPolicy: Always
  app:
    name: google-chrome
    minMajor: 110 # the emulator image ships Chrome 113
    args: [--headless=new, https://cozystack.io/, https://kubernetes.io/docs/concepts/architecture/]
  state: {adapter: chrome-cdp, intervalSeconds: 10}
YAML

cat > "$W/demo.sh" <<DEMO
. hack/demo/lib.sh
B=$BIN; W=$W
tabs() { kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d | python3 -c 'import json,sys; d=json.load(sys.stdin); print("saved on", d["machine"], "("+d["os"]+")"); [print("  ", t["url"]) for t in d["tabs"]]' 2>/dev/null || echo "no checkpoint"; }
on() { for i in \$(seq 90); do kubectl get run chrome-0 -o jsonpath='{.status.machine}' | grep -qx "\$1" && return 0; sleep 2; done; echo "chrome-0 did not reach \$1"; kubectl get run chrome-0 -o yaml; exit 1; }
first() { for i in \$(seq 60); do kubectl get run chrome-0 >/dev/null 2>&1 && break; sleep 1; done; kubectl uncontained move chrome-0 --to runner >/dev/null 2>&1 || true; on runner; }
# Screenshots for the docs, taken without showing in the recording.
shot() { adb exec-out screencap -p > "$E/\$1.png" 2>/dev/null || true; }
dismiss() { local ui; ui=\$(adb shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1; adb exec-out cat /sdcard/ui.xml 2>/dev/null); for t in 'No thanks' 'Okay' 'Got it' 'Not now'; do printf '%s' "\$ui" | tap "^\$t\$" 2>/dev/null && sleep 1; done; }
switcher() {
  dismiss
  adb shell uiautomator dump /sdcard/ui.xml >/dev/null 2>&1
  adb exec-out cat /sdcard/ui.xml | python3 -c '
import re, sys, xml.etree.ElementTree as ET
for n in ET.fromstring(sys.stdin.read()).iter("node"):
    if n.get("resource-id", "").endswith("tab_switcher_button"):
        x1, y1, x2, y2 = map(int, re.findall(r"\\d+", n.get("bounds"))); print((x1 + x2) // 2, (y1 + y2) // 2); break
' | { read -r x y && adb shell input tap "\$x" "\$y"; }
  sleep 3; shot "\$1"; adb shell input keyevent KEYCODE_BACK; sleep 1
}
say "the app on the phone is paired with Wireless debugging: the agent reads Chrome's tabs through adbd"
p "kubectl get machines -o custom-columns=NAME:.metadata.name,OS:.status.os,CAPABILITIES:.status.capabilities"
p "kubectl apply -f \$W/chrome.yaml"
PAUSE=0 p "first; sleep 15; kubectl get run chrome-0 -o wide"
say "open one more tab in the runner's Chrome"
PORT=\$(head -1 \$W/runner/apps/chrome/chrome/DevToolsActivePort)
p "curl -s -X PUT 'http://127.0.0.1:\$PORT/json/new?https://github.com/tym83/uncontained' | grep -m1 '\"url\"'"
PAUSE=0 p "sleep 12; tabs"
dismiss; shot android-chrome-before-move
adb shell screenrecord --time-limit 170 /sdcard/move.mp4 >/dev/null 2>&1 &
p "kubectl uncontained move chrome-0 --to pixel-emulator"
PAUSE=0 p "on pixel-emulator; sleep 25; kubectl get run chrome-0 -o wide"
p "kubectl uncontained output chrome-0"
p "tabs"
# What the phone saved, for the checks below.
kubectl get run chrome-0 -o jsonpath='{.status.checkpoint.data}' | base64 -d > "$E/phone-checkpoint.json" 2>/dev/null || true
dismiss; shot android-chrome-after-move; switcher android-chrome-tabs-after-move
say "open a tab on the phone by hand, then move Chrome back"
p "adb shell am start -a android.intent.action.VIEW -d https://go.dev/ --ez create_new_tab true com.android.chrome >/dev/null"
PAUSE=0 p "sleep 15; tabs"
switcher android-chrome-tabs-with-local-tab
p "kubectl uncontained move chrome-0 --to runner"
PAUSE=0 p "on runner; sleep 15; kubectl uncontained output chrome-0 | grep -E 'restoring|opened'"
switcher android-chrome-tabs-after-move-back
p "curl -s http://127.0.0.1:\\\$(head -1 \$W/runner/apps/chrome/chrome/DevToolsActivePort)/json/list | python3 -c 'import json,sys; [print(t[\"url\"]) for t in json.load(sys.stdin) if t[\"type\"]==\"page\"]'"
p "kubectl get run chrome-0 -o jsonpath='{range .status.history[*]}{.since}  {.os}/{.machine}  ({.reason}){\"\\\\n\"}{end}'"
DEMO
. hack/android-ui.sh
export -f tap 2>/dev/null || true
asciinema rec -q --overwrite --cols 140 --rows 36 -c "bash $W/demo.sh" "$E/r5-02-chrome-android.cast"
adb exec-out screencap -p > "$E/r5-02-chrome-android.png" || true
sleep 3
adb shell pkill -INT screenrecord || true; sleep 3
adb pull /sdcard/move.mp4 "$E/android-chrome-move.mp4" || true
adb logcat -d -s uncontained-agent:V uncontained:V > "$E/agent.log" || true
kubectl get run chrome-0 -o yaml > "$E/run.yaml"
adb logcat -d | grep -iE 'AdbDebuggingManager|adbwifi' > "$E/adbwifi.log" || true
adb logcat -d -b crash > "$E/crash.log" || true

# Checks: the tabs went to the phone and came back, plus the one opened
# there, without duplicates, and they no longer stay open on the phone.
adb forward tcp:19222 localabstract:chrome_devtools_remote
python3 - "$W" "$E" <<'PY'
import json, sys, urllib.request
W, E = sys.argv[1:]
port = open(f"{W}/runner/apps/chrome/chrome/DevToolsActivePort").readline().strip()
pages = [t["url"] for t in json.load(urllib.request.urlopen(f"http://127.0.0.1:{port}/json/list")) if t["type"] == "page"]
urls = set(pages)
phone = [t["url"] for t in json.load(urllib.request.urlopen("http://127.0.0.1:19222/json/list")) if t["type"] == "page" and t["url"].startswith("http")]
print("phone tabs after the move back:", phone)
assert not phone, f"tabs left behind on the phone: {phone}"
assert len(pages) == len(urls), f"duplicate tabs on the runner: {pages}"
want = ["cozystack.io", "kubernetes.io/docs/concepts/architecture", "github.com/tym83/uncontained", "go.dev"]
hist = open(f"{E}/run.yaml").read()
# Every tab that left the runner must be open, and saved, on the phone.
phone_saved = json.load(open(f"{E}/phone-checkpoint.json"))
print("saved on", phone_saved["machine"], [t["url"] for t in phone_saved["tabs"]])
assert phone_saved["machine"] == "pixel-emulator", "the checkpoint after the move is not the phone's"
lost = [w for w in want[:3] if not any(w in t["url"] for t in phone_saved["tabs"])]
assert not lost, f"tabs lost on the way to the phone: {lost}"
missing = [w for w in want if not any(w in u for u in urls)]
print("runner tabs:", sorted(urls))
assert not missing, f"missing tabs after the round trip: {missing}"
assert "pixel-emulator" in hist, "the Run never reached the emulator"
print("PASS: tabs moved runner -> emulator -> runner")
PY
