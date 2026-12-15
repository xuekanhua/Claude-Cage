package workbench

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func TestRunSSHBridgeCLI_OfflineStatusEnableDisableAndSync(t *testing.T) {
	tmp := t.TempDir()
	profile := filepath.Join(tmp, "profile")
	configPath := filepath.Join(profile, "config.json")
	hostConfig := filepath.Join(tmp, "host-ssh", "config")
	if err := os.MkdirAll(filepath.Dir(hostConfig), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2222
  User deploy
  IdentityFile ~/.ssh/prod_key
  ProxyCommand cloudflared access ssh --hostname %h

Host staging
  HostName 10.20.30.50
  User ops
`), 0600); err != nil {
		t.Fatal(err)
	}

	runCLI := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := RunSSHBridgeCLIWithOptions(t.Context(), configPath, hostConfig, args, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// 1. Default status is disabled with both aliases discovered and unchecked.
	code, stdout, stderr := runCLI("status", "--json")
	if code != 0 {
		t.Fatalf("status --json failed: code=%d stderr=%q", code, stderr)
	}
	var st sshbridge.Status
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("unmarshal status: %v\n%s", err, stdout)
	}
	if st.Enabled || len(st.ApprovedAliases) != 0 || len(st.Aliases) != 2 {
		t.Fatalf("unexpected default status: %+v", st)
	}

	// 2. Enable with --host prod succeeds, reports ProxyCommand warning & missing key with target keys dir hint.
	code, stdout, stderr = runCLI("enable", "--host", "prod")
	if code != 0 {
		t.Fatalf("enable --host prod failed: code=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "prod") || !strings.Contains(stdout, "prod_key") || !strings.Contains(stdout, sshbridge.KeysDir(profile)) {
		t.Fatalf("expected alias, missing key, and keys dir hint in output:\n%s", stdout)
	}
	if !strings.Contains(stdout, "cloudflared") {
		t.Fatalf("expected ProxyCommand warning in output:\n%s", stdout)
	}

	// 3. Unknown alias rejected with non-zero exit code.
	code, _, stderr = runCLI("enable", "--host", "nonexistent")
	if code == 0 || !strings.Contains(stderr, "nonexistent") {
		t.Fatalf("expected failure for unknown alias, code=%d stderr=%q", code, stderr)
	}

	// 4. Sync while controller is stopped reports actionable error.
	code, _, stderr = runCLI("sync")
	if code == 0 || !strings.Contains(stderr, "cage start") {
		t.Fatalf("expected stopped-VM guidance on sync, code=%d stderr=%q", code, stderr)
	}

	// 5. Disable persists enabled=false.
	code, stdout, stderr = runCLI("disable", "--json")
	if code != 0 {
		t.Fatalf("disable failed: code=%d stderr=%q", code, stderr)
	}
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatal(err)
	}
	if st.Enabled {
		t.Fatalf("expected disabled after disable command: %+v", st)
	}
}

func TestRunSSHBridgeCLI_LiveControllerAuthAndErrors(t *testing.T) {
	s := agentTestController(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

	hostConfig := filepath.Join(t.TempDir(), "host-ssh", "config")
	if err := os.MkdirAll(filepath.Dir(hostConfig), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostConfig, []byte(`
Host prod
  HostName 10.20.30.40
  Port 2222
  User deploy

Host staging
  HostName 10.20.30.50
  User ops
`), 0600); err != nil {
		t.Fatal(err)
	}
	s.sshBridge.hostConfigPath = hostConfig

	runCLI := func(args ...string) (int, string, string) {
		t.Helper()
		var out, errBuf bytes.Buffer
		code := RunSSHBridgeCLI(t.Context(), s.configPath, args, &out, &errBuf)
		return code, out.String(), errBuf.String()
	}

	// 1. status --json succeeds against the live authenticated controller.
	code, stdout, stderr := runCLI("status", "--json")
	if code != 0 {
		t.Fatalf("live status --json failed: code=%d stderr=%q", code, stderr)
	}
	var st sshbridge.Status
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("unmarshal status: %v\n%s", err, stdout)
	}
	if st.Enabled || len(st.Aliases) != 2 || st.KeysDir != sshbridge.KeysDir(s.profile) {
		t.Fatalf("unexpected live default status: %+v", st)
	}

	// 2. enable --host prod --json updates state via live controller.
	code, stdout, stderr = runCLI("enable", "--host", "prod", "--json")
	if code != 0 {
		t.Fatalf("live enable --json failed: code=%d stderr=%q", code, stderr)
	}
	st = sshbridge.Status{}
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("unmarshal enable status: %v\n%s", err, stdout)
	}
	if !st.Enabled || !slices.Equal(st.ApprovedAliases, []string{"prod"}) {
		t.Fatalf("unexpected live enable status: %+v", st)
	}

	// 3. sync --json succeeds against the live authenticated controller.
	code, stdout, stderr = runCLI("sync", "--json")
	if code != 0 {
		t.Fatalf("live sync --json failed: code=%d stderr=%q", code, stderr)
	}
	st = sshbridge.Status{}
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("unmarshal sync status: %v\n%s", err, stdout)
	}
	if !st.Enabled || !slices.Equal(st.ApprovedAliases, []string{"prod"}) {
		t.Fatalf("unexpected live sync status: %+v", st)
	}

	// 4. disable --json disables bridge via live controller.
	code, stdout, stderr = runCLI("disable", "--json")
	if code != 0 {
		t.Fatalf("live disable --json failed: code=%d stderr=%q", code, stderr)
	}
	st = sshbridge.Status{}
	if err := json.Unmarshal([]byte(stdout), &st); err != nil {
		t.Fatalf("unmarshal disable status: %v\n%s", err, stdout)
	}
	if st.Enabled {
		t.Fatalf("expected disabled after live disable: %+v", st)
	}

	// 5. Locked account fails cleanly and does not bypass the lock via offline fallback.
	s.account.lock()
	code, stdout, stderr = runCLI("status", "--json")
	if code == 0 || stdout != "" || !strings.Contains(stderr, "已锁定") {
		t.Fatalf("expected locked-account failure without offline fallback, code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	// 6. Unauthenticated controller (wrong token in control.json while controller lock is held)
	// fails properly instead of silently falling back to offline mode.
	controlPath := filepath.Join(s.profile, "control.json")
	raw, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	var record controlFile
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	record.Token = strings.Repeat("0", 64)
	if err := writePrivate(controlPath, record); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCLI("status", "--json")
	if code == 0 || stdout != "" || strings.TrimSpace(stderr) == "" {
		t.Fatalf("expected auth failure for bad controller token, code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}
