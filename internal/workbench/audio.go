package workbench

import (
	"compress/flate"
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const audioCaptureCommand = "if [ -x /usr/local/libexec/audio-output ]; then exec /usr/local/libexec/audio-output unix:/run/audio-output/native null; fi; exec /usr/bin/parec --server=unix:/run/audio-output/native --record --raw --format=s16le --rate=48000 --channels=2 --device=null.monitor --latency-msec=20"

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c cancelReadCloser) Close() error {
	c.cancel()
	return c.ReadCloser.Close()
}

var audioFormat = struct {
	Format     string `json:"format"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
}{"s16le", 48000, 2}

// Audio is a local output stream. It does not grant guest Internet access and
// cannot select a microphone, arbitrary guest command, or host audio source.
func (s *Server) audio(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	available := !s.closing && !s.guestUpdateRequired
	s.mu.Unlock()
	if !available || !s.vmRunning() {
		http.Error(w, "请先启动并更新 Cage 环境", http.StatusConflict)
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		jsonReply(w, audioFormat)
		return
	}
	s.mu.Lock()
	if s.audioClients >= 4 {
		s.mu.Unlock()
		http.Error(w, "声音连接过多，请关闭重复的工作台窗口", http.StatusConflict)
		return
	}
	s.audioClients++
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.audioClients--; s.mu.Unlock() }()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	command, renderErr := s.linuxTemplate(audioCaptureCommand)
	if renderErr != nil {
		http.Error(w, "音频创建配置无效", http.StatusConflict)
		return
	}
	cmd := s.sshCommand(ctx, "-T", s.sshTarget(), "--", command)
	if s.audioStartCommand != nil {
		cmd = s.audioStartCommand(ctx, command)
	}
	// Keep stdin open for the lifetime of the stream so OpenSSH `ssh -T` does
	// not forward immediate EOF to the guest audio-output helper. Closing this
	// pipe on mute/cancel signals clean remote teardown in addition to killing ssh.
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		http.Error(w, "声音连接未能建立", http.StatusBadGateway)
		return
	}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		http.Error(w, "声音连接未能建立", http.StatusBadGateway)
		return
	}
	if err = cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		http.Error(w, "声音连接未能建立", http.StatusBadGateway)
		return
	}
	var closeStdinOnce sync.Once
	closeStdin := func() {
		closeStdinOnce.Do(func() {
			_ = stdinPipe.Close()
		})
	}
	stopAudio := func() {
		closeStdin()
		cancel()
	}
	go func() {
		<-ctx.Done()
		closeStdin()
	}()
	defer func() {
		stopAudio()
		_ = pipe.Close()
		_ = cmd.Wait()
	}()
	s.streamAudio(w, r.WithContext(ctx), cancelReadCloser{ReadCloser: pipe, cancel: stopAudio})
}

func (s *Server) streamAudio(w http.ResponseWriter, r *http.Request, source io.ReadCloser) {
	defer source.Close()
	ws, err := s.upgradeWithCompression(w, r, true)
	if err != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(1024)
	if err := ws.SetCompressionLevel(flate.BestSpeed); err != nil {
		return
	}
	ws.EnableWriteCompression(false)
	_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if ws.WriteJSON(audioFormat) != nil {
		return
	}
	// Reading is necessary to observe the client disconnect. The client sends
	// no audio or commands; any data message closes this output-only stream.
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ws.Close()
		_ = sendAudioPCM(ws, source, r.URL.Query().Get("silence") == "compact")
	}()
	defer func() { _ = source.Close(); _ = ws.Close(); <-done }()
	// The stream is output-only. Do not read/decompress incoming data: a wire
	// read limit alone does not bound the expanded size of a compressed message.
	_, _, _ = ws.NextReader()
}

func sendAudioPCM(ws *websocket.Conn, source io.Reader, compact bool) error {
	const packetsPerSecond = 50
	silentPackets := 0
	packet := make([]byte, 48000*2*2/packetsPerSecond) // 20 ms, complete stereo frames.
	for {
		n, err := io.ReadFull(source, packet)
		n -= n % 4
		if n > 0 {
			// Only an idle-aware player opts in. Keep the first second of
			// exact silence in full, then one packet per second for delayed
			// players. Never delay the first sound or shorten a brief pause.
			silent := audioPCMSilent(packet[:n])
			if compact && silent && err == nil {
				silentPackets++
				if silentPackets > packetsPerSecond && (silentPackets-1)%packetsPerSecond != 0 {
					continue
				}
			} else {
				silentPackets = 0
			}
			ws.EnableWriteCompression(silent)
			_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if writeErr := ws.WriteMessage(websocket.BinaryMessage, packet[:n]); writeErr != nil {
				return writeErr
			}
		}
		if err != nil {
			return err
		}
	}
}

func audioPCMSilent(packet []byte) bool {
	for _, b := range packet {
		if b != 0 {
			return false
		}
	}
	return true
}
