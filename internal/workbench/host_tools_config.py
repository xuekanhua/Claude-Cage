# Synchronizes one managed MCP server across all Built-in Tools registered in
# the ToolAdapter registry (Claude JSON, Codex TOML, Antigravity JSON): HTTP
# targets receive the loopback MCP URL + headers, stdio-relay targets start a
# small relay program instead.
# ENTRY, RELAY, and TARGETS (JSON strings) are defined by the lines placed
# before this script; the server's name is the first argument and "add" or
# "remove" the second.
import json
import os
import re
import sys
import tempfile
from pathlib import Path

try:
    import tomllib
except ImportError:  # pragma: no cover - Python 3.11+ includes tomllib
    tomllib = None


class _FallbackTOMLDecodeError(ValueError):
    pass


_TOMLDecodeError = tomllib.TOMLDecodeError if tomllib is not None else _FallbackTOMLDecodeError


def _fallback_parse_toml(text):
    """Minimal strict TOML 1.0 parser used only on Python < 3.11 without tomllib."""
    text = text.replace("\r\n", "\n")
    length = len(text)
    pos = 0

    def skip_ws():
        nonlocal pos
        while pos < length and text[pos] in " \t":
            pos += 1

    def skip_ws_and_comments(allow_newlines=False):
        nonlocal pos
        while pos < length:
            ch = text[pos]
            if ch in " \t" or (allow_newlines and ch == "\n"):
                pos += 1
            elif ch == "#":
                nl = text.find("\n", pos)
                pos = length if nl < 0 else nl + (1 if allow_newlines else 0)
            else:
                break

    def parse_basic_string(multiline=False):
        nonlocal pos
        delim = '"""' if multiline else '"'
        pos += len(delim)
        if multiline and pos < length and text[pos] == "\n":
            pos += 1
        out = []
        while pos < length:
            if multiline and text.startswith('"""', pos):
                pos += 3
                return "".join(out)
            ch = text[pos]
            if not multiline and ch == '"':
                pos += 1
                return "".join(out)
            if not multiline and ch == "\n":
                raise _FallbackTOMLDecodeError("unterminated basic string")
            if ch == "\\":
                pos += 1
                if pos >= length:
                    raise _FallbackTOMLDecodeError("unterminated escape")
                esc = text[pos]
                if multiline and esc in " \t\n":
                    while pos < length and text[pos] in " \t\n":
                        pos += 1
                    continue
                escapes = {"b": "\b", "t": "\t", "n": "\n", "f": "\f", "r": "\r", '"': '"', "\\": "\\"}
                if esc in escapes:
                    out.append(escapes[esc])
                    pos += 1
                elif esc in ("u", "U"):
                    size = 4 if esc == "u" else 8
                    hex_digits = text[pos + 1 : pos + 1 + size]
                    if len(hex_digits) != size:
                        raise _FallbackTOMLDecodeError("invalid unicode escape")
                    out.append(chr(int(hex_digits, 16)))
                    pos += 1 + size
                else:
                    raise _FallbackTOMLDecodeError(f"invalid escape \\{esc}")
            else:
                out.append(ch)
                pos += 1
        raise _FallbackTOMLDecodeError("unterminated string")

    def parse_literal_string(multiline=False):
        nonlocal pos
        delim = "'''" if multiline else "'"
        pos += len(delim)
        if multiline and pos < length and text[pos] == "\n":
            pos += 1
        end = text.find(delim, pos)
        if end < 0 or (not multiline and "\n" in text[pos:end]):
            raise _FallbackTOMLDecodeError("unterminated literal string")
        value = text[pos:end]
        pos = end + len(delim)
        return value

    def parse_key():
        nonlocal pos
        segments = []
        while True:
            skip_ws()
            if pos >= length:
                raise _FallbackTOMLDecodeError("unexpected EOF in key")
            ch = text[pos]
            if ch == '"':
                segments.append(parse_basic_string(False))
            elif ch == "'":
                segments.append(parse_literal_string(False))
            else:
                start = pos
                while pos < length and (text[pos].isalnum() or text[pos] in "_-"):
                    pos += 1
                if pos == start:
                    raise _FallbackTOMLDecodeError(f"invalid key at {pos}")
                segments.append(text[start:pos])
            skip_ws()
            if pos < length and text[pos] == ".":
                pos += 1
                continue
            break
        return segments

    def parse_value():
        nonlocal pos
        skip_ws()
        if pos >= length:
            raise _FallbackTOMLDecodeError("expected value")
        ch = text[pos]
        if text.startswith('"""', pos):
            return parse_basic_string(True)
        if ch == '"':
            return parse_basic_string(False)
        if text.startswith("'''", pos):
            return parse_literal_string(True)
        if ch == "'":
            return parse_literal_string(False)
        if ch == "[":
            pos += 1
            items = []
            while True:
                skip_ws_and_comments(allow_newlines=True)
                if pos >= length:
                    raise _FallbackTOMLDecodeError("unterminated array")
                if text[pos] == "]":
                    pos += 1
                    return items
                items.append(parse_value())
                skip_ws_and_comments(allow_newlines=True)
                if pos < length and text[pos] == ",":
                    pos += 1
                    continue
                if pos < length and text[pos] == "]":
                    pos += 1
                    return items
                raise _FallbackTOMLDecodeError("expected ',' or ']' in array")
        if ch == "{":
            pos += 1
            table = {}
            while True:
                skip_ws()
                if pos >= length:
                    raise _FallbackTOMLDecodeError("unterminated inline table")
                if text[pos] == "}":
                    pos += 1
                    return table
                kpath = parse_key()
                skip_ws()
                if pos >= length or text[pos] != "=":
                    raise _FallbackTOMLDecodeError("expected '=' in inline table")
                pos += 1
                val = parse_value()
                _set_nested(table, kpath, val)
                skip_ws()
                if pos < length and text[pos] == ",":
                    pos += 1
                    continue
                if pos < length and text[pos] == "}":
                    pos += 1
                    return table
                raise _FallbackTOMLDecodeError("expected ',' or '}' in inline table")
        start = pos
        while pos < length and text[pos] not in " \t\n#,]}" :
            pos += 1
        token = text[start:pos]
        if not token:
            raise _FallbackTOMLDecodeError("empty value")
        if token == "true":
            return True
        if token == "false":
            return False
        cleaned = token.replace("_", "")
        try:
            return int(cleaned, 0)
        except ValueError:
            pass
        try:
            return float(cleaned)
        except ValueError:
            pass
        if re.match(r"^\d{4}-\d{2}-\d{2}([Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})?)?$", token):
            return token
        raise _FallbackTOMLDecodeError(f"invalid value {token!r}")

    def _set_nested(container, kpath, val):
        cur = container
        for seg in kpath[:-1]:
            nxt = cur.get(seg)
            if nxt is None:
                nxt = {}
                cur[seg] = nxt
            elif not isinstance(nxt, dict):
                raise _FallbackTOMLDecodeError(f"key conflict at {seg}")
            cur = nxt
        if kpath[-1] in cur:
            raise _FallbackTOMLDecodeError(f"duplicate key {kpath[-1]}")
        cur[kpath[-1]] = val

    root = {}
    current = root
    inline_tables = set()

    def ensure_table(path, is_array=False):
        cur = root
        prefix = ()
        for seg in path[:-1]:
            prefix = prefix + (seg,)
            if prefix in inline_tables:
                raise _FallbackTOMLDecodeError(f"cannot extend inline table {prefix}")
            nxt = cur.get(seg)
            if nxt is None:
                nxt = {}
                cur[seg] = nxt
            elif isinstance(nxt, list):
                nxt = nxt[-1]
            elif not isinstance(nxt, dict):
                raise _FallbackTOMLDecodeError(f"key conflict at {seg}")
            cur = nxt
        last = path[-1]
        full = prefix + (last,)
        if full in inline_tables:
            raise _FallbackTOMLDecodeError(f"cannot extend inline table {full}")
        if is_array:
            arr = cur.get(last)
            if arr is None:
                arr = []
                cur[last] = arr
            elif not isinstance(arr, list):
                raise _FallbackTOMLDecodeError(f"array table conflict at {last}")
            entry = {}
            arr.append(entry)
            return entry
        nxt = cur.get(last)
        if nxt is None:
            nxt = {}
            cur[last] = nxt
        elif not isinstance(nxt, dict):
            raise _FallbackTOMLDecodeError(f"table conflict at {last}")
        return nxt

    current_prefix = ()
    while pos < length:
        skip_ws_and_comments(allow_newlines=True)
        if pos >= length:
            break
        if text[pos] == "[":
            is_array = text.startswith("[[", pos)
            pos += 2 if is_array else 1
            kpath = parse_key()
            skip_ws()
            closing = "]]" if is_array else "]"
            if not text.startswith(closing, pos):
                raise _FallbackTOMLDecodeError("unclosed table header")
            pos += len(closing)
            skip_ws()
            if pos < length and text[pos] == "#":
                nl = text.find("\n", pos)
                pos = length if nl < 0 else nl
            if pos < length and text[pos] != "\n":
                raise _FallbackTOMLDecodeError("unexpected trailing tokens after table header")
            current = ensure_table(kpath, is_array=is_array)
            current_prefix = tuple(kpath)
        else:
            kpath = parse_key()
            skip_ws()
            if pos >= length or text[pos] != "=":
                raise _FallbackTOMLDecodeError("expected '='")
            pos += 1
            val = parse_value()
            if isinstance(val, dict):
                inline_tables.add(current_prefix + tuple(kpath))
            _set_nested(current, kpath, val)
            skip_ws()
            if pos < length and text[pos] == "#":
                nl = text.find("\n", pos)
                pos = length if nl < 0 else nl
            if pos < length and text[pos] != "\n":
                raise _FallbackTOMLDecodeError("unexpected trailing tokens after assignment")
    return root


