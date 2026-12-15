# Installs or updates one plugin desktop application to the vendor's latest
# release. Runs inside the maintenance operation as the workspace user, after
# the caller has set the app_* variables from a validated plugin manifest.
# Every privileged step is here; the plugin's resolver, when there is one,
# runs as the ordinary user and only names the release.
set -euo pipefail
[[ $app_id =~ ^[0-9a-f]{24}$ ]]
case "$(dpkg --print-architecture)" in
  amd64) arch=amd64 ;;
  arm64) arch=arm64 ;;
  *) echo '此处理器暂不支持这个应用。' >&2; exit 1 ;;
esac
record_dir="/usr/local/lib/desktop-apps/$app_id"
lock_dir="$HOME/.local/share/desktop-apps/$app_id"
mkdir -p "$lock_dir"
exec 8>"$lock_dir/install.lock"
flock -n 8 || { echo '这个应用正在安装或更新，请稍候。' >&2; exit 1; }
if systemctl is-active --quiet "desktop-$app_id.service"; then
  echo '请先保存工作并关闭应用，再更新或修复安装。' >&2
  exit 1
fi
temporary=$(mktemp -d)
created_apt_list=
created_apt_keyring=
cleanup_install() {
  if [[ -n $created_apt_list ]]; then
    sudo rm -f -- "$created_apt_list" 2>/dev/null || :
  fi
  if [[ -n $created_apt_keyring ]]; then
    sudo rm -f -- "$created_apt_keyring" 2>/dev/null || :
  fi
  if [[ -n ${_curl_compat_home:-} ]]; then
    rm -rf -- "$_curl_compat_home"
  fi
  rm -rf "$temporary"
}
trap cleanup_install EXIT
chmod 0755 "$temporary"
previous_version=
if sudo test -s "$record_dir/app.json"; then
  previous_version=$(python3 -I -c 'import json,sys;print(json.load(open(sys.argv[1])).get("version",""))' "$record_dir/app.json" 2>/dev/null || :)
fi
printf '正在准备安装依赖…\n'
cage_desktop_apt update
# shellcheck disable=SC2086
cage_desktop_apt install -y --no-install-recommends $app_dependencies ${app_packages:-}

# The sources and keyrings a vendor's package adds for itself are recorded so
# that removing the application removes them too.
apt_files() {
  sudo find /etc/apt/sources.list.d /usr/share/keyrings /etc/apt/keyrings /etc/apt/trusted.gpg.d -maxdepth 1 -type f 2>/dev/null | sort || :
}
apt_files > "$temporary/apt-before"

