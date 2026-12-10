#!/usr/bin/env bash
# Inside the Android emulator job of the stand-agent workflow: join the
# emulator to a running control plane as pixel-emulator, through
# oidc-proxy on the runner (the job's OIDC token, refreshed), pair the app
# with Wireless debugging so that Chrome's tabs can be saved, and keep it
# up for a while, taking a screenshot every 10 seconds.
#   hack/stand-android.sh APK OIDC-PROXY SERVER MINUTES
set -euo pipefail
APK=$1 PROXY=$2 SERVER=$3 MINUTES=$4
PKG=dev.uncontained.agent
mkdir -p e2e; E=$(cd e2e && pwd)
tok=$RUNNER_TEMP/token
refresh() { curl -sf -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=uncontained" | python3 -c 'import json,sys; print(json.load(sys.stdin)["value"])' > $tok.new && mv $tok.new $tok; }
refresh
(while true; do sleep 240; refresh || true; done) &
"$PROXY" -listen 0.0.0.0:18443 -target "$SERVER" -token-file $tok > "$E/oidc-proxy.log" 2>&1 &

# Chrome without first-run screens.
adb shell 'echo "_ --disable-fre --no-default-browser-check --no-first-run" > /data/local/tmp/chrome-command-line'
adb shell am set-debug-app --persistent com.android.chrome
# Chrome asks for notifications on its first pages: answer it in advance.
adb shell pm grant com.android.chrome android.permission.POST_NOTIFICATIONS || true
adb shell am start -W -a android.intent.action.VIEW -d about:blank com.android.chrome >/dev/null; sleep 5

adb install -r "$APK"
adb shell pm grant $PKG android.permission.POST_NOTIFICATIONS || true
adb shell appops set $PKG SYSTEM_ALERT_WINDOW allow
adb shell dumpsys deviceidle whitelist +$PKG
LINK="uncontained://join?server=$(python3 -c 'import urllib.parse; print(urllib.parse.quote("http://10.0.2.2:18443", safe=""))')&token=via-proxy&name=pixel-emulator"
adb shell "am start -W -a android.intent.action.VIEW -d '$LINK' $PKG"
# Wait for the machine through the proxy; on failure show why and stop.
ready=
for i in $(seq 36); do
  st=$(curl -s -m 5 http://127.0.0.1:18443/apis/uncontained.dev/v1alpha1/machines/pixel-emulator | python3 -c 'import json,sys; d=json.load(sys.stdin); print([c["status"] for c in d.get("status",{}).get("conditions",[]) if c["type"]=="Ready"])' 2>&1)
  echo "machine: $st"
  case $st in *True*) ready=1; break ;; esac
  sleep 10
done
if [ -z "$ready" ]; then
  tail -20 "$E/oidc-proxy.log"
  adb logcat -d -s uncontained-agent:V uncontained:V AndroidRuntime:E | tail -40
  exit 1
fi

. hack/android-ui.sh
P=$(wireless_debugging_on)
read -r CODE PAIR < <(pairing_code stand)
adb shell am broadcast -n $PKG/.PairCommandReceiver --es code "$CODE" --es pair_port "$PAIR" --es connect_port "$P" >/dev/null
sleep 10; adb shell input keyevent KEYCODE_HOME
adb logcat -d -s uncontained:V | grep -E 'pair|adb check' | cut -c1-160 || true

end=$(( $(date +%s) + MINUTES * 60 ))
i=0
while [ "$(date +%s)" -lt "$end" ]; do
  adb exec-out screencap -p > "$E/android-$(printf %04d $i).png" 2>/dev/null || true
  i=$((i + 1)); sleep 10
done
adb logcat -d -s uncontained-agent:V uncontained:V > "$E/agent.log" || true