def _toml_loads(text):
    if tomllib is not None:
        return tomllib.loads(text)
    return _fallback_parse_toml(text)


DEFAULT_TARGETS = [
    {
        "tool_id": "claude",
        "name": "claude-code-cli",
        "format": "json",
        "relative_path": ".claude.json",
        "profile_globs": [
            ".local/share/workbench/claude-accounts/*/config/.claude.json",
            ".local/share/desktop-profiles/*/code/.claude.json",
        ],
        "transport": "http",
        "root_key": "mcpServers",
    },
    {
        "tool_id": "claude",
        "name": "claude-desktop",
        "format": "json",
        "relative_path": ".config/Claude/claude_desktop_config.json",
        "profile_globs": [
            ".local/share/desktop-profiles/*/data/claude_desktop_config.json",
        ],
        "transport": "stdio-relay",
        "root_key": "mcpServers",
    },
    {
        "tool_id": "codex",
        "name": "codex-cli",
        "format": "toml",
        "relative_path": ".codex/config.toml",
        "transport": "http",
        "root_key": "mcp_servers",
    },
    {
        "tool_id": "antigravity",
        "name": "antigravity-cli",
        "format": "json",
        "relative_path": ".gemini/antigravity/mcp_config.json",
        "transport": "http",
        "root_key": "mcpServers",
    },
]


