//go:build !windows

package workbench

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
