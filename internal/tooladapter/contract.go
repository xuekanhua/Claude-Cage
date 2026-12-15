// Package tooladapter defines the unified Tool Adapter contract and registry
// for Built-in Tools (Claude, Codex, Antigravity) running inside the Sandbox VM.
package tooladapter

import (
	"errors"
	"slices"
)

// ErrMalformedConfig indicates an existing tool configuration file could not be
// parsed safely, so managed MCP synchronization refused to modify it.
var ErrMalformedConfig = errors.New("tooladapter: malformed tool configuration")

// EgressMode defines how the Host CLI Bridge behaves when the Egress Gateway is
// not open for a non-info CLI invocation.
type EgressMode string

const (
	// EgressWarnOnly prints a diagnostic notice without blocking the command
	// (existing Claude Code behavior).
	EgressWarnOnly EgressMode = "warn"
	// EgressFailClosed refuses to launch the tool until the Egress Gateway is ready.
	EgressFailClosed EgressMode = "fail-closed"
)

// MCPConfigFormat identifies the serialization format of a tool's MCP config file.
type MCPConfigFormat string

const (
	MCPFormatJSON MCPConfigFormat = "json"
	MCPFormatTOML MCPConfigFormat = "toml"
)

// ToolIdentity describes a Built-in Tool's canonical identifiers and capabilities.
type ToolIdentity struct {
	ID                           string
	DisplayName                  string
	CLICommand                   string
	GuestBinary                  string
	SupportsMultiAccount         bool
	SupportsMultiInstanceDesktop bool
}

// CLIInstallSpec describes how the guest CLI binary is provisioned and updated.
type CLIInstallSpec struct {
	ToolPackage          string
	LazyInstallOnMissing bool
	IncludeInToolsUpdate bool
	AllowedHTTPSHosts    []string
}

// IntegrityPolicy constrains package verification for a Guest Desktop App.
// Strong hash or GPG verification is required by default. AllowGCSCRC32CFallback
// is reserved exclusively for Antigravity's ARM64 updater fallback path.
type IntegrityPolicy struct {
	RequireStrongHash        bool
	StrongHashAlgorithms     []string
	AllowGCSCRC32CFallback   bool
	GCSCRC32CAllowedArches   []string
	GCSCRC32CAllowedPrefixes []string
}

// DesktopAppSpec describes the on-demand Guest Desktop App for a Built-in Tool.
type DesktopAppSpec struct {
	AppID                 string
	Title                 string
	BrowserFallbackURL    string
	SourceType            string
	PackageName           string
	Command               []string
	Packages              []string
	AllowedHTTPSHosts     []string
	AllowedURLPrefixes    []string
	SigningKeyFingerprint string
	Integrity             IntegrityPolicy
	Schemes               []string
	MultiInstance         bool
}

// CLIInvocationPolicy defines host-to-guest invocation behavior for a tool CLI.
type CLIInvocationPolicy struct {
	EgressMode             EgressMode
	AllowCloseOnDisconnect bool
	ExtraDirFlag           string
	GuestEnv               map[string]string
}

// CLIArgOccurrence records a single parsed option from a CLI argv slice without
// altering the original arguments.
type CLIArgOccurrence struct {
	Flag       string
	ValueIndex int
	Inline     bool
	Value      string
}

// CLIArgAnalysis captures host-relevant metadata extracted from a pass-through
// CLI invocation without mutating or stripping user arguments.
type CLIArgAnalysis struct {
	PassThroughArgs []string
	StopIndex       int
	Command         string
	Verb            string
	IsInfoOnly      bool
	IsGlobal        bool
	IsSubcommand    bool
	IsPrintMode     bool
	ChangesAuth     bool
	Bare            bool
	HasResume       bool
	ResumeValue     string
	HasContinue     bool
	ExtraDirs       []CLIArgOccurrence
	HostPaths       []CLIArgOccurrence
	Options         []CLIArgOccurrence
}

// Option returns the last value seen for any of the specified flag names before "--".
func (a CLIArgAnalysis) Option(names ...string) (string, bool) {
	var value string
	var found bool
	for _, opt := range a.Options {
		if slices.Contains(names, opt.Flag) {
			found = true
			value = opt.Value
		}
	}
	return value, found
}

// OAuthSpec declares how OAuth sign-in for a Built-in Tool is routed inside the
// Sandbox VM's isolated browser.
type OAuthSpec struct {
	UseIsolatedBrowser   bool
	BrowserOpener        string
	BrowserEntryURL      string
	AllowedDomains       []string
	CallbackSchemes      []string
	LocalhostCallback    bool
	FocusWorkbenchOnAuth bool
}

// MCPTargetSpec identifies one configuration surface where a Built-in Tool reads
// managed MCP server entries.
type MCPTargetSpec struct {
	Name         string
	Format       MCPConfigFormat
	RelativePath string
	ProfileGlobs []string
	Transport    string
	RootKey      string
}

// MCPSyncSpec declares all managed MCP configuration targets for a Built-in Tool.
type MCPSyncSpec struct {
	ManagedServerName string
	Targets           []MCPTargetSpec
}

// ManagedMCPTarget binds a Built-in Tool's MCP target specification with its
// owning tool ID and managed server name for registry-driven synchronization.
type ManagedMCPTarget struct {
	ToolID       string          `json:"tool_id"`
	ServerName   string          `json:"server_name"`
	Name         string          `json:"name"`
	Format       MCPConfigFormat `json:"format"`
	RelativePath string          `json:"relative_path"`
	ProfileGlobs []string        `json:"profile_globs,omitempty"`
	Transport    string          `json:"transport"`
	RootKey      string          `json:"root_key"`
}

// MCPServerEntry describes a single managed MCP server entry to synchronize.
type MCPServerEntry struct {
	Name    string
	Type    string
	URL     string
	Headers map[string]string
	Command string
	Args    []string
}

// MCPSyncResult contains the resulting config bytes and whether they changed.
type MCPSyncResult struct {
	Data    []byte
	Changed bool
}

// ToolAdapter is the four-dimensional contract implemented by every Built-in Tool:
//  1. Identity & provisioning (CLI + Guest Desktop App metadata & integrity policy)
//  2. Host CLI Bridge argument analysis & pass-through invocation policy
//  3. OAuth routing & isolated browser policy
//  4. Non-destructive managed MCP configuration synchronization
type ToolAdapter interface {
	Identity() ToolIdentity
	CLIInstall() CLIInstallSpec
	DesktopApp() DesktopAppSpec
	CLIInvocation() CLIInvocationPolicy
	AnalyzeCLIArgs(args []string) CLIArgAnalysis
	OAuth() OAuthSpec
	MCPSyncSpec() MCPSyncSpec
	MergeManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error)
	RemoveManagedMCP(existing []byte, entry MCPServerEntry) (MCPSyncResult, error)
}
