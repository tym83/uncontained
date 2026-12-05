#!/usr/bin/env bash
# Inside the Android emulator job: container images run by the agent in the
# APK, the way a phone runs them. A control plane on the runner, the app
# joined by a deep link, one Program per image placed on the emulator; the
# agent pulls the linux/amd64 variant into the app's files and starts it as
# a process of the app (uid u0_aXX, the app's SELinux domain and seccomp
# filter). Real work is checked through `kubectl uncontained output` and
# over HTTP. adb is used only to install the app, to forward the HTTP
# ports and to collect logs, never to start a program.
#   hack/android-images-e2e.sh APK BIN-DIR TAG
# Writes e2e/matrix-apk.jsonl and the cast e2e/15-android-apk-images.cast.
set -uo pipefail
APK=$1; BIN=$(cd "$2" && pwd); TAG=$3
mkdir -p e2e; E=$(cd e2e && pwd); W=$(mktemp -d)
PKG=dev.uncontained.agent M=pixel-emulator G=ghcr.io/tym83
export PATH=$BIN:$PATH
"$BIN/uncontained-apiserver" --data-dir "$W/data" --embedded-etcd-dir "$W/etcd" --secure-port 16443 \
  --embedded-etcd-port 12379 --tls-san 10.0.2.2 >"$E/apiserver.log" 2>&1 &
export KUBECONFIG=$W/data/admin.kubeconfig
for i in $(seq 1 120); do [ -f "$KUBECONFIG" ] && kubectl get ns uncontained-system >/dev/null 2>&1 && break; sleep 1; done

adb install -r "$APK" || exit 1
adb shell dumpsys package $PKG | grep -m1 targetSdk
adb shell pm grant $PKG android.permission.POST_NOTIFICATIONS || true
adb shell dumpsys deviceidle whitelist +$PKG
LINK=$("$BIN/kubectl-uncontained" join $M --server https://10.0.2.2:16443)
adb shell "am start -W -a android.intent.action.VIEW -d '$LINK' $PKG"
kubectl wait --for=jsonpath='{.status.conditions[0].status}'=True machine/$M --timeout=180s || {
  adb logcat -d -s uncontained-agent:V uncontained:V | tail -50; exit 1; }
adb shell input keyevent KEYCODE_HOME

RESULTS=$E/matrix-apk.jsonl; : >"$RESULTS"
program() { # name image variants-yaml
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: $1}
spec:
  selector: {matchLabels: {uncontained.dev/device: phone}}
  image: $2
  platforms: [linux/amd64]
  restartPolicy: Never
  variants: $3
YAML
}
row() { # image ok detail
  d=$(printf '%s' "$3" | tr '\n\r"' '  '"'"'' | cut -c1-400)
  echo "{\"image\":\"$1\",\"host\":\"android-apk\",\"ok\":$2,\"detail\":\"$d\"}" >>"$RESULTS"
  echo "== $1: ok=$2 $d"
}
why() { kubectl get run $1-$M -o jsonpath='{.status.phase} {.status.message}' 2>/dev/null; echo " | $(kubectl uncontained output $1-$M 2>/dev/null | tail -6)"; }
server() { # name image port expect
  program $1 $2 "[{env: [{name: PORT, value: '$3'}]}]"
  adb forward tcp:$3 tcp:$3 >/dev/null
  ok=false out=""
  for i in $(seq 90); do
    out=$(curl -sf --max-time 3 http://127.0.0.1:$3/) && echo "$out" | grep -q "$4" && { ok=true; break; }
    case $(kubectl get run $1-$M -o jsonpath='{.status.phase}' 2>/dev/null) in Failed|Succeeded) break ;; esac
    sleep 2
  done
  [ $ok = true ] && out="HTTP 200: $out | $(kubectl uncontained output $1-$M | grep -m1 '^image ')" || out="$out | $(why $1)"
  row $1 $ok "$out"
  kubectl delete program $1 --wait=false >/dev/null
}
script() { # name image expect variants-yaml
  program $1 $2 "$4"
  ph=""
  for i in $(seq 90); do
    ph=$(kubectl get run $1-$M -o jsonpath='{.status.phase}' 2>/dev/null)
    case $ph in Succeeded|Failed) break ;; esac
    sleep 2
  done
  out=$(kubectl uncontained output $1-$M 2>/dev/null | tail -3)
  ok=false; [ "$ph" = Succeeded ] && echo "$out" | grep -q "$3" && ok=true
  [ $ok = true ] || out="$out | $(why $1)"
  row $1 $ok "$out"
  kubectl delete program $1 --wait=false >/dev/null
}

