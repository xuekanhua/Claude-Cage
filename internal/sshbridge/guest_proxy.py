import os
import select
import socket
import sys


def write_all(fd: int, data: bytes) -> None:
    view = memoryview(data)
    written = 0
    while written < len(view):
        n = os.write(fd, view[written:])
        if n <= 0:
            raise OSError("short write to stdout")
        written += n


def connect_endpoint(endpoint: str) -> socket.socket:
    if endpoint.startswith("unix:"):
        sock_path = endpoint[len("unix:") :]
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(15.0)
        s.connect(sock_path)
        return s
    if endpoint.startswith("tcp:"):
        addr = endpoint[len("tcp:") :]
        host, port_str = addr.rsplit(":", 1)
        host = host.strip("[]")
        s = socket.create_connection((host, int(port_str)), timeout=15.0)
        return s
    raise ValueError(f"unsupported relay endpoint: {endpoint}")


def read_line(sock: socket.socket, limit: int = 1024) -> str:
    buf = bytearray()
    while len(buf) < limit:
        ch = sock.recv(1)
        if not ch:
            break
        if ch == b"\n":
            break
        buf.extend(ch)
    return buf.decode("utf-8", errors="replace").rstrip("\r")


def main() -> int:
    if len(sys.argv) != 3:
        sys.stderr.write("cage-ssh-bridge: usage: cage-bridge-proxy.py <host> <port>\n")
        return 2

    host, port = sys.argv[1], sys.argv[2]
    ssh_dir = os.path.join(os.path.expanduser("~"), ".ssh")
    try:
        with open(os.path.join(ssh_dir, "cage-bridge-endpoint"), "r", encoding="utf-8") as f:
            endpoint = f.read().strip()
        with open(os.path.join(ssh_dir, "cage-bridge-token"), "r", encoding="utf-8") as f:
            token = f.read().strip()
    except OSError as exc:
        sys.stderr.write(f"cage-ssh-bridge: failed to read relay config: {exc}\n")
        return 1

    try:
        sock = connect_endpoint(endpoint)
    except OSError as exc:
        sys.stderr.write(f"cage-ssh-bridge: cannot connect to host relay: {exc}\n")
        return 1

    try:
        req = f"CONNECT {host} {port} {token}\n".encode("utf-8")
        sock.sendall(req)
        reply = read_line(sock)
        if reply != "OK":
            msg = reply[4:] if reply.startswith("ERR ") else (reply or "connection rejected")
            sys.stderr.write(f"cage-ssh-bridge: {msg}\n")
            return 1

        sock.settimeout(None)
        stdin_fd = sys.stdin.fileno()
        stdout_fd = sys.stdout.fileno()
        stdin_open = True

        while True:
            rlist = [sock]
            if stdin_open:
                rlist.append(stdin_fd)
            readable, _, _ = select.select(rlist, [], [])
            if sock in readable:
                data = sock.recv(65536)
                if not data:
                    break
                write_all(stdout_fd, data)
            if stdin_open and stdin_fd in readable:
                data = os.read(stdin_fd, 65536)
                if not data:
                    stdin_open = False
                    try:
                        sock.shutdown(socket.SHUT_WR)
                    except OSError:
                        pass
                else:
                    sock.sendall(data)
    except OSError as exc:
        sys.stderr.write(f"cage-ssh-bridge: relay io error: {exc}\n")
        return 1
    finally:
        sock.close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
