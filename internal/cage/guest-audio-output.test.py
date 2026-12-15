import importlib.util
import io
from pathlib import Path
import signal
import subprocess
import sys
import threading
import time
import unittest


def load_module():
    spec = importlib.util.spec_from_file_location("guest_audio_output", Path(__file__).with_name("guest-audio-output.py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class FakeCaptureProcess:
    def __init__(self, chunks):
        self.chunks = list(chunks)
        self.terminated = False
        self.killed = False
        self._stop = threading.Event()
        self._r, self._w = io.BytesIO(), None
        r_fd, w_fd = __import__("os").pipe()
        self.stdout = __import__("os").fdopen(r_fd, "rb", buffering=0)
        self._writer = __import__("os").fdopen(w_fd, "wb", buffering=0)
        self._thread = threading.Thread(target=self._feed, daemon=True)
        self._thread.start()

    def _feed(self):
        try:
            for chunk in self.chunks:
                if self._stop.is_set():
                    break
                self._writer.write(chunk)
                self._writer.flush()
            self._stop.wait(timeout=5.0)
        except OSError:
            pass
        finally:
            try:
                self._writer.close()
            except OSError:
                pass

    def poll(self):
        return 0 if self.terminated or self.killed else None

    def terminate(self):
        self.terminated = True
        self._stop.set()

    def kill(self):
        self.killed = True
        self._stop.set()

    def wait(self, timeout=None):
        self._thread.join(timeout=timeout or 2.0)
        return 0


class GuestAudioOutputTests(unittest.TestCase):
    def test_parses_active_and_corked_sink_inputs(self):
        mod = load_module()
        sinks = "0\tnull\tmodule-null-sink.c\ts16le 2ch 48000Hz\tSUSPENDED\n"
        self.assertEqual(mod.parse_sink_index(sinks, "null"), "0")
        self.assertIsNone(mod.parse_sink_index(sinks, "other"))

        active_output = (
            "Sink Input #12\n"
            "\tDriver: protocol-native.c\n"
            "\tSink: 0\n"
            "\tCorked: no\n"
        )
        corked_output = (
            "Sink Input #12\n"
            "\tDriver: protocol-native.c\n"
            "\tSink: 0\n"
            "\tCorked: yes\n"
        )
        wrong_sink = (
            "Sink Input #12\n"
            "\tSink: 1\n"
            "\tCorked: no\n"
        )
        self.assertTrue(mod.has_active_playback(active_output, "0"))
        self.assertFalse(mod.has_active_playback(corked_output, "0"))
        self.assertFalse(mod.has_active_playback(wrong_sink, "0"))
        self.assertFalse(mod.has_active_playback("", "0"))

    def test_idle_does_not_spawn_parec_and_playback_starts_stops_and_resumes_cleanly(self):
        mod = load_module()
        active = {"value": False}
        spawned = []
        r_out, w_out = __import__("os").pipe()
        out_reader = __import__("os").fdopen(r_out, "rb", buffering=0)
        out_writer = __import__("os").fdopen(w_out, "wb", buffering=0)
        r_in, w_in = __import__("os").pipe()
        in_reader = __import__("os").fdopen(r_in, "rb", buffering=0)
        in_writer = __import__("os").fdopen(w_in, "wb", buffering=0)

        first_tone = b"\x01\x00\x02\x00" * 500  # 2000 bytes (intentionally not a multiple of 3840)
        second_tone = b"\x03\x00\x04\x00" * 960  # 3840 bytes (1 full 20ms packet)

        def spawn_capture():
            idx = len(spawned)
            proc = FakeCaptureProcess([first_tone if idx == 0 else second_tone])
            spawned.append(proc)
            return proc

        gate = mod.AudioOutputGate(
            query_fn=lambda: active["value"],
            spawn_capture=spawn_capture,
            stdout=out_writer,
            stdin=in_reader,
            grace_seconds=0.15,
            active_recheck_seconds=0.05,
        )
        runner = threading.Thread(target=gate.run, kwargs={"start_subscriber": False}, daemon=True)
        runner.start()
        try:
            # 1. Silent startup: no parec spawned.
            time.sleep(0.1)
            self.assertEqual(len(spawned), 0)

            # 2. App starts playing -> parec spawns immediately and streams PCM.
            active["value"] = True
            gate.check_event.set()
            deadline = time.monotonic() + 2.0
            while len(spawned) < 1 and time.monotonic() < deadline:
                time.sleep(0.01)
            self.assertEqual(len(spawned), 1)
            got = out_reader.read(len(first_tone))
            self.assertEqual(got, first_tone)

            # 3. Playback ends -> after grace window parec is terminated and partial packet is zero-padded to 3840 bytes.
            active["value"] = False
            gate.check_event.set()
            deadline = time.monotonic() + 2.0
            while not spawned[0].terminated and time.monotonic() < deadline:
                time.sleep(0.01)
            self.assertTrue(spawned[0].terminated)
            pad_needed = mod.PACKET_BYTES - (len(first_tone) % mod.PACKET_BYTES)
            pad = out_reader.read(pad_needed)
            self.assertEqual(pad, b"\x00" * pad_needed)

            # 4. Another app starts playing -> parec restarts automatically and resumes streaming!
            active["value"] = True
            gate.check_event.set()
            deadline = time.monotonic() + 2.0
            while len(spawned) < 2 and time.monotonic() < deadline:
                time.sleep(0.01)
            self.assertEqual(len(spawned), 2)
            got2 = out_reader.read(len(second_tone))
            self.assertEqual(got2, second_tone)
        finally:
            # 5. Closing stdin (host mute / SSH close) stops gate and terminates active parec immediately.
            in_writer.close()
            runner.join(timeout=2.0)
            self.assertFalse(runner.is_alive())
            self.assertTrue(spawned[-1].terminated)
            out_writer.close()
            out_reader.close()
            in_reader.close()

    def test_sigterm_exits_promptly_while_stdin_remains_open(self):
        script = str(Path(__file__).with_name("guest-audio-output.py"))
        proc = subprocess.Popen(
            [sys.executable, script, "unix:/nonexistent/pulse-test", "null"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        try:
            # Give the process a moment to install signal handlers and enter _stdin_loop.
            time.sleep(0.25)
            self.assertIsNone(proc.poll(), "process exited prematurely while stdin was still open")

            # Send SIGTERM while keeping stdin open: must exit cleanly without hanging on PEP 475 read retry.
            proc.send_signal(signal.SIGTERM)
            try:
                rc = proc.wait(timeout=2.0)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=2.0)
                self.fail("guest-audio-output.py hung on SIGTERM while stdin remained open")
            self.assertEqual(rc, 0, f"expected clean exit code 0 on SIGTERM, got {rc}")
        finally:
            for stream in (proc.stdin, proc.stdout, proc.stderr):
                if stream is not None:
                    try:
                        stream.close()
                    except OSError:
                        pass
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=2.0)


if __name__ == "__main__":
    unittest.main()