server unc-hello $G/unc-hello:$TAG 18080 unc-hello
server caddy $G/unc-caddy:$TAG 18081 caddy
server py-hello $G/unc-py-hello:$TAG 18082 py-hello
script python $G/unc-conv-python:$TAG 42 "[{args: [-c, 'import platform; print(6*7, platform.libc_ver())']}]"
script busybox $G/unc-conv-busybox:$TAG 42 "[{args: [-c, 'echo \$((6*7)); id']}]"

# When a glibc program dies of SIGSYS, the system call the app's seccomp
# filter refused: the image's loader under strace, as a Program of the app.
if ! jq -e 'select(.image=="python") | .ok' "$RESULTS" >/dev/null; then
  cat <<YAML | kubectl apply -f - >/dev/null
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: diag}
spec:
  selector: {matchLabels: {uncontained.dev/device: phone}}
  image: $G/unc-conv-python:$TAG
  platforms: [linux/amd64]
  restartPolicy: Never
  variants: [{command: [strace, -f, '\${UNC_ROOTFS}/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2', --library-path, '\${UNC_ROOTFS}/lib/x86_64-linux-gnu:\${UNC_ROOTFS}/usr/lib/x86_64-linux-gnu:\${UNC_ROOTFS}/usr/local/lib', '\${UNC_ROOTFS}/usr/local/bin/python3', -c, 'print(42)']}]
YAML
  for i in $(seq 60); do case $(kubectl get run diag-$M -o jsonpath='{.status.phase}' 2>/dev/null) in Succeeded|Failed) break ;; esac; sleep 2; done
  kubectl uncontained output diag-$M > "$E/diag-strace.txt" 2>&1
  tail -25 "$E/diag-strace.txt"
fi

# The cast: one Program again, seen from kubectl.
cat > "$W/demo.sh" <<DEMO
set -x
kubectl get machine $M -o wide
kubectl apply -f - <<'YAML'
apiVersion: uncontained.dev/v1alpha1
kind: Program
metadata: {name: py}
spec:
  selector: {matchLabels: {uncontained.dev/device: phone}}
  image: $G/unc-conv-python:$TAG
  platforms: [linux/amd64]
  restartPolicy: Never
  variants: [{args: [-c, 'import os, platform; print("python", platform.python_version(), "uid", os.getuid(), "on", platform.release())']}]
YAML
kubectl wait --for=jsonpath='{.status.phase}'=Succeeded run/py-$M --timeout=120s
kubectl get runs -o wide
kubectl uncontained output py-$M
DEMO
asciinema rec -q --overwrite -c "bash $W/demo.sh" "$E/15-android-apk-images.cast" || true
adb exec-out screencap -p > "$E/android-apk.png" || true
adb shell run-as $PKG cat files/agent.log > "$E/agent.log" 2>/dev/null || adb logcat -d -s uncontained-agent:V > "$E/agent.log"
# seccomp and SELinux denials of the app's processes, if any
adb logcat -d | grep -iE 'audit|seccomp|SIGSYS|avc: denied' > "$E/logcat-denials.txt" || true
adb shell dmesg 2>/dev/null | grep -iE 'audit|seccomp' >> "$E/logcat-denials.txt" || true
jq -r '"\(.image)\t\(.ok)\t\(.detail[0:200])"' "$RESULTS"
# unc-hello is the floor: if a static binary does not run, the app cannot exec
jq -e 'select(.image=="unc-hello") | .ok' "$RESULTS" >/dev/null