def data_root(home):
    # Environments whose components predate the current names keep the data
    # under the former one until their next update moves it.
    current = home / ".local/share/workbench"
    former = home / ".local/share/cage"
    return former if not os.path.lexists(current) and former.is_dir() else current


def profile_files(home):
    files = [home / ".claude.json"]
    accounts = data_root(home) / "claude-accounts"
    files += [d / ".claude.json" for d in sorted(accounts.glob("*/config")) if d.is_dir()]
    desktops = home / ".local/share/desktop-profiles"
    files += [d / ".claude.json" for d in sorted(desktops.glob("*/code")) if d.is_dir()]
    return files


def desktop_config_dirs(home):
    dirs = []
    default = home / ".config/Claude"
    if default.is_dir():
        dirs.append(default)
    desktops = home / ".local/share/desktop-profiles"
    dirs += [d for d in sorted(desktops.glob("*/data")) if d.is_dir()]
    return dirs


MISSING = object()


def write_private(path, text, mode=0o600, *, original=None):
    """Replaces path in one step; returns whether its content changed."""
    try:
        current = path.read_bytes()
    except FileNotFoundError:
        current = MISSING
    if original is not None and current != original:
        raise OSError("client settings changed during synchronization")
    if current == text.encode("utf-8"):
        return False
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=path.parent, prefix="." + path.name + ".")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as output:
            output.write(text)
        os.chmod(temporary, mode)
        if original is MISSING:
            # Install only if the client has not created its own settings meanwhile.
            os.link(temporary, path)
            os.unlink(temporary)
        else:
            if original is not None and path.read_bytes() != original:
                raise OSError("client settings changed during synchronization")
            os.replace(temporary, path)
    except BaseException:
        os.unlink(temporary)
        raise
    return True


def add_server(path, name, entry, ours, root_key="mcpServers"):
    """Adds the entry to a client's JSON configuration; returns whether it wrote.

    ours tells whether an existing entry of this name is one written here, as
    opposed to the user's own server, which is kept.
    """
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        data = {}
    except (ValueError, UnicodeDecodeError):
        # The client may be part-way through rewriting it; the next start retries.
        return False
    if not isinstance(data, dict):
        return False
    raw_servers = data.get(root_key)
    if raw_servers is None:
        servers = {}
    elif isinstance(raw_servers, dict):
        servers = dict(raw_servers)
    else:
        return False
    current = servers.get(name)
    if current == entry or (current is not None and not ours(current)):
        return False
    servers[name] = entry
    data[root_key] = servers
    mode = path.stat().st_mode & 0o777 if path.exists() else 0o600
    return write_private(path, json.dumps(data, indent=2), mode)


def remove_server(path, name, ours, root_key="mcpServers"):
    """Removes the entry written here from a client's JSON configuration."""
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (FileNotFoundError, ValueError, UnicodeDecodeError):
        return False
    if not isinstance(data, dict):
        return False
    raw_servers = data.get(root_key)
    if not isinstance(raw_servers, dict) or name not in raw_servers or not ours(raw_servers[name]):
        return False
    servers = dict(raw_servers)
    del servers[name]
    if not servers:
        del data[root_key]
    else:
        data[root_key] = servers
    return write_private(path, json.dumps(data, indent=2), path.stat().st_mode & 0o777)


_TOML_BARE_KEY = re.compile(r"^[A-Za-z0-9_-]+$")


def _format_toml_key(key):
    if _TOML_BARE_KEY.match(key):
        return key
    return json.dumps(key)


