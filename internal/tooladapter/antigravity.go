package tooladapter

import (
	"slices"
	"strings"
)

const (
	// AntigravityToolID is the canonical Built-in Tool ID for Antigravity.
	AntigravityToolID = "antigravity"
	// AntigravityBrowserURL is the official web fallback / login URL for Antigravity.
	AntigravityBrowserURL = "https://antigravity.google"
)

// AntigravityAdapter implements ToolAdapter for Google Antigravity CLI (`agy`)
// and the Antigravity Guest Desktop App.
type AntigravityAdapter struct{}

// Antigravity returns the built-in ToolAdapter for Antigravity.
func Antigravity() ToolAdapter { return AntigravityAdapter{} }

func (AntigravityAdapter) Identity() ToolIdentity {
	return ToolIdentity{
		ID:                           AntigravityToolID,
		DisplayName:                  "Antigravity",
		CLICommand:                   "agy",
		GuestBinary:                  "agy",
		SupportsMultiAccount:         false,
		SupportsMultiInstanceDesktop: false,
	}
}

func (AntigravityAdapter) CLIInstall() CLIInstallSpec {
	return CLIInstallSpec{
		ToolPackage:          "agy",
		LazyInstallOnMissing: true,
		IncludeInToolsUpdate: true,
		AllowedHTTPSHosts: []string{
			"antigravity-cli-auto-updater-974169037036.us-central1.run.app",
			"storage.googleapis.com",
		},
	}
}

func (AntigravityAdapter) DesktopApp() DesktopAppSpec {
	return DesktopAppSpec{
		AppID:              "antigravity",
		Title:              "Antigravity",
		BrowserFallbackURL: AntigravityBrowserURL,
		SourceType:  "archive",
		PackageName: "antigravity",
		Command:     []string{"antigravity"},
		Packages: []string{
			"libnss3",
			"libgtk-3-0t64",
			"libgbm1",
			"libasound2t64",
			"libatk-bridge2.0-0t64",
			"libcups2t64",
			"libxss1",
			"libxtst6",
			"libsecret-1-0",
			"libnotify4",
			"libxshmfence1",
			"libdrm2",
			"libxkbfile1",
			"git",
		},
		AllowedHTTPSHosts: []string{
			"antigravity-hub-auto-updater-974169037036.us-central1.run.app",
			"storage.googleapis.com",
		},
		AllowedURLPrefixes: []string{
			"https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/",
			"https://storage.googleapis.com/antigravity-public/antigravity-hub/",
		},
		Integrity: IntegrityPolicy{
			RequireStrongHash:        true,
			StrongHashAlgorithms:     []string{"sha512", "sha256"},
			AllowGCSCRC32CFallback:   true,
			GCSCRC32CAllowedArches:   []string{"arm64"},
			GCSCRC32CAllowedPrefixes: []string{"https://storage.googleapis.com/antigravity-public/antigravity-hub/"},
		},
		Schemes:       []string{"antigravity"},
		MultiInstance: false,
	}
}

func (AntigravityAdapter) CLIInvocation() CLIInvocationPolicy {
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
	antigravityGlobalCommands = []string{
		"login", "logout", "update", "install", "models", "usage", "changelog", "help",
	}
	antigravitySubcommands = []string{
		"acp", "agent", "agents", "changelog", "conversations", "help", "install",
		"login", "logout", "mcp", "mic-serve", "models", "plugin", "plugins",
		"remote-control", "update", "usage",
	}
)

func (AntigravityAdapter) AnalyzeCLIArgs(args []string) CLIArgAnalysis {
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
			case "--settings", "--json-schema", "--log-file":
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
		case "-p", "--prompt":
			if !inline && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				n.ValueIndex = i
				n.Value = args[i]
			}
		case "--add-dir", "--agent", "--conversation", "-r", "--resume",
			"--effort", "-i", "--prompt-interactive", "--input-format",
			"--json-schema", "--log-file", "--mode", "--model",
			"--output-format", "--print-timeout", "--project", "--settings", "--profile":
			if !inline && i+1 < len(args) {
				i++
				n.ValueIndex = i
				n.Value = args[i]
			}
		}
		record(n)
	}

	_, out.IsInfoOnly = out.Option("--help", "-h", "--version", "-v", "-V")
	_, out.IsPrintMode = out.Option("-p", "--print", "--prompt")
	if !out.IsPrintMode {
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
	}

	if out.Command == "help" {
		out.IsInfoOnly = true
	}
	out.ResumeValue, out.HasResume = out.Option("-r", "--resume", "--conversation")
	_, out.HasContinue = out.Option("-c", "--continue")
	out.IsGlobal = out.IsInfoOnly || slices.Contains(antigravityGlobalCommands, out.Command)
	out.IsSubcommand = slices.Contains(antigravitySubcommands, out.Command)
	out.ChangesAuth = out.Command == "login" || out.Command == "logout"
	return out
}

func (AntigravityAdapter) OAuth() OAuthSpec {
	return OAuthSpec{
		UseIsolatedBrowser:   true,
		BrowserOpener:        "/usr/local/bin/xdg-open",
		BrowserEntryURL:      AntigravityBrowserURL,
		AllowedDomains:       []string{"accounts.google.com", "antigravity.google"},
		CallbackSchemes:      []string{"antigravity"},
		LocalhostCallback:    true,
		FocusWorkbenchOnAuth: true,
	}
}

func (AntigravityAdapter) MCPSyncSpec() MCPSyncSpec {
	return MCPSyncSpec{
		ManagedServerName: ManagedMCPServerName,
		Targets: []MCPTargetSpec{
			{
				Name:         "antigravity-cli",
				Format:       MCPFormatJSON,
				RelativePath: ".gemini/antigravity/mcp_config.json",
				Transport:    "http",
				RootKey:      "mcpServers",
			},
		},
	}
}

func (AntigravityAdapter) MergeManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return MergeManagedMCPJSON(existing, "mcpServers", entry)
}

func (AntigravityAdapter) RemoveManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error) {
	return RemoveManagedMCPJSON(existing, "mcpServers", entry)
}
