"""py-hello: the Python twin of unc-hello, standard library only.

It answers with the operating system, architecture and host the native
interpreter runs on, and with UNC_MACHINE / UNC_ISOLATION set by the
uncontained agent. On WASI (no sockets) it prints the answer and exits.
"""
import http.server
import json
import os
import platform
import socket
import sys
import time

STARTED = time.time()


def answer():
    try:
        host = socket.gethostname()
    except Exception as e:  # WASI has no gethostname
        host = "unknown (%s)" % e
    return {
        "service": "py-hello",
        "os": sys.platform,
        "system": platform.system(),
        "arch": platform.machine(),
        "hostname": host,
        "machine": os.environ.get("UNC_MACHINE", ""),
        "isolation": os.environ.get("UNC_ISOLATION", ""),
        "python": platform.python_implementation() + " " + platform.python_version(),
        "executable": sys.executable,
        "pid": os.getpid(),
        "uptime": round(time.time() - STARTED, 1),
    }


def text(a):
    s = "py-hello: %s/%s on %s (%s)" % (a["os"], a["arch"], a["hostname"], a["python"])
    if a["machine"]:
        s += " machine=" + a["machine"]
    if a["isolation"]:
        s += " isolation=" + a["isolation"]
    return s + "\n"


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        a = answer()
        if "json" in self.path or self.headers.get("Accept") == "application/json":
            body, ctype = json.dumps(a, indent=2).encode(), "application/json"
        else:
            body, ctype = text(a).encode(), "text/plain; charset=utf-8"
        self.send_response(200)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def main():
    if "--once" in sys.argv or sys.platform == "wasi":
        a = answer()
        sys.stdout.write(json.dumps(a, indent=2) + "\n" if "--json" in sys.argv else text(a))
        return
    port = int(os.environ.get("PORT", "8080"))
    srv = http.server.ThreadingHTTPServer(("", port), Handler)
    print("py-hello serving on :%d (%s)" % (port, sys.platform), flush=True)
    srv.serve_forever()


if __name__ == "__main__":
    main()