def build_toml_server_object(entry):
    if entry.get("type") == "stdio" or (not entry.get("url") and entry.get("command")):
        obj = {"command": entry["command"]}
        if entry.get("args"):
            obj["args"] = list(entry["args"])
        return obj
    obj = {"url": entry["url"]}
    headers = entry.get("headers")
    if isinstance(headers, dict) and headers:
        obj["http_headers"] = dict(headers)
    return obj


def render_toml_server_section(root_key, name, entry):
    section = _format_toml_key(root_key) + "." + _format_toml_key(name)
    lines = [f"[{section}]"]
    if entry.get("type") == "stdio" or (not entry.get("url") and entry.get("command")):
        lines.append(f"command = {json.dumps(entry['command'])}")
        if entry.get("args"):
            args = ", ".join(json.dumps(a) for a in entry["args"])
            lines.append(f"args = [{args}]")
        return "\n".join(lines) + "\n"
    lines.append(f"url = {json.dumps(entry['url'])}")
    headers = entry.get("headers")
    if isinstance(headers, dict) and headers:
        lines.append("")
        lines.append(f"[{section}.http_headers]")
        for key in sorted(headers):
            lines.append(f"{_format_toml_key(key)} = {json.dumps(headers[key])}")
    return "\n".join(lines) + "\n"


def _parse_toml_key_path(inner):
    inner = inner.strip()
    if not inner:
        return None
    segments = []
    while inner:
        inner = inner.lstrip()
        if not inner:
            break
        if inner[0] == '"':
            end = 1
            esc = False
            while end < len(inner):
                if esc:
                    esc = False
                elif inner[end] == "\\":
                    esc = True
                elif inner[end] == '"':
                    break
                end += 1
            if end >= len(inner):
                return None
            try:
                segments.append(json.loads(inner[: end + 1]))
            except ValueError:
                return None
            inner = inner[end + 1 :].lstrip()
        elif inner[0] == "'":
            end = inner.find("'", 1)
            if end < 0:
                return None
            segments.append(inner[1:end])
            inner = inner[end + 1 :].lstrip()
        else:
            dot = inner.find(".")
            if dot < 0:
                raw = inner.strip()
                inner = ""
            else:
                raw = inner[:dot].strip()
                inner = inner[dot:].lstrip()
            if not raw:
                return None
            segments.append(raw)
        if inner.startswith("."):
            inner = inner[1:].lstrip()
            if not inner:
                return None
        elif inner:
            return None
    return segments


def _parse_toml_table_header(line):
    trimmed = line.strip()
    if not trimmed.startswith("[") or trimmed.startswith("[["):
        return None
    in_double = False
    in_single = False
    escaped = False
    close_idx = -1
    for idx in range(1, len(trimmed)):
        ch = trimmed[idx]
        if escaped:
            escaped = False
            continue
        if in_double:
            if ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
            continue
        if in_single:
            if ch == "'":
                in_single = False
            continue
        if ch == '"':
            in_double = True
        elif ch == "'":
            in_single = True
        elif ch == "]":
            close_idx = idx
            break
    if close_idx < 0:
        return None
    rest = trimmed[close_idx + 1 :].strip()
    if rest and not rest.startswith("#"):
        return None
    return _parse_toml_key_path(trimmed[1:close_idx])


def _parse_toml_assignment_key(line):
    trimmed = line.strip()
    if not trimmed or trimmed.startswith("#") or trimmed.startswith("["):
        return None
    in_double = False
    in_single = False
    escaped = False
    eq_idx = -1
    for idx, ch in enumerate(trimmed):
        if escaped:
            escaped = False
            continue
        if in_double:
            if ch == "\\":
                escaped = True
            elif ch == '"':
                in_double = False
            continue
        if in_single:
            if ch == "'":
                in_single = False
            continue
        if ch == '"':
            in_double = True
        elif ch == "'":
            in_single = True
        elif ch == "=":
            eq_idx = idx
            break
    if eq_idx <= 0:
        return None
    return _parse_toml_key_path(trimmed[:eq_idx])


def _advance_toml_multiline(line, active):
    idx = 0
    length = len(line)
    while idx < length:
        if active:
            if active == '"""' and line[idx] == "\\":
                idx += 2
                continue
            if line.startswith(active, idx):
                active = ""
                idx += 3
                continue
            idx += 1
            continue
        ch = line[idx]
        if ch == "#":
            return ""
        if ch == '"':
            if line.startswith('"""', idx):
                active = '"""'
                idx += 3
                continue
            idx += 1
            while idx < length:
                if line[idx] == "\\":
                    idx += 2
                    continue
                if line[idx] == '"':
                    idx += 1
                    break
                idx += 1
        elif ch == "'":
            if line.startswith("'''", idx):
                active = "'''"
                idx += 3
                continue
            idx += 1
            while idx < length and line[idx] != "'":
                idx += 1
            if idx < length:
                idx += 1
        else:
            idx += 1
    return active


