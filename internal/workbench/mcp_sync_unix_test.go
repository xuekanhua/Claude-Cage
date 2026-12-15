//go:build !windows

package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
	toml "github.com/pelletier/go-toml/v2"
)

func fileInode(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("unexpected stat type for %s", path)
	}
	return st.Ino
}

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v\n%s", path, err, raw)
	}
	return doc
}

func readTOMLMap(t *testing.T, path string) (string, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("toml.Unmarshal %s: %v\n%s", path, err, raw)
	}
	return string(raw), doc
}

func TestManagedMCPSyncProjectsAcrossClaudeCodexAndAntigravityIdempotently(t *testing.T) {
	guest := newLocalGuest(t)
	ctx := t.Context()

	// Seed pre-existing user configs across all three Built-in Tools plus Claude multi-account & desktop.
	claudePath := filepath.Join(guest.home, ".claude.json")
	claudeAccountDir := filepath.Join(guest.home, ".local", "share", "workbench", "claude-accounts", "work", "config")
	claudeAccountPath := filepath.Join(claudeAccountDir, ".claude.json")
	claudeDesktopDir := filepath.Join(guest.home, ".config", "Claude")
	claudeDesktopPath := filepath.Join(claudeDesktopDir, "claude_desktop_config.json")
	codexPath := filepath.Join(guest.home, ".codex", "config.toml")
	agyPath := filepath.Join(guest.home, ".gemini", "antigravity", "mcp_config.json")

	for _, dir := range []string{claudeAccountDir, claudeDesktopDir, filepath.Dir(codexPath), filepath.Dir(agyPath)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(claudePath, []byte(`{"theme":"dark","mcpServers":{"user-claude":{"type":"http","url":"https://user-claude.example.com/"}}}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeAccountPath, []byte(`{"account":"work","mcpServers":{"acct-custom":{"command":"node","args":["a.js"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeDesktopPath, []byte(`{"preferences":{"sidebarMode":"compact"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	codexInitial := `# User Codex settings
model = "gpt-5.4"
approval_policy = "on-request"
instructions = """
Do not confuse literal text:
[mcp_servers.computer]
"""

[mcp_servers.user-codex]
url = "https://user-codex.example.com/"

# Custom profile
[profiles.work]
model = "o3"
`
	if err := os.WriteFile(codexPath, []byte(codexInitial), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyPath, []byte(`{"theme":"nord","mcpServers":{"user-agy":{"type":"http","url":"https://user-agy.example.com/"}}}`), 0o640); err != nil {
		t.Fatal(err)
	}

	assertSyncedToken := func(token string) {
		t.Helper()
		wantAuth := "Bearer " + token

		// 1. Claude default JSON
		cDoc := readJSONMap(t, claudePath)
		if cDoc["theme"] != "dark" {
			t.Fatalf("claude theme lost: %+v", cDoc)
		}
		cServers := cDoc["mcpServers"].(map[string]any)
		if cServers["user-claude"].(map[string]any)["url"] != "https://user-claude.example.com/" {
			t.Fatalf("claude user server lost: %+v", cServers)
		}
		cManaged := cServers["computer"].(map[string]any)
		if cManaged["url"] != "http://127.0.0.1:18962/" || cManaged["headers"].(map[string]any)["Authorization"] != wantAuth {
			t.Fatalf("claude managed server mismatch: %+v", cManaged)
		}

		// 2. Claude multi-account JSON
		aDoc := readJSONMap(t, claudeAccountPath)
		if aDoc["account"] != "work" {
			t.Fatalf("claude account key lost: %+v", aDoc)
		}
		aServers := aDoc["mcpServers"].(map[string]any)
		if aServers["acct-custom"] == nil || aServers["computer"].(map[string]any)["headers"].(map[string]any)["Authorization"] != wantAuth {
			t.Fatalf("claude account servers mismatch: %+v", aServers)
		}

		// 3. Claude Desktop stdio relay JSON
		dDoc := readJSONMap(t, claudeDesktopPath)
		if dDoc["preferences"].(map[string]any)["sidebarMode"] != "compact" {
			t.Fatalf("claude desktop preferences lost: %+v", dDoc)
		}
		if dDoc["mcpServers"].(map[string]any)["computer"].(map[string]any)["command"] != "/usr/bin/python3" {
			t.Fatalf("claude desktop relay missing: %+v", dDoc)
		}

		// 4. Codex TOML
		codexRaw, tDoc := readTOMLMap(t, codexPath)
		if !strings.Contains(codexRaw, "# User Codex settings") || !strings.Contains(codexRaw, "# Custom profile\n[profiles.work]") {
			t.Fatalf("codex comments lost:\n%s", codexRaw)
		}
		if tDoc["model"] != "gpt-5.4" || tDoc["approval_policy"] != "on-request" {
			t.Fatalf("codex top-level keys lost: %+v", tDoc)
		}
		if tDoc["profiles"].(map[string]any)["work"].(map[string]any)["model"] != "o3" {
			t.Fatalf("codex profiles.work lost: %+v", tDoc)
		}
		tServers := tDoc["mcp_servers"].(map[string]any)
		if tServers["user-codex"].(map[string]any)["url"] != "https://user-codex.example.com/" {
			t.Fatalf("codex user server lost: %+v", tServers)
		}
		tManaged := tServers["computer"].(map[string]any)
		if tManaged["url"] != "http://127.0.0.1:18962/" || tManaged["http_headers"].(map[string]any)["Authorization"] != wantAuth {
			t.Fatalf("codex managed server mismatch: %+v", tManaged)
		}

		// 5. Antigravity JSON
		gDoc := readJSONMap(t, agyPath)
		if gDoc["theme"] != "nord" {
			t.Fatalf("antigravity theme lost: %+v", gDoc)
		}
		gServers := gDoc["mcpServers"].(map[string]any)
		if gServers["user-agy"].(map[string]any)["url"] != "https://user-agy.example.com/" {
			t.Fatalf("antigravity user server lost: %+v", gServers)
		}
		gManaged := gServers["computer"].(map[string]any)
		if gManaged["type"] != "http" || gManaged["url"] != "http://127.0.0.1:18962/" || gManaged["headers"].(map[string]any)["Authorization"] != wantAuth {
			t.Fatalf("antigravity managed server mismatch: %+v", gManaged)
		}
	}

	// First sync (token-v1)
	if err := writeHostToolsConfig(ctx, guest, "token-v1", "add"); err != nil {
		t.Fatalf("first add sync failed: %v", err)
	}
	assertSyncedToken("token-v1")

	// Preserve file permissions on pre-existing files.
	for _, p := range []string{claudePath, codexPath, agyPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o640 {
			t.Fatalf("%s mode = %o, want 0640", p, info.Mode().Perm())
		}
	}

	// Repeated sync with same token must be strictly idempotent (no rewrite, same inodes).
	watched := []string{claudePath, claudeAccountPath, claudeDesktopPath, codexPath, agyPath}
	inodesBefore := map[string]uint64{}
	bytesBefore := map[string][]byte{}
	for _, p := range watched {
		inodesBefore[p] = fileInode(t, p)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		bytesBefore[p] = raw
	}
	if err := writeHostToolsConfig(ctx, guest, "token-v1", "add"); err != nil {
		t.Fatalf("second add sync failed: %v", err)
	}
	for _, p := range watched {
		if got := fileInode(t, p); got != inodesBefore[p] {
			t.Fatalf("repeated sync rewrote unchanged file %s (inode %d -> %d)", p, inodesBefore[p], got)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, bytesBefore[p]) {
			t.Fatalf("repeated sync changed bytes of %s", p)
		}
	}

	// Token rotation updates all three tools in place while preserving user settings.
	if err := writeHostToolsConfig(ctx, guest, "token-v2", "add"); err != nil {
		t.Fatalf("rotation sync failed: %v", err)
	}
	assertSyncedToken("token-v2")

	// Removal cleans ONLY Cage-managed entries and preserves all user config across all three tools.
	if err := writeHostToolsConfig(ctx, guest, "", "remove"); err != nil {
		t.Fatalf("remove sync failed: %v", err)
	}
	if _, exists := readJSONMap(t, claudePath)["mcpServers"].(map[string]any)["computer"]; exists {
		t.Fatal("claude managed entry still present after remove")
	}
	if readJSONMap(t, claudePath)["mcpServers"].(map[string]any)["user-claude"] == nil {
		t.Fatal("claude user server removed")
	}
	if _, exists := readJSONMap(t, claudeAccountPath)["mcpServers"].(map[string]any)["computer"]; exists {
		t.Fatal("claude account managed entry still present after remove")
	}
	if _, exists := readJSONMap(t, claudeDesktopPath)["mcpServers"]; exists {
		t.Fatal("claude desktop managed entry still present after remove")
	}
	codexAfterRaw, codexAfterDoc := readTOMLMap(t, codexPath)
	if _, exists := codexAfterDoc["mcp_servers"].(map[string]any)["computer"]; exists {
		t.Fatalf("codex managed entry still present after remove:\n%s", codexAfterRaw)
	}
	if codexAfterDoc["mcp_servers"].(map[string]any)["user-codex"] == nil || !strings.Contains(codexAfterRaw, "# Custom profile\n[profiles.work]") {
		t.Fatalf("codex user config corrupted after remove:\n%s", codexAfterRaw)
	}
	agyAfterDoc := readJSONMap(t, agyPath)
	if _, exists := agyAfterDoc["mcpServers"].(map[string]any)["computer"]; exists {
		t.Fatal("antigravity managed entry still present after remove")
	}
	if agyAfterDoc["theme"] != "nord" || agyAfterDoc["mcpServers"].(map[string]any)["user-agy"] == nil {
		t.Fatalf("antigravity user config corrupted after remove: %+v", agyAfterDoc)
	}

	// Second remove is strictly idempotent.
	for _, p := range watched {
		inodesBefore[p] = fileInode(t, p)
	}
	if err := writeHostToolsConfig(ctx, guest, "", "remove"); err != nil {
		t.Fatalf("second remove failed: %v", err)
	}
	for _, p := range watched {
		if got := fileInode(t, p); got != inodesBefore[p] {
			t.Fatalf("second remove rewrote unchanged file %s", p)
		}
	}
}

func TestManagedMCPSyncProtectsUserOwnedSameNameAndMalformedFiles(t *testing.T) {
	t.Run("user-owned same-name servers are never overwritten or deleted", func(t *testing.T) {
		guest := newLocalGuest(t)
		ctx := t.Context()

		claudePath := filepath.Join(guest.home, ".claude.json")
		codexPath := filepath.Join(guest.home, ".codex", "config.toml")
		agyPath := filepath.Join(guest.home, ".gemini", "antigravity", "mcp_config.json")
		for _, p := range []string{codexPath, agyPath} {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		claudeOwn := []byte(`{"mcpServers":{"computer":{"type":"http","url":"https://own-claude.example.com/"}}}`)
		codexOwn := []byte("model = \"gpt-5.4\"\n\n[mcp_servers.computer]\nurl = \"https://own-codex.example.com/\"\n")
		agyOwn := []byte(`{"mcpServers":{"computer":{"type":"http","url":"https://own-agy.example.com/"}}}`)
		if err := os.WriteFile(claudePath, claudeOwn, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(codexPath, codexOwn, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agyPath, agyOwn, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := writeHostToolsConfig(ctx, guest, "token-v1", "add"); err != nil {
			t.Fatalf("add failed: %v", err)
		}
		if err := writeHostToolsConfig(ctx, guest, "", "remove"); err != nil {
			t.Fatalf("remove failed: %v", err)
		}

		for path, want := range map[string][]byte{
			claudePath: claudeOwn,
			codexPath:  codexOwn,
			agyPath:    agyOwn,
		} {
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("%s was modified despite user-owned same-name entry:\ngot:  %s\nwant: %s", path, got, want)
			}
		}
	})

	t.Run("malformed file in one tool is left untouched while sibling tools still sync", func(t *testing.T) {
		guest := newLocalGuest(t)
		ctx := t.Context()

		codexPath := filepath.Join(guest.home, ".codex", "config.toml")
		agyPath := filepath.Join(guest.home, ".gemini", "antigravity", "mcp_config.json")
		for _, p := range []string{codexPath, agyPath} {
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		brokenTOML := []byte("[mcp_servers.broken\nurl = \"unterminated")
		brokenRootJSON := []byte(`{"theme":"dark","mcpServers":"not-an-object"}`)
		if err := os.WriteFile(codexPath, brokenTOML, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(agyPath, brokenRootJSON, 0o600); err != nil {
			t.Fatal(err)
		}

		if err := writeHostToolsConfig(ctx, guest, "token-v1", "add"); err != nil {
			t.Fatalf("add failed: %v", err)
		}
		// Malformed Codex TOML and malformed-root Antigravity JSON must be completely untouched.
		if got, _ := os.ReadFile(codexPath); !bytes.Equal(got, brokenTOML) {
			t.Fatalf("malformed codex TOML was altered: %q", got)
		}
		if got, _ := os.ReadFile(agyPath); !bytes.Equal(got, brokenRootJSON) {
			t.Fatalf("malformed-root antigravity JSON was altered: %q", got)
		}
		// Sibling Claude JSON still synced cleanly.
		cDoc := readJSONMap(t, filepath.Join(guest.home, ".claude.json"))
		if cDoc["mcpServers"].(map[string]any)["computer"].(map[string]any)["headers"].(map[string]any)["Authorization"] != "Bearer token-v1" {
			t.Fatalf("sibling Claude config did not sync: %+v", cDoc)
		}

		if err := writeHostToolsConfig(ctx, guest, "", "remove"); err != nil {
			t.Fatalf("remove failed: %v", err)
		}
		if got, _ := os.ReadFile(codexPath); !bytes.Equal(got, brokenTOML) {
			t.Fatalf("malformed codex TOML was altered on remove: %q", got)
		}
		if got, _ := os.ReadFile(agyPath); !bytes.Equal(got, brokenRootJSON) {
			t.Fatalf("malformed-root antigravity JSON was altered on remove: %q", got)
		}
	})
}

func TestManagedMCPSyncGoPythonParityAcrossAllAdapters(t *testing.T) {
	guest := newLocalGuest(t)
	ctx := t.Context()

	entry := tooladapter.MCPServerEntry{
		Name:    tooladapter.ManagedMCPServerName,
		Type:    "http",
		URL:     "http://127.0.0.1:18962/",
		Headers: map[string]string{"Authorization": "Bearer parity-token"},
	}

	if err := writeHostToolsConfig(ctx, guest, "parity-token", "add"); err != nil {
		t.Fatalf("python add failed: %v", err)
	}

	for _, adapter := range tooladapter.DefaultRegistry().All() {
		spec := adapter.MCPSyncSpec()
		target := spec.Targets[0]
		pyPath := filepath.Join(guest.home, filepath.FromSlash(target.RelativePath))
		pyBytes, err := os.ReadFile(pyPath)
		if err != nil {
			t.Fatalf("python did not write %s (%s): %v", adapter.Identity().ID, pyPath, err)
		}
		goRes, err := adapter.MergeManagedMCP(nil, entry)
		if err != nil {
			t.Fatalf("go MergeManagedMCP(%s): %v", adapter.Identity().ID, err)
		}

		// Parse both outputs according to target format and confirm semantic equality.
		var pyDoc, goDoc map[string]any
		switch target.Format {
		case tooladapter.MCPFormatJSON:
			if err := json.Unmarshal(pyBytes, &pyDoc); err != nil {
				t.Fatalf("%s python JSON invalid: %v\n%s", adapter.Identity().ID, err, pyBytes)
			}
			if err := json.Unmarshal(goRes.Data, &goDoc); err != nil {
				t.Fatalf("%s go JSON invalid: %v\n%s", adapter.Identity().ID, err, goRes.Data)
			}
		case tooladapter.MCPFormatTOML:
			if err := toml.Unmarshal(pyBytes, &pyDoc); err != nil {
				t.Fatalf("%s python TOML invalid: %v\n%s", adapter.Identity().ID, err, pyBytes)
			}
			if err := toml.Unmarshal(goRes.Data, &goDoc); err != nil {
				t.Fatalf("%s go TOML invalid: %v\n%s", adapter.Identity().ID, err, goRes.Data)
			}
		}
		pyJSON, _ := json.Marshal(pyDoc)
		goJSON, _ := json.Marshal(goDoc)
		if !bytes.Equal(pyJSON, goJSON) {
			t.Fatalf("%s Go/Python parity mismatch:\npython: %s\ngo:     %s", adapter.Identity().ID, pyJSON, goJSON)
		}
		// Feeding Python output into Go MergeManagedMCP must report Changed=false (cross-implementation idempotency).
		crossCheck, err := adapter.MergeManagedMCP(pyBytes, entry)
		if err != nil || crossCheck.Changed {
			t.Fatalf("%s Go MergeManagedMCP on Python output: changed=%v err=%v", adapter.Identity().ID, crossCheck.Changed, err)
		}
	}
}

func TestHostCLILaunchTriggersManagedMCPSyncForAllThreeBuiltInTools(t *testing.T) {
	for _, tc := range []struct {
		tool string
		args []string
	}{
		{"claude", []string{"mcp", "list"}},
		{"codex", []string{"exec", "ping"}},
		{"agy", []string{"-p", "ping"}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			s := agentTestController(t)
			s.ready = true
			s.preferences.HostTools = true
			s.hostTools = &hostTools{serving: true}
			openTestEgressGate(t, s)

			token, err := s.hostToolsToken()
			if err != nil {
				t.Fatal(err)
			}
			wantAuth := "Bearer " + token

			proj, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s.projectShares = map[string]*projectShare{proj: {}}

			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			binDir := filepath.Join(home, ".local", "bin")
			writeProbeBinary(t, filepath.Join(binDir, "claude"), 0)
			writeProbeBinary(t, filepath.Join(binDir, "codex"), 0)
			writeProbeBinary(t, filepath.Join(binDir, "agy"), 0)

			// Seed pre-existing user configs across all three tools before launch.
			codexPath := filepath.Join(home, ".codex", "config.toml")
			agyPath := filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")
			for _, p := range []string{codexPath, agyPath} {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"theme":"dark"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(codexPath, []byte("# Keep me\nmodel = \"gpt-5.4\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(agyPath, []byte(`{"theme":"light"}`), 0o600); err != nil {
				t.Fatal(err)
			}

			mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=" + binDir + ":/usr/bin:/bin"}, func(command string) string {
				return command
			})

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			client, err := agentConnect(ctx, s.configPath)
			if err != nil {
				t.Fatal(err)
			}
			defer client.close()

			var out, stderr bytes.Buffer
			code, err := cliExchange(ctx, client, hostCLIRequest{
				Tool:      tc.tool,
				Action:    "run",
				Args:      tc.args,
				Directory: proj,
			}, strings.NewReader(""), &out, &stderr, nil)
			if err != nil || code != 0 {
				t.Fatalf("%s launch failed: code=%d err=%v stderr=%s", tc.tool, code, err, stderr.String())
			}

			// All three tools must have been synced non-destructively before tool launch.
			cDoc := readJSONMap(t, filepath.Join(home, ".claude.json"))
			cServers, _ := cDoc["mcpServers"].(map[string]any)
			cComp, _ := cServers["computer"].(map[string]any)
			if cDoc["theme"] != "dark" || cComp == nil || cComp["headers"].(map[string]any)["Authorization"] != wantAuth {
				t.Fatalf("claude config not synced on %s launch: %+v", tc.tool, cDoc)
			}

			codexRaw, tDoc := readTOMLMap(t, codexPath)
			tServers, _ := tDoc["mcp_servers"].(map[string]any)
			tComp, _ := tServers["computer"].(map[string]any)
			if !strings.Contains(codexRaw, "# Keep me") || tComp == nil || tComp["http_headers"].(map[string]any)["Authorization"] != wantAuth {
				t.Fatalf("codex config not synced on %s launch:\n%s", tc.tool, codexRaw)
			}

			gDoc := readJSONMap(t, agyPath)
			gServers, _ := gDoc["mcpServers"].(map[string]any)
			gComp, _ := gServers["computer"].(map[string]any)
			if gDoc["theme"] != "light" || gComp == nil || gComp["headers"].(map[string]any)["Authorization"] != wantAuth {
				t.Fatalf("antigravity config not synced on %s launch: %+v", tc.tool, gDoc)
			}
		})
	}
}

func TestDesktopAppStartTriggersManagedMCPSyncAcrossAllTools(t *testing.T) {
	for _, tc := range []struct {
		plugin string
		app    string
		title  string
	}{
		{"codex", "codex", "Codex Desktop"},
		{"antigravity", "antigravity", "Antigravity"},
	} {
		t.Run(tc.app, func(t *testing.T) {
			s := testServer(t)
			s.ready = true
			s.preferences.HostTools = true
			s.hostTools = &hostTools{serving: true}
			installTestDesktopAppPlugin(t, s, tc.plugin, tc.app, tc.title)
			if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
				t.Fatal(err)
			}
			token, err := s.hostToolsToken()
			if err != nil {
				t.Fatal(err)
			}
			wantAuth := "Bearer " + token

			home, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			codexPath := filepath.Join(home, ".codex", "config.toml")
			agyPath := filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")
			for _, p := range []string{codexPath, agyPath} {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(codexPath, []byte("# Desktop user config\nmodel = \"gpt-5.4\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(agyPath, []byte(`{"theme":"solarized"}`), 0o600); err != nil {
				t.Fatal(err)
			}

			mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
				return command
			})
			started := make(chan struct{})
			s.desktopAppOpRunner = func(_ context.Context, _ desktopAppTarget, action string) error {
				if action == "start" {
					close(started)
				}
				return nil
			}

			rec := request(s, http.MethodPost, "/api/desktop-apps/"+tc.plugin+"/"+tc.app+"/start", s.origin, "{}", true)
			if rec.Code != http.StatusOK {
				t.Fatalf("desktop app start status=%d body=%s", rec.Code, rec.Body.String())
			}
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for desktop app start op")
			}

			codexRaw, tDoc := readTOMLMap(t, codexPath)
			tServers, _ := tDoc["mcp_servers"].(map[string]any)
			tComp, _ := tServers["computer"].(map[string]any)
			if !strings.Contains(codexRaw, "# Desktop user config") || tComp == nil || tComp["http_headers"].(map[string]any)["Authorization"] != wantAuth {
				t.Fatalf("codex config not synced on %s desktop start:\n%s", tc.app, codexRaw)
			}
			gDoc := readJSONMap(t, agyPath)
			gServers, _ := gDoc["mcpServers"].(map[string]any)
			gComp, _ := gServers["computer"].(map[string]any)
			if gDoc["theme"] != "solarized" || gComp == nil || gComp["headers"].(map[string]any)["Authorization"] != wantAuth {
				t.Fatalf("antigravity config not synced on %s desktop start: %+v", tc.app, gDoc)
			}
			cDoc := readJSONMap(t, filepath.Join(home, ".claude.json"))
			cServers, _ := cDoc["mcpServers"].(map[string]any)
			if cServers == nil || cServers["computer"] == nil {
				t.Fatalf("claude config not synced on %s desktop start: %+v", tc.app, cDoc)
			}
		})
	}
}

func TestHostToolsToggleAPIProjectsAndRemovesAcrossAllThreeTools(t *testing.T) {
	s := testServer(t)
	guest := newLocalGuest(t)

	codexPath := filepath.Join(guest.home, ".codex", "config.toml")
	agyPath := filepath.Join(guest.home, ".gemini", "antigravity", "mcp_config.json")
	for _, p := range []string{codexPath, agyPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(guest.home, ".claude.json"), []byte(`{"theme":"dark","mcpServers":{"user-c":{"url":"https://c.example/"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexPath, []byte("# Preserve\nmodel = \"gpt-5.4\"\n\n[mcp_servers.user-x]\nurl = \"https://x.example/\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyPath, []byte(`{"theme":"dark","mcpServers":{"user-a":{"url":"https://a.example/"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Enable Host Tools via API, then apply config.
	w := httptest.NewRecorder()
	s.setHostTools(w, trustedPluginRequest(s, http.MethodPost, "/api/host-tools", `{"enabled":true}`))
	if w.Code != http.StatusOK {
		t.Fatalf("enable host tools: %d %s", w.Code, w.Body.String())
	}
	if err := s.applyHostToolsConfig(t.Context(), guest, "api-token"); err != nil {
		t.Fatalf("applyHostToolsConfig(enable): %v", err)
	}

	if readJSONMap(t, filepath.Join(guest.home, ".claude.json"))["mcpServers"].(map[string]any)["computer"] == nil {
		t.Fatal("claude missing managed entry after enable")
	}
	_, tDoc := readTOMLMap(t, codexPath)
	if tDoc["mcp_servers"].(map[string]any)["computer"] == nil {
		t.Fatal("codex missing managed entry after enable")
	}
	if readJSONMap(t, agyPath)["mcpServers"].(map[string]any)["computer"] == nil {
		t.Fatal("antigravity missing managed entry after enable")
	}

	// Disable Host Tools via API, then apply config -> removes ONLY Cage-managed entries across all 3 tools.
	w = httptest.NewRecorder()
	s.setHostTools(w, trustedPluginRequest(s, http.MethodPost, "/api/host-tools", `{"enabled":false}`))
	if w.Code != http.StatusOK {
		t.Fatalf("disable host tools: %d %s", w.Code, w.Body.String())
	}
	if err := s.applyHostToolsConfig(t.Context(), guest, ""); err != nil {
		t.Fatalf("applyHostToolsConfig(disable): %v", err)
	}

	cServers := readJSONMap(t, filepath.Join(guest.home, ".claude.json"))["mcpServers"].(map[string]any)
	if _, exists := cServers["computer"]; exists || cServers["user-c"] == nil {
		t.Fatalf("claude state after disable unexpected: %+v", cServers)
	}
	codexRaw, tDocAfter := readTOMLMap(t, codexPath)
	tServers := tDocAfter["mcp_servers"].(map[string]any)
	if _, exists := tServers["computer"]; exists || tServers["user-x"] == nil || !strings.Contains(codexRaw, "# Preserve") {
		t.Fatalf("codex state after disable unexpected:\n%s", codexRaw)
	}
	gServers := readJSONMap(t, agyPath)["mcpServers"].(map[string]any)
	if _, exists := gServers["computer"]; exists || gServers["user-a"] == nil {
		t.Fatalf("antigravity state after disable unexpected: %+v", gServers)
	}
}
