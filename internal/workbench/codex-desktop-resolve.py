"""Resolves the latest official OpenAI Codex Desktop (chatgpt) Debian package.

Reads OpenAI's signed APT repository Packages index for the requested
architecture (amd64 or arm64) and emits version, pinned .deb URL, and mandatory
SHA-256 checksum as JSON.
"""
import json
import re
import subprocess
import sys
import urllib.request

REPO_BASE = "https://persistent.oaistatic.com/codex-app-prod/linux/deb"
SHA256_RE = re.compile(r"^[0-9a-fA-F]{64}$")
VERSION_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9.+_~-]{0,63}$")


def _version_gt(candidate, current):
    if not current:
        return True
    try:
        res = subprocess.run(
            ["dpkg", "--compare-versions", candidate, "gt", current],
            check=False,
        )
        return res.returncode == 0
    except OSError:
        def key(ver):
            return [int(p) if p.isdigit() else p for p in re.split(r"([0-9]+)", ver)]
        return key(candidate) > key(current)


def select_package(index_text, arch):
    if arch not in ("amd64", "arm64"):
        raise ValueError(f"unsupported architecture: {arch}")
    best = None
    for block in re.split(r"\r?\n\r?\n+", index_text.strip()):
        fields = {}
        current_key = None
        for line in block.splitlines():
            if not line or line[0] in (" ", "\t"):
                continue
            key, sep, value = line.partition(":")
            if sep:
                current_key = key.strip()
                fields[current_key] = value.strip()
        if fields.get("Package") != "chatgpt":
            continue
        pkg_arch = fields.get("Architecture", "")
        if pkg_arch and pkg_arch not in (arch, "all"):
            continue
        version = fields.get("Version", "")
        filename = fields.get("Filename", "").lstrip("/")
        digest = fields.get("SHA256", "").lower()
        if not VERSION_RE.fullmatch(version):
            continue
        if (not filename or not filename.endswith(".deb")
                or ".." in filename.split("/") or "\\" in filename):
            continue
        if not SHA256_RE.fullmatch(digest):
            raise ValueError(f"missing or invalid SHA256 for chatgpt {version}")
        if best is None or _version_gt(version, best["version"]):
            best = {
                "version": version,
                "url": f"{REPO_BASE}/{filename}",
                "sha256": digest,
            }
    if best is None:
        raise ValueError(f"no valid chatgpt package found for {arch}")
    return best


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in ("amd64", "arm64"):
        sys.exit("usage: codex-desktop-resolve.py <amd64|arm64>")
    arch = sys.argv[1]
    index_url = f"{REPO_BASE}/dists/stable/main/binary-{arch}/Packages"
    with urllib.request.urlopen(index_url, timeout=30) as response:
        index_text = response.read().decode("utf-8", errors="replace")
    try:
        release = select_package(index_text, arch)
    except ValueError as exc:
        sys.exit(str(exc))
    print(json.dumps(release))


if __name__ == "__main__":
    main()
