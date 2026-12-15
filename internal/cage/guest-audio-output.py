#!/usr/bin/env python3
"""Demand-driven PulseAudio speaker capture for the guest audio service.

Watches PulseAudio sink-inputs targeting the configured virtual null sink via
`pactl subscribe`. While no non-corked playback stream is present, no `parec`
process runs and zero PCM traffic crosses the SSH channel. As soon as any guest
application starts playing audio, `parec` spawns immediately and streams raw
48 kHz stereo s16le PCM to stdout. After all playback stops for a short grace
window, `parec` terminates cleanly and stdout is padded to a complete 20 ms
stereo packet boundary so host framing stays aligned across idle pauses.
"""

import os
import select
import signal
import subprocess
import sys
import threading
import time

DEFAULT_SERVER = "unix:/run/audio-output/native"
DEFAULT_SINK = "null"
PACKET_BYTES = 48000 * 2 * 2 // 50  # 20 ms @ 48 kHz stereo s16le (3840 bytes)
IDLE_GRACE_SECONDS = 2.0
ACTIVE_RECHECK_SECONDS = 1.0


def c_locale_env():
    env = os.environ.copy()
    env["LC_ALL"] = "C"
    env["LANG"] = "C"
    return env


def parse_sink_index(short_sinks_text, sink_name):
    for line in short_sinks_text.splitlines():
        parts = line.split("\t")
        if len(parts) >= 2 and parts[1].strip() == sink_name:
            return parts[0].strip()
    return None


def has_active_playback(sink_inputs_text, target_sink_index):
    in_block = False
    current_sink = None
    current_corked = False

    def block_active():
        if not in_block or current_corked:
            return False
        if target_sink_index and current_sink != target_sink_index:
            return False
        return True

    for raw in sink_inputs_text.splitlines():
        line = raw.strip()
        if line.startswith("Sink Input #"):
            if block_active():
                return True
            in_block = True
            current_sink = None
            current_corked = False
            continue
        if not in_block:
            continue
        if line.startswith("Sink:"):
            current_sink = line.split(":", 1)[1].strip()
        elif line.startswith("Corked:"):
            current_corked = line.split(":", 1)[1].strip().lower() == "yes"
    return block_active()


def query_pulse_playback_active(server, sink_name):
    env = c_locale_env()
    try:
        sinks = subprocess.run(
            ["/usr/bin/pactl", f"--server={server}", "list", "short", "sinks"],
            capture_output=True,
            text=True,
            timeout=3,
            check=True,
            env=env,
        ).stdout
        idx = parse_sink_index(sinks, sink_name)
        if not idx:
            return False
        inputs = subprocess.run(
            ["/usr/bin/pactl", f"--server={server}", "list", "sink-inputs"],
            capture_output=True,
            text=True,
            timeout=3,
            check=True,
            env=env,
        ).stdout
        return has_active_playback(inputs, idx)
    except Exception:
        return False


def spawn_parec(server, sink_name):
    return subprocess.Popen(
        [
            "/usr/bin/parec",
            f"--server={server}",
            "--record",
            "--raw",
            "--format=s16le",
            "--rate=48000",
            "--channels=2",
            f"--device={sink_name}.monitor",
            "--latency-msec=20",
        ],
        stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL,
        bufsize=0,
    )


