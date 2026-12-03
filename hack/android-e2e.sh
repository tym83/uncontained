#!/usr/bin/env bash
# Inside the Android emulator job: a control plane on the runner, the APK
# joined to it by a deep link, a Program whose Run must succeed on the
# emulator. Leaves a cast, a screenshot and a screen recording in e2e/.
#   hack/android-e2e.sh APK BIN-DIR
set -euo pipefail
APK=$1; BIN=$(cd "$2" && pwd)
mkdir -p e2e; E=$(cd e2e && pwd); W=$(mktemp -d)
"$BIN/uncontained-apiserver" --data-dir "$W/data" --embedded-etcd-dir "$W/etcd" --secure-port 16443 \
  --embedded-etcd-port 12379 --tls-san 10.0.2.2 >"$E/apiserver.log" 2>&1 &
export KUBECONFIG=$W/data/admin.kubeconfig
for i in $(seq 1 120); do [ -f "$KUBECONFIG" ] && kubectl get ns uncontained-system >/dev/null 2>&1 && break; sleep 1; done
LINK=$("$BIN/kubectl-uncontained" join pixel-emulator --server https://10.0.2.2:16443)
adb install -r "$APK"
adb shell pm grant dev.uncontained.agent android.permission.POST_NOTIFICATIONS || true
adb shell dumpsys deviceidle whitelist +dev.uncontained.agent
adb shell screenrecord --time-limit 120 /sdcard/e2e.mp4 &
REC=$!
adb shell "am start -W -a android.intent.action.VIEW -d '$LINK' dev.uncontained.agent"
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=True machine/pixel-emulator --timeout=180s || {
  adb shell run-as dev.uncontained.agent cat files/agent.log | tail -50; exit 1; }
cat > "$W/demo.sh" <<DEMO
set -x
kubectl get machines -o wide
kubectl apply -f examples/hello.yaml
sleep 8
kubectl get runs -o wide
$BIN/kubectl-uncontained output hello-pixel-emulator
DEMO
asciinema rec -q --overwrite -c "bash $W/demo.sh" "$E/android-emulator.cast"
asciinema cat "$E/android-emulator.cast" > "$E/android-emulator.txt" 2>/dev/null || cp "$E/android-emulator.cast" "$E/android-emulator.txt"
adb exec-out screencap -p > "$E/android-emulator.png"
kill $REC || true; sleep 3
adb pull /sdcard/e2e.mp4 "$E/android-emulator.mp4" || true
adb shell run-as dev.uncontained.agent cat files/agent.log > "$E/agent.log" || true
[ "$(kubectl get run hello-pixel-emulator -o jsonpath='{.status.phase}')" = Succeeded ]
echo PASS
