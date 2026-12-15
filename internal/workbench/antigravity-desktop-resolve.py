"""Resolves the latest official Google Antigravity Linux archive release.

Fetches the official Antigravity Hub updater release list and emits the
unified Antigravity.tar.gz download URL under the pinned GCS prefix. When the
updater metadata provides a strong hash (SHA-512 or SHA-256), it is emitted so
the installer verifies it preferentially; otherwise the installer enforces
strict prefix-pinned GCS crc32c verification.
"""
import json
import re
import sys
import urllib.request

RELEASES = "https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/releases"
ARCHIVE_PREFIX = "https://storage.googleapis.com/antigravity-public/antigravity-hub/"
FOLDERS = {"amd64": "linux-x64", "arm64": "linux-arm"}
SHA512_RE = re.compile(r"^[0-9a-fA-F]{128}$")
SHA256_RE = re.compile(r"^[0-9a-fA-F]{64}$")


def _version_key(release):
    return tuple(int(part) for part in release["version"].split("."))


def _extract_strong_hashes(release, folder):
    sources = []
    platforms = release.get("platforms")
    if isinstance(platforms, dict) and isinstance(platforms.get(folder), dict):
        sources.append(platforms[folder])
    sources.append(release)
    out = {}
    for src in sources:
        sha512 = src.get("sha512")
        if "sha512" not in out and isinstance(sha512, str) and SHA512_RE.fullmatch(sha512):
            out["sha512"] = sha512.lower()
        sha256 = src.get("sha256")
        if "sha256" not in out and isinstance(sha256, str) and SHA256_RE.fullmatch(sha256):
            out["sha256"] = sha256.lower()
    return out


def select_release(releases, arch):
    if arch not in FOLDERS:
        raise ValueError(f"unsupported architecture: {arch}")
    if not isinstance(releases, list):
        raise ValueError("invalid release listing")
    folder = FOLDERS[arch]
    valid = [
        r for r in releases
        if isinstance(r, dict)
        and re.fullmatch(r"\d+(\.\d+){1,3}", str(r.get("version", "")))
        and re.fullmatch(r"\d{1,24}", str(r.get("execution_id", "")))
    ]
    if not valid:
        raise ValueError("no release listed")
    latest = max(valid, key=_version_key)
    version = str(latest["version"])
    execution_id = str(latest["execution_id"])
    url = f"{ARCHIVE_PREFIX}{version}-{execution_id}/{folder}/Antigravity.tar.gz"
    result = {"version": version, "url": url}
    result.update(_extract_strong_hashes(latest, folder))
    return result


def main():
    if len(sys.argv) < 2 or sys.argv[1] not in FOLDERS:
        sys.exit("usage: antigravity-desktop-resolve.py <amd64|arm64>")
    arch = sys.argv[1]
    with urllib.request.urlopen(RELEASES, timeout=30) as response:
        releases = json.load(response)
    try:
        release = select_release(releases, arch)
    except ValueError as exc:
        sys.exit(str(exc))
    print(json.dumps(release))


if __name__ == "__main__":
    main()
