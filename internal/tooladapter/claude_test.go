package tooladapter_test

import (
	"encoding/json"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter/contracttest"
)

func TestClaudeAdapterContractBaseline(t *testing.T) {
	reg := tooladapter.DefaultRegistry()
	adapter, ok := reg.ByID("claude")
	if !ok {
		t.Fatal("DefaultRegistry missing claude adapter")
	}
	if byCLI, ok := reg.ByCLICommand("claude"); !ok || byCLI.Identity().ID != "claude" {
		t.Fatalf("DefaultRegistry ByCLICommand(claude) = %v, %v", byCLI, ok)
	}

	userConfig := []byte(`{
  "theme": "dark",
  "numStartups": 7,
  "mcpServers": {
    "user-custom": {
      "type": "http",
      "url": "https://user-mcp.example.com/"
    }
  }
}`)
	userOwnedSameName := []byte(`{
  "theme": "dark",
  "mcpServers": {
    "computer": {
      "type": "http",
      "url": "https://my-own-computer.example.com/"
    }
  }
}`)

	contracttest.Run(t, adapter, contracttest.Fixtures{
		CLICases: []contracttest.CLICase{
			{
				Name:          "print mode short flag",
				Args:          []string{"-p", "summarize repo"},
				WantPrintMode: true,
			},
			{
				Name:          "print mode long flag",
				Args:          []string{"--print", "--output-format", "json"},
				WantPrintMode: true,
			},
			{
				Name:       "global auth login",
				Args:       []string{"auth", "login"},
				WantGlobal: true,
			},
			{
				Name:          "extra dir and settings path",
				Args:          []string{"--settings", "/tmp/s.json", "--add-dir", "../lib", "--add-dir=/tmp/extra"},
				WantExtraDirs: []string{"../lib", "/tmp/extra"},
				WantHostPaths: []string{"/tmp/s.json"},
			},
			{
				Name:          "opaque operand does not grant extra dir",
				Args:          []string{"-p", "--append-system-prompt", "--add-dir", "/tmp/secret"},
				WantPrintMode: true,
			},
		},
		UserConfig: userConfig,
		AssertUserPreserved: func(t *testing.T, data []byte) {
			t.Helper()
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if doc["theme"] != "dark" {
				t.Errorf("theme = %v, want dark", doc["theme"])
			}
			if doc["numStartups"] != float64(7) {
				t.Errorf("numStartups = %v, want 7", doc["numStartups"])
			}
			servers, _ := doc["mcpServers"].(map[string]any)
			custom, _ := servers["user-custom"].(map[string]any)
			if custom["url"] != "https://user-mcp.example.com/" {
				t.Errorf("user-custom server lost: %+v", servers)
			}
		},
		AssertManagedPresent: func(t *testing.T, data []byte, entry tooladapter.MCPServerEntry) {
			t.Helper()
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			servers, _ := doc["mcpServers"].(map[string]any)
			got, _ := servers[entry.Name].(map[string]any)
			if got["type"] != "http" || got["url"] != entry.URL {
				t.Fatalf("managed server = %+v, want url %q", got, entry.URL)
			}
			headers, _ := got["headers"].(map[string]any)
			if headers["Authorization"] != entry.Headers["Authorization"] {
				t.Fatalf("managed headers = %+v, want %+v", headers, entry.Headers)
			}
		},
		AssertManagedAbsent: func(t *testing.T, data []byte, serverName string) {
			t.Helper()
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			servers, _ := doc["mcpServers"].(map[string]any)
			if _, exists := servers[serverName]; exists {
				t.Fatalf("managed server %q still present: %+v", serverName, servers)
			}
		},
		UserOwnedSameNameConfig: userOwnedSameName,
		MalformedConfig:         []byte("{not valid json"),
		MalformedRootKeyConfig:  []byte(`{"theme":"dark","mcpServers":"not-an-object"}`),
	})
}

