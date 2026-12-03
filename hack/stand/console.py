# Drive a VM's serial console through virtctl: send lines, print output.
# usage: python3 console.py VMI 'line1' 'line2' ... (lines prefixed "@N" wait N seconds)
import os, pty, sys, time, select, subprocess
vmi = sys.argv[1]
pid, fd = pty.fork()
if pid == 0:
    os.execvp("virtctl", ["virtctl", "--kubeconfig", os.path.expanduser("~/workshop.txt"), "--context", "admin@workshop", "-n", "tenant-physis", "console", vmi])
def drain(t):
    end = time.time() + t
    out = b""
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.3)
        if r:
            try:
                out += os.read(fd, 65536)
            except OSError:
                break
    sys.stdout.write(out.decode("utf-8", "replace")); sys.stdout.flush()
drain(3)
for line in sys.argv[2:]:
    wait = 3
    if line.startswith("@"):
        n, line = line[1:].split(" ", 1)
        wait = float(n)
    os.write(fd, line.encode() + b"\r")
    drain(wait)
os.write(fd, b"\x1d")
time.sleep(0.5)
