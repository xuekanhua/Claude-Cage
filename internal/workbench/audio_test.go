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
