# Type text into a VM through KubeVirt's VNC (RFB 3.8, no auth), for
# guests whose console is the screen (9front). usage:
#   python3 vnctype.py VMI 'text\n' ['@3' (sleep 3s)] ...
import os, socket, struct, subprocess, sys, time, re
vmi = sys.argv[1]
port = 5917
p = subprocess.Popen(["virtctl", "--kubeconfig", os.path.expanduser("~/workshop.txt"), "--context", "admin@workshop",
                      "-n", "tenant-physis", "vnc", vmi, "--proxy-only", "--port", str(port)],
                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
time.sleep(3)
s = socket.create_connection(("127.0.0.1", port))
s.recv(12); s.sendall(b"RFB 003.008\n")
n = s.recv(1)[0]; types = s.recv(n)
s.sendall(b"\x01")
if struct.unpack(">I", s.recv(4))[0] != 0: sys.exit("vnc auth failed")
s.sendall(b"\x01")
hdr = s.recv(24); nl = struct.unpack(">I", hdr[20:24])[0]; s.recv(nl)
SHIFTED = '~!@#$%^&*()_+{}|:"<>?'
def key(sym, down):
    s.sendall(struct.pack(">BBxxI", 4, 1 if down else 0, sym))
def tap(sym, shift=False):
    if shift: key(0xffe1, True)
    key(sym, True); key(sym, False)
    if shift: key(0xffe1, False)
    time.sleep(0.02)
for arg in sys.argv[2:]:
    if arg.startswith("@"):
        time.sleep(float(arg[1:])); continue
    text = arg.encode().decode("unicode_escape")
    for ch in text:
        if ch == "\n": tap(0xff0d)
        elif ch == "\t": tap(0xff09)
        else: tap(ord(ch), ch.isupper() or ch in SHIFTED)
s.close(); p.terminate()