def strip_toml_server_sections(existing, root_key, name):
    lines = existing.replace("\r\n", "\n").split("\n")
    kept = []
    pending = []
    current_table = []
    skipping = False
    multiline = ""

    for line in lines:
        if multiline:
            if not skipping:
                kept.append(line)
            multiline = _advance_toml_multiline(line, multiline)
            continue
        trimmed = line.strip()
        is_array_header = trimmed.startswith("[[")
        segs = None if is_array_header else _parse_toml_table_header(line)
        if is_array_header or segs:
            next_skipping = bool(not is_array_header and segs and len(segs) >= 2 and segs[0] == root_key and segs[1] == name)
            if skipping and not next_skipping and pending:
                kept.extend(pending)
            pending = []
            skipping = next_skipping
            current_table = [] if is_array_header else list(segs)
            if not skipping:
                kept.append(line)
            continue
        if skipping:
            if not trimmed or trimmed.startswith("#"):
                pending.append(line)
            else:
                pending = []
            multiline = _advance_toml_multiline(line, "")
            continue
        key_path = _parse_toml_assignment_key(line)
        if key_path:
            full_path = current_table + key_path
            if len(full_path) >= 2 and full_path[0] == root_key and full_path[1] == name:
                multiline = _advance_toml_multiline(line, "")
                continue
        kept.append(line)
        multiline = _advance_toml_multiline(line, "")

    result = "\n".join(kept).rstrip("\n")
    return result + "\n" if result else ""


def add_toml_server(path, name, entry, ours, root_key="mcp_servers"):
    """Non-destructively merges a managed MCP entry into a TOML config file."""
    try:
        existing = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        existing = ""
    except UnicodeDecodeError:
        return False
    try:
        doc = _toml_loads(existing) if existing.strip() else {}
    except _TOMLDecodeError:
        return False
    if not isinstance(doc, dict):
        return False
    raw_servers = doc.get(root_key)
    if raw_servers is None:
        servers = {}
    elif isinstance(raw_servers, dict):
        servers = raw_servers
    else:
        return False
    desired = build_toml_server_object(entry)
    current = servers.get(name)
    if current == desired or (current is not None and not ours(current)):
        return False
    base = strip_toml_server_sections(existing, root_key, name)
    section = render_toml_server_section(root_key, name, entry)
    out = section if not base else base + "\n" + section
    try:
        _toml_loads(out)
    except _TOMLDecodeError:
        return False
    mode = path.stat().st_mode & 0o777 if path.exists() else 0o600
    return write_private(path, out, mode)


def remove_toml_server(path, name, ours, root_key="mcp_servers"):
    """Non-destructively removes a Cage-owned MCP entry from a TOML config file."""
    try:
        existing = path.read_text(encoding="utf-8")
    except (FileNotFoundError, UnicodeDecodeError):
        return False
    if not existing.strip():
        return False
    try:
        doc = _toml_loads(existing)
    except _TOMLDecodeError:
        return False
    if not isinstance(doc, dict):
        return False
    servers = doc.get(root_key)
    if not isinstance(servers, dict) or name not in servers or not ours(servers[name]):
        return False
    out = strip_toml_server_sections(existing, root_key, name)
    try:
        parsed = _toml_loads(out) if out.strip() else {}
    except _TOMLDecodeError:
        return False
    if isinstance(parsed.get(root_key), dict) and name in parsed[root_key]:
        return False
    return write_private(path, out, path.stat().st_mode & 0o777)


def resolve_target_paths(home, target):
    """Expands a ToolAdapter ManagedMCPTarget into concrete guest file paths."""
    paths = []
    seen = set()

    def add_path(p):
        key = str(p)
        if key not in seen:
            seen.add(key)
            paths.append(p)

    transport = target.get("transport", "http")
    rel = target.get("relative_path", "")
    if rel:
        primary = home / rel
        if transport != "stdio-relay" or primary.parent.is_dir():
            add_path(primary)

    root = data_root(home)
    use_former = root.name == "cage"
    for pattern in target.get("profile_globs") or ():
        if use_former and pattern.startswith(".local/share/workbench/"):
            pattern = ".local/share/cage/" + pattern[len(".local/share/workbench/"):]
        parent_glob, sep, filename = pattern.rpartition("/")
        if not sep or not filename:
            continue
        for directory in sorted(home.glob(parent_glob)):
            if directory.is_dir():
                add_path(directory / filename)
    return paths


def relay_files(home, name):
    return home / ".local/share/mcp-relay/relay.py", home / ".config/mcp-relay" / (name + ".json")


def host_mode_state_file(home):
    return home / ".config/mcp-relay/host-mode.json"


