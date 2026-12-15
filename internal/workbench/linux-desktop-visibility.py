import fcntl
import json
import os
import socket
import sys
import tempfile
from pathlib import Path


def signal_governor(runtime, show):
    sock_path = runtime / 'display-governor.sock'
    if not sock_path.exists():
        return
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
            client.settimeout(1.0)
            client.connect(str(sock_path))
            client.sendall(b'show\n' if show else b'hide\n')
    except OSError:
        pass


def owner(window, pid_atom, match_exe):
    from Xlib import X
    prop = window.get_full_property(pid_atom, X.AnyPropertyType)
    if prop is None or len(prop.value) != 1:
        return None
    pid = int(prop.value[0])
    try:
        if match_exe != '*' and Path(f'/proc/{pid}/exe').resolve() != Path(match_exe):
            return None
        fields = Path(f'/proc/{pid}/stat').read_text().split(') ', 1)[1].split()
        return [pid, fields[19]]
    except (OSError, ValueError):
        return None


def visibility(show, runtime_dir='/run/desktop-session', display_name=':78', match_exe='/usr/lib/claude-desktop/claude-desktop'):
    runtime = Path(runtime_dir)
    if not runtime.is_dir():
        return
    if show:
        signal_governor(runtime, True)
    # Startup and legacy unmanaged sessions must remain viewable before the
    # managed session is ready. Previously hidden windows can always restore.
    if runtime_dir == '/run/desktop-session' and not (runtime / 'keyring-ready').exists() and not (runtime / 'hidden-windows.json').exists():
        if not show:
            signal_governor(runtime, False)
        return
    from Xlib import X, display, error, protocol
    os.environ.update(DISPLAY=display_name, XAUTHORITY=str(runtime / 'Xauthority'))
    os.umask(0o077)
    with (runtime / 'visibility.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        connection = display.Display()
        try:
            root = connection.screen().root
            pid_atom = connection.intern_atom('_NET_WM_PID')
            saved_file = runtime / 'hidden-windows.json'
            saved = json.loads(saved_file.read_text()) if saved_file.exists() else {'windows': {}, 'active': 0}
            if show:
                mapped = []
                for key, identity in saved['windows'].items():
                    window = connection.create_resource_object('window', int(key))
                    try:
                        if owner(window, pid_atom, match_exe) != identity:
                            continue
                        window.map()
                        mapped.append(window.id)
                    except error.XError:
                        continue
                connection.sync()
                target = saved['active'] if saved['active'] in mapped else (mapped[-1] if mapped else 0)
                if target:
                    root.send_event(protocol.event.ClientMessage(window=target, client_type=connection.intern_atom('_NET_ACTIVE_WINDOW'),
                                    data=(32, [2, X.CurrentTime, 0, 0, 0])),
                                    event_mask=X.SubstructureRedirectMask | X.SubstructureNotifyMask)
                    connection.sync()
                saved_file.unlink(missing_ok=True)
                return
            clients = root.get_full_property(connection.intern_atom('_NET_CLIENT_LIST'), X.AnyPropertyType)
            active = root.get_full_property(connection.intern_atom('_NET_ACTIVE_WINDOW'), X.AnyPropertyType)
            windows = []
            for wid in clients.value if clients is not None else []:
                window = connection.create_resource_object('window', int(wid))
                try:
                    identity = owner(window, pid_atom, match_exe)
                    if identity is None or window.get_attributes().map_state != X.IsViewable:
                        continue
                    saved['windows'][str(window.id)] = identity
                    windows.append(window)
                except error.XError:
                    continue
            if not windows:
                signal_governor(runtime, False)
                return
            if active is not None and len(active.value) == 1 and str(int(active.value[0])) in saved['windows']:
                saved['active'] = int(active.value[0])
            # Save the owned windows before withdrawing them from the window manager.
            # Their IDs disappear from _NET_CLIENT_LIST while they are hidden.
            with tempfile.NamedTemporaryFile(mode='w', dir=runtime, prefix='hidden-windows-', delete=False) as pending:
                json.dump(saved, pending)
            Path(pending.name).replace(saved_file)
            for window in windows:
                try:
                    if owner(window, pid_atom, match_exe) == saved['windows'][str(window.id)]:
                        window.unmap()
                except error.XError:
                    continue
            connection.sync()
            signal_governor(runtime, False)
        finally:
            connection.close()


if __name__ == '__main__':
    show = sys.argv[1] == 'true'
    runtime_dir = sys.argv[2] if len(sys.argv) > 2 else '/run/desktop-session'
    display_name = sys.argv[3] if len(sys.argv) > 3 else ':78'
    match_exe = sys.argv[4] if len(sys.argv) > 4 else '/usr/lib/claude-desktop/claude-desktop'
    visibility(show, runtime_dir, display_name, match_exe)
