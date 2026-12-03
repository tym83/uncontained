# Android agent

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
  other machines and resume from their last checkpoint; a phone is a
  one-way target for application state (it receives a checkpoint, but an
  app on the phone is not moved back).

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
