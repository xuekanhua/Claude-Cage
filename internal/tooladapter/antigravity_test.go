package tooladapter_test

import (
	"encoding/json"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter/contracttest"
)

func TestAntigravityAdapterContract(t *testing.T) {
	adapter := tooladapter.Antigravity()
	id := adapter.Identity()
	if id.ID != "antigravity" || id.CLICommand != "agy" || id.GuestBinary != "agy" {
		t.Fatalf("unexpected Antigravity identity: %+v", id)
	}
	if id.SupportsMultiAccount || id.SupportsMultiInstanceDesktop {
		t.Fatalf("Antigravity must start single-account/single-instance: %+v", id)
	}
	if !adapter.CLIInstall().LazyInstallOnMissing {
		t.Fatal("Antigravity CLI must enable LazyInstallOnMissing")
	}
	if adapter.CLIInvocation().EgressMode != tooladapter.EgressFailClosed {
		t.Fatalf("Antigravity EgressMode = %q, want fail-closed", adapter.CLIInvocation().EgressMode)
	}
	if adapter.CLIInvocation().AllowCloseOnDisconnect {
		t.Fatal("Antigravity CLI must keep strict 100% argument pass-through (AllowCloseOnDisconnect=false)")
	}
	if !adapter.DesktopApp().Integrity.AllowGCSCRC32CFallback {
		t.Fatal("Antigravity desktop app must declare pinned GCS crc32c fallback for ARM64")
	}

	userConfig := []byte(`{
  "theme": "dark",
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
				Name:          "prompt alias print mode",
				Args:          []string{"--prompt", "explain tests"},
				WantPrintMode: true,
			},
			{
				Name:       "global login subcommand",
				Args:       []string{"login"},
				WantGlobal: true,
			},
			{
				Name:          "extra dir and settings path",
				Args:          []string{"--settings", "/tmp/agy.json", "--add-dir", "../lib", "--add-dir=/tmp/extra", "--json-schema", "/tmp/schema.json"},
				WantExtraDirs: []string{"../lib", "/tmp/extra"},
				WantHostPaths: []string{"/tmp/agy.json", "/tmp/schema.json"},
			},
			{
				Name:          "opaque operand does not grant extra dir",
				Args:          []string{"-p", "--model", "--add-dir", "/tmp/secret"},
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
		MalformedRootKeyConfig:  []byte(`{"theme":"dark","mcpServers":["not-an-object"]}`),
	})
}

func TestAntigravityAdapterCLIAnalysisEdgeCases(t *testing.T) {
	adapter := tooladapter.Antigravity()

	got := adapter.AnalyzeCLIArgs([]string{"--add-dir", "/dir/a", "-r", "conv-42", "-c", "--", "login", "--help"})
	if !got.HasResume || got.ResumeValue != "conv-42" || !got.HasContinue {
		t.Fatalf("unexpected resume/continue flags: %+v", got)
	}
	if got.ChangesAuth || got.IsGlobal || got.IsInfoOnly || got.StopIndex != 5 {
		t.Fatalf("flags after '--' leaked into classification: %+v", got)
	}
	if len(got.ExtraDirs) != 1 || got.ExtraDirs[0].Value != "/dir/a" {
		t.Fatalf("ExtraDirs = %+v", got.ExtraDirs)
	}

	login := adapter.AnalyzeCLIArgs([]string{"login"})
	if !login.ChangesAuth || !login.IsGlobal || !login.IsSubcommand || login.Command != "login" {
		t.Fatalf("agy login analysis = %+v", login)
	}
	logout := adapter.AnalyzeCLIArgs([]string{"logout"})
	if !logout.ChangesAuth || !logout.IsGlobal || !logout.IsSubcommand {
		t.Fatalf("agy logout analysis = %+v", logout)
	}

	// Print/prompt values matching subcommand names must NOT be classified as subcommands
	// (would otherwise bypass fail-closed egress checks or skip cwd mounting).
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"short -p help", []string{"-p", "help"}},
		{"short -p login", []string{"-p", "login"}},
		{"long --prompt help", []string{"--prompt", "help"}},
		{"long --print with flags before help prompt", []string{"--print", "--output-format", "json", "help"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := adapter.AnalyzeCLIArgs(tc.args)
			if !res.IsPrintMode {
				t.Errorf("%q: IsPrintMode = false, want true", tc.args)
			}
			if res.Command != "" {
				t.Errorf("%q: Command = %q, want empty", tc.args, res.Command)
			}
			if res.IsInfoOnly || res.IsGlobal || res.ChangesAuth || res.IsSubcommand {
				t.Errorf("%q: prompt misclassified as command: %+v", tc.args, res)
			}
		})
	}
}
