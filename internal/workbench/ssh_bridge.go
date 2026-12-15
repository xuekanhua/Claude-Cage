package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

const hostSSHBridgePort = 18964

type hostSSHBridgeState struct {
	mu              sync.Mutex
	relay           *sshbridge.Relay
	watcher         *sshbridge.Watcher
	tunnelCancel    context.CancelFunc
	tunnelDone      chan struct{}
	tunnelEndpoint  string
	synced          bool
	lastFingerprint string
	lastSyncedAt    time.Time
	lastError       string

	// Test-only overrides (unused in production).
	hostConfigPath string
	guestOverride  Guest
	noTunnel       bool
	watchDebounce  time.Duration
	openDirFn      func(context.Context, string) error
}

func (s *Server) sshBridgeHostConfigPath() string {
	s.sshBridge.mu.Lock()
	override := s.sshBridge.hostConfigPath
	s.sshBridge.mu.Unlock()
	if override != "" {
		return override
	}
	return sshbridge.DefaultHostConfigPath()
}

func (s *Server) sshBridgeGuest() Guest {
	s.sshBridge.mu.Lock()
	override := s.sshBridge.guestOverride
	s.sshBridge.mu.Unlock()
	if override != nil {
		return override
	}
	return s.link()
}

func (s *Server) sshBridgeReady() bool {
	s.mu.Lock()
	ready := s.ready && !s.closing
	s.mu.Unlock()
	return ready
}

// ensureHostSSHBridge reconciles the live relay, reverse tunnel, and guest SSH
// files with ssh-bridge.json. When disabled and never synced, it performs zero
// guest operations so default Sandbox VM behavior is completely unchanged.
func (s *Server) ensureHostSSHBridge() error {
	if s.clientOnly {
		return nil
	}
	s.mu.Lock()
	closing, ready := s.closing, s.ready
	s.mu.Unlock()
	if closing {
		s.closeHostSSHBridge()
		return nil
	}
	cfg, err := sshbridge.LoadConfig(s.profile)
	if err != nil {
		return err
	}
	s.sshBridge.mu.Lock()
	wasActive := s.sshBridge.relay != nil || s.sshBridge.tunnelCancel != nil || s.sshBridge.synced
	tunnelAlive := s.sshBridge.tunnelDone != nil && !isClosedChan(s.sshBridge.tunnelDone)
	noTunnel := s.sshBridge.noTunnel
	s.sshBridge.mu.Unlock()

	if !cfg.Enabled {
		s.closeSSHBridgeWatcher()
		if !wasActive {
			return nil
		}
		ctx, cancel := context.WithTimeout(s.lifetimeContext(), 15*time.Second)
		defer cancel()
		return s.applyHostSSHBridge(ctx, true)
	}
	if !ready {
		return nil
	}
	_ = s.ensureSSHBridgeWatcher()
	if wasActive && (noTunnel || tunnelAlive) {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 20*time.Second)
	defer cancel()
	return s.applyHostSSHBridge(ctx, false)
}

func (s *Server) ensureSSHBridgeWatcher() error {
	if s.clientOnly || s.profile == "" {
		return nil
	}
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		return nil
	}

	s.sshBridge.mu.Lock()
	if s.sshBridge.watcher != nil {
		s.sshBridge.mu.Unlock()
		return nil
	}
	hostCfg := s.sshBridge.hostConfigPath
	debounce := s.sshBridge.watchDebounce
	s.sshBridge.mu.Unlock()

	if hostCfg == "" {
		hostCfg = sshbridge.DefaultHostConfigPath()
	}
	w, err := sshbridge.NewWatcher(sshbridge.WatcherOptions{
		HostConfigPath: hostCfg,
		KeysDir:        sshbridge.KeysDir(s.profile),
		Debounce:       debounce,
		OnChange:       s.handleSSHBridgeWatchChange,
	})
	if err != nil {
		diagnostics.Log("warn", "ssh-bridge", fmt.Sprintf("watcher start error=%v", err))
		return err
	}

	s.sshBridge.mu.Lock()
	if s.sshBridge.watcher != nil {
		s.sshBridge.mu.Unlock()
		_ = w.Close()
		return nil
	}
	s.sshBridge.watcher = w
	s.sshBridge.mu.Unlock()
	return nil
}

