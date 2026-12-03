"""Recording proxy that refuses every request, for scripts/check-agy-image.sh.

Usage: python3 -I scripts/agy-probe-proxy.py BIND PORT SUBNET LOG

Listens on BIND:PORT (PORT 0 picks a free port) and, once listening, prints
the bound port on stdout and flushes it. For each connection from SUBNET it
reads one request head, appends one JSON line {"method", "authority"} to LOG
(the CONNECT target, or the Host header otherwise), answers 403, and closes.
Connections from any other address are closed unread and unlogged, so a LAN
peer that reaches the host can't write to the log. It never dials out: the
check needs to know what a guest asks for, not to let anything through.

The check binds 0.0.0.0 rather than the network's gateway address, because
the gateway address exists on the host only while a guest is attached
(docs/spikes/antigravity-harness.zsh, proxy-start); the subnet filter is what
narrows it. The proxy exits when its parent does, so a checker killed before
its cleanup runs leaves no listener behind.

Modeled on the spike's proxy (docs/spikes/antigravity-harness.zsh,
proxy-start), minus the allowlist and the forwarding.
"""

import ipaddress
import json
import os
import socket
import sys
import threading
import time

HEAD_LIMIT = 16384
READ_TIMEOUT_SECONDS = 10


def authority_of(head):
    """The authority a request head asks for, and its method."""
    lines = head.split(b"\r\n")
    words = lines[0].decode("latin-1").split()
    method, target = (words + ["", ""])[:2]
    if method == "CONNECT":
        return method, target
    for line in lines[1:]:
        if line.lower().startswith(b"host:"):
            return method, line.split(b":", 1)[1].strip().decode("latin-1")
    return method, ""


def main():
    if len(sys.argv) != 5:
        sys.stderr.write("usage: agy-probe-proxy.py BIND PORT SUBNET LOG\n")
        return 2
    bind, port, subnet, log_path = sys.argv[1:]
    network = ipaddress.ip_network(subnet, strict=False)
    lock = threading.Lock()

    def record(method, authority):
        line = json.dumps({"method": method, "authority": authority}) + "\n"
        with lock, open(log_path, "a", encoding="utf-8") as log:
            log.write(line)

    def handle(conn):
        try:
            conn.settimeout(READ_TIMEOUT_SECONDS)
            head = b""
            while b"\r\n\r\n" not in head and len(head) < HEAD_LIMIT:
                data = conn.recv(4096)
                if not data:
                    break
                head += data
            if not head:
                return
            method, authority = authority_of(head)
            record(method, authority)
            conn.sendall(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
        except OSError:
            pass
        finally:
            conn.close()

    parent = os.getppid()

    def exit_with_parent():
        while os.getppid() == parent:
            time.sleep(1)
        os._exit(0)

    server = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    server.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    server.bind((bind, int(port)))
    server.listen(64)
    threading.Thread(target=exit_with_parent, daemon=True).start()
    sys.stdout.write("%d\n" % server.getsockname()[1])
    sys.stdout.flush()
    while True:
        conn, peer = server.accept()
        try:
            allowed = ipaddress.ip_address(peer[0]) in network
        except ValueError:
            allowed = False
        if not allowed:
            conn.close()
            continue
        threading.Thread(target=handle, args=(conn,), daemon=True).start()


if __name__ == "__main__":
    sys.exit(main())