class AudioOutputGate:
    def __init__(
        self,
        server=DEFAULT_SERVER,
        sink_name=DEFAULT_SINK,
        query_fn=None,
        spawn_capture=None,
        stdout=None,
        stdin=None,
        grace_seconds=IDLE_GRACE_SECONDS,
        active_recheck_seconds=ACTIVE_RECHECK_SECONDS,
        clock=time.monotonic,
    ):
        self.server = server
        self.sink_name = sink_name
        self.query_fn = query_fn or (lambda: query_pulse_playback_active(self.server, self.sink_name))
        self.spawn_capture = spawn_capture or (lambda: spawn_parec(self.server, self.sink_name))
        self.stdout = stdout if stdout is not None else sys.stdout.buffer
        self.stdin = stdin if stdin is not None else sys.stdin.buffer
        self.grace_seconds = grace_seconds
        self.active_recheck_seconds = active_recheck_seconds
        self.clock = clock

        self.stop_event = threading.Event()
        self.check_event = threading.Event()
        self._signal_stop = False
        self._wake_r, self._wake_w = os.pipe()
        os.set_blocking(self._wake_r, False)
        os.set_blocking(self._wake_w, False)
        self._lock = threading.Lock()
        self._stdout_lock = threading.Lock()
        self._sub_lock = threading.Lock()
        self._sub_proc = None
        self._capture_proc = None
        self._pump_thread = None
        self._inactive_since = None
        self._bytes_in_packet = 0

    def _wake_stdin(self):
        fd = self._wake_w
        if fd is None:
            return
        try:
            os.write(fd, b"\x01")
        except OSError:
            pass

    def request_stop(self):
        """Async-signal-safe stop request: never acquires locks."""
        self._signal_stop = True
        self._wake_stdin()

    def _close_wake_pipe(self):
        r_fd, w_fd = self._wake_r, self._wake_w
        self._wake_r, self._wake_w = None, None
        for fd in (r_fd, w_fd):
            if fd is not None:
                try:
                    os.close(fd)
                except OSError:
                    pass

    def _write_stdout(self, data):
        if not data:
            return True
        with self._stdout_lock:
            try:
                self.stdout.write(data)
                self.stdout.flush()
                self._bytes_in_packet = (self._bytes_in_packet + len(data)) % PACKET_BYTES
                return True
            except OSError:
                self.stop_event.set()
                self.check_event.set()
                self._wake_stdin()
                return False

    def _pad_packet_boundary(self):
        with self._stdout_lock:
            rem = self._bytes_in_packet
            if rem == 0:
                return
            pad = b"\x00" * (PACKET_BYTES - rem)
            try:
                self.stdout.write(pad)
                self.stdout.flush()
                self._bytes_in_packet = 0
            except OSError:
                self.stop_event.set()
                self.check_event.set()
                self._wake_stdin()

    def _pump_capture(self, proc):
        stream = proc.stdout
        if stream is None:
            return
        try:
            while not self.stop_event.is_set():
                chunk = stream.read(PACKET_BYTES)
                if not chunk:
                    break
                if not self._write_stdout(chunk):
                    break
        except OSError:
            pass
        finally:
            try:
                stream.close()
            except OSError:
                pass
            with self._lock:
                if self._capture_proc is proc:
                    self._capture_proc = None
            self.check_event.set()

    def _start_capture(self):
        with self._lock:
            if self._capture_proc is not None and self._capture_proc.poll() is None:
                return
            try:
                proc = self.spawn_capture()
            except OSError:
                return
            self._capture_proc = proc
            pump = threading.Thread(target=self._pump_capture, args=(proc,), name="pcm-pump", daemon=True)
            self._pump_thread = pump
        pump.start()

    def _stop_capture(self, pad=True):
        with self._lock:
            proc = self._capture_proc
            pump = self._pump_thread
            self._capture_proc = None
            self._pump_thread = None
        if proc is not None:
            try:
                proc.terminate()
                proc.wait(timeout=1.0)
            except Exception:
                try:
                    proc.kill()
                    proc.wait(timeout=1.0)
                except Exception:
                    pass
        if pump is not None and pump is not threading.current_thread():
            pump.join(timeout=1.0)
        if pad and not self.stop_event.is_set():
            self._pad_packet_boundary()

    def _capture_running(self):
        with self._lock:
            return self._capture_proc is not None and self._capture_proc.poll() is None

    def apply_observed_state(self, observed, now=None):
        if now is None:
            now = self.clock()
        if observed:
            self._inactive_since = None
            self._start_capture()
            return
        if not self._capture_running():
            self._inactive_since = None
            return
        if self._inactive_since is None:
            self._inactive_since = now
            return
        if now - self._inactive_since >= self.grace_seconds:
            self._inactive_since = None
            self._stop_capture(pad=True)

    def _next_wait_timeout(self):
        if not self._capture_running():
            return None
        if self._inactive_since is not None:
            remaining = self.grace_seconds - (self.clock() - self._inactive_since)
            return max(0.01, remaining)
        return self.active_recheck_seconds

    def _subscribe_loop(self):
        env = c_locale_env()
        while not self.stop_event.is_set():
            proc = None
            try:
                proc = subprocess.Popen(
                    ["/usr/bin/pactl", f"--server={self.server}", "subscribe"],
                    stdout=subprocess.PIPE,
                    stderr=subprocess.DEVNULL,
                    text=True,
                    bufsize=1,
                    env=env,
                )
                with self._sub_lock:
                    self._sub_proc = proc
                self.check_event.set()
                assert proc.stdout is not None
                for line in proc.stdout:
                    if self.stop_event.is_set():
                        break
                    if "sink-input" in line or " on sink " in line:
                        self.check_event.set()
            except OSError:
                pass
            finally:
                with self._sub_lock:
                    if self._sub_proc is proc:
                        self._sub_proc = None
                if proc is not None:
                    try:
                        proc.terminate()
                        proc.wait(timeout=1.0)
                    except Exception:
                        try:
                            proc.kill()
                        except Exception:
                            pass
            if not self.stop_event.is_set():
                self.check_event.set()
                self.stop_event.wait(0.5)

    def _stdin_loop(self):
        stdin_fd = None
        try:
            stdin_fd = self.stdin.fileno()
        except (AttributeError, OSError, ValueError):
            stdin_fd = None

        try:
            if stdin_fd is not None and self._wake_r is not None:
                while not self.stop_event.is_set() and not self._signal_stop:
                    wake_r = self._wake_r
                    if wake_r is None:
                        break
                    try:
                        readable, _, _ = select.select([stdin_fd, wake_r], [], [])
                    except InterruptedError:
                        continue
                    except (OSError, ValueError):
                        break
                    if wake_r in readable:
                        try:
                            os.read(wake_r, 64)
                        except OSError:
                            pass
                        if self.stop_event.is_set() or self._signal_stop:
                            break
                    if stdin_fd in readable:
                        try:
                            data = os.read(stdin_fd, 64)
                        except InterruptedError:
                            continue
                        except OSError:
                            break
                        if not data:
                            break
            else:
                while not self.stop_event.is_set() and not self._signal_stop:
                    data = self.stdin.read(64)
                    if not data:
                        break
        except OSError:
            pass
        finally:
            self.stop()

    def _monitor_loop(self):
        self.check_event.set()
        while not self.stop_event.is_set():
            timeout = self._next_wait_timeout()
            self.check_event.wait(timeout=timeout)
            if self.stop_event.is_set():
                break
            self.check_event.clear()
            observed = self.query_fn()
            self.apply_observed_state(observed)

    def stop(self):
        self.stop_event.set()
        self.check_event.set()
        self._wake_stdin()
        with self._sub_lock:
            sub = self._sub_proc
        if sub is not None:
            try:
                sub.terminate()
            except OSError:
                pass
        self._stop_capture(pad=False)

    def run(self, start_subscriber=True):
        threads = [
            threading.Thread(target=self._monitor_loop, name="monitor", daemon=True),
        ]
        if start_subscriber:
            threads.append(threading.Thread(target=self._subscribe_loop, name="subscribe", daemon=True))
        for t in threads:
            t.start()
        try:
            self._stdin_loop()
        finally:
            self.stop()
            for t in threads:
                t.join(timeout=1.5)
            self._close_wake_pipe()


def main(argv):
    server = argv[1] if len(argv) >= 2 and argv[1] else DEFAULT_SERVER
    sink_name = argv[2] if len(argv) >= 3 and argv[2] else DEFAULT_SINK
    gate = AudioOutputGate(server=server, sink_name=sink_name)

    def handle_signal(_signum, _frame):
        gate.request_stop()

    signal.signal(signal.SIGTERM, handle_signal)
    signal.signal(signal.SIGINT, handle_signal)
    if hasattr(signal, "SIGHUP"):
        signal.signal(signal.SIGHUP, handle_signal)
    gate.run()
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
