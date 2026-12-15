package tooladapter_test

import (
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter/contracttest"
	toml "github.com/pelletier/go-toml/v2"
)

func TestCodexAdapterContract(t *testing.T) {
	adapter := tooladapter.Codex()
	id := adapter.Identity()
	if id.ID != "codex" || id.CLICommand != "codex" || id.GuestBinary != "codex" {
		t.Fatalf("unexpected Codex identity: %+v", id)
	}
	if id.SupportsMultiAccount || id.SupportsMultiInstanceDesktop {
		t.Fatalf("Codex must start single-account/single-instance: %+v", id)
	}
	if !adapter.CLIInstall().LazyInstallOnMissing {
		t.Fatal("Codex CLI must enable LazyInstallOnMissing")
	}
	if adapter.CLIInvocation().EgressMode != tooladapter.EgressFailClosed {
		t.Fatalf("Codex EgressMode = %q, want fail-closed", adapter.CLIInvocation().EgressMode)
	}
	if adapter.CLIInvocation().AllowCloseOnDisconnect {
		t.Fatal("Codex CLI must keep strict 100% argument pass-through (AllowCloseOnDisconnect=false)")
	}

	userConfig := []byte(`# User Codex configuration
model = "gpt-5.4"
approval_policy = "on-request"

[mcp_servers.user-custom]
url = "https://user-mcp.example.com/"
`)
	userOwnedSameName := []byte(`model = "gpt-5.4"

[mcp_servers.computer]
url = "https://my-own-computer.example.com/"
`)

	parseTOML := func(t *testing.T, data []byte) map[string]any {
		t.Helper()
		var doc map[string]any
		if err := toml.Unmarshal(data, &doc); err != nil {
			t.Fatalf("toml.Unmarshal: %v\ndata:\n%s", err, string(data))
		}
		return doc
	}

	contracttest.Run(t, adapter, contracttest.Fixtures{
		CLICases: []contracttest.CLICase{
			{
				Name:          "short -p is profile selector, NOT print mode",
				Args:          []string{"-p", "work", "explain main.go"},
				WantPrintMode: false,
			},
			{
				Name:          "long --profile is profile selector, NOT print mode",
				Args:          []string{"--profile=fast", "--model", "o3"},
				WantPrintMode: false,
			},
			{
				Name:          "exec subcommand is non-interactive print mode",
				Args:          []string{"exec", "--profile", "ci", "summarize repo"},
				WantPrintMode: true,
			},
			{
				Name:          "short alias e is non-interactive print mode",
				Args:          []string{"e", "check tests"},
				WantPrintMode: true,
			},
			{
				Name:          "review subcommand is non-interactive print mode",
				Args:          []string{"review", "--base", "main"},
				WantPrintMode: true,
			},
			{
				Name:       "global login subcommand",
				Args:       []string{"login"},
				WantGlobal: true,
			},
			{
				Name:          "add-dir and -C/--cd directories plus -i image host path",
				Args:          []string{"-C", "../other-repo", "--add-dir", "../shared-lib", "--add-dir=/tmp/extra", "-i", "/tmp/shot.png"},
				WantExtraDirs: []string{"../other-repo", "../shared-lib", "/tmp/extra"},
				WantHostPaths: []string{"/tmp/shot.png"},
			},
			{
				Name:          "flag value matching --add-dir does not grant extra dir",
				Args:          []string{"-p", "--add-dir", "/tmp/secret"},
				WantPrintMode: false,
			},
		},
		UserConfig: userConfig,
		AssertUserPreserved: func(t *testing.T, data []byte) {
			t.Helper()
			doc := parseTOML(t, data)
			if doc["model"] != "gpt-5.4" {
				t.Errorf("model = %v, want gpt-5.4", doc["model"])
			}
			if doc["approval_policy"] != "on-request" {
				t.Errorf("approval_policy = %v, want on-request", doc["approval_policy"])
			}
			servers, _ := doc["mcp_servers"].(map[string]any)
			custom, _ := servers["user-custom"].(map[string]any)
			if custom["url"] != "https://user-mcp.example.com/" {
				t.Errorf("user-custom server lost: %+v", servers)
			}
			if !strings.Contains(string(data), "# User Codex configuration") {
				t.Errorf("user comment was dropped from TOML:\n%s", string(data))
			}
		},
		AssertManagedPresent: func(t *testing.T, data []byte, entry tooladapter.MCPServerEntry) {
			t.Helper()
			doc := parseTOML(t, data)
			servers, _ := doc["mcp_servers"].(map[string]any)
			got, _ := servers[entry.Name].(map[string]any)
			if got["url"] != entry.URL {
				t.Fatalf("managed server = %+v, want url %q", got, entry.URL)
			}
			headers, _ := got["http_headers"].(map[string]any)
			if headers["Authorization"] != entry.Headers["Authorization"] {
				t.Fatalf("managed http_headers = %+v, want %+v", headers, entry.Headers)
			}
		},
		AssertManagedAbsent: func(t *testing.T, data []byte, serverName string) {
			t.Helper()
			doc := parseTOML(t, data)
			servers, _ := doc["mcp_servers"].(map[string]any)
			if _, exists := servers[serverName]; exists {
				t.Fatalf("managed server %q still present: %+v", serverName, servers)
			}
		},
		UserOwnedSameNameConfig: userOwnedSameName,
		MalformedConfig:         []byte("[mcp_servers.broken\nurl = \"unterminated"),
	})
}

func TestCodexAdapterCLIAnalysisEdgeCases(t *testing.T) {
	adapter := tooladapter.Codex()

	got := adapter.AnalyzeCLIArgs([]string{"-p", "work", "-C", "/repo", "--add-dir", "/extra", "--", "login", "--help"})
	if got.IsInfoOnly || got.IsGlobal || got.IsPrintMode || got.ChangesAuth {
		t.Fatalf("flags after '--' leaked into classification: %+v", got)
	}
	if got.StopIndex != 6 {
		t.Fatalf("StopIndex = %d, want 6", got.StopIndex)
	}
	if prof, ok := got.Option("-p", "--profile"); !ok || prof != "work" {
		t.Fatalf("Option(-p/--profile) = %q, %v; want work, true", prof, ok)
	}
	if len(got.ExtraDirs) != 2 || got.ExtraDirs[0].Value != "/repo" || got.ExtraDirs[1].Value != "/extra" {
		t.Fatalf("ExtraDirs = %+v", got.ExtraDirs)
	}

	login := adapter.AnalyzeCLIArgs([]string{"login"})
	if !login.ChangesAuth || !login.IsGlobal || !login.IsSubcommand || login.Command != "login" {
		t.Fatalf("codex login analysis = %+v", login)
	}
	logout := adapter.AnalyzeCLIArgs([]string{"logout"})
	if !logout.ChangesAuth || !logout.IsGlobal || !logout.IsSubcommand {
		t.Fatalf("codex logout analysis = %+v", logout)
	}
}
