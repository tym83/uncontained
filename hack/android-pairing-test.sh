#!/usr/bin/env bash
# Tests pkg/adb against the emulator's real adbd: turns on Wireless
# debugging, opens "Pair device with pairing code", reads the code and
# port from the screen, and runs TestRealAdbd on the device as the shell
# user (the app's agent runs there as the app, which works the same way).
#   hack/android-pairing-test.sh ADB-TEST-BINARY
set -euo pipefail
BIN=$1
mkdir -p e2e; E=$(cd e2e && pwd)
adb shell settings put global development_settings_enabled 1
adb shell settings put global adb_wifi_enabled 1
for i in $(seq 30); do P=$(adb shell getprop service.adb.tls.port | tr -d '\r'); [ -n "$P" ] && [ "$P" != 0 ] && break; sleep 1; done
echo "wireless debugging port: ${P:?wireless debugging did not start}"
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
adb shell am start -a android.settings.APPLICATION_DEVELOPMENT_SETTINGS --es :settings:fragment_args_key toggle_adb_wireless >/dev/null
sleep 3
dump | tap '^Wireless debugging$'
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
