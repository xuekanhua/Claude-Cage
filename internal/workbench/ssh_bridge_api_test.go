package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func TestWorkbenchSSHBridge_HTTPBoundaryAgentRoutesAndOpenKeysDir(t *testing.T) {
	s := testServer(t)
	t.Cleanup(func() { s.closeHostSSHBridge() })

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
  ProxyCommand local-tunnel %h %p
`), 0600); err != nil {
		t.Fatal(err)
	}
	s.sshBridge.hostConfigPath = hostConfig

	// 1. Authentication & CSRF/Origin boundary through full s.handler().
	if w := request(s, "GET", "/api/ssh-bridge", "", "", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/ssh-bridge = %d, want 401", w.Code)
	}
	for _, path := range []string{"/api/ssh-bridge", "/api/ssh-bridge/sync", "/api/ssh-bridge/open-keys-dir"} {
		for _, badOrigin := range []string{"", "https://evil.example"} {
			if w := request(s, "POST", path, badOrigin, `{}`, true); w.Code != http.StatusForbidden {
				t.Fatalf("cross-origin POST %s origin=%q = %d, want 403", path, badOrigin, w.Code)
			}
		}
	}

	// 2. Agent route discovery exposes all Host SSH Bridge routes.
	w := request(s, "GET", "/api/agent/routes", "", "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/agent/routes = %d body=%s", w.Code, w.Body.String())
	}
	var routes []string
	if err := json.Unmarshal(w.Body.Bytes(), &routes); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"GET /api/ssh-bridge",
		"POST /api/ssh-bridge",
		"POST /api/ssh-bridge/sync",
		"POST /api/ssh-bridge/open-keys-dir",
	} {
		if !slices.Contains(routes, want) {
			t.Fatalf("missing route %q in /api/agent/routes", want)
		}
	}

	// 3. Reject unknown JSON field and unknown alias with 400.
	if w := request(s, "POST", "/api/ssh-bridge", s.origin, `{"bogus":true}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown JSON field = %d, want 400", w.Code)
	}
	if w := request(s, "POST", "/api/ssh-bridge", s.origin, `{"enabled":true,"approved_aliases":["does-not-exist"]}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown alias = %d, want 400", w.Code)
	}

	// 4. POST /api/ssh-bridge/open-keys-dir creates ~/.claude-cage/ssh/keys and invokes host opener.
	var openedDir string
	s.sshBridge.openDirFn = func(_ context.Context, dir string) error {
		openedDir = dir
		return nil
	}
	w = request(s, "POST", "/api/ssh-bridge/open-keys-dir", s.origin, `{}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge/open-keys-dir = %d body=%s", w.Code, w.Body.String())
	}
	var openRes struct {
		OK      bool   `json:"ok"`
		Opened  bool   `json:"opened"`
		KeysDir string `json:"keys_dir"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &openRes); err != nil {
		t.Fatal(err)
	}
	wantKeysDir := sshbridge.KeysDir(s.profile)
	if !openRes.OK || !openRes.Opened || openRes.KeysDir != wantKeysDir || openedDir != wantKeysDir {
		t.Fatalf("unexpected open-keys-dir result: %+v openedDir=%q", openRes, openedDir)
	}
	info, err := os.Stat(wantKeysDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected keys dir to exist: err=%v", err)
	}

	// 5. Graceful degradation when host file manager is unavailable (e.g. headless Linux).
	s.sshBridge.openDirFn = func(_ context.Context, _ string) error {
		return errors.New("no display available")
	}
	w = request(s, "POST", "/api/ssh-bridge/open-keys-dir", s.origin, `{}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("graceful degradation open-keys-dir = %d body=%s", w.Code, w.Body.String())
	}
	openRes = struct {
		OK      bool   `json:"ok"`
		Opened  bool   `json:"opened"`
		KeysDir string `json:"keys_dir"`
		Message string `json:"message"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &openRes); err != nil {
		t.Fatal(err)
	}
	if !openRes.OK || openRes.Opened || openRes.KeysDir != wantKeysDir || strings.TrimSpace(openRes.Message) == "" {
		t.Fatalf("expected graceful degradation payload, got %+v", openRes)
	}

	// 6. Parity between Workbench HTTP API and `cage ssh status --json`.
	w = request(s, "POST", "/api/ssh-bridge", s.origin, `{"enabled":true,"approved_aliases":["prod"]}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ssh-bridge = %d body=%s", w.Code, w.Body.String())
	}
	var apiStatus sshbridge.Status
	if err := json.Unmarshal(w.Body.Bytes(), &apiStatus); err != nil {
		t.Fatal(err)
	}

	var cliOut, cliErr bytes.Buffer
	code := RunSSHBridgeCLIWithOptions(t.Context(), s.configPath, hostConfig, []string{"status", "--json"}, &cliOut, &cliErr)
	if code != 0 {
		t.Fatalf("cage ssh status --json failed: code=%d stderr=%q", code, cliErr.String())
	}
	var cliStatus sshbridge.Status
	if err := json.Unmarshal(cliOut.Bytes(), &cliStatus); err != nil {
		t.Fatal(err)
	}
	if apiStatus.Enabled != cliStatus.Enabled ||
		!slices.Equal(apiStatus.ApprovedAliases, cliStatus.ApprovedAliases) ||
		len(apiStatus.Warnings) != len(cliStatus.Warnings) ||
		len(apiStatus.MissingKeys) != len(cliStatus.MissingKeys) ||
		apiStatus.KeysDir != cliStatus.KeysDir {
		t.Fatalf("API/CLI status mismatch:\nAPI=%+v\nCLI=%+v", apiStatus, cliStatus)
	}
}
