//go:build !windows

package sshbridge_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

type localGuestRunner struct {
	home string
}

func newLocalGuestRunner(t *testing.T) *localGuestRunner {
	t.Helper()
	for _, bin := range []string{"python3", "bash"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " unavailable")
		}
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &localGuestRunner{home: home}
}

func (g *localGuestRunner) QuickInput(ctx context.Context, script string, input []byte, limit int) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", script)
	cmd.Env = []string{"HOME=" + g.home, "PATH=/usr/bin:/bin", "LANG=C.UTF-8"}
	cmd.Dir = g.home
	var stdout, stderr bytes.Buffer
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.Bytes(), stderr.String(), err
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %04o, want %04o", path, got, want)
	}
}

func TestSyncGuest_AtomicPermissionsStaleKeyCleanupAndKnownHostsIsolation(t *testing.T) {
	guest := newLocalGuestRunner(t)
	ctx := t.Context()

	sshDir := filepath.Join(guest.home, ".ssh")
	if err := os.MkdirAll(sshDir, 0755); err != nil { // intentionally too permissive; sync must tighten to 0700
		t.Fatal(err)
	}
	knownHostsPath := filepath.Join(sshDir, "known_hosts")
	knownHostsContent := "github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest\n"
	if err := os.WriteFile(knownHostsPath, []byte(knownHostsContent), 0644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(sshDir, "config")
	customConfig := "Host local-custom\n  HostName example.org\n"
	if err := os.WriteFile(configPath, []byte(customConfig), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Initial enabled sync with two keys.
	res, err := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{
		Enabled:       true,
		GuestConfig:   "Host prod\n  HostName 10.20.30.40\n  IdentityFile ~/.ssh/cage-keys/prod_key\n  ProxyCommand " + sshbridge.DefaultProxyCommand + "\n",
		RelayEndpoint: "unix:" + filepath.Join(sshDir, "cage-bridge.sock"),
		RelayToken:    "secret-token-1",
		Keys: map[string][]byte{
			"prod_key":  []byte("KEY-PROD"),
			"extra_key": []byte("KEY-EXTRA"),
		},
	})
	if err != nil {
		t.Fatalf("SyncGuest enable: %v", err)
	}
	if res.WorkHome != guest.home {
		t.Fatalf("WorkHome = %q, want %q", res.WorkHome, guest.home)
	}

	assertMode(t, sshDir, 0700)
	assertMode(t, filepath.Join(sshDir, "cage-keys"), 0700)
	for _, f := range []string{
		configPath,
		filepath.Join(sshDir, "cage-keys", "prod_key"),
		filepath.Join(sshDir, "cage-keys", "extra_key"),
		filepath.Join(sshDir, "cage-bridge-proxy.py"),
		filepath.Join(sshDir, "cage-bridge-token"),
		filepath.Join(sshDir, "cage-bridge-endpoint"),
	} {
		assertMode(t, f, 0600)
	}

	gotCfg, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotCfg), "Host prod") || !strings.Contains(string(gotCfg), "Host local-custom") {
		t.Fatalf("expected both synced Host prod and preserved local-custom:\n%s", gotCfg)
	}
	gotKH, err := os.ReadFile(knownHostsPath)
	if err != nil || string(gotKH) != knownHostsContent {
		t.Fatalf("known_hosts was altered: %q err=%v", gotKH, err)
	}

	// 2. Second sync removes extra_key (simulating unchecked alias).
	if _, err := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{
		Enabled:       true,
		GuestConfig:   "Host prod\n  HostName 10.20.30.40\n  IdentityFile ~/.ssh/cage-keys/prod_key\n  ProxyCommand " + sshbridge.DefaultProxyCommand + "\n",
		RelayEndpoint: "unix:" + filepath.Join(sshDir, "cage-bridge.sock"),
		RelayToken:    "secret-token-2",
		Keys: map[string][]byte{
			"prod_key": []byte("KEY-PROD"),
		},
	}); err != nil {
		t.Fatalf("SyncGuest update: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(sshDir, "cage-keys", "extra_key")); !os.IsNotExist(err) {
		t.Fatalf("stale key extra_key should have been removed, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(sshDir, "cage-keys", "prod_key")); err != nil {
		t.Fatalf("prod_key should remain: %v", err)
	}

	// 3. Disable cleans up bridge block, keys, and helper files, preserving custom config & known_hosts.
	if _, err := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{Enabled: false}); err != nil {
		t.Fatalf("SyncGuest disable: %v", err)
	}
	gotCfgAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotCfgAfter), "Host prod") || strings.Contains(string(gotCfgAfter), "CLAUDE-CAGE") {
		t.Fatalf("bridge block not removed on disable:\n%s", gotCfgAfter)
	}
	if !strings.Contains(string(gotCfgAfter), "Host local-custom") {
		t.Fatalf("user custom config lost on disable:\n%s", gotCfgAfter)
	}
	for _, gone := range []string{"cage-keys", "cage-bridge-proxy.py", "cage-bridge-token", "cage-bridge-endpoint"} {
		if _, err := os.Lstat(filepath.Join(sshDir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should be removed on disable, err=%v", gone, err)
		}
	}
	gotKHAfter, err := os.ReadFile(knownHostsPath)
	if err != nil || string(gotKHAfter) != knownHostsContent {
		t.Fatalf("known_hosts altered after disable: %q err=%v", gotKHAfter, err)
	}
}

