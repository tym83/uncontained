#!/usr/bin/env bash
# Tests pkg/adb against the emulator's real adbd: turns on Wireless
# debugging, opens "Pair device with pairing code", reads the code and
# port from the screen, and runs TestRealAdbd on the device as the shell
# user. The app's agent does the same as the app's user.
#   hack/android-pairing-test.sh ADB-TEST-BINARY
set -euo pipefail
BIN=$1
mkdir -p e2e; E=$(cd e2e && pwd)
. "$(dirname "$0")/android-ui.sh"
P=$(wireless_debugging_on) || { echo "wireless debugging did not start"; exit 1; }
echo "wireless debugging port: $P"
read -r CODE PAIR < <(pairing_code test)
echo "pairing code $CODE on port $PAIR"
adb push "$BIN" /data/local/tmp/adb.test >/dev/null
adb shell chmod 755 /data/local/tmp/adb.test
adb shell "cd /data/local/tmp && UNC_ADB_CODE=$CODE UNC_ADB_PAIR=127.0.0.1:$PAIR UNC_ADB_CONNECT=127.0.0.1:$P HOME=/data/local/tmp TMPDIR=/data/local/tmp ./adb.test -test.v -test.run 'TestRealAdbd|TestSPAKE2'" | tee "$E/pairing-test.txt"
adb shell input keyevent KEYCODE_HOME
grep -q '^--- PASS: TestRealAdbd' "$E/pairing-test.txt"