func (s *Server) handleSSHBridgeWatchChange(ctx context.Context) {
	if s.clientOnly || ctx.Err() != nil {
		return
	}
	cfg, err := sshbridge.LoadConfig(s.profile)
	if err != nil || !cfg.Enabled {
		return
	}
	if !s.sshBridgeReady() {
		return
	}
	_, plan, err := sshbridge.Inspect(s.profile, s.sshBridgeHostConfigPath())
	if err != nil {
		diagnostics.Log("warn", "ssh-bridge", fmt.Sprintf("watch inspect error=%v", err))
		return
	}
	fp := syncPlanFingerprint(plan)
	s.sshBridge.mu.Lock()
	unchanged := s.sshBridge.synced && s.sshBridge.lastFingerprint == fp
	s.sshBridge.mu.Unlock()
	if unchanged {
		return
	}
	syncCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.applyHostSSHBridge(syncCtx, false); err != nil {
		diagnostics.Log("warn", "ssh-bridge", fmt.Sprintf("watch auto-sync error=%v", err))
	}
}

func (s *Server) closeSSHBridgeWatcher() {
	s.sshBridge.mu.Lock()
	watcher := s.sshBridge.watcher
	s.sshBridge.watcher = nil
	s.sshBridge.mu.Unlock()
	if watcher != nil {
		_ = watcher.Close()
	}
}

func (s *Server) closeHostSSHBridge() {
	s.closeSSHBridgeWatcher()
	s.sshBridge.mu.Lock()
	relay := s.sshBridge.relay
	cancel := s.sshBridge.tunnelCancel
	done := s.sshBridge.tunnelDone
	s.sshBridge.relay = nil
	s.sshBridge.tunnelCancel = nil
	s.sshBridge.tunnelDone = nil
	s.sshBridge.tunnelEndpoint = ""
	s.sshBridge.synced = false
	s.sshBridge.lastFingerprint = ""
	s.sshBridge.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if relay != nil {
		_ = relay.Close()
	}
}

func (s *Server) stopSSHBridgeTransportLocked() {
	relay := s.sshBridge.relay
	cancel := s.sshBridge.tunnelCancel
	done := s.sshBridge.tunnelDone
	s.sshBridge.relay = nil
	s.sshBridge.tunnelCancel = nil
	s.sshBridge.tunnelDone = nil
	s.sshBridge.tunnelEndpoint = ""
	s.sshBridge.synced = false
	s.sshBridge.lastFingerprint = ""
	s.sshBridge.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	if relay != nil {
		_ = relay.Close()
	}
	s.sshBridge.mu.Lock()
}

