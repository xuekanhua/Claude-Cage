package tooladapter_test

import (
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

type stubAdapter struct {
	id         tooladapter.ToolIdentity
	install    tooladapter.CLIInstallSpec
	desktop    tooladapter.DesktopAppSpec
	invocation tooladapter.CLIInvocationPolicy
	oauth      tooladapter.OAuthSpec
	mcpSpec    tooladapter.MCPSyncSpec
}

func (s stubAdapter) Identity() tooladapter.ToolIdentity           { return s.id }
func (s stubAdapter) CLIInstall() tooladapter.CLIInstallSpec       { return s.install }
func (s stubAdapter) DesktopApp() tooladapter.DesktopAppSpec       { return s.desktop }
func (s stubAdapter) CLIInvocation() tooladapter.CLIInvocationPolicy { return s.invocation }
func (s stubAdapter) AnalyzeCLIArgs(args []string) tooladapter.CLIArgAnalysis {
	return tooladapter.CLIArgAnalysis{PassThroughArgs: append([]string(nil), args...)}
}
func (s stubAdapter) OAuth() tooladapter.OAuthSpec         { return s.oauth }
func (s stubAdapter) MCPSyncSpec() tooladapter.MCPSyncSpec { return s.mcpSpec }
func (s stubAdapter) MergeManagedMCP(existing []byte, _ tooladapter.MCPServerEntry) (tooladapter.MCPSyncResult, error) {
	return tooladapter.MCPSyncResult{Data: existing}, nil
}
func (s stubAdapter) RemoveManagedMCP(existing []byte, _ tooladapter.MCPServerEntry) (tooladapter.MCPSyncResult, error) {
	return tooladapter.MCPSyncResult{Data: existing}, nil
}

func TestRegistryResolvesByIDAndCLICommandAndRejectsConflicts(t *testing.T) {
	first := stubAdapter{id: tooladapter.ToolIdentity{ID: "claude", DisplayName: "Claude", CLICommand: "claude", GuestBinary: "claude"}}
	second := stubAdapter{id: tooladapter.ToolIdentity{ID: "antigravity", DisplayName: "Antigravity", CLICommand: "agy", GuestBinary: "agy"}}

	reg, err := tooladapter.NewRegistry(first, second)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	if got, ok := reg.ByID("claude"); !ok || got.Identity().ID != "claude" {
		t.Fatalf("ByID(claude) = %v, %v", got, ok)
	}
	if got, ok := reg.ByCLICommand("agy"); !ok || got.Identity().ID != "antigravity" {
		t.Fatalf("ByCLICommand(agy) = %v, %v", got, ok)
	}
	if got, ok := reg.Resolve("agy"); !ok || got.Identity().ID != "antigravity" {
		t.Fatalf("Resolve(agy) = %v, %v", got, ok)
	}
	if got, ok := reg.Resolve("antigravity"); !ok || got.Identity().ID != "antigravity" {
		t.Fatalf("Resolve(antigravity) = %v, %v", got, ok)
	}
	if _, ok := reg.Resolve("unknown"); ok {
		t.Fatal("Resolve(unknown) unexpectedly succeeded")
	}

	all := reg.All()
	if len(all) != 2 || all[0].Identity().ID != "claude" || all[1].Identity().ID != "antigravity" {
		t.Fatalf("All() order = %+v", all)
	}

	cmds := reg.ReservedCLICommands()
	if len(cmds) != 2 || cmds[0] != "claude" || cmds[1] != "agy" {
		t.Fatalf("ReservedCLICommands() = %q", cmds)
	}

	// Duplicate ID must be rejected.
	if err := reg.Register(stubAdapter{id: tooladapter.ToolIdentity{ID: "claude", DisplayName: "Dup", CLICommand: "other", GuestBinary: "other"}}); err == nil {
		t.Fatal("Register accepted duplicate ID")
	}
	// Duplicate CLI command (including case-insensitive variant) must be rejected.
	if err := reg.Register(stubAdapter{id: tooladapter.ToolIdentity{ID: "other", DisplayName: "Other", CLICommand: "AGY", GuestBinary: "other"}}); err == nil {
		t.Fatal("Register accepted duplicate CLI command")
	}
	// Nil or empty ID/command must be rejected.
	if err := reg.Register(nil); err == nil {
		t.Fatal("Register accepted nil adapter")
	}
	if err := reg.Register(stubAdapter{id: tooladapter.ToolIdentity{ID: "", CLICommand: "x"}}); err == nil {
		t.Fatal("Register accepted empty ID")
	}
	if err := reg.Register(stubAdapter{id: tooladapter.ToolIdentity{ID: "x", CLICommand: ""}}); err == nil {
		t.Fatal("Register accepted empty CLI command")
	}
}

func TestDefaultRegistryRegistersClaudeCodexAndAntigravity(t *testing.T) {
	reg := tooladapter.DefaultRegistry()
	cmds := reg.ReservedCLICommands()
	if len(cmds) != 3 || cmds[0] != "claude" || cmds[1] != "codex" || cmds[2] != "agy" {
		t.Fatalf("DefaultRegistry().ReservedCLICommands() = %q, want [claude codex agy]", cmds)
	}
	for _, tc := range []struct {
		lookup string
		wantID string
		wantCLI string
	}{
		{"claude", "claude", "claude"},
		{"codex", "codex", "codex"},
		{"antigravity", "antigravity", "agy"},
		{"agy", "antigravity", "agy"},
	} {
		a, ok := reg.Resolve(tc.lookup)
		if !ok || a.Identity().ID != tc.wantID || a.Identity().CLICommand != tc.wantCLI {
			t.Fatalf("DefaultRegistry().Resolve(%q) = %+v, %v; want id=%q cli=%q", tc.lookup, a, ok, tc.wantID, tc.wantCLI)
		}
	}
}

func TestDefaultRegistryManagedMCPTargetsCoversAllBuiltInTools(t *testing.T) {
	targets := tooladapter.DefaultRegistry().ManagedMCPTargets()
	if len(targets) != 4 {
		t.Fatalf("ManagedMCPTargets len = %d, want 4: %+v", len(targets), targets)
	}
	want := []struct {
		toolID       string
		serverName   string
		name         string
		format       tooladapter.MCPConfigFormat
		relativePath string
		transport    string
		rootKey      string
	}{
		{"claude", "computer", "claude-code-cli", tooladapter.MCPFormatJSON, ".claude.json", "http", "mcpServers"},
		{"claude", "computer", "claude-desktop", tooladapter.MCPFormatJSON, ".config/Claude/claude_desktop_config.json", "stdio-relay", "mcpServers"},
		{"codex", "computer", "codex-cli", tooladapter.MCPFormatTOML, ".codex/config.toml", "http", "mcp_servers"},
		{"antigravity", "computer", "antigravity-cli", tooladapter.MCPFormatJSON, ".gemini/antigravity/mcp_config.json", "http", "mcpServers"},
	}
	for i, w := range want {
		got := targets[i]
		if got.ToolID != w.toolID || got.ServerName != w.serverName || got.Name != w.name ||
			got.Format != w.format || got.RelativePath != w.relativePath ||
			got.Transport != w.transport || got.RootKey != w.rootKey {
			t.Errorf("targets[%d] = %+v, want %+v", i, got, w)
		}
	}
	if len(targets[0].ProfileGlobs) != 2 || len(targets[1].ProfileGlobs) != 1 {
		t.Errorf("Claude profile globs not preserved: cli=%v desktop=%v", targets[0].ProfileGlobs, targets[1].ProfileGlobs)
	}
}