func TestGuestProxyHelper_EndToEndWithLiveRelayTCPAndUnixSocket(t *testing.T) {
	guest := newLocalGuestRunner(t)
	ctx := t.Context()

	sshUpstream := startFakeTCPUpstream(t, func(c net.Conn) {
		_, _ = io.WriteString(c, "SSH-2.0-FakeOpenSSH_9.6\r\n")
		line, err := bufio.NewReader(c).ReadString('\n')
		if err == nil {
			_, _ = io.WriteString(c, "ECHO:"+line)
		}
	})

	token := "e2e-proxy-helper-token"
	relay, err := sshbridge.StartRelay(sshbridge.RelayOptions{
		Token:         token,
		BannerTimeout: 2 * time.Second,
		Allowlist:     []sshbridge.Target{{Host: "prod.internal", Port: 2222}},
		DialUpstream: func(ctx context.Context, host string, port int) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", sshUpstream)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })

	// Create a Unix domain socket forwarder to relay.Addr() (simulating ssh -R <sock>:<relay.Addr()>).
	// Use a short directory under /tmp because macOS sun_path is limited to 104 bytes.
	sockDir, err := os.MkdirTemp("/tmp", "cage-ssh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "relay.sock")
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	t.Cleanup(func() { _ = unixLn.Close() })
	go func() {
		for {
			uc, err := unixLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				rc, err := net.Dial("tcp", relay.Addr())
				if err != nil {
					return
				}
				defer rc.Close()
				go func() {
					_, _ = io.Copy(rc, c)
					if cw, ok := rc.(interface{ CloseWrite() error }); ok {
						_ = cw.CloseWrite()
					}
				}()
				_, _ = io.Copy(c, rc)
			}(uc)
		}
	}()

	for _, tc := range []struct {
		name     string
		endpoint string
	}{
		{name: "tcp", endpoint: "tcp:" + relay.Addr()},
		{name: "unix", endpoint: "unix:" + sockPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sshbridge.SyncGuest(ctx, guest, sshbridge.GuestSyncPayload{
				Enabled:       true,
				GuestConfig:   "Host prod\n  HostName prod.internal\n  Port 2222\n",
				RelayEndpoint: tc.endpoint,
				RelayToken:    token,
			}); err != nil {
				t.Fatalf("SyncGuest: %v", err)
			}

			// Allowed target relays banner and echoed payload.
			cmd := exec.CommandContext(ctx, "python3", "-I", filepath.Join(guest.home, ".ssh", "cage-bridge-proxy.py"), "prod.internal", "2222")
			cmd.Env = []string{"HOME=" + guest.home, "PATH=/usr/bin:/bin"}
			cmd.Stdin = strings.NewReader("SSH-2.0-GuestClient\r\n")
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("proxy helper failed: %v stderr=%q", err, stderr.String())
			}
			want := "SSH-2.0-FakeOpenSSH_9.6\r\nECHO:SSH-2.0-GuestClient\r\n"
			if stdout.String() != want {
				t.Fatalf("stdout = %q, want %q", stdout.String(), want)
			}

			// Denied target fails cleanly with diagnostic on stderr.
			denyCmd := exec.CommandContext(ctx, "python3", "-I", filepath.Join(guest.home, ".ssh", "cage-bridge-proxy.py"), "evil.internal", "22")
			denyCmd.Env = []string{"HOME=" + guest.home, "PATH=/usr/bin:/bin"}
			var denyOut, denyErr bytes.Buffer
			denyCmd.Stdout = &denyOut
			denyCmd.Stderr = &denyErr
			if err := denyCmd.Run(); err == nil {
				t.Fatalf("expected non-zero exit for denied target, stdout=%q", denyOut.String())
			}
			if !strings.Contains(denyErr.String(), "target not allowed") {
				t.Fatalf("expected 'target not allowed' in stderr, got %q", denyErr.String())
			}
		})
	}
}
