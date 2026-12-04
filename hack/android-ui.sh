# Shell functions that drive Settings on the emulator over adb: turn on
# Wireless debugging and read a pairing code from the screen. Source this
# file; E must name a directory for screenshots and UI dumps.

dump() { adb shell uiautomator dump /sdcard/ui.xml >/dev/null; adb exec-out cat /sdcard/ui.xml; }

tap() { # tap the centre of the first node whose text matches $1 (UI dump on stdin)
  python3 -c '
import re, sys, xml.etree.ElementTree as ET
pat = re.compile(sys.argv[1])
for n in ET.fromstring(sys.stdin.read()).iter("node"):
    if pat.search(n.get("text", "")):
        x1, y1, x2, y2 = map(int, re.findall(r"\d+", n.get("bounds")))
        print((x1 + x2) // 2, (y1 + y2) // 2); break
' "$1" | { read -r x y || { echo "no node matching $1" >&2; return 1; }; adb shell input tap "$x" "$y"; }
}

# adbd logs the port it listens on ("adbwifi started on port N").
adb_wifi_port() { adb logcat -d -s adbd:I | grep -o 'adbwifi started on port [0-9]*' | tail -1 | grep -o '[0-9]*$' || true; }

# open_wireless_debugging opens Settings → System → Developer options →
# Wireless debugging.
open_wireless_debugging() {
  adb shell am force-stop com.android.settings
  adb shell am start -W -a android.settings.SETTINGS >/dev/null
  sleep 2
  tap_scroll '^System$' && sleep 2
  tap_scroll '^Developer options$' && sleep 3
  tap_scroll '^Wireless debugging$' && sleep 3
}

# wireless_debugging_on turns Wireless debugging on the way a user does,
# allowing it on this network for good (Android turns it off again on the
# next network change for a network that is not allowed), and prints its
# port.
wireless_debugging_on() {
  adb shell svc wifi enable || true
  for i in $(seq 60); do
    adb shell dumpsys wifi 2>/dev/null | grep -q 'Supplicant state: COMPLETED' && break
    sleep 2
  done
  adb shell settings put global development_settings_enabled 1
  local p= i
  if [ "$(adb shell settings get global adb_wifi_enabled | tr -d '\r')" != 1 ] || [ -z "$(adb_wifi_port)" ]; then
    # Settings may not list Developer options on the first visit right
    # after they were turned on.
    for i in 1 2 3; do
      open_wireless_debugging >&2 || true
      dump > "$E/wireless-debugging-off.xml"
      grep -q 'Use wireless debugging' "$E/wireless-debugging-off.xml" && break
      cp "$E/ui-last.xml" "$E/wireless-debugging-miss-$i.xml" 2>/dev/null || true
      sleep 3
    done
    tap '^Use wireless debugging$' < "$E/wireless-debugging-off.xml" >&2 || true
    sleep 2
    dump > "$E/wireless-debugging-allow.xml"
    adb exec-out screencap -p > "$E/wireless-debugging-allow.png"
    tap 'Always allow on this network' < "$E/wireless-debugging-allow.xml" >&2 || true
    sleep 1
    dump | tap '^(Allow|ALLOW)$' >&2 || true
  fi
  for i in $(seq 30); do
    p=$(adb_wifi_port)
    [ -n "$p" ] && [ "$(adb shell settings get global adb_wifi_enabled | tr -d '\r')" = 1 ] && break
    p=
    sleep 2
  done
  [ -n "$p" ] || { adb logcat -d | grep -iE 'AdbDebuggingManager|adbwifi' | tail -10 >&2; return 1; }
  sleep 3; adb_wifi_port
}

# tap_scroll finds a node whose text matches $1, scrolling down if needed.
tap_scroll() {
  local i size w h
  size=$(adb shell wm size | grep -o '[0-9]*x[0-9]*' | tail -1); w=${size%x*}; h=${size#*x}
  for i in $(seq 12); do
    dump > "$E/ui-last.xml"
    tap "$1" < "$E/ui-last.xml" 2>/dev/null && return 0
    adb shell input swipe $((w / 2)) $((h * 7 / 10)) $((w / 2)) $((h * 3 / 10)) 300; sleep 1
  done
  echo "no node matching $1 after scrolling" >&2; return 1
}

# pairing_code opens Settings → System → Developer options → Wireless
# debugging → "Pair device with pairing code" and prints "CODE PORT".
pairing_code() {
  local tag=$1
  open_wireless_debugging
  dump > "$E/$tag-wireless-debugging.xml"
  tap_scroll 'Pair device with pairing code' && sleep 3
  dump > "$E/$tag-pairing-dialog.xml"
  adb exec-out screencap -p > "$E/$tag-pairing-dialog.png"
  python3 -c '
import re, sys, xml.etree.ElementTree as ET
texts = [n.get("text", "") for n in ET.parse(sys.argv[1]).iter("node")]
code = next(t for t in texts if re.fullmatch(r"\d{6}", t))
port = next(re.search(r":(\d+)$", t).group(1) for t in texts if re.search(r"\d+\.\d+\.\d+\.\d+:\d+$", t))
print(code, port)' "$E/$tag-pairing-dialog.xml"
}
