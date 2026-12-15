package sshbridge

import (
	"fmt"
	"strings"
)

const (
	// WarningProxyCommandReplaced indicates a host-local ProxyCommand was replaced
	// by the Host SSH Bridge relay ProxyCommand.
	WarningProxyCommandReplaced = "proxy_command_replaced"

	// GuestKeysRelDir is the guest-side path (relative to $HOME) where synced keys live.
	GuestKeysRelDir = "~/.ssh/cage-keys"

	// GuestProxyHelperRelPath is the guest-side ProxyCommand helper script path.
	GuestProxyHelperRelPath = "$HOME/.ssh/cage-bridge-proxy.py"

	// DefaultProxyCommand is the ProxyCommand written into rendered guest Host blocks.
	DefaultProxyCommand = `/usr/bin/python3 -I "$HOME/.ssh/cage-bridge-proxy.py" %h %p`
)

// Target represents an allowlisted upstream TCP destination (HostName, Port).
type Target struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

// Canonical returns a normalized target for case-insensitive matching.
func (t Target) Canonical() Target {
	return Target{
		Host: normalizeHost(t.Host),
		Port: t.Port,
	}
}

func (t Target) String() string {
	return fmt.Sprintf("%s:%d", t.Host, t.Port)
}

func normalizeHost(h string) string {
	h = strings.TrimSpace(h)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// Warning is a structured non-blocking diagnostic produced during SSH config sanitization.
type Warning struct {
	Code     string `json:"code"`
	Alias    string `json:"alias"`
	Original string `json:"original,omitempty"`
	Message  string `json:"message"`
}

// MissingKey reports an IdentityFile referenced by an approved alias (or its ProxyJump chain)
// that has not yet been placed by the user into the dedicated host keys directory.
type MissingKey struct {
	Alias            string `json:"alias"`
	KeyName          string `json:"key_name"`
	OriginalPath     string `json:"original_path"`
	ExpectedHostPath string `json:"expected_host_path"`
	KeysDir          string `json:"keys_dir"`
}

// Config is the persisted Host SSH Bridge configuration stored in ssh-bridge.json.
type Config struct {
	Enabled         bool     `json:"enabled"`
	ApprovedAliases []string `json:"approved_aliases"`
	KnownAliases    []string `json:"known_aliases,omitempty"`
}

// AliasInfo describes one concrete named Host alias discovered from the host SSH config.
type AliasInfo struct {
	Name                string   `json:"name"`
	HostName            string   `json:"host_name"`
	Port                int      `json:"port"`
	User                string   `json:"user,omitempty"`
	ProxyJump           string   `json:"proxy_jump,omitempty"`
	OriginalProxyCmd    string   `json:"original_proxy_command,omitempty"`
	IdentityFiles       []string `json:"identity_files,omitempty"`
	IdentityKeyNames    []string `json:"identity_key_names,omitempty"`
	StrippedDirectives  []string `json:"stripped_directives,omitempty"`
	SourceFile          string   `json:"source_file,omitempty"`
	Approved            bool     `json:"approved"`
	IsNew               bool     `json:"is_new,omitempty"`
	MissingKeys         []string `json:"missing_keys,omitempty"`
	ProxyCommandWarning string   `json:"proxy_command_warning,omitempty"`
}

// ParsedHostConfig holds all concrete aliases and raw sections extracted from host SSH config.
type ParsedHostConfig struct {
	ConfigPath    string
	IncludedFiles []string
	Aliases       []AliasInfo
	byName        map[string]resolvedAlias
}

// SyncPlan is the fully sanitized artifact ready to push to the Sandbox VM and load into the host Relay.
type SyncPlan struct {
	GuestConfig string            `json:"guest_config"`
	Allowlist   []Target          `json:"allowlist"`
	Keys        map[string][]byte `json:"-"`
	KeyNames    []string          `json:"key_names"`
	Warnings    []Warning         `json:"warnings"`
	MissingKeys []MissingKey      `json:"missing_keys"`
}

// Status is the shared status view returned by both Workbench API and `cage ssh` CLI.
type Status struct {
	Enabled         bool         `json:"enabled"`
	HostConfigPath  string       `json:"host_config_path"`
	HostConfigFound bool         `json:"host_config_found"`
	KeysDir         string       `json:"keys_dir"`
	ApprovedAliases []string     `json:"approved_aliases"`
	Aliases         []AliasInfo  `json:"aliases"`
	Allowlist       []Target     `json:"allowlist"`
	Warnings        []Warning    `json:"warnings"`
	MissingKeys     []MissingKey `json:"missing_keys"`
	Synced          bool         `json:"synced"`
	RelayRunning    bool         `json:"relay_running"`
	LastSyncedAt    string       `json:"last_synced_at,omitempty"`
	LastError       string       `json:"last_error,omitempty"`
}
