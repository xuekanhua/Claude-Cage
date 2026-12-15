package tooladapter

import (
	"slices"
	"strings"
)

const (
	// ClaudeToolID is the canonical Built-in Tool ID for Claude.
	ClaudeToolID = "claude"
	// ClaudeBrowserURL is the official web fallback / login URL for Claude.
	ClaudeBrowserURL = "https://claude.ai"
	// ManagedMCPServerName is the default managed MCP server name exposed by Host Tools.
	ManagedMCPServerName = "computer"
)

// ClaudeAdapter implements ToolAdapter for Claude Code and Claude Desktop,
// preserving existing multi-account scheduling, multi-instance desktop support,
// CLI argument semantics, OAuth browser routing, and non-destructive MCP sync.
type ClaudeAdapter struct{}

// Claude returns the built-in ToolAdapter for Claude.
func Claude() ToolAdapter { return ClaudeAdapter{} }

func (ClaudeAdapter) Identity() ToolIdentity {
	return ToolIdentity{
		ID:                           ClaudeToolID,
		DisplayName:                  "Claude",
		CLICommand:                   "claude",
		GuestBinary:                  "claude",
		SupportsMultiAccount:         true,
		SupportsMultiInstanceDesktop: true,
	}
}

func (ClaudeAdapter) CLIInstall() CLIInstallSpec {
	return CLIInstallSpec{
		ToolPackage:          "claude",
		LazyInstallOnMissing: false,
		IncludeInToolsUpdate: true,
		AllowedHTTPSHosts:    []string{"registry.npmjs.org", "cdn.npmmirror.com"},
	}
}

func (ClaudeAdapter) DesktopApp() DesktopAppSpec {
	return DesktopAppSpec{
		AppID:                 "claude",
		Title:                 "Claude Desktop",
		BrowserFallbackURL:    ClaudeBrowserURL,
		SourceType:            "apt",
		PackageName:           "claude-desktop",
		Command:               []string{"/usr/bin/claude-desktop"},
		AllowedHTTPSHosts:     []string{"downloads.claude.ai"},
		AllowedURLPrefixes:    []string{"https://downloads.claude.ai/claude-desktop/"},
		SigningKeyFingerprint: "31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE",
		Integrity: IntegrityPolicy{
			RequireStrongHash:      true,
			StrongHashAlgorithms:   []string{"apt-gpg"},
			AllowGCSCRC32CFallback: false,
		},
		Schemes:       []string{"claude"},
		MultiInstance: true,
	}
}

func (ClaudeAdapter) CLIInvocation() CLIInvocationPolicy {
	return CLIInvocationPolicy{
		EgressMode:             EgressWarnOnly,
		AllowCloseOnDisconnect: true,
		ExtraDirFlag:           "--add-dir",
		GuestEnv: map[string]string{
			"BROWSER": "/usr/local/bin/xdg-open",
		},
	}
}

var (
	claudeGlobalCommands = []string{
		"auth", "agents", "attach", "logs", "stop", "kill", "rm",
		"daemon", "install", "update", "upgrade", "setup-token",
	}
	claudeSubcommands = []string{
		"agents", "attach", "auth", "auto-mode", "daemon", "doctor", "gateway",
		"import", "install", "logs", "mcp", "plugin", "plugins", "purge",
		"respawn", "rm", "setup-token", "stop", "kill", "update", "upgrade", "ultrareview",
	}
)

