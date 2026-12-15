package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/gorilla/websocket"
)

func TestAudioBoundary(t *testing.T) {
	s := testServer(t)
	if w := request(s, "GET", "/api/audio", "", "", false); w.Code != 401 {
		t.Fatal("audio allowed without session", w.Code)
	}
	s.account.lock()
	if w := request(s, "GET", "/api/audio", "", "", true); w.Code != 423 {
		t.Fatal("audio allowed while locked", w.Code)
	}
	r := httptest.NewRequest("GET", s.origin+"/api/audio", nil)
	r.Header.Set("Upgrade", "websocket")
	r.Header.Set("Origin", "https://other.example")
	w := httptest.NewRecorder()
	s.handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin audio allowed", w.Code)
	}
}

func TestAudioStreamsWholeFramesAndClosesOnCancellation(t *testing.T) {
	s := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		s.streamAudio(w, r.WithContext(ctx), reader)
	}))
	defer server.Close()
	s.origin = server.URL
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), http.Header{"Origin": {server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_, header, err := ws.ReadMessage()
	var format map[string]any
	if err != nil || json.Unmarshal(header, &format) != nil || format["sample_rate"] != float64(48000) {
		t.Fatal("missing audio format", err)
	}
	packet := bytes.Repeat([]byte{0, 128, 255, 127}, 960)
	go func() { _, _ = writer.Write(packet[:13]); _, _ = writer.Write(packet[13:]) }()
	kind, data, err := ws.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(data, packet) {
		t.Fatal("PCM frame changed", err)
	}
	cancel()
	_ = ws.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err = ws.ReadMessage(); err == nil {
		t.Fatal("cancelled stream stayed open")
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("audio handler leaked")
	}
}

func TestAudioMuteDisconnectKillsCaptureImmediatelyWhileSilent(t *testing.T) {
	if !strings.Contains(audioCaptureCommand, "/usr/local/libexec/audio-output") || !strings.Contains(audioCaptureCommand, "/usr/bin/parec") {
		t.Fatalf("audioCaptureCommand should invoke event-gated audio-output with parec fallback: %q", audioCaptureCommand)
	}
	s := testServer(t)
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(filepath.Join(dir, "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 2)
	killed := make(chan struct{}, 2)
	s.audioStartCommand = func(ctx context.Context, _ string) *exec.Cmd {
		// Simulate an idle event-gated guest audio-output process that emits no PCM while silent.
		started <- struct{}{}
		go func() {
			<-ctx.Done()
			killed <- struct{}{}
		}()
		return exec.CommandContext(ctx, "sleep", "30")
	}
	server := httptest.NewServer(s.handler())
	defer server.Close()
	s.origin = server.URL
	ws, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/api/audio?silence=compact",
		http.Header{"Origin": {server.URL}, "Cookie": {s.cookieName() + "=" + s.session}},
	)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("audio capture command did not start")
	}
	_, header, err := ws.ReadMessage()
	if err != nil || !strings.Contains(string(header), `"sample_rate":48000`) {
		t.Fatalf("missing audio format header: %q %v", header, err)
	}
	// Mute closes the WebSocket while no PCM bytes are flowing; guest capture must be killed immediately.
	_ = ws.Close()
	select {
	case <-killed:
	case <-time.After(time.Second):
		t.Fatal("muting while silent did not immediately cancel guest audio capture")
	}
}

// TestAudioStdinHelperProcess is a subprocess helper used by TestAudioKeepsStdinOpenDuringStreamAndClosesOnMute.
func TestAudioStdinHelperProcess(t *testing.T) {
	if os.Getenv("CAGE_AUDIO_STDIN_HELPER") != "1" {
		return
	}
	markerPath := os.Getenv("CAGE_AUDIO_STDIN_MARKER")
	eofCh := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(eofCh)
	}()

	// Verify stdin does NOT hit immediate EOF (as happens with /dev/null over ssh -T).
	select {
	case <-eofCh:
		_ = os.WriteFile(markerPath, []byte("early-eof"), 0600)
		os.Exit(2)
	case <-time.After(120 * time.Millisecond):
	}

	// Emit one full 20ms stereo PCM frame while stdin remains open.
	packet := bytes.Repeat([]byte{1, 2, 3, 4}, 960)
	_, _ = os.Stdout.Write(packet)

	// Now wait for host mute/cancel to close stdin cleanly.
	select {
	case <-eofCh:
		_ = os.WriteFile(markerPath, []byte("closed-on-teardown"), 0600)
		os.Exit(0)
	case <-time.After(3 * time.Second):
		_ = os.WriteFile(markerPath, []byte("stdin-never-closed"), 0600)
		os.Exit(3)
	}
}

func TestAudioKeepsStdinOpenDuringStreamAndClosesOnMute(t *testing.T) {
	s := testServer(t)
	if err := writePrivate(filepath.Join(s.profile, "environment.json"), cage.EnvironmentRecord{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	dir := s.instanceDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writePrivate(filepath.Join(dir, "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}

	markerPath := filepath.Join(t.TempDir(), "stdin-marker")
	s.audioStartCommand = func(ctx context.Context, _ string) *exec.Cmd {
		// Use exec.Command (without immediate SIGKILL on ctx cancel) so the helper
		// can observe stdin EOF directly when audio.go tears down the stream.
		cmd := exec.Command(os.Args[0], "-test.run=^TestAudioStdinHelperProcess$")
		cmd.Env = append(os.Environ(),
			"CAGE_AUDIO_STDIN_HELPER=1",
			"CAGE_AUDIO_STDIN_MARKER="+markerPath,
		)
		return cmd
	}

	server := httptest.NewServer(s.handler())
	defer server.Close()
	s.origin = server.URL

	ws, _, err := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(server.URL, "http")+"/api/audio?silence=compact",
		http.Header{"Origin": {server.URL}, "Cookie": {s.cookieName() + "=" + s.session}},
	)
	if err != nil {
		t.Fatal(err)
	}

	_ = ws.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, header, err := ws.ReadMessage()
	if err != nil || !strings.Contains(string(header), `"sample_rate":48000`) {
		t.Fatalf("missing audio format header: %q %v", header, err)
	}
	kind, data, err := ws.ReadMessage()
	wantPacket := bytes.Repeat([]byte{1, 2, 3, 4}, 960)
	if err != nil || kind != websocket.BinaryMessage || !bytes.Equal(data, wantPacket) {
		marker, _ := os.ReadFile(markerPath)
		t.Fatalf("did not receive PCM while stdin open: err=%v kind=%d len=%d marker=%q", err, kind, len(data), marker)
	}

	// Closing the WebSocket (mute) must close stdin on the capture command promptly.
	_ = ws.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b, readErr := os.ReadFile(markerPath); readErr == nil {
			if string(b) != "closed-on-teardown" {
				t.Fatalf("unexpected stdin lifecycle marker: %q", string(b))
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("audio capture command did not observe stdin EOF after mute/teardown")
}