def read_managed_rules(state_path, bash_state):
    try:
        state = json.loads(state_path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    # Publish the migration journal before relinquishing ownership in this one.
    # If interrupted between writes, reuse the pending journal on the next run.
    rules = state.get("rules", {})
    managed = {path for path in state.get("managed", []) if isinstance(path, str)}
    for key, owned in list(rules.items()):
        if "Bash" in owned.get("deny", []):
            managed.add(key)
            owned["deny"] = [rule for rule in owned["deny"] if rule != "Bash"]
            if not owned["deny"]:
                del owned["deny"]
            if not owned:
                del rules[key]
    if managed or "remaining" in state:
        if not bash_state.exists():
            pending = {"remaining": state["remaining"]} if "remaining" in state else {"managed": sorted(managed)}
            write_private(bash_state, json.dumps(pending))
        save_managed_rules(state_path, rules)
    return rules


def save_managed_rules(path, rules):
    if rules:
        write_private(path, json.dumps({"rules": rules}, sort_keys=True))
    else:
        path.unlink(missing_ok=True)


def update_rules(path, desired, records, state_path):
    key = str(path)
    previous = records.get(key, {})
    if not desired and not previous:
        return
    try:
        original = path.read_bytes()
        data = json.loads(original.decode("utf-8"))
    except FileNotFoundError:
        original = MISSING
        data = {}
    except ValueError:
        if previous:
            raise ValueError("Client settings are being written; retry permission cleanup") from None
        return
    permissions = data.get("permissions", {}) if isinstance(data, dict) else None
    if not isinstance(permissions, dict):
        if previous:
            raise ValueError("Cannot clean up invalid client permissions")
        return
    permissions = dict(permissions)
    owned = {}
    pending = {}
    retained_ownership = {}
    for kind in ("allow", "deny"):
        current = permissions.get(kind, [])
        if not isinstance(current, list):
            if previous:
                raise ValueError("Cannot clean up invalid client permission rules")
            return
        wanted = desired.get(kind, [])
        prior = previous.get(kind, [])
        added = [rule for rule in wanted if rule not in current or rule in prior]
        if added:
            owned[kind] = added
        values = list(current)
        retained = set(prior)
        for rule in prior:
            if rule not in wanted and rule in values:
                values.remove(rule)
                if rule in values:
                    # The user added another copy. A retry must not remove it.
                    retained.discard(rule)
        if retained:
            retained_ownership[kind] = sorted(retained)
        if retained or added:
            pending[kind] = sorted(retained.union(added))
        values.extend(rule for rule in wanted if rule not in values)
        if values != current:
            if values:
                permissions[kind] = values
            else:
                permissions.pop(kind, None)

    if permissions != data.get("permissions", {}):
        # Journal new entries before writing settings. Keep ownership of removals
        # until settings are replaced so an interrupted revoke can be retried.
        def journal(ownership):
            if ownership:
                records[key] = ownership
            else:
                records.pop(key, None)
            save_managed_rules(state_path, records)

        if pending != previous:
            journal(pending)
        if permissions:
            data["permissions"] = permissions
        else:
            data.pop("permissions", None)
        mode = path.stat().st_mode & 0o777 if path.exists() else 0o600
        try:
            write_private(path, json.dumps(data, indent=2), mode, original=original)
        except OSError:
            # A failed write contributed no new rules to this client.
            if retained_ownership != pending:
                journal(retained_ownership)
            raise
    if owned:
        records[key] = owned
    else:
        records.pop(key, None)


def configured_server(path, name, expected):
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (FileNotFoundError, ValueError):
        return False
    servers = data.get("mcpServers") if isinstance(data, dict) else None
    return isinstance(servers, dict) and servers.get(name) == expected


def sync_host_mode(home, name, entry, enabled, desktop_entry=None):
    state = host_mode_state_file(home)
    bash_state = state.with_name("host-mode-bash-migration.json")
    if not enabled and not state.exists() and not bash_state.exists():
        return True
    if not unlinked(home, state) or not unlinked(home, bash_state):
        raise ValueError("Invalid host permission journal path")
    state.parent.mkdir(parents=True, exist_ok=True)
    # A config refresh and a client launch can synchronize at the same time.
    # Serialize the handoff and both journals through the same directory.
    import fcntl
    descriptor = os.open(state.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX)
        records = read_managed_rules(state, bash_state)
        restored = cleanup_legacy_settings(home)
        sync_terminal_rules(home, name, entry, enabled, desktop_entry, records, state)
        return restored
    finally:
        os.close(descriptor)


def sync_terminal_rules(home, name, entry, enabled, desktop_entry, records, state_path):
    for profile in profile_files(home):
        is_default = profile.parent == home
        settings = (home / ".claude" if is_default else profile.parent) / "settings.json"
        # Pre-migration journals name the same account settings through the
        # former data directory. Claim those entries only for the same folder.
        current = home / ".local/share/workbench"
        if settings.is_relative_to(current):
            former = home / ".local/share/cage" / settings.relative_to(current)
            if str(former) in records and former.parent.is_dir() and former.parent.samefile(settings.parent):
                owned = records.setdefault(str(settings), {})
                for kind, rules in records.pop(str(former)).items():
                    owned[kind] = list(dict.fromkeys(owned.get(kind, []) + rules))
        desktop = None
        if is_default:
            desktop = home / ".config/Claude"
        elif profile.parent.name == "code":
            desktop = profile.parent.parent / "data"
        desired = {}
        if enabled and configured_server(profile, name, entry):
            # Desktop and Code may share a settings file. A user's own server
            # named "computer" must never inherit the built-in tool approvals.
            if (desktop is None or not desktop.is_dir() or
                    configured_server(desktop / "claude_desktop_config.json", name, desktop_entry)):
                desired["deny"] = ["mcp__terminal__run_in_terminal"]
        update_rules(settings, desired, records, state_path)
    save_managed_rules(state_path, {p: rules for p, rules in records.items() if Path(p).is_file()})


def json_object(contents):
    value = json.loads(contents)
    if not isinstance(value, dict):
        raise ValueError("expected a settings object")
    return value


def bash_denials(settings):
    permissions = settings.get("permissions") if isinstance(settings, dict) else None
    deny = permissions.get("deny") if isinstance(permissions, dict) else None
    return deny if isinstance(deny, list) else []


def unlinked(home, path):
    return Path(os.path.realpath(path)) == home.resolve() / path.relative_to(home)


def account_data_root(home, root):
    # The relocator supports both link directions. Two real directories may
    # also coexist before it moves the former one and sets the other aside.
    if unlinked(home, root):
        return root
    other = root.with_name("cage" if root.name == "workbench" else "workbench")
    if root.is_symlink() and unlinked(home, other) and Path(os.path.realpath(root)) == other.resolve():
        return other
    return None


def migration_path(home, raw):
    """Only the three supported profile layouts and their account records are writable."""
    if not isinstance(raw, str) or not Path(raw).is_relative_to(home):
        return None
    path = Path(raw)
    parts = path.relative_to(home).parts
    account = (parts[:2] == (".local", "share") and len(parts) >= 6
               and parts[2] in ("cage", "workbench") and parts[3] == "claude-accounts")
    if account:
        if parts[5:] not in (("config", "settings.json"), ("shared-settings.json",)) or parts[4] == "..":
            return None
        root = account_data_root(home, home.joinpath(*parts[:3]))
        if root is None:
            return None
        current = root.with_name("workbench")
        marker = current / ".relocated"
        if root.name == "cage" and not root.exists() and unlinked(home, marker) and marker.is_file():
            root = current
        path = root.joinpath(*parts[3:])
    elif parts != (".claude", "settings.json") and not (
        len(parts) == 6 and parts[:3] == (".local", "share", "desktop-profiles")
        and parts[3] != ".." and parts[4:] == ("code", "settings.json")
    ):
        return None
    return path if unlinked(home, path) and (not path.exists() or path.is_file()) else None


def legacy_targets(home, managed):
    targets = {}
    for raw in managed:
        path = migration_path(home, raw)
        if path and path.name == "settings.json":
            targets[str(path)] = None
    if str(home / ".claude/settings.json") in targets:
        for name in ("cage", "workbench"):
            root = account_data_root(home, home / ".local/share" / name)
            if root and unlinked(home, root / "claude-accounts"):
                for shared in (root / "claude-accounts").glob("*/shared-settings.json"):
                    if unlinked(home, shared) and shared.is_file():
                        direct = str(shared.parent / "config/settings.json") in targets
                        targets[str(shared)] = None if direct else "inspect"
    return targets


def retire_bash_rules(home):
    state = host_mode_state_file(home).with_name("host-mode-bash-migration.json")
    if not unlinked(home, state) or not state.is_file():
        return True
    import fcntl
    from contextlib import ExitStack
    # During relocation, old and new account helpers can still use different
    # resource locks. A busy helper leaves this migration for the next sync.
    roots = set()
    for name in ("cage", "workbench"):
        root = home / ".local/share" / name
        if root.is_dir():
            roots.add(account_data_root(home, root))
    roots.discard(None)
    with ExitStack() as locks:
        for root in sorted(roots):
            path = root / "claude-shared/resources.lock"
            if not unlinked(home, path):
                return False
            path.parent.mkdir(parents=True, exist_ok=True)
            lock = locks.enter_context(path.open("a"))
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        try:
            record = json_object(state.read_bytes())
        except FileNotFoundError:
            return True
        if "remaining" in record:
            targets = {}
            for raw, intent in record["remaining"].items():
                path = migration_path(home, raw)
                if path and (intent is None or type(intent) is int and intent >= 0
                             or intent == "inspect" and path.name == "shared-settings.json"):
                    targets[str(path)] = intent
        else:
            targets = legacy_targets(home, record["managed"])

        def save():
            write_private(state, json.dumps({"remaining": targets}), 0o600)

        # Add each inherited account only when its synchronizer recorded that
        # it copied the deny. A broken record stays queued on its own.
        for raw, intent in list(targets.items()):
            if intent != "inspect":
                continue
            shared = Path(raw)
            try:
                baseline = json_object(shared.read_bytes())
                inherited = "Bash" in bash_denials(baseline.get("keys"))
            except FileNotFoundError:
                inherited = False
            except (OSError, ValueError, TypeError):
                continue
            if inherited:
                path = migration_path(home, str(shared.parent / "config/settings.json"))
                if path:
                    targets.setdefault(str(path), None)
                targets[raw] = None
            else:
                del targets[raw]

        for raw, intent in list(targets.items()):
            if intent == "inspect":
                continue
            path = Path(raw)
            try:
                original = path.read_bytes()
                document = json_object(original)
                settings = document.get("keys", {}) if path.name == "shared-settings.json" else document
                deny = bash_denials(settings)
                count = deny.count("Bash")
                if count:
                    if intent is None:
                        # Journal the target count before writing. A retry after
                        # publication must preserve a second Bash added by the user.
                        targets[raw] = intent = count - 1
                        save()
                    if count == intent + 1:
                        deny.remove("Bash")
                        if not deny:
                            del settings["permissions"]["deny"]
                        if not settings["permissions"]:
                            del settings["permissions"]
                        write_private(path, json.dumps(document, indent=2), path.stat().st_mode & 0o777, original=original)
            except FileNotFoundError:
                pass
            except (OSError, ValueError, TypeError):
                continue
            del targets[raw]
        if targets:
            save()
            return False
        state.unlink()
        return True


def cleanup_legacy_settings(home):
    try:
        return retire_bash_rules(home)
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return False


def configure(home, name, entry, relay, host_mode=False, targets=None):
    active_targets = DEFAULT_TARGETS if targets is None else targets
    http_ours = lambda current: isinstance(current, dict) and current.get("url") == entry["url"]
    program, endpoint = relay_files(home, name)
    local = {"command": "/usr/bin/python3", "args": [str(program), str(endpoint)]}
    relay_ours = lambda current: isinstance(current, dict) and current.get("args") == local["args"]
    relay_written = False

    for target in active_targets:
        target_name = target.get("server_name") or name
        fmt = target.get("format", "json")
        transport = target.get("transport", "http")
        root_key = target.get("root_key") or ("mcp_servers" if fmt == "toml" else "mcpServers")
        paths = resolve_target_paths(home, target)
        if transport == "stdio-relay":
            if not paths:
                continue
            if not relay_written:
                write_private(program, relay)
                write_private(endpoint, json.dumps({"url": entry["url"], "headers": entry.get("headers", {})}))
                relay_written = True
            for file in paths:
                if fmt == "toml":
                    add_toml_server(file, target_name, local, relay_ours, root_key=root_key)
                else:
                    add_server(file, target_name, local, relay_ours, root_key=root_key)
        else:
            for file in paths:
                if fmt == "toml":
                    add_toml_server(file, target_name, entry, http_ours, root_key=root_key)
                else:
                    add_server(file, target_name, entry, http_ours, root_key=root_key)
    sync_host_mode(home, name, entry, host_mode, local)


def unconfigure(home, name, entry, targets=None):
    """Takes back what configure wrote, leaving the user's own servers."""
    active_targets = DEFAULT_TARGETS if targets is None else targets
    http_ours = lambda current: isinstance(current, dict) and current.get("url") == entry["url"]
    program, endpoint = relay_files(home, name)
    args = [str(program), str(endpoint)]
    relay_ours = lambda current: isinstance(current, dict) and current.get("args") == args

    for target in active_targets:
        if target.get("transport", "http") == "stdio-relay":
            continue
        target_name = target.get("server_name") or name
        fmt = target.get("format", "json")
        root_key = target.get("root_key") or ("mcp_servers" if fmt == "toml" else "mcpServers")
        for file in resolve_target_paths(home, target):
            if fmt == "toml":
                remove_toml_server(file, target_name, http_ours, root_key=root_key)
            else:
                remove_server(file, target_name, http_ours, root_key=root_key)

    restored = sync_host_mode(home, name, entry, False)

    for target in active_targets:
        if target.get("transport", "http") != "stdio-relay":
            continue
        target_name = target.get("server_name") or name
        fmt = target.get("format", "json")
        root_key = target.get("root_key") or ("mcp_servers" if fmt == "toml" else "mcpServers")
        for file in resolve_target_paths(home, target):
            if fmt == "toml":
                remove_toml_server(file, target_name, relay_ours, root_key=root_key)
            else:
                remove_server(file, target_name, relay_ours, root_key=root_key)

    # The endpoint file holds the token; the relay program has no other user.
    for file in (endpoint, program):
        try:
            file.unlink()
        except FileNotFoundError:
            pass
    if not restored:
        raise RuntimeError("Could not finish restoring the previous Bash settings")
    for directory in (endpoint.parent, program.parent):
        try:
            directory.rmdir()
        except OSError:
            pass


if __name__ == "__main__":
    _targets_raw = globals().get("TARGETS")
    _targets = json.loads(_targets_raw) if _targets_raw else None
    if sys.argv[2] == "remove":
        unconfigure(Path.home(), sys.argv[1], json.loads(ENTRY), targets=_targets)  # noqa: F821
    else:
        configure(Path.home(), sys.argv[1], json.loads(ENTRY), RELAY, bool(globals().get("HOST_MODE", False)), targets=_targets)  # noqa: F821
