# Android agent

[Русская версия](android.ru.md)

The APK (`apps/android`) runs the same Go agent as every other machine. The
agent is built for `android/arm64` and `android/amd64` with cgo, so that it
uses the bionic DNS resolver, and is shipped as `libuncontained_agent.so`;
a foreground service starts it, restarts it when it exits and shows its
state in a notification. CI builds and signs the APK, boots an Android 14
emulator, joins it to a control plane and runs a Program on it
(`.github/workflows/android.yaml`, `hack/android-e2e.sh`).

## Joining a phone

1. Install `uncontained-agent.apk` from the GitHub release (or the `apk`
   artifact of the `android` workflow). Allow installing from the browser
   when Android asks.
2. On a computer with access to the control plane, issue a join link for
   the phone and show it as a QR code:

   ```sh
   kubectl uncontained join pixel --server https://<public API URL> --no-ca --qr
   ```

   `--no-ca` leaves the CA out when the API has a publicly trusted
   certificate (a tunnel, an ingress); otherwise the link carries the CA.
3. Open the app, tap **Scan QR code** and point the camera at the code, or open
   the `uncontained://join?...` link on the phone. Tap **Save and start**.
4. Allow notifications, and allow the app to ignore battery optimisation
   when asked.

```sh
kubectl get machines pixel -o wide
kubectl apply -f examples/hello.yaml
kubectl uncontained output hello-pixel
```

## Doze and App Standby

Android stops background network access and defers timers when the phone
is idle with the screen off (Doze) and for apps the user has not opened
recently (App Standby). The agent copes with this as follows:

- the foreground service and its notification keep the process alive and
  exempt it from App Standby;
- a partial wake lock keeps the CPU running with the screen off;
- network access in deep Doze needs the battery optimisation exemption,
  which the app requests on start; without it the phone keeps working
  while it is in use or charging, and goes NotReady in deep Doze;
- the heartbeat runs every 10 seconds and the controller marks the machine
  NotReady only after the lease (40 seconds) plus a grace period, so short
  maintenance windows in light Doze do not flap it;
- when the phone does go NotReady, Runs of Programs with `replicas` move to
  other machines and resume from their last checkpoint. Chrome is the
  exception that moves both ways (see below); other apps on the phone
  receive a checkpoint but are not moved back.

## Chrome as a Program

Chrome on the phone can be the machine of a `google-chrome` Program
(`examples/chrome.yaml`): its tabs arrive from a computer and leave for
another one, the same as between desktop machines. Two things stand in
the way of an ordinary app. It cannot start activities from the
background, and Chrome's DevTools socket (`localabstract:chrome_devtools_remote`)
is closed to it: Chrome accepts only the shell user, root and itself, and
SELinux lets only adbd connect to another app's socket, so even a helper
running as the shell user is refused. The app solves both as follows:

- tabs are opened with VIEW intents to `com.android.chrome`, one new tab
  per page, sent by the foreground service. Android lets a service start
  an activity only when the app may display over other apps; without that
  permission each page arrives as a notification that opens it on a tap;
- tabs are read through adbd. The app pairs once with **Wireless
  debugging** (Android 11 and later) using the adb pairing protocol, which
  the agent implements in `pkg/adb` (TLS 1.3, SPAKE2 and AES-GCM, written
  from the AOSP sources). The agent then connects to adbd on the phone with
  the paired key and asks it to open the DevTools socket, the same way
  `adb forward` does, and reads the tab list over this stream with the code
  it uses on macOS, Linux and Windows. The key stays in the app's private
  storage; the Wireless debugging port, which changes every time it is
  turned on, is found over mDNS.

The phone advertises `app:google-chrome@<major version>` from the package
manager. A reboot turns Wireless debugging off; until the user turns it on
again, the capability reads `app:google-chrome@<major>;restore-only`, the
Machine has the condition `ChromeDevTools=False`, and the app shows that
tabs can be restored but not saved, with a **Re-pair** button. In that
state the phone still receives tabs but sends no checkpoints, so a later
move starts from the tabs it was given. Chrome itself is never closed, as
it is the user's browser: when the Run moves away, the agent saves the
tabs and closes only them.

### Setting it up on a phone

1. In **Settings → About phone**, tap **Build number** seven times to turn
   on Developer options.
2. In **Settings → System → Developer options**, turn on **Wireless
   debugging** (the phone must be on Wi-Fi) and allow it for this network.
3. In the uncontained app, tap **Allow display over other apps** and turn
   the switch on for uncontained.
4. Tap **Re-pair with Wireless debugging**. Developer options open; tap
   **Wireless debugging → Pair device with pairing code**. A notification
   from uncontained asks for the code: expand it, tap **Enter pairing
   code**, type the six digits from the dialog and send. Alternatively,
   open the app in split screen and type the code (and, if it is not found,
   the port shown in the dialog) into the fields under **Chrome**.
5. The notification reports that Chrome access is ready, and within half a
   minute the app shows that tabs are saved and restored on this phone.
   `kubectl get machine pixel -o jsonpath='{.status.capabilities}'` lists
   `app:google-chrome@<major>` without `;restore-only`.

After a reboot, turn Wireless debugging on again. The pairing is kept, so
the app picks up the new port by itself; **Re-pair** asks for a code only
if the phone has forgotten the app.

### How it is tested

The `chrome` job of `.github/workflows/android.yaml` boots an Android 14
emulator with Google APIs, which includes Chrome. `hack/android-pairing-test.sh`
turns on Wireless debugging, reads the pairing code and port from the
screen and runs the `pkg/adb` tests on the emulator against its real
adbd: pairing succeeds, and a command run through the new connection
reports `uid=2000(shell)`.
`hack/android-chrome-e2e.sh` then pairs the app the same way, passing the
code it reads from the screen to the app as a user would type it, and
moves Chrome from headless Chrome on the Linux runner to the emulator and
back. It checks that the runner ends with the original tabs plus one
opened by hand on the emulator, with no duplicates, and that none of
these tabs stay open on the emulator. The recording is
`docs/casts/r5-02-chrome-android`.

## Recording the phone

For the demo the phone's screen is recorded together with a terminal:

1. Connect the phone with USB debugging on and run
   `scrcpy --record pixel.mp4 --max-size 1080` on the computer (or use the
   built-in screen recorder from Quick Settings).
2. In the terminal, record with asciinema: `kubectl get machines -o wide`,
   apply `examples/hello.yaml`, show `kubectl uncontained output hello-pixel`,
   then `kubectl uncontained move primes-0 --to pixel` and the output of
   the job on the phone.
3. On the phone, the notification shows the agent's state and the running
   Run; open the app to show the log.
4. Turn the screen off and wait: the machine stays Ready while the
   exemption is granted. Switch on flight mode: the machine goes NotReady
   after about a minute and `primes-0` moves to another machine.