# resolve prints the latest release as JSON. It runs as the ordinary user,
# with only the download proxy and a clean environment, and must finish soon.
resolve() {
  printf '%s' "$app_resolver" | base64 -d > "$temporary/resolve"
  local runner=(/bin/bash)
  [[ $app_resolver_kind == py ]] && runner=(/usr/bin/python3 -I)
  local arguments=() _arg
  while IFS= read -r -d '' _arg; do
    arguments+=("$_arg")
  done < <(python3 -I -c 'import json,sys
for value in json.loads(sys.argv[1]): sys.stdout.write(value + "\0")' "$app_resolver_args")
  (cd "$temporary" && timeout 90 env -i HOME="$HOME" PATH=/usr/bin:/bin LANG=C.UTF-8 \
    http_proxy="${http_proxy:-}" https_proxy="${https_proxy:-}" HTTP_PROXY="${HTTP_PROXY:-}" HTTPS_PROXY="${HTTPS_PROXY:-}" \
    "${runner[@]}" "$temporary/resolve" "$arch" ${arguments[@]+"${arguments[@]}"}) | head -c 65536 > "$temporary/release.json"
  python3 -I - "$temporary/release.json" "$app_hosts" "${app_url_prefixes:-}" "${app_require_strong_hash:-0}" "${app_strong_hash_algs:-}" "${app_allow_gcs_crc32c:-0}" "${app_gcs_crc32c_prefixes:-}" "$arch" "${app_gcs_crc32c_arches:-}" > "$temporary/release" <<'CHECK'
import json, posixpath, re, sys
from urllib.parse import urlsplit

def matches_prefix(url, parts, prefixes, require_gcs=False):
    cleaned = posixpath.normpath(parts.path)
    if parts.path.endswith("/") and not cleaned.endswith("/"):
        cleaned += "/"
    for raw_prefix in prefixes:
        p = urlsplit(raw_prefix)
        if p.scheme != "https" or p.username or p.password or p.port not in (None, 443):
            continue
        if require_gcs and (p.hostname != "storage.googleapis.com" or not p.path.strip("/")):
            continue
        if p.hostname != parts.hostname:
            continue
        prefix_path = p.path if p.path.endswith("/") else p.path + "/"
        if parts.path.startswith(prefix_path) and (cleaned + "/").startswith(prefix_path):
            return True
    return False

try:
    release = json.load(open(sys.argv[1]))
except ValueError:
    sys.exit("插件未能给出最新版本：返回内容不是 JSON")
hosts = sys.argv[2].split()
url_prefixes = sys.argv[3].split()
require_strong = sys.argv[4] == "1"
strong_algs = sys.argv[5].split()
allow_gcs_crc32c = sys.argv[6] == "1"
gcs_prefixes = sys.argv[7].split()
arch = sys.argv[8].strip().lower()
gcs_arches = [a.lower() for a in sys.argv[9].split()] or ["arm64"]

if not isinstance(release, dict):
    sys.exit("插件未能给出最新版本")
version, url = release.get("version"), release.get("url")
sha512, sha256 = release.get("sha512", ""), release.get("sha256", "")
if not isinstance(version, str) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.+_~-]{0,63}", version):
    sys.exit("插件给出的版本号无效")
if not isinstance(url, str) or len(url) > 2048 or any(c in url for c in " \t\r\n\\\"'"):
    sys.exit("插件给出的下载地址无效")
parts = urlsplit(url)
if parts.scheme != "https" or parts.username or parts.password or parts.port not in (None, 443) or parts.hostname not in hosts:
    sys.exit("下载地址不在插件声明的官方下载站点内")
for seg in parts.path.split("/"):
    if seg == ".." or "%2e%2e" in seg.lower():
        sys.exit("下载地址包含非法路径跳转")
if url_prefixes and not matches_prefix(url, parts, url_prefixes, require_gcs=False):
    sys.exit("下载地址不在官方允许的前缀路径内")
if not isinstance(sha512, str) or (sha512 and not re.fullmatch(r"[0-9a-fA-F]{128}", sha512)):
    sys.exit("插件给出的 SHA-512 校验值无效")
if not isinstance(sha256, str) or (sha256 and not re.fullmatch(r"[0-9a-fA-F]{64}", sha256)):
    sys.exit("插件给出的校验值无效")

verify_alg, digest = "none", ""
if sha512:
    if strong_algs and "sha512" not in strong_algs:
        sys.exit("当前应用不允许使用 SHA-512 校验策略")
    verify_alg, digest = "sha512", sha512.lower()
elif sha256:
    if strong_algs and "sha256" not in strong_algs:
        sys.exit("当前应用不允许使用 SHA-256 校验策略")
    verify_alg, digest = "sha256", sha256.lower()
elif require_strong:
    if allow_gcs_crc32c and arch in gcs_arches and parts.hostname == "storage.googleapis.com" and matches_prefix(url, parts, gcs_prefixes, require_gcs=True):
        verify_alg, digest = "gcs-crc32c", ""
    else:
        sys.exit("安装策略要求强哈希校验（SHA-256/SHA-512），但未提供有效校验值，安装已停止。")

print(version)
print(url)
print(verify_alg)
print(digest)
CHECK
  { read -r release_version; read -r release_url; read -r release_verify_alg; read -r release_digest || :; } < "$temporary/release"
}

