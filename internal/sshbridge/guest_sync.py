import base64
import json
import os
import shutil
import stat
import sys
import tempfile

BEGIN_MARKER = "# BEGIN CLAUDE-CAGE HOST SSH BRIDGE"
END_MARKER = "# END CLAUDE-CAGE HOST SSH BRIDGE"


def atomic_write(path: str, data: bytes, mode: int = 0o600) -> None:
    parent = os.path.dirname(path)
    fd, tmp_path = tempfile.mkstemp(prefix=".cage-ssh-tmp-", dir=parent)
    try:
        os.fchmod(fd, mode)
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.chmod(tmp_path, mode)
        os.replace(tmp_path, path)
    except Exception:
        try:
            os.unlink(tmp_path)
        except OSError:
            pass
        raise


def strip_managed_block(existing: str) -> str:
    lines = existing.splitlines(keepends=True)
    out = []
    inside = False
    for line in lines:
        stripped = line.strip()
        if stripped == BEGIN_MARKER:
            inside = True
            continue
        if stripped == END_MARKER:
            inside = False
            continue
        if not inside:
            out.append(line)
    # Trim leading blank lines introduced by previous managed block separation.
    while out and out[0].strip() == "":
        out.pop(0)
    return "".join(out)


def safe_key_name(name: str) -> bool:
    if not name or name in (".", ".."):
        return False
    return "/" not in name and "\\" not in name and "\x00" not in name


def main() -> int:
    os.umask(0o077)
    raw = sys.stdin.read()
    payload = json.loads(raw)

    home = os.path.expanduser("~")
    ssh_dir = os.path.join(home, ".ssh")
    keys_dir = os.path.join(ssh_dir, "cage-keys")
    config_path = os.path.join(ssh_dir, "config")
    proxy_path = os.path.join(ssh_dir, "cage-bridge-proxy.py")
    token_path = os.path.join(ssh_dir, "cage-bridge-token")
    endpoint_path = os.path.join(ssh_dir, "cage-bridge-endpoint")
    socket_path = os.path.join(ssh_dir, "cage-bridge.sock")

    enabled = bool(payload.get("enabled", False))

    if not enabled:
        if os.path.isdir(ssh_dir):
            if os.path.isfile(config_path) and not os.path.islink(config_path):
                with open(config_path, "r", encoding="utf-8", errors="replace") as f:
                    existing = f.read()
                cleaned = strip_managed_block(existing)
                if cleaned != existing:
                    if cleaned.strip():
                        atomic_write(config_path, cleaned.encode("utf-8"), 0o600)
                    else:
                        try:
                            os.unlink(config_path)
                        except FileNotFoundError:
                            pass
            for p in (proxy_path, token_path, endpoint_path):
                try:
                    os.unlink(p)
                except FileNotFoundError:
                    pass
            try:
                st = os.lstat(socket_path)
                if stat.S_ISSOCK(st.st_mode):
                    os.unlink(socket_path)
            except FileNotFoundError:
                pass
            if os.path.isdir(keys_dir) and not os.path.islink(keys_dir):
                shutil.rmtree(keys_dir)
        print(json.dumps({"work_home": home, "socket_path": socket_path, "synced_keys": []}))
        return 0

    os.makedirs(ssh_dir, mode=0o700, exist_ok=True)
    os.chmod(ssh_dir, 0o700)

    os.makedirs(keys_dir, mode=0o700, exist_ok=True)
    os.chmod(keys_dir, 0o700)

    # Sync user-placed keys atomically and remove any stale keys from unchecked aliases.
    keys_map = payload.get("keys") or {}
    kept_keys = set()
    for name, b64_content in keys_map.items():
        if not safe_key_name(name):
            raise ValueError(f"invalid key name: {name!r}")
        data = base64.b64decode(b64_content.encode("ascii"))
        atomic_write(os.path.join(keys_dir, name), data, 0o600)
        kept_keys.add(name)

    for entry in os.listdir(keys_dir):
        if entry.startswith(".cage-ssh-tmp-"):
            continue
        if entry not in kept_keys:
            target = os.path.join(keys_dir, entry)
            try:
                if os.path.isdir(target) and not os.path.islink(target):
                    shutil.rmtree(target)
                else:
                    os.unlink(target)
            except FileNotFoundError:
                pass

    # Write relay helper, token, and endpoint with strict 0600 permissions.
    proxy_script = payload.get("proxy_script") or ""
    relay_token = payload.get("relay_token") or ""
    relay_endpoint = payload.get("relay_endpoint") or ""
    if relay_endpoint == "unix:auto":
        relay_endpoint = "unix:" + socket_path
    atomic_write(proxy_path, proxy_script.encode("utf-8"), 0o600)
    atomic_write(token_path, (relay_token + "\n").encode("utf-8"), 0o600)
    atomic_write(endpoint_path, (relay_endpoint + "\n").encode("utf-8"), 0o600)

    # Merge managed SSH config block while preserving any user-owned entries and never touching known_hosts.
    existing = ""
    if os.path.isfile(config_path) and not os.path.islink(config_path):
        with open(config_path, "r", encoding="utf-8", errors="replace") as f:
            existing = f.read()
    preserved = strip_managed_block(existing)
    guest_config = (payload.get("guest_config") or "").strip()

    parts = []
    if guest_config:
        parts.append(f"{BEGIN_MARKER}\n{guest_config}\n{END_MARKER}\n")
    if preserved.strip():
        parts.append(preserved if preserved.endswith("\n") else preserved + "\n")
    final_config = "\n".join(parts)
    atomic_write(config_path, final_config.encode("utf-8"), 0o600)

    print(
        json.dumps(
            {
                "work_home": home,
                "socket_path": socket_path,
                "synced_keys": sorted(kept_keys),
            }
        )
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