// applyHostSSHBridge pushes the current Host SSH Bridge config/keys to the guest
// and maintains the allowlisted host relay and reverse tunnel.
func (s *Server) applyHostSSHBridge(ctx context.Context, cleanGuestIfDisabled bool) error {
	status, plan, err := sshbridge.Inspect(s.profile, s.sshBridgeHostConfigPath())
	if err != nil {
		s.sshBridge.mu.Lock()
		s.sshBridge.lastError = err.Error()
		s.sshBridge.mu.Unlock()
		return err
	}

	s.sshBridge.mu.Lock()
	defer s.sshBridge.mu.Unlock()

	if !status.Enabled {
		wasSynced := s.sshBridge.synced
		s.stopSSHBridgeTransportLocked()
		s.sshBridge.lastError = ""
		if (wasSynced || cleanGuestIfDisabled) && s.sshBridgeReady() {
			guest := s.sshBridge.guestOverride
			if guest == nil {
				guest = s.link()
			}
			s.sshBridge.mu.Unlock()
			_, cleanErr := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{Enabled: false})
			s.sshBridge.mu.Lock()
			if cleanErr != nil {
				s.sshBridge.lastError = cleanErr.Error()
				return cleanErr
			}
		}
		return nil
	}

	if !s.sshBridgeReady() {
		s.sshBridge.synced = false
		s.sshBridge.lastError = ""
		return nil
	}

	// Ensure host-side allowlisted SSH-only TCP relay is running and updated.
	if s.sshBridge.relay == nil {
		relay, startErr := sshbridge.StartRelay(sshbridge.RelayOptions{
			Allowlist: plan.Allowlist,
		})
		if startErr != nil {
			s.sshBridge.lastError = startErr.Error()
			return startErr
		}
		s.sshBridge.relay = relay
	} else {
		s.sshBridge.relay.SetAllowlist(plan.Allowlist)
	}
	relayAddr := s.sshBridge.relay.Addr()
	relayToken := s.sshBridge.relay.Token()

	endpointSpec := "unix:auto"
	useUnixForward := runtime.GOOS != "windows" && s.accountDesktopsSupported()
	if s.sshBridge.noTunnel {
		endpointSpec = "tcp:" + relayAddr
	} else if !useUnixForward {
		endpointSpec = fmt.Sprintf("tcp:127.0.0.1:%d", hostSSHBridgePort)
	}

	guest := s.sshBridge.guestOverride
	if guest == nil {
		guest = s.link()
	}

	// Atomically push sanitized config, proxy helper, token, endpoint, and user-placed keys.
	s.sshBridge.mu.Unlock()
	syncRes, syncErr := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{
		Enabled:       true,
		GuestConfig:   plan.GuestConfig,
		RelayEndpoint: endpointSpec,
		RelayToken:    relayToken,
		Keys:          plan.Keys,
	})
	s.sshBridge.mu.Lock()
	if syncErr != nil {
		s.sshBridge.lastError = syncErr.Error()
		return syncErr
	}

	// Start or verify the reverse SSH tunnel from guest to host relay.
	if !s.sshBridge.noTunnel {
		desiredEndpoint := endpointSpec
		if useUnixForward {
			desiredEndpoint = "unix:" + syncRes.SocketPath
		}
		tunnelAlive := s.sshBridge.tunnelDone != nil && !isClosedChan(s.sshBridge.tunnelDone)
		if !tunnelAlive || s.sshBridge.tunnelEndpoint != desiredEndpoint {
			if s.sshBridge.tunnelCancel != nil {
				cancel := s.sshBridge.tunnelCancel
				done := s.sshBridge.tunnelDone
				s.sshBridge.tunnelCancel = nil
				s.sshBridge.tunnelDone = nil
				s.sshBridge.tunnelEndpoint = ""
				s.sshBridge.mu.Unlock()
				cancel()
				if done != nil {
					<-done
				}
				s.sshBridge.mu.Lock()
			}
			s.sshBridge.mu.Unlock()
			tCancel, tDone, tErr := s.startSSHBridgeTunnel(useUnixForward, syncRes.SocketPath, relayAddr)
			s.sshBridge.mu.Lock()
			if tErr != nil {
				s.sshBridge.lastError = tErr.Error()
				return tErr
			}
			s.sshBridge.tunnelCancel = tCancel
			s.sshBridge.tunnelDone = tDone
			s.sshBridge.tunnelEndpoint = desiredEndpoint
		}
	}

	s.sshBridge.synced = true
	s.sshBridge.lastFingerprint = syncPlanFingerprint(plan)
	s.sshBridge.lastSyncedAt = time.Now()
	s.sshBridge.lastError = ""
	return nil
}