download() {
  local destination="$1"
  local cache_dir="$HOME/.cache/desktop-apps/$app_id"
  local key part stale attempt status http attempts=3 alg="${release_verify_alg:-}"
  key=$(python3 -I -c 'import hashlib,sys;print(hashlib.sha256((sys.argv[1]+"\n"+sys.argv[2]).encode()).hexdigest()[:16])' "$release_version" "$release_url")
  mkdir -p -m 0700 "$cache_dir"
  for stale in "$cache_dir"/*; do
    [ -e "$stale" ] || continue
    case "$(basename "$stale")" in
      "$key.part"|"$key.part.ranges") ;;
      *) rm -rf -- "$stale" ;;
    esac
  done
  part="$cache_dir/$key.part"
  printf '正在从官方站点下载 %s…\n' "$release_version"
  for ((attempt=1; attempt<=attempts; attempt++)); do
    if (( attempt > 1 )); then
      printf '下载中断，正在续传重试（%s/%s）…\n' "$attempt" "$attempts"
    fi
    if http="$(cage_curl_download "$part" --proto '=https' --proto-redir '=https' --max-redirs 5 -fSL --connect-timeout 15 --continue-at - --write-out '%{http_code}' "$release_url" -o "$part" </dev/null)"; then
      status=0
    else
      status=$?
    fi
    if [[ $status == 0 ]]; then
      if [[ -z $alg && -n ${release_digest:-} ]]; then
        alg=sha256
      fi
      case "$alg" in
        sha256|sha512)
          if ! python3 -I - "$alg" "$release_digest" "$part" <<'VERIFY_SHA'
import hashlib, sys
alg, expected, path = sys.argv[1], sys.argv[2].lower(), sys.argv[3]
h = hashlib.new(alg)
with open(path, "rb") as fh:
    while True:
        chunk = fh.read(1024 * 1024)
        if not chunk:
            break
        h.update(chunk)
if h.hexdigest().lower() != expected:
    sys.exit(1)
VERIFY_SHA
          then
            rm -rf -- "$part" "$part.ranges"
            echo '下载文件校验失败，安装已停止。' >&2
            exit 1
          fi
          ;;
        gcs-crc32c)
          if [[ ${app_allow_gcs_crc32c:-0} != 1 || " ${app_gcs_crc32c_arches:-arm64} " != *" ${arch:-} "* ]]; then
            rm -rf -- "$part" "$part.ranges"
            echo '当前应用或处理器架构不允许 GCS crc32c 回退校验，安装已停止。' >&2
            exit 1
          fi
          local gcs_headers
          if declare -F cage_gcs_head >/dev/null 2>&1; then
            gcs_headers="$(cage_gcs_head "$release_url")" || { rm -rf -- "$part" "$part.ranges"; echo '未能获取官方 GCS 校验头，安装已停止。' >&2; exit 1; }
          else
            gcs_headers="$(curl --proto '=https' --proto-redir '=https' --max-redirs 5 -fsSLI --connect-timeout 15 --max-time 30 "$release_url" </dev/null)" || { rm -rf -- "$part" "$part.ranges"; echo '未能获取官方 GCS 校验头，安装已停止。' >&2; exit 1; }
          fi
          if ! CAGE_GCS_HEADERS="$gcs_headers" python3 -I - "$release_url" "${app_gcs_crc32c_prefixes:-}" "$part" <<'VERIFY_CRC32C'
import base64, os, posixpath, struct, sys
from urllib.parse import urlsplit

url, prefixes_raw, path = sys.argv[1], sys.argv[2], sys.argv[3]
parts = urlsplit(url)
cleaned = posixpath.normpath(parts.path)
if parts.scheme != "https" or parts.hostname != "storage.googleapis.com":
    sys.exit("下载地址不是官方 GCS 源")
if any(seg == ".." or "%2e%2e" in seg.lower() for seg in parts.path.split("/")):
    sys.exit("下载地址包含非法路径跳转")
allowed = False
for raw_prefix in prefixes_raw.split():
    p = urlsplit(raw_prefix)
    if p.scheme != "https" or p.hostname != "storage.googleapis.com" or not p.path.strip("/"):
        continue
    prefix_path = p.path if p.path.endswith("/") else p.path + "/"
    if parts.path.startswith(prefix_path) and (cleaned + "/").startswith(prefix_path):
        allowed = True
        break
if not allowed:
    sys.exit("下载地址不在允许的 GCS 前缀路径内")

raw_headers = os.environ.get("CAGE_GCS_HEADERS", "").replace("\r\n", "\n")
blocks = [b for b in raw_headers.split("\n\n") if b.strip()]
final_headers = []
for block in blocks:
    lines = block.splitlines()
    if lines and lines[0].startswith("HTTP/"):
        if lines[0].lower().endswith("connection established"):
            continue
        final_headers = lines[1:]
expected_crc = ""
for line in final_headers:
    key, sep, value = line.partition(":")
    if sep and key.strip().lower() == "x-goog-hash":
        for item in value.split(","):
            item = item.strip()
            if item.startswith("crc32c="):
                expected_crc = item[len("crc32c="):].strip()
if not expected_crc:
    sys.exit("未能从官方 GCS 响应头获取有效的 crc32c 校验值，安装已停止。")
try:
    expected_bytes = base64.b64decode(expected_crc, validate=True)
except Exception:
    sys.exit("官方 GCS crc32c 校验值格式无效，安装已停止。")
if len(expected_bytes) != 4:
    sys.exit("官方 GCS crc32c 校验值长度无效，安装已停止。")

table = []
for i in range(256):
    c = i
    for _ in range(8):
        c = (c >> 1) ^ 0x82F63B78 if (c & 1) else (c >> 1)
    table.append(c)
crc = 0xFFFFFFFF
with open(path, "rb") as fh:
    while True:
        chunk = fh.read(1024 * 1024)
        if not chunk:
            break
        for b in chunk:
            crc = table[(crc ^ b) & 0xFF] ^ (crc >> 8)
actual_bytes = struct.pack(">I", crc ^ 0xFFFFFFFF)
if actual_bytes != expected_bytes:
    sys.exit("下载文件 GCS crc32c 校验失败，安装已停止。")
VERIFY_CRC32C
          then
            rm -rf -- "$part" "$part.ranges"
            exit 1
          fi
          ;;
        ""|none)
          if [[ ${app_require_strong_hash:-0} == 1 ]]; then
            rm -rf -- "$part" "$part.ranges"
            echo '安装策略要求强哈希校验，但未提供有效校验值，安装已停止。' >&2
            exit 1
          fi
          ;;
        *)
          rm -rf -- "$part" "$part.ranges"
          echo '不支持的校验算法，安装已停止。' >&2
          exit 1
          ;;
      esac
      rm -rf -- "$part.ranges"
      mv -f "$part" "$destination"
      return 0
    fi
    if [[ $http == 416 ]]; then
      rm -rf -- "$part" "$part.ranges"
      if (( attempt < attempts )); then
        continue
      fi
    fi
    case "$status" in
      33|36) rm -rf -- "$part" "$part.ranges" ;;
      5|6|7|18|28|35|52|55|56|92) ;;
      22) case "$http" in 408|429|500|502|503|504) ;; *) exit "$status" ;; esac ;;
      *) exit "$status" ;;
    esac
    if (( attempt < attempts )); then
      sleep $((attempt * 2))
    fi
  done
  exit "${status:-1}"
}

package=
command_json=$app_command
case "$app_source" in
  apt)
    package=$app_package
    list="/etc/apt/sources.list.d/desktop-app-$app_id.list"
    keyring="/usr/share/keyrings/desktop-app-$app_id.gpg"
    # Once the vendor's package has configured the same repository, it is the
    # one apt uses: two entries with different keyrings make apt refuse both.
    # That package came from the repository verified below, so its keyring is
    # the vendor's own.
    vendor_source=$(sudo grep -rlsF -- "$app_repository" /etc/apt/sources.list.d 2>/dev/null | grep -vxF "$list" || :)
    if [[ -z $vendor_source ]]; then
      printf '正在验证官方安装源…\n'
      cage_curl_download "$temporary/key" --proto '=https' --proto-redir '=https' -fSL --connect-timeout 15 "$app_key" -o "$temporary/key"
      mkdir -m 0700 "$temporary/gnupg"
      gpg --batch --quiet --homedir "$temporary/gnupg" --import "$temporary/key" 2>/dev/null
      fingerprints=$(gpg --batch --homedir "$temporary/gnupg" --with-colons --list-keys | awk -F: '$1 == "fpr" {print $10}')
      grep -qxF "$app_fingerprint" <<<"$fingerprints" || { echo '官方签名密钥与插件声明的指纹不符，安装已停止。' >&2; exit 1; }
      gpg --batch --homedir "$temporary/gnupg" --export "$app_fingerprint" > "$temporary/keyring.gpg"
      if ! sudo test -e "$keyring"; then created_apt_keyring=$keyring; fi
      sudo install -m 0644 "$temporary/keyring.gpg" "$keyring"
      if ! sudo test -e "$list"; then created_apt_list=$list; fi
      printf 'deb [arch=%s signed-by=%s] %s %s %s\n' "$arch" "$keyring" "$app_repository" "$app_suite" "$app_components" | sudo tee "$list" >/dev/null
    else
      sudo rm -f "$list" "$keyring"
    fi
    declare -F cage_refresh_apt_sources >/dev/null && cage_refresh_apt_sources || :
    cage_desktop_apt update
    printf '正在下载并安装最新版本…\n'
    cage_desktop_apt install -y --no-install-recommends "$package"
    created_apt_list=
    created_apt_keyring=
    if sudo grep -rlsF -- "$app_repository" /etc/apt/sources.list.d 2>/dev/null | grep -vqxF "$list"; then
      if sudo test -e "$list"; then
        sudo rm -f "$list" "$keyring"
        declare -F cage_refresh_apt_sources >/dev/null && cage_refresh_apt_sources || :
        cage_desktop_apt update
      fi
    fi
    version=$(dpkg-query -W -f='${Version}' "$package")
    ;;
  deb)
    resolve
    download "$temporary/app.deb"
    package=$(dpkg-deb -f "$temporary/app.deb" Package)
    [[ $package =~ ^[a-z0-9][a-z0-9+.-]{1,62}$ ]] || { echo '下载的安装包无效。' >&2; exit 1; }
    printf '正在安装 %s…\n' "$release_version"
    cage_desktop_apt install -y --no-install-recommends "$temporary/app.deb"
    version=$(dpkg-query -W -f='${Version}' "$package")
    ;;
  archive)
    resolve
    root="/opt/desktop-apps/$app_id"
    current=$(sudo readlink "$root/current" 2>/dev/null || :)
    # The release in use is already the latest: nothing to download.
    if [[ $current == "releases/$release_version" ]] && sudo test -d "$root/$current"; then
      :
    else
      download "$temporary/app.archive"
      printf '正在解压 %s…\n' "$release_version"
      sudo install -d -m 0755 /opt/desktop-apps "$root" "$root/releases"
      staging="$root/releases/.staging"
      sudo rm -rf "$staging"
      sudo install -d -m 0755 "$staging"
      sudo tar -xf "$temporary/app.archive" -C "$staging" --no-same-owner
      # A release whose files sit in one folder is used from inside it, so the
      # command does not depend on the folder's name for each processor.
      sudo python3 -I - "$staging" "$root/releases/$release_version" <<'PLACE'
import os, shutil, sys
staging, target = sys.argv[1], sys.argv[2]
entries = os.listdir(staging)
source = staging
if len(entries) == 1 and os.path.isdir(os.path.join(staging, entries[0])) and not os.path.islink(os.path.join(staging, entries[0])):
    source = os.path.join(staging, entries[0])
if os.path.lexists(target):
    shutil.rmtree(target)
os.rename(source, target)
if os.path.exists(staging):
    shutil.rmtree(staging)
PLACE
      release="$root/releases/$release_version"
      sudo chown -R root:root "$release"
      sudo chmod -R u+rwX,go+rX,go-w "$release"
      # Chromium-based applications need their sandbox helper set up as root.
      sudo find "$release" -maxdepth 3 -type f -name chrome-sandbox -exec chmod 4755 {} +
      program=$(python3 -I -c 'import json,sys;print(json.loads(sys.argv[1])[0])' "$app_command")
      sudo test -x "$release/$program" || { echo '新版本中没有插件声明的启动程序，已保留原版本。' >&2; sudo rm -rf "$release"; exit 1; }
      sudo ln -sfn "releases/$release_version" "$root/current.new"
      sudo mv -Tf "$root/current.new" "$root/current"
      # Keep the release before this one to return to; remove older ones.
      for old in $(sudo find "$root/releases" -mindepth 1 -maxdepth 1 -printf '%f\n'); do
        [[ "releases/$old" == "$current" || $old == "$release_version" ]] && continue
        sudo rm -rf -- "${root:?}/releases/$old"
      done
    fi
    command_json=$(python3 -I -c 'import json,sys
command = json.loads(sys.argv[1])
command[0] = sys.argv[2] + "/current/" + command[0]
print(json.dumps(command))' "$app_command" "$root")
    version=$release_version
    ;;
  *) exit 2 ;;
esac
apt_files > "$temporary/apt-after"
added=$(comm -13 "$temporary/apt-before" "$temporary/apt-after" | grep -vxF "/etc/apt/sources.list.d/desktop-app-$app_id.list" | grep -vxF "/usr/share/keyrings/desktop-app-$app_id.gpg" || :)

# The record is root's: what the session runs comes only from here.
sudo install -d -m 0755 "$record_dir"
sudo python3 -I - "$record_dir/app.json" "$app_source" "$version" "$package" "$command_json" "$app_schemes" "$added" <<'RECORD'
import json, os, sys
path, source, version, package, command, schemes, added = sys.argv[1:]
previous = {}
try:
    previous = json.load(open(path))
except (OSError, ValueError):
    pass
vendor = sorted(set(previous.get("vendor_files", [])) | {line for line in added.splitlines() if line})
record = {"source": source, "version": version, "command": json.loads(command), "schemes": schemes.split(), "vendor_files": vendor}
if package:
    record["package"] = package
if previous.get("version") and previous.get("version") != version:
    record["previous_version"] = previous["version"]
temporary = path + ".new"
with open(temporary, "w") as output:
    json.dump(record, output)
os.chmod(temporary, 0o644)
os.replace(temporary, path)
RECORD
# Rebuild the table of schemes from every installed application's record.
sudo python3 -I - <<'SCHEMES'
import json, os
from pathlib import Path
root = Path("/usr/local/lib/desktop-apps")
lines = []
for record in sorted(root.glob("*/app.json")):
    try:
        schemes = json.loads(record.read_text()).get("schemes", [])
    except ValueError:
        continue
    lines += [f"{scheme} {record.parent.name}\n" for scheme in schemes]
temporary = root / "schemes.new"
temporary.write_text("".join(lines))
os.chmod(temporary, 0o644)
os.replace(temporary, root / "schemes")
SCHEMES
# The browser hands the application's sign-in links to the opener.
if [[ -n $app_schemes ]]; then
  mimes=""
  for scheme in $app_schemes; do mimes+="x-scheme-handler/$scheme;"; done
  sudo install -d -m 0755 /usr/local/share/applications
  printf '%s\n' '[Desktop Entry]' 'Type=Application' 'Name=Sign-in' 'NoDisplay=true' 'Exec=/usr/local/bin/xdg-open %u' "MimeType=$mimes" | sudo tee "/usr/local/share/applications/desktop-app-$app_id.desktop" >/dev/null
  # The browser's account reads it whatever the caller's umask.
  sudo chmod 0644 "/usr/local/share/applications/desktop-app-$app_id.desktop"
  for scheme in $app_schemes; do
    sudo -H -u cage-browser xdg-mime default "desktop-app-$app_id.desktop" "x-scheme-handler/$scheme"
  done
fi
if [[ -n $previous_version && $previous_version == "$version" ]]; then
  printf '已是最新版本 %s。\n' "$version"
else
  printf '已安装 %s。\n' "$version"
fi
