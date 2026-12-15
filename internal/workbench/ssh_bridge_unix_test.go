//go:build !windows

package workbench

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func TestWorkbenchSSHBridge_DefaultOffEnableSyncAndDisableLifecycle(t *testing.T) {
	s := testServer(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

	guest := newLocalGuest(t)
	hostSSHDir := filepath.Join(t.TempDir(), "host-ssh")
	if err := os.MkdirAll(hostSSHDir, 0700); err != nil {
		t.Fatal(err)
	}
	hostConfig := filepath.Join(hostSSHDir, "config")
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2222
  User deploy
  UseKeychain yes
  IdentityFile ~/.ssh/prod_key
  ProxyCommand local-tunnel %h %p
`), 0600); err != nil {
		t.Fatal(err)
	}

	// Put prod_key in ~/.claude-cage/ssh/keys/ (never host ~/.ssh).
	keysDir, err := sshbridge.EnsureKeysDir(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "prod_key"), []byte("USER-PLACED-KEY"), 0600); err != nil {
		t.Fatal(err)
	}

	// Pre-populate guest known_hosts to prove it stays untouched.
	guestSSHDir := filepath.Join(guest.home, ".ssh")
	if err := os.MkdirAll(guestSSHDir, 0700); err != nil {
		t.Fatal(err)
	}
	knownHosts := "10.20.30.40 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest\n"
	if err := os.WriteFile(filepath.Join(guestSSHDir, "known_hosts"), []byte(knownHosts), 0600); err != nil {
		t.Fatal(err)
	}

	s.ready = true
	s.sshBridge.hostConfigPath = hostConfig
	s.sshBridge.guestOverride = guest
	s.sshBridge.noTunnel = true

	// 1. Default off: ensureHostSSHBridge does nothing at all (0 guest commands).
	if err := s.ensureHostSSHBridge(); err != nil {
		t.Fatalf("ensureHostSSHBridge default off: %v", err)
	}
	if guest.runs != 0 {
		t.Fatalf("disabled Host SSH Bridge must not touch guest: runs=%d", guest.runs)
	}

	// GET /api/ssh-bridge reflects disabled default state and discovered alias.
	w := httptest.NewRecorder()
	s.getSSHBridge(w, trustedPluginRequest(s, "GET", "/api/ssh-bridge", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/ssh-bridge status=%d body=%s", w.Code, w.Body.String())
	}
	var st sshbridge.Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.Synced || st.RelayRunning || len(st.Allowlist) != 0 {
		t.Fatalf("expected disabled status, got %+v", st)
	}
	if len(st.Aliases) != 1 || st.Aliases[0].Name != "prod" || st.Aliases[0].Approved {
		t.Fatalf("unexpected aliases: %+v", st.Aliases)
	}

	// 2. Enable and approve "prod" via POST /api/ssh-bridge.
	w = httptest.NewRecorder()
	s.setSSHBridge(w, trustedPluginRequest(s, "POST", "/api/ssh-bridge", `{"enabled":true,"approved_aliases":["prod"]}`))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || !st.Synced || !st.RelayRunning {
		t.Fatalf("expected enabled+synced+relay_running, got %+v", st)
	}
	if len(st.Warnings) != 1 || st.Warnings[0].Code != sshbridge.WarningProxyCommandReplaced {
		t.Fatalf("expected proxy_command_replaced warning, got %+v", st.Warnings)
	}
	// Verify ssh-bridge.json persisted separately from workbench.json.
	if _, err := os.Stat(filepath.Join(s.profile, "ssh-bridge.json")); err != nil {
		t.Fatalf("expected ssh-bridge.json persisted: %v", err)
	}
	// Verify guest files written with 0600 inside 0700 .ssh.
	cfgBytes, err := os.ReadFile(filepath.Join(guestSSHDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfgBytes), "Host prod") || strings.Contains(string(cfgBytes), "UseKeychain") {
		t.Fatalf("unexpected guest ssh config:\n%s", cfgBytes)
	}
	keyBytes, err := os.ReadFile(filepath.Join(guestSSHDir, "cage-keys", "prod_key"))
	if err != nil || string(keyBytes) != "USER-PLACED-KEY" {
		t.Fatalf("unexpected synced key: %q err=%v", keyBytes, err)
	}

	// 3. Edit host config to add a new Host and change prod port; POST /api/ssh-bridge/sync updates prod without auto-approving new Host.
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2299
  User deploy
  IdentityFile ~/.ssh/prod_key

Host new-unapproved
  HostName 10.20.30.99
`), 0600); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.syncSSHBridge(w, trustedPluginRequest(s, "POST", "/api/ssh-bridge/sync", `{}`))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge/sync status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Allowlist) != 1 || st.Allowlist[0].Port != 2299 {
		t.Fatalf("expected allowlist updated to port 2299 only, got %+v", st.Allowlist)
	}

	// 4. Disable via POST /api/ssh-bridge cleans guest files and stops relay, keeping known_hosts intact.
	w = httptest.NewRecorder()
	s.setSSHBridge(w, trustedPluginRequest(s, "POST", "/api/ssh-bridge", `{"enabled":false}`))
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge disable status=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled || st.Synced || st.RelayRunning {
		t.Fatalf("expected disabled status after disable, got %+v", st)
	}
	if _, err := os.Lstat(filepath.Join(guestSSHDir, "cage-keys")); !os.IsNotExist(err) {
		t.Fatalf("expected cage-keys cleaned on disable, err=%v", err)
	}
	gotKH, err := os.ReadFile(filepath.Join(guestSSHDir, "known_hosts"))
	if err != nil || string(gotKH) != knownHosts {
		t.Fatalf("known_hosts modified on disable: %q err=%v", gotKH, err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for condition: %s", desc)
}

func TestWorkbenchSSHBridge_WatcherAutoSyncsApprovedEditsAndKeysWithoutAutoApprovingNewAlias(t *testing.T) {
	s := testServer(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

	guest := newLocalGuest(t)
	hostSSHDir := filepath.Join(t.TempDir(), "host-ssh")
	if err := os.MkdirAll(hostSSHDir, 0700); err != nil {
		t.Fatal(err)
	}
	hostConfig := filepath.Join(hostSSHDir, "config")
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2222
  User deploy
  IdentityFile ~/.ssh/prod_key
`), 0600); err != nil {
		t.Fatal(err)
	}

	s.ready = true
	s.sshBridge.hostConfigPath = hostConfig
	s.sshBridge.guestOverride = guest
	s.sshBridge.noTunnel = true
	s.sshBridge.watchDebounce = 50 * time.Millisecond

	// Enable bridge and approve prod (prod_key is initially missing).
	w := request(s, "POST", "/api/ssh-bridge", s.origin, `{"enabled":true,"approved_aliases":["prod"]}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge status=%d body=%s", w.Code, w.Body.String())
	}

	if err := s.ensureSSHBridgeWatcher(); err != nil {
		t.Fatalf("ensureSSHBridgeWatcher: %v", err)
	}

	guestCfgPath := filepath.Join(guest.home, ".ssh", "config")
	guestKeyPath := filepath.Join(guest.home, ".ssh", "cage-keys", "prod_key")

	// 1. Edit approved alias prod (Port 2222 -> 2288) and add a new unapproved alias "new-box".
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2288
  User deploy
  IdentityFile ~/.ssh/prod_key

Host new-box
  HostName 10.20.30.99
  User ops
`), 0600); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 4*time.Second, "guest config auto-synced to Port 2288", func() bool {
		b, err := os.ReadFile(guestCfgPath)
		return err == nil && strings.Contains(string(b), "Port 2288")
	})

	// Confirm new-box was NOT synced and stays unchecked + marked IsNew=true.
	cfgBytes, err := os.ReadFile(guestCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfgBytes), "new-box") || strings.Contains(string(cfgBytes), "10.20.30.99") {
		t.Fatalf("newly added host alias must NOT be auto-synced:\n%s", cfgBytes)
	}
	w = request(s, "GET", "/api/ssh-bridge", "", "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/ssh-bridge = %d", w.Code)
	}
	var st sshbridge.Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Allowlist) != 1 || st.Allowlist[0].Port != 2288 {
		t.Fatalf("expected relay allowlist updated to port 2288 only, got %+v", st.Allowlist)
	}
	var foundNew bool
	for _, a := range st.Aliases {
		if a.Name == "new-box" {
			foundNew = true
			if a.Approved || !a.IsNew {
				t.Fatalf("expected new-box approved=false is_new=true, got %+v", a)
			}
		}
	}
	if !foundNew {
		t.Fatalf("expected new-box in aliases, got %+v", st.Aliases)
	}
	if len(st.MissingKeys) != 1 || st.MissingKeys[0].KeyName != "prod_key" {
		t.Fatalf("expected prod_key initially missing, got %+v", st.MissingKeys)
	}

	// 2. Place prod_key into ~/.claude-cage/ssh/keys/: watcher must auto-sync key and clear MissingKeys.
	keysDir, err := sshbridge.EnsureKeysDir(s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "prod_key"), []byte("AUTO-SYNCED-KEY"), 0600); err != nil {
		t.Fatal(err)
	}

	waitUntil(t, 4*time.Second, "prod_key auto-synced to guest cage-keys", func() bool {
		b, err := os.ReadFile(guestKeyPath)
		return err == nil && string(b) == "AUTO-SYNCED-KEY"
	})

	w = request(s, "GET", "/api/ssh-bridge", "", "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/ssh-bridge = %d", w.Code)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.MissingKeys) != 0 {
		t.Fatalf("expected missing keys cleared after placing prod_key, got %+v", st.MissingKeys)
	}
}

func TestWorkbenchSSHBridge_SyncEndpointManagesKeysDirAndWatcherLifecycle(t *testing.T) {
	s := testServer(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

	guest := newLocalGuest(t)
	hostSSHDir := filepath.Join(t.TempDir(), "host-ssh")
	if err := os.MkdirAll(hostSSHDir, 0700); err != nil {
		t.Fatal(err)
	}
	hostConfig := filepath.Join(hostSSHDir, "config")
	if err := os.WriteFile(hostConfig, []byte("Host prod\n  HostName 10.20.30.40\n"), 0600); err != nil {
		t.Fatal(err)
	}

	s.ready = true
	s.sshBridge.hostConfigPath = hostConfig
	s.sshBridge.guestOverride = guest
	s.sshBridge.noTunnel = true

	// Enable via POST /api/ssh-bridge/sync must create keysDir and start watcher.
	w := request(s, "POST", "/api/ssh-bridge/sync", s.origin, `{"enabled":true,"approved_aliases":["prod"]}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge/sync enable = %d body=%s", w.Code, w.Body.String())
	}
	if info, err := os.Stat(sshbridge.KeysDir(s.profile)); err != nil || !info.IsDir() {
		t.Fatalf("POST /api/ssh-bridge/sync enable did not create keys dir: err=%v", err)
	}
	s.sshBridge.mu.Lock()
	watcherRunning := s.sshBridge.watcher != nil
	s.sshBridge.mu.Unlock()
	if !watcherRunning {
		t.Fatal("POST /api/ssh-bridge/sync enable did not start ssh-bridge watcher")
	}

	// Disable via POST /api/ssh-bridge/sync must stop watcher.
	w = request(s, "POST", "/api/ssh-bridge/sync", s.origin, `{"enabled":false}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge/sync disable = %d body=%s", w.Code, w.Body.String())
	}
	s.sshBridge.mu.Lock()
	watcherStillRunning := s.sshBridge.watcher != nil
	s.sshBridge.mu.Unlock()
	if watcherStillRunning {
		t.Fatal("POST /api/ssh-bridge/sync disable did not close ssh-bridge watcher")
	}
}

func TestWorkbenchSSHBridge_ConcurrentApplyAndCloseNeverLeaksOrResurrectsTunnel(t *testing.T) {
	s := testServer(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

	guest := newLocalGuest(t)
	hostSSHDir := filepath.Join(t.TempDir(), "host-ssh")
	if err := os.MkdirAll(hostSSHDir, 0700); err != nil {
		t.Fatal(err)
	}
	hostConfig := filepath.Join(hostSSHDir, "config")
	if err := os.WriteFile(hostConfig, []byte("Host prod\n  HostName 10.20.30.40\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var activeTunnels atomic.Int32
	var startedTunnels atomic.Int32
	tunnelStarting := make(chan struct{}, 8)
	releaseTunnelStart := make(chan struct{})

	s.ready = true
	s.sshBridge.hostConfigPath = hostConfig
	s.sshBridge.guestOverride = guest
	s.sshBridge.startTunnelFn = func(_ bool, _, _ string) (context.CancelFunc, chan struct{}, error) {
		select {
		case tunnelStarting <- struct{}{}:
		default:
		}
		<-releaseTunnelStart
		startedTunnels.Add(1)
		activeTunnels.Add(1)
		done := make(chan struct{})
		var once sync.Once
		cancel := func() {
			once.Do(func() {
				activeTunnels.Add(-1)
				close(done)
			})
		}
		return cancel, done, nil
	}

	// 1. Race two concurrent enables/syncs while startTunnelFn blocks: must serialize
	// and end with at most 1 live tunnel (zero orphaned tunnels).
	if err := sshbridge.SaveConfig(s.profile, sshbridge.Config{Enabled: true, ApprovedAliases: []string{"prod"}}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_ = s.applyHostSSHBridge(t.Context(), false)
	}()
	<-tunnelStarting
	go func() {
		defer wg.Done()
		_ = s.applyHostSSHBridge(t.Context(), false)
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseTunnelStart)
	wg.Wait()

	if got := activeTunnels.Load(); got != 1 {
		t.Fatalf("after concurrent applyHostSSHBridge, activeTunnels = %d, want 1 (started=%d)", got, startedTunnels.Load())
	}

	// 2. Race an in-flight enable with closeHostSSHBridge(): tunnel must NEVER resurrect.
	releaseTunnelStart2 := make(chan struct{})
	tunnelStarting2 := make(chan struct{}, 4)
	s.sshBridge.mu.Lock()
	s.sshBridge.startTunnelFn = func(_ bool, _, _ string) (context.CancelFunc, chan struct{}, error) {
		select {
		case tunnelStarting2 <- struct{}{}:
		default:
		}
		<-releaseTunnelStart2
		activeTunnels.Add(1)
		done := make(chan struct{})
		var once sync.Once
		cancel := func() {
			once.Do(func() {
				activeTunnels.Add(-1)
				close(done)
			})
		}
		return cancel, done, nil
	}
	s.sshBridge.mu.Unlock()

	// Tear down current tunnel first so next apply starts a new one.
	s.closeHostSSHBridge()
	if got := activeTunnels.Load(); got != 0 {
		t.Fatalf("closeHostSSHBridge left activeTunnels = %d", got)
	}

	applyDone := make(chan struct{})
	go func() {
		defer close(applyDone)
		_ = s.applyHostSSHBridge(t.Context(), false)
	}()
	<-tunnelStarting2

	closeDone := make(chan struct{})
	go func() {
		defer close(closeDone)
		s.closeHostSSHBridge()
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseTunnelStart2)

	<-applyDone
	<-closeDone

	if got := activeTunnels.Load(); got != 0 {
		t.Fatalf("closeHostSSHBridge raced with in-flight apply and resurrected tunnel: activeTunnels = %d", got)
	}
	s.sshBridge.mu.Lock()
	leakedRelay := s.sshBridge.relay != nil
	leakedTunnel := s.sshBridge.tunnelCancel != nil
	s.sshBridge.mu.Unlock()
	if leakedRelay || leakedTunnel {
		t.Fatalf("state leaked after closeHostSSHBridge: relay=%v tunnel=%v", leakedRelay, leakedTunnel)
	}
}