func syncPlanFingerprint(plan *sshbridge.SyncPlan) string {
	if plan == nil {
		return ""
	}
	h := sha256.New()
	_, _ = h.Write([]byte(plan.GuestConfig))
	_, _ = h.Write([]byte{0})
	for _, t := range plan.Allowlist {
		_, _ = fmt.Fprintf(h, "%s:%d\n", t.Host, t.Port)
	}
	_, _ = h.Write([]byte{0})
	names := make([]string, 0, len(plan.Keys))
	for k := range plan.Keys {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		_, _ = h.Write([]byte(name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(plan.Keys[name])
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Server) startSSHBridgeTunnel(useUnix bool, guestSocketPath, relayAddr string) (context.CancelFunc, chan struct{}, error) {
	prepCtx, prepCancel := context.WithTimeout(s.lifetimeContext(), 10*time.Second)
	defer prepCancel()
	if err := s.prepareSSHBridgeForward(prepCtx, useUnix, guestSocketPath); err != nil {
		return nil, nil, fmt.Errorf("prepare ssh bridge forward: %w", err)
	}

	tunnelCtx, tunnelCancel := context.WithCancel(s.lifetimeContext())
	var forwardSpec string
	if useUnix {
		forwardSpec = guestSocketPath + ":" + relayAddr
	} else {
		forwardSpec = fmt.Sprintf("127.0.0.1:%d:%s", hostSSHBridgePort, relayAddr)
	}
	args := []string{"-o", "ExitOnForwardFailure=yes", "-N", "-T", "-R", forwardSpec, s.sshTarget()}
	cmd := s.sshCommandWithForwarding(tunnelCtx, args...)
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		tunnelCancel()
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		err := cmd.Wait()
		diagnostics.Log("info", "ssh-bridge", fmt.Sprintf("forward ended stopped=%t error=%v", tunnelCtx.Err() != nil, err))
	}()
	return tunnelCancel, done, nil
}

func (s *Server) prepareSSHBridgeForward(ctx context.Context, useUnix bool, guestSocketPath string) error {
	var script string
	if useUnix {
		qSock := shellescape.Quote(guestSocketPath)
		script = "set -e\nif test -S " + qSock + "; then rm -- " + qSock + "; fi\n"
	} else {
		script = fmt.Sprintf(hostToolsReleaseScript, hostSSHBridgePort)
	}
	cmd := s.sshCommand(ctx, "-T", s.sshTarget(), "--", "exec /bin/sh")
	cmd.Stdin = strings.NewReader(script)
	return cmd.Run()
}

func (s *Server) sshBridgeStatusView() (sshbridge.Status, error) {
	status, _, err := sshbridge.Inspect(s.profile, s.sshBridgeHostConfigPath())
	if err != nil {
		return sshbridge.Status{}, err
	}
	s.sshBridge.mu.Lock()
	status.Synced = s.sshBridge.synced
	status.RelayRunning = s.sshBridge.relay != nil
	if !s.sshBridge.lastSyncedAt.IsZero() {
		status.LastSyncedAt = s.sshBridge.lastSyncedAt.UTC().Format(time.RFC3339)
	}
	status.LastError = s.sshBridge.lastError
	s.sshBridge.mu.Unlock()
	return status, nil
}

type sshBridgeMutationRequest struct {
	Enabled         *bool     `json:"enabled"`
	ApproveAll      bool      `json:"approve_all"`
	ApprovedAliases *[]string `json:"approved_aliases"`
	AddAliases      []string  `json:"add_aliases"`
	RemoveAliases   []string  `json:"remove_aliases"`
}

func (s *Server) getSSHBridge(w http.ResponseWriter, r *http.Request) {
	status, err := s.sshBridgeStatusView()
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, status)
}

func (s *Server) setSSHBridge(w http.ResponseWriter, r *http.Request) {
	var in sshBridgeMutationRequest
	if !readJSON(w, r, &in) {
		return
	}
	current, err := sshbridge.LoadConfig(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	parsed, err := sshbridge.ParseHostConfig(s.sshBridgeHostConfigPath())
	if err != nil {
		requestError(w, err)
		return
	}
	next, err := sshbridge.ApplySelection(current, parsed, sshbridge.SelectionUpdate{
		Enabled:        in.Enabled,
		ApproveAll:     in.ApproveAll,
		ReplaceAliases: in.ApprovedAliases,
		AddAliases:     in.AddAliases,
		RemoveAliases:  in.RemoveAliases,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := sshbridge.SaveConfig(s.profile, next); err != nil {
		requestError(w, err)
		return
	}
	if next.Enabled {
		_, _ = sshbridge.EnsureKeysDir(s.profile)
		_ = s.ensureSSHBridgeWatcher()
	} else {
		s.closeSSHBridgeWatcher()
	}
	syncCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.applyHostSSHBridge(syncCtx, !next.Enabled); err != nil {
		diagnostics.Log("warn", "ssh-bridge", fmt.Sprintf("apply error=%v", err))
	}
	status, err := s.sshBridgeStatusView()
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, status)
}

func (s *Server) syncSSHBridge(w http.ResponseWriter, r *http.Request) {
	var in sshBridgeMutationRequest
	if r.ContentLength != 0 {
		if !readJSON(w, r, &in) {
			return
		}
	}
	hasMutation := in.Enabled != nil || in.ApproveAll || in.ApprovedAliases != nil || len(in.AddAliases) > 0 || len(in.RemoveAliases) > 0
	if hasMutation {
		current, err := sshbridge.LoadConfig(s.profile)
		if err != nil {
			requestError(w, err)
			return
		}
		parsed, err := sshbridge.ParseHostConfig(s.sshBridgeHostConfigPath())
		if err != nil {
			requestError(w, err)
			return
		}
		next, err := sshbridge.ApplySelection(current, parsed, sshbridge.SelectionUpdate{
			Enabled:        in.Enabled,
			ApproveAll:     in.ApproveAll,
			ReplaceAliases: in.ApprovedAliases,
			AddAliases:     in.AddAliases,
			RemoveAliases:  in.RemoveAliases,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := sshbridge.SaveConfig(s.profile, next); err != nil {
			requestError(w, err)
			return
		}
	}
	syncCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := s.applyHostSSHBridge(syncCtx, true); err != nil {
		requestError(w, err)
		return
	}
	status, err := s.sshBridgeStatusView()
	if err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, status)
}

func (s *Server) openSSHBridgeKeysDir(w http.ResponseWriter, r *http.Request) {
	dir, err := sshbridge.EnsureKeysDir(s.profile)
	if err != nil {
		requestError(w, err)
		return
	}
	s.sshBridge.mu.Lock()
	opener := s.sshBridge.openDirFn
	s.sshBridge.mu.Unlock()
	if opener == nil {
		opener = openHostSSHKeysDir
	}
	openCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := opener(openCtx, dir); err != nil {
		diagnostics.Log("info", "ssh-bridge", fmt.Sprintf("open keys dir fallback err=%v", err))
		jsonReply(w, map[string]any{
			"ok":       true,
			"opened":   false,
			"keys_dir": dir,
			"message":  "已确保专用密钥目录存在，但当前环境无法自动打开文件管理器，请手动前往该目录。",
		})
		return
	}
	jsonReply(w, map[string]any{
		"ok":       true,
		"opened":   true,
		"keys_dir": dir,
	})
}

func openHostSSHKeysDir(ctx context.Context, dir string) error {
	if err := launchHostFile(ctx, dir, true); err == nil {
		return nil
	} else if runtime.GOOS == "linux" {
		cmd := exec.CommandContext(ctx, "xdg-open", dir)
		host.HideCommandWindow(cmd)
		if cmd.Run() == nil {
			return nil
		}
		return err
	} else {
		return err
	}
}

func isClosedChan(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
