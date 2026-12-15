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
		MalformedRootKeyConfig:  []byte("model = \"gpt-5.4\"\nmcp_servers = \"not-a-table\"\n"),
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

func TestCodexAdapterTOMLPreservesCommentsMultilineStringsAndInlineTables(t *testing.T) {
	adapter := tooladapter.Codex()
	entryV1 := tooladapter.MCPServerEntry{
		Name:    "computer",
		Type:    "http",
		URL:     "http://127.0.0.1:18962/",
		Headers: map[string]string{"Authorization": "Bearer v1"},
	}
	entryV2 := tooladapter.MCPServerEntry{
		Name:    "computer",
		Type:    "http",
		URL:     "http://127.0.0.1:18962/",
		Headers: map[string]string{"Authorization": "Bearer v2"},
	}

	// 1. Comment before a following section and multiline string containing a fake header survive update & remove.
	withFollowingSection := []byte(`# Top comment
model = "gpt-5.4"
developer_instructions = """
Do not confuse literal text with a section:
[mcp_servers.computer]
url = "http://127.0.0.1:18962/"
"""

[mcp_servers.computer]
url = "http://127.0.0.1:18962/"

[mcp_servers.computer.http_headers]
Authorization = "Bearer v1"

# Work profile comment
[profiles.work]
model = "o3"

[[projects]]
path = "/workspace/app"
`)
	rotated, err := adapter.MergeManagedMCP(withFollowingSection, entryV2)
	if err != nil || !rotated.Changed {
		t.Fatalf("MergeManagedMCP(rotate): changed=%v err=%v", rotated.Changed, err)
	}
	if !strings.Contains(string(rotated.Data), "# Work profile comment\n[profiles.work]") {
		t.Fatalf("comment before [profiles.work] was lost:\n%s", rotated.Data)
	}
	if !strings.Contains(string(rotated.Data), "Do not confuse literal text with a section:\n[mcp_servers.computer]\nurl = \"http://127.0.0.1:18962/\"") {
		t.Fatalf("multiline string was corrupted:\n%s", rotated.Data)
	}
	var doc map[string]any
	if err := toml.Unmarshal(rotated.Data, &doc); err != nil {
		t.Fatalf("rotated TOML invalid: %v\n%s", err, rotated.Data)
	}
	removed, err := adapter.RemoveManagedMCP(rotated.Data, entryV2)
	if err != nil || !removed.Changed {
		t.Fatalf("RemoveManagedMCP: changed=%v err=%v", removed.Changed, err)
	}
	if !strings.Contains(string(removed.Data), "# Work profile comment\n[profiles.work]") {
		t.Fatalf("comment before [profiles.work] was lost after removal:\n%s", removed.Data)
	}
	if !strings.Contains(string(removed.Data), "Do not confuse literal text with a section:") {
		t.Fatalf("multiline string lost after removal:\n%s", removed.Data)
	}

	// 2. Cage-owned inline table under [mcp_servers] is cleanly replaced on rotation and removed on unconfigure.
	inlineOwned := []byte(`[mcp_servers]
other = { url = "https://other.example.com/" }
computer = { url = "http://127.0.0.1:18962/", http_headers = { Authorization = "Bearer v1" } }
`)
	inlineRotated, err := adapter.MergeManagedMCP(inlineOwned, entryV2)
	if err != nil || !inlineRotated.Changed {
		t.Fatalf("MergeManagedMCP(inline owned): changed=%v err=%v", inlineRotated.Changed, err)
	}
	var inlineDoc map[string]any
	if err := toml.Unmarshal(inlineRotated.Data, &inlineDoc); err != nil {
		t.Fatalf("inline rotated TOML invalid: %v\n%s", err, inlineRotated.Data)
	}
	servers, _ := inlineDoc["mcp_servers"].(map[string]any)
	other, _ := servers["other"].(map[string]any)
	comp, _ := servers["computer"].(map[string]any)
	headers, _ := comp["http_headers"].(map[string]any)
	if other["url"] != "https://other.example.com/" || headers["Authorization"] != "Bearer v2" {
		t.Fatalf("inline rotation mismatch: %+v\n%s", servers, inlineRotated.Data)
	}

	inlineRemoved, err := adapter.RemoveManagedMCP(inlineOwned, entryV1)
	if err != nil || !inlineRemoved.Changed {
		t.Fatalf("RemoveManagedMCP(inline owned): changed=%v err=%v", inlineRemoved.Changed, err)
	}
	var afterRemove map[string]any
	if err := toml.Unmarshal(inlineRemoved.Data, &afterRemove); err != nil {
		t.Fatalf("inline removed TOML invalid: %v\n%s", err, inlineRemoved.Data)
	}
	remServers, _ := afterRemove["mcp_servers"].(map[string]any)
	if _, exists := remServers["computer"]; exists {
		t.Fatalf("inline computer entry was not removed:\n%s", inlineRemoved.Data)
	}
	remOther, _ := remServers["other"].(map[string]any)
	if remOther["url"] != "https://other.example.com/" {
		t.Fatalf("user other inline entry lost:\n%s", inlineRemoved.Data)
	}
}
