package tooladapter

import (
	"slices"
	"strings"
)

const (
	// CodexToolID is the canonical Built-in Tool ID for Codex.
	CodexToolID = "codex"
	// CodexBrowserURL is the official web fallback / login URL for Codex.
	CodexBrowserURL = "https://chatgpt.com/codex"
)

// CodexAdapter implements ToolAdapter for OpenAI Codex CLI and Codex Desktop.
type CodexAdapter struct{}

// Codex returns the built-in ToolAdapter for Codex.
func Codex() ToolAdapter { return CodexAdapter{} }

func (CodexAdapter) Identity() ToolIdentity {
	return ToolIdentity{
		ID:                           CodexToolID,
		DisplayName:                  "Codex",
		CLICommand:                   "codex",
		GuestBinary:                  "codex",
		SupportsMultiAccount:         false,
		SupportsMultiInstanceDesktop: false,
	}
}

func (CodexAdapter) CLIInstall() CLIInstallSpec {
	return CLIInstallSpec{
		ToolPackage:          "codex",
		LazyInstallOnMissing: true,
		IncludeInToolsUpdate: true,
		AllowedHTTPSHosts:    []string{"registry.npmjs.org", "cdn.npmmirror.com"},
	}
}

func (CodexAdapter) DesktopApp() DesktopAppSpec {
	return DesktopAppSpec{
		AppID:              "codex",
		Title:              "Codex Desktop",
		BrowserFallbackURL: CodexBrowserURL,
		SourceType:         "deb",
		PackageName:        "chatgpt",
		Command:            []string{"/usr/bin/chatgpt"},
		Packages:           []string{"git"},
		AllowedHTTPSHosts:  []string{"persistent.oaistatic.com"},
		AllowedURLPrefixes: []string{"https://persistent.oaistatic.com/codex-app-prod/linux/deb/"},
		Integrity: IntegrityPolicy{
			RequireStrongHash:      true,
			StrongHashAlgorithms:   []string{"sha256", "sha512"},
			AllowGCSCRC32CFallback: false,
		},
		Schemes:       []string{"codex", "chatgpt"},
		MultiInstance: false,
	}
}

func (CodexAdapter) CLIInvocation() CLIInvocationPolicy {
	return CLIInvocationPolicy{
		EgressMode:             EgressFailClosed,
		AllowCloseOnDisconnect: false,
		ExtraDirFlag:           "--add-dir",
		GuestEnv: map[string]string{
			"BROWSER": "/usr/local/bin/xdg-open",
		},
	}
}

var (
	codexGlobalCommands = []string{
		"login", "logout", "update", "doctor", "completion", "features", "help",
	}
	codexSubcommands = []string{
		"agents", "exec", "e", "review", "login", "logout", "mcp", "plugin",
		"app-server", "remote-control", "app", "completion", "update", "doctor",
		"sandbox", "debug", "resume", "queue", "archive", "delete",
		"migrate-rollouts", "migrate-nfs-db", "unarchive", "fork",
		"exec-server", "features", "help",
	}
)

func (CodexAdapter) AnalyzeCLIArgs(args []string) CLIArgAnalysis {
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
			case "--add-dir", "-C", "--cd":
				out.ExtraDirs = append(out.ExtraDirs, opt)
			case "-i", "--image", "-o", "--output-last-message", "--output-schema":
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
		case "-i", "--image":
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
		case "--add-dir", "-C", "--cd", "-p", "--profile", "-m", "--model",
			"-s", "--sandbox", "-a", "--ask-for-approval", "-c", "--config",
			"--enable", "--disable", "--env", "--local-provider", "--color",
			"-o", "--output-last-message", "--output-schema", "--base", "--commit":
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

	_, out.IsInfoOnly = out.Option("--help", "-h", "--version", "-V")
	if out.Command == "help" {
		out.IsInfoOnly = true
	}
	// In Codex, -p/--profile selects a configuration profile (NOT print mode).
	// Non-interactive runs use subcommands such as `exec`/`e` or `review`.
	out.IsPrintMode = out.Command == "exec" || out.Command == "e" || out.Command == "review"
	out.IsGlobal = out.IsInfoOnly || slices.Contains(codexGlobalCommands, out.Command)
	out.IsSubcommand = slices.Contains(codexSubcommands, out.Command)
	out.ChangesAuth = out.Command == "login" || out.Command == "logout"
	return out
}

func (CodexAdapter) OAuth() OAuthSpec {
	return OAuthSpec{
		UseIsolatedBrowser:   true,
		BrowserOpener:        "/usr/local/bin/xdg-open",
		BrowserEntryURL:      CodexBrowserURL,
		AllowedDomains:       []string{"auth.openai.com", "chatgpt.com", "platform.openai.com"},
		CallbackSchemes:      []string{"codex", "chatgpt"},
		LocalhostCallback:    true,
		FocusWorkbenchOnAuth: true,
	}
}

func (CodexAdapter) MCPSyncSpec() MCPSyncSpec {
	return MCPSyncSpec{
		ManagedServerName: ManagedMCPServerName,
		Targets: []MCPTargetSpec{
			{
				Name:         "codex-cli",
				Format:       MCPFormatTOML,
				RelativePath: ".codex/config.toml",
				Transport:    "http",
				RootKey:      "mcp_servers",
			},
		},
	}
}

func (CodexAdapter) MergeManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return MergeManagedMCPTOML(existing, "mcp_servers", entry)
}

func (CodexAdapter) RemoveManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return RemoveManagedMCPTOML(existing, "mcp_servers", entry)
}