func TestIntegrityPolicyRestrictsCRC32CFallbackToAntigravityOnly(t *testing.T) {
	codexWithCRC := tooladapter.DesktopAppSpec{
		SourceType: "deb",
		Integrity: tooladapter.IntegrityPolicy{
			RequireStrongHash:        true,
			StrongHashAlgorithms:     []string{"sha256"},
			AllowGCSCRC32CFallback:   true,
			GCSCRC32CAllowedPrefixes: []string{"https://storage.googleapis.com/antigravity/"},
		},
	}
	if err := contracttest.ValidateIntegrityPolicy("codex", codexWithCRC); err == nil {
		t.Fatal("ValidateIntegrityPolicy allowed crc32c fallback for codex")
	}

	antigravityPinned := tooladapter.DesktopAppSpec{
		SourceType: "archive",
		Integrity: tooladapter.IntegrityPolicy{
			RequireStrongHash:        true,
			StrongHashAlgorithms:     []string{"sha512", "sha256"},
			AllowGCSCRC32CFallback:   true,
			GCSCRC32CAllowedArches:   []string{"arm64"},
			GCSCRC32CAllowedPrefixes: []string{"https://storage.googleapis.com/antigravity-releases/"},
		},
	}
	if err := contracttest.ValidateIntegrityPolicy("antigravity", antigravityPinned); err != nil {
		t.Fatalf("ValidateIntegrityPolicy rejected valid antigravity policy: %v", err)
	}

	antigravityAMD64 := tooladapter.DesktopAppSpec{
		SourceType: "archive",
		Integrity: tooladapter.IntegrityPolicy{
			RequireStrongHash:        true,
			StrongHashAlgorithms:     []string{"sha512", "sha256"},
			AllowGCSCRC32CFallback:   true,
			GCSCRC32CAllowedArches:   []string{"arm64", "amd64"},
			GCSCRC32CAllowedPrefixes: []string{"https://storage.googleapis.com/antigravity-releases/"},
		},
	}
	if err := contracttest.ValidateIntegrityPolicy("antigravity", antigravityAMD64); err == nil {
		t.Fatal("ValidateIntegrityPolicy allowed crc32c fallback on amd64")
	}

	antigravityUnpinned := tooladapter.DesktopAppSpec{
		SourceType: "archive",
		Integrity: tooladapter.IntegrityPolicy{
			RequireStrongHash:        true,
			StrongHashAlgorithms:     []string{"sha512"},
			AllowGCSCRC32CFallback:   true,
			GCSCRC32CAllowedArches:   []string{"arm64"},
			GCSCRC32CAllowedPrefixes: []string{"https://storage.googleapis.com/"},
		},
	}
	if err := contracttest.ValidateIntegrityPolicy("antigravity", antigravityUnpinned); err == nil {
		t.Fatal("ValidateIntegrityPolicy allowed unpinned storage.googleapis.com root prefix")
	}
}

func TestClaudeAdapterStdioRelayMCPSyncIsIdempotentAndNonDestructive(t *testing.T) {
	adapter := tooladapter.Claude()
	relayEntry := tooladapter.MCPServerEntry{
		Name:    "computer",
		Type:    "stdio",
		Command: "/usr/bin/python3",
		Args:    []string{"/home/cage/.local/share/mcp-relay/relay.py", "/home/cage/.config/mcp-relay/computer.json"},
	}
	// Compact single-line JSON already containing the exact managed stdio relay entry.
	alreadyConfigured := []byte(`{"mcpServers":{"computer":{"args":["/home/cage/.local/share/mcp-relay/relay.py","/home/cage/.config/mcp-relay/computer.json"],"command":"/usr/bin/python3"},"custom":{"command":"node","args":["server.js"]}}}`)

	res, err := adapter.MergeManagedMCP(alreadyConfigured, relayEntry)
	if err != nil {
		t.Fatalf("MergeManagedMCP(stdio existing): %v", err)
	}
	if res.Changed {
		t.Fatalf("MergeManagedMCP rewrote already-identical stdio entry: %s", res.Data)
	}

	// Removing should drop only the managed stdio entry and preserve custom.
	removed, err := adapter.RemoveManagedMCP(alreadyConfigured, relayEntry)
	if err != nil {
		t.Fatalf("RemoveManagedMCP(stdio): %v", err)
	}
	if !removed.Changed {
		t.Fatal("RemoveManagedMCP(stdio): Changed=false, want true")
	}
	var doc map[string]any
	if err := json.Unmarshal(removed.Data, &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	servers, _ := doc["mcpServers"].(map[string]any)
	if _, exists := servers["computer"]; exists {
		t.Fatalf("managed stdio entry was not removed: %+v", servers)
	}
	if _, exists := servers["custom"]; !exists {
		t.Fatalf("user custom stdio entry was lost: %+v", servers)
	}
}

func TestClaudeAdapterCLIAnalysisEdgeCases(t *testing.T) {
	adapter := tooladapter.Claude()

	// Multiple --add-dir values, resume value, continue flag, bare flag.
	got := adapter.AnalyzeCLIArgs([]string{"--add-dir", "/dir/a", "/dir/b", "-r", "sess-123", "-c", "--bare", "--", "auth", "login"})
	if !got.HasResume || got.ResumeValue != "sess-123" || !got.HasContinue || !got.Bare {
		t.Fatalf("unexpected flags: %+v", got)
	}
	if got.ChangesAuth || got.IsGlobal || got.StopIndex != 7 {
		t.Fatalf("flags after '--' leaked into classification: %+v", got)
	}
	if len(got.ExtraDirs) != 2 || got.ExtraDirs[0].Value != "/dir/a" || got.ExtraDirs[1].Value != "/dir/b" {
		t.Fatalf("ExtraDirs = %+v", got.ExtraDirs)
	}

	// Auth logout and subcommand recognition.
	logout := adapter.AnalyzeCLIArgs([]string{"auth", "logout"})
	if !logout.ChangesAuth || !logout.IsGlobal || !logout.IsSubcommand || logout.Command != "auth" || logout.Verb != "logout" {
		t.Fatalf("auth logout: %+v", logout)
	}
	mcpCmd := adapter.AnalyzeCLIArgs([]string{"mcp", "list"})
	if !mcpCmd.IsSubcommand || mcpCmd.IsGlobal || mcpCmd.ChangesAuth {
		t.Fatalf("mcp list: %+v", mcpCmd)
	}
}