func (ClaudeAdapter) AnalyzeCLIArgs(args []string) CLIArgAnalysis {
	out := CLIArgAnalysis{
		PassThroughArgs: slices.Clone(args),
		StopIndex:       len(args),
	}
	operands := make([]bool, len(args))

	record := func(opt CLIArgOccurrence) {
		out.Options = append(out.Options, opt)
		if opt.ValueIndex >= 0 {
			operands[opt.ValueIndex] = true
			switch opt.Flag {
			case "--add-dir":
				out.ExtraDirs = append(out.ExtraDirs, opt)
			case "--settings", "--mcp-config", "--plugin-dir", "--append-system-prompt-file", "--system-prompt-file":
				out.HostPaths = append(out.HostPaths, opt)
			}
		}
	}

	for i := 0; i < len(args); i++ {
		token := args[i]
		if token == "--" {
			out.StopIndex = i
			break
		}
		if !strings.HasPrefix(token, "-") {
			continue
		}
		key, value, inline := strings.Cut(token, "=")
		n := CLIArgOccurrence{Flag: key, ValueIndex: -1, Inline: inline, Value: value}
		if inline {
			n.ValueIndex = i
		}
		switch key {
		case "--add-dir", "--mcp-config", "--allowedTools", "--allowed-tools",
			"--disallowedTools", "--disallowed-tools", "--tools", "--betas", "--file":
			if inline {
				record(n)
				continue
			} else if i+1 == len(args) || strings.HasPrefix(args[i+1], "-") {
				record(n)
			}
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				n.Inline = false
				n.ValueIndex = i
				n.Value = args[i]
				record(n)
			}
			continue
		case "--resume", "-r", "--from-pr", "--remote-control", "--teleport",
			"--worktree", "-w", "--debug", "-d", "--prompt-suggestions", "--cloud":
			if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				n.ValueIndex = i
				n.Value = args[i]
			}
		case "--model", "--name", "-n", "--permission-mode", "--permission-prompts",
			"--permission-prompt-tool", "--append-system-prompt", "--system-prompt",
			"--append-system-prompt-file", "--system-prompt-file", "--settings",
			"--setting-sources", "--session-id", "--agents", "--agent", "--input-format",
			"--output-format", "--json-schema", "--fallback-model", "--effort",
			"--max-turns", "--max-budget-usd", "--max-thinking-tokens", "--debug-file",
			"--plugin-dir", "--plugin-url", "--allowed-agents", "--sdk-url",
			"--plugin-manifest", "--task-budget", "--autocompact", "--environment",
			"--remote-control-session-name-prefix", "--system-prompt-snapshot":
			if !inline && i+1 < len(args) {
				i++
				n.ValueIndex = i
				n.Value = args[i]
			}
		}
		record(n)
	}

	for i, token := range args[:out.StopIndex] {
		if operands[i] || strings.HasPrefix(token, "-") {
			continue
		}
		if out.Command != "" {
			out.Verb = token
			break
		}
		if token == "" {
			break
		}
		out.Command = token
	}

	_, out.IsInfoOnly = out.Option("--help", "-h", "--version", "-v", "-V")
	_, out.IsPrintMode = out.Option("-p", "--print")
	_, out.Bare = out.Option("--bare")
	out.ResumeValue, out.HasResume = out.Option("--resume", "-r")
	_, out.HasContinue = out.Option("--continue", "-c")
	out.IsGlobal = out.IsInfoOnly || slices.Contains(claudeGlobalCommands, out.Command)
	out.IsSubcommand = slices.Contains(claudeSubcommands, out.Command)
	out.ChangesAuth = out.Command == "auth" && (out.Verb == "login" || out.Verb == "logout")
	return out
}

func (ClaudeAdapter) OAuth() OAuthSpec {
	return OAuthSpec{
		UseIsolatedBrowser:   true,
		BrowserOpener:        "/usr/local/bin/xdg-open",
		BrowserEntryURL:      ClaudeBrowserURL,
		AllowedDomains:       []string{"claude.ai", "console.anthropic.com", "platform.claude.com"},
		CallbackSchemes:      []string{"claude"},
		LocalhostCallback:    true,
		FocusWorkbenchOnAuth: true,
	}
}

func (ClaudeAdapter) MCPSyncSpec() MCPSyncSpec {
	return MCPSyncSpec{
		ManagedServerName: ManagedMCPServerName,
		Targets: []MCPTargetSpec{
			{
				Name:         "claude-code-cli",
				Format:       MCPFormatJSON,
				RelativePath: ".claude.json",
				ProfileGlobs: []string{
					".local/share/workbench/claude-accounts/*/config/.claude.json",
					".local/share/desktop-profiles/*/code/.claude.json",
				},
				Transport: "http",
				RootKey:   "mcpServers",
			},
			{
				Name:         "claude-desktop",
				Format:       MCPFormatJSON,
				RelativePath: ".config/Claude/claude_desktop_config.json",
				ProfileGlobs: []string{
					".local/share/desktop-profiles/*/data/claude_desktop_config.json",
				},
				Transport: "stdio-relay",
				RootKey:   "mcpServers",
			},
		},
	}
}

func (ClaudeAdapter) MergeManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return MergeManagedMCPJSON(existing, "mcpServers", entry)
}

func (ClaudeAdapter) RemoveManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return RemoveManagedMCPJSON(existing, "mcpServers", entry)
}
