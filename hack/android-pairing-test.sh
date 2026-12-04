#!/usr/bin/env bash
# Tests pkg/adb against the emulator's real adbd: turns on Wireless
# debugging, opens "Pair device with pairing code", reads the code and
# port from the screen, and runs TestRealAdbd on the device as the shell
# user (the app's agent runs there as the app, which works the same way).
#   hack/android-pairing-test.sh ADB-TEST-BINARY
set -euo pipefail
BIN=$1
mkdir -p e2e; E=$(cd e2e && pwd)
dump() { adb shell uiautomator dump /sdcard/ui.xml >/dev/null; adb exec-out cat /sdcard/ui.xml; }
tap() { # tap the centre of the first node whose text matches $1
  python3 -c '
import re, sys, xml.etree.ElementTree as ET
pat = re.compile(sys.argv[1])
for n in ET.fromstring(sys.stdin.read()).iter("node"):
    if pat.search(n.get("text", "")):
        x1, y1, x2, y2 = map(int, re.findall(r"\d+", n.get("bounds")))
        print((x1 + x2) // 2, (y1 + y2) // 2); break
' "$1" | { read -r x y || { echo "no node matching $1" >&2; return 1; }; adb shell input tap "$x" "$y"; }
}
# Wireless debugging needs a Wi-Fi connection: the emulator's AndroidWifi.
adb shell svc wifi enable || true
for i in $(seq 60); do
  adb shell dumpsys wifi 2>/dev/null | grep -q 'Supplicant state: COMPLETED' && break
  [ $((i % 10)) = 5 ] && adb shell cmd wifi connect-network AndroidWifi open >/dev/null 2>&1 || true
  sleep 2
done
adb shell cmd wifi status | head -3 || true
adb shell settings put global development_settings_enabled 1
adb shell settings put global adb_wifi_enabled 1
# Android asks once whether to allow wireless debugging on this network.
# adbd logs the port it listens on ("adbwifi started on port N").
port() { adb logcat -d -s adbd:I | grep -o 'adbwifi started on port [0-9]*' | tail -1 | grep -o '[0-9]*$' || true; }
P=
for i in $(seq 40); do
  P=$(port)
  [ -n "$P" ] && break
  # adbd gives up if Wi-Fi was not connected when the setting changed.
  if [ $((i % 15)) = 0 ]; then
    adb shell settings put global adb_wifi_enabled 0; sleep 1; adb shell settings put global adb_wifi_enabled 1
  fi
  ui=$(dump || true)
  if grep -q 'Always allow on this network' <<<"$ui"; then
    tap 'Always allow on this network' <<<"$ui" || true
    sleep 1; dump | tap '^(Allow|ALLOW)$' || true
  fi
  sleep 2
done
if [ -z "$P" ]; then
  dump > "$E/no-wireless-debugging.xml" || true
  adb exec-out screencap -p > "$E/no-wireless-debugging.png" || true
  adb shell dumpsys wifi | grep -m3 -E 'mWifiInfo|Wi-Fi is' || true
  adb shell settings get global adb_wifi_enabled
  adb logcat -d | grep -iE 'AdbDebuggingManager|adbwifi|adb_wifi' | tail -20 || true
  echo "wireless debugging did not start"; exit 1
fi
sleep 3; P=$(port)
echo "wireless debugging port: $P"
adb shell am start -a android.settings.APPLICATION_DEVELOPMENT_SETTINGS --es :settings:fragment_args_key toggle_adb_wireless >/dev/null
sleep 3
for i in $(seq 8); do
  dump > "$E/developer-options.xml"
  tap '^Wireless debugging$' < "$E/developer-options.xml" 2>/dev/null && break
  adb shell input swipe 500 1500 500 700 300; sleep 1
done
sleep 3
dump > "$E/wireless-debugging.xml"
tap 'Pair device with pairing code' < "$E/wireless-debugging.xml"
sleep 3
dump > "$E/pairing-dialog.xml"
adb exec-out screencap -p > "$E/pairing-dialog.png"
read -r CODE PAIR < <(python3 -c '
import re, sys, xml.etree.ElementTree as ET
texts = [n.get("text", "") for n in ET.parse(sys.argv[1]).iter("node")]
code = next(t for t in texts if re.fullmatch(r"\d{6}", t))
port = next(re.search(r":(\d+)$", t).group(1) for t in texts if re.search(r"\d+\.\d+\.\d+\.\d+:\d+$", t))
print(code, port)' "$E/pairing-dialog.xml")
echo "pairing code $CODE on port $PAIR"
adb push "$BIN" /data/local/tmp/adb.test >/dev/null
adb shell chmod 755 /data/local/tmp/adb.test
adb shell "cd /data/local/tmp && UNC_ADB_CODE=$CODE UNC_ADB_PAIR=127.0.0.1:$PAIR UNC_ADB_CONNECT=127.0.0.1:$P HOME=/data/local/tmp TMPDIR=/data/local/tmp ./adb.test -test.v -test.run 'TestRealAdbd|TestSPAKE2'" | tee "$E/pairing-test.txt"
grep -q '^--- PASS: TestRealAdbd' "$E/pairing-test.txt"
