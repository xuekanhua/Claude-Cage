// Package contracttest provides the reusable ToolAdapter contract test suite
// that Built-in Tool adapters (Claude, Codex, Antigravity) must satisfy.
package contracttest

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

var (
	hostPattern        = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)+$`)
	fingerprintPattern = regexp.MustCompile(`^[0-9A-F]{40}$`)
	idPattern          = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// CLICase specifies an expected classification for a single CLI invocation.
type CLICase struct {
	Name          string
	Args          []string
	WantInfoOnly  bool
	WantGlobal    bool
	WantPrintMode bool
	WantExtraDirs []string
	WantHostPaths []string
}

// Fixtures supplies adapter-specific sample inputs so the contract suite can
// verify real behavioral invariants without coupling to private internals.
type Fixtures struct {
	CLICases []CLICase
	// UserConfig is a valid config document containing custom user settings and
	// a user-defined MCP server (unrelated to the managed server).
	UserConfig []byte
	// AssertUserPreserved checks that user-written keys and non-managed MCP
	// servers survived a merge or removal.
	AssertUserPreserved func(t *testing.T, data []byte)
	// AssertManagedPresent checks that the managed MCP entry is present with the
	// expected authorization header / URL.
	AssertManagedPresent func(t *testing.T, data []byte, entry tooladapter.MCPServerEntry)
	// AssertManagedAbsent checks that the managed MCP entry is not present.
	AssertManagedAbsent func(t *testing.T, data []byte, serverName string)
	// UserOwnedSameNameConfig is a valid config document where the user manually
	// defined an MCP server with the same name as the managed server but pointing
	// to a non-Cage endpoint.
	UserOwnedSameNameConfig []byte
	// MalformedConfig is a syntactically broken config document.
	MalformedConfig []byte
	// MalformedRootKeyConfig is a syntactically valid config document whose MCP
	// root key (e.g. mcpServers / mcp_servers) has a non-table/non-object type.
	MalformedRootKeyConfig []byte
}

// ValidateIntegrityPolicy enforces the platform verification invariant:
// every Built-in Tool desktop app requires strong hash/GPG verification, and
// GCS crc32c fallback is permitted ONLY for Antigravity's ARM64 updater path
// with strictly pinned storage.googleapis.com HTTPS prefixes.
func ValidateIntegrityPolicy(toolID string, spec tooladapter.DesktopAppSpec) error {
	policy := spec.Integrity
	if !policy.RequireStrongHash {
		return fmt.Errorf("adapter %q desktop app must require strong hash/signature verification", toolID)
	}
	if len(policy.StrongHashAlgorithms) == 0 {
		return fmt.Errorf("adapter %q desktop app must declare StrongHashAlgorithms", toolID)
	}
	if policy.AllowGCSCRC32CFallback {
		if toolID != "antigravity" {
			return fmt.Errorf("adapter %q must not enable AllowGCSCRC32CFallback (reserved exclusively for antigravity)", toolID)
		}
		if !slices.Equal(policy.GCSCRC32CAllowedArches, []string{"arm64"}) {
			return fmt.Errorf("adapter %q enables AllowGCSCRC32CFallback with arches %q: must be restricted strictly to [arm64]", toolID, policy.GCSCRC32CAllowedArches)
		}
		if len(policy.GCSCRC32CAllowedPrefixes) == 0 {
			return fmt.Errorf("adapter %q enables AllowGCSCRC32CFallback without GCSCRC32CAllowedPrefixes", toolID)
		}
		for _, prefix := range policy.GCSCRC32CAllowedPrefixes {
			u, err := url.Parse(prefix)
			if err != nil || u.Scheme != "https" || u.Host != "storage.googleapis.com" || len(strings.Trim(u.Path, "/")) == 0 {
				return fmt.Errorf("adapter %q has invalid GCS crc32c prefix %q: must pin https://storage.googleapis.com/<non-empty-prefix>", toolID, prefix)
			}
		}
	} else {
		if len(policy.GCSCRC32CAllowedArches) > 0 {
			return fmt.Errorf("adapter %q must not declare GCSCRC32CAllowedArches when AllowGCSCRC32CFallback is false", toolID)
		}
		if len(policy.GCSCRC32CAllowedPrefixes) > 0 {
			return fmt.Errorf("adapter %q must not declare GCSCRC32CAllowedPrefixes when AllowGCSCRC32CFallback is false", toolID)
		}
	}
	if spec.SourceType == "apt" && !fingerprintPattern.MatchString(spec.SigningKeyFingerprint) {
		return fmt.Errorf("adapter %q APT desktop app must declare a 40-char uppercase hex SigningKeyFingerprint, got %q", toolID, spec.SigningKeyFingerprint)
	}
	return nil
}

// Run executes the full four-dimensional ToolAdapter contract test suite
// against the supplied adapter.
func Run(t *testing.T, adapter tooladapter.ToolAdapter, fx Fixtures) {
	t.Helper()
	if adapter == nil {
		t.Fatal("adapter must not be nil")
	}

	t.Run("IdentityAndProvisioning", func(t *testing.T) {
		runIdentityAndProvisioning(t, adapter)
	})
	t.Run("CLIArgumentAnalysisAndPassThrough", func(t *testing.T) {
		runCLIArgs(t, adapter, fx)
	})
	t.Run("OAuthIsolatedBrowserPolicy", func(t *testing.T) {
		runOAuth(t, adapter)
	})
	t.Run("NonDestructiveManagedMCPSync", func(t *testing.T) {
		runMCPSync(t, adapter, fx)
	})
}

func runIdentityAndProvisioning(t *testing.T, adapter tooladapter.ToolAdapter) {
	id := adapter.Identity()
	if !idPattern.MatchString(id.ID) {
		t.Errorf("Identity().ID = %q, want lowercase identifier", id.ID)
	}
	if strings.TrimSpace(id.DisplayName) == "" {
		t.Error("Identity().DisplayName must not be empty")
	}
	if !idPattern.MatchString(id.CLICommand) {
		t.Errorf("Identity().CLICommand = %q, want lowercase command", id.CLICommand)
	}
	if strings.TrimSpace(id.GuestBinary) == "" {
		t.Error("Identity().GuestBinary must not be empty")
	}

	cli := adapter.CLIInstall()
	if strings.TrimSpace(cli.ToolPackage) == "" {
		t.Error("CLIInstall().ToolPackage must not be empty")
	}
	if !cli.IncludeInToolsUpdate {
		t.Error("CLIInstall().IncludeInToolsUpdate must be true for Built-in Tools")
	}
	if len(cli.AllowedHTTPSHosts) == 0 {
		t.Error("CLIInstall().AllowedHTTPSHosts must not be empty")
	}
	for _, h := range cli.AllowedHTTPSHosts {
		if !hostPattern.MatchString(h) {
			t.Errorf("CLIInstall().AllowedHTTPSHosts contains invalid hostname %q", h)
		}
	}

	desktop := adapter.DesktopApp()
	if !idPattern.MatchString(desktop.AppID) {
		t.Errorf("DesktopApp().AppID = %q, want lowercase identifier", desktop.AppID)
	}
	if strings.TrimSpace(desktop.Title) == "" {
		t.Error("DesktopApp().Title must not be empty")
	}
	assertValidHTTPSURL(t, "DesktopApp().BrowserFallbackURL", desktop.BrowserFallbackURL)
	switch desktop.SourceType {
	case "apt", "deb", "archive":
	default:
		t.Errorf("DesktopApp().SourceType = %q, want apt|deb|archive", desktop.SourceType)
	}
	if len(desktop.AllowedHTTPSHosts) == 0 {
		t.Error("DesktopApp().AllowedHTTPSHosts must not be empty")
	}
	for _, h := range desktop.AllowedHTTPSHosts {
		if !hostPattern.MatchString(h) {
			t.Errorf("DesktopApp().AllowedHTTPSHosts contains invalid hostname %q", h)
		}
	}
	for _, prefix := range desktop.AllowedURLPrefixes {
		u := assertValidHTTPSURL(t, "DesktopApp().AllowedURLPrefixes", prefix)
		if u != nil && !slices.Contains(desktop.AllowedHTTPSHosts, u.Host) {
			t.Errorf("DesktopApp().AllowedURLPrefixes %q host %q is not in AllowedHTTPSHosts %q", prefix, u.Host, desktop.AllowedHTTPSHosts)
		}
	}
	if err := ValidateIntegrityPolicy(id.ID, desktop); err != nil {
		t.Error(err)
	}
	runDesktopArtifactIntegrity(t, id.ID, desktop)
}

func runDesktopArtifactIntegrity(t *testing.T, toolID string, desktop tooladapter.DesktopAppSpec) {
	t.Helper()
	if len(desktop.Command) == 0 {
		t.Errorf("DesktopApp().Command must not be empty for %q", toolID)
	}
	sampleSHA256 := strings.Repeat("a", 64)
	sampleSHA512 := strings.Repeat("b", 128)

	// Arbitrary untrusted URL must always be rejected even with a valid SHA-256.
	if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
		Version: "1.0.0",
		URL:     "https://untrusted.example.com/release.tar.gz",
		SHA256:  sampleSHA256,
	}); err == nil {
		t.Errorf("VerifyArtifactPlan(%q) accepted untrusted host URL", toolID)
	}

	// Plain HTTP URL must always be rejected.
	if len(desktop.AllowedURLPrefixes) > 0 {
		plainHTTP := strings.Replace(desktop.AllowedURLPrefixes[0], "https://", "http://", 1) + "app.bin"
		if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
			Version: "1.0.0",
			URL:     plainHTTP,
			SHA256:  sampleSHA256,
		}); err == nil {
			t.Errorf("VerifyArtifactPlan(%q) accepted plain HTTP URL %q", toolID, plainHTTP)
		}
		// Path traversal escaping the pinned prefix must be rejected.
		escaped := desktop.AllowedURLPrefixes[0] + "../../other-bucket/app.bin"
		if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
			Version: "1.0.0",
			URL:     escaped,
			SHA256:  sampleSHA256,
		}); err == nil {
			t.Errorf("VerifyArtifactPlan(%q) accepted path-traversal URL %q", toolID, escaped)
		}
	}

	switch desktop.SourceType {
	case "deb", "archive":
		if len(desktop.AllowedURLPrefixes) == 0 {
			t.Fatalf("DesktopApp().AllowedURLPrefixes must not be empty for %q", toolID)
		}
		validURL := desktop.AllowedURLPrefixes[len(desktop.AllowedURLPrefixes)-1] + "release-1.0.0"

		// Malformed strong hashes must always be rejected.
		if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
			Version: "1.0.0",
			URL:     validURL,
			SHA256:  "not-a-sha256",
		}); err == nil {
			t.Errorf("VerifyArtifactPlan(%q) accepted malformed sha256", toolID)
		}

		// Strong hash must be preferred and accepted when provided.
		if slices.Contains(desktop.Integrity.StrongHashAlgorithms, "sha512") {
			method, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version: "1.0.0",
				URL:     validURL,
				SHA512:  sampleSHA512,
			})
			if err != nil || method != tooladapter.VerifySHA512 {
				t.Errorf("VerifyArtifactPlan(%q, sha512) = (%q, %v), want (%q, nil)", toolID, method, err, tooladapter.VerifySHA512)
			}
		}
		if slices.Contains(desktop.Integrity.StrongHashAlgorithms, "sha256") {
			method, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version: "1.0.0",
				URL:     validURL,
				SHA256:  sampleSHA256,
			})
			if err != nil || method != tooladapter.VerifySHA256 {
				t.Errorf("VerifyArtifactPlan(%q, sha256) = (%q, %v), want (%q, nil)", toolID, method, err, tooladapter.VerifySHA256)
			}
		}

		// Missing strong hash behavior: ONLY Antigravity on ARM64 with its pinned GCS prefix may fall back to GCS crc32c.
		if desktop.Integrity.AllowGCSCRC32CFallback {
			if toolID != "antigravity" {
				t.Fatalf("only antigravity may enable AllowGCSCRC32CFallback, got %q", toolID)
			}
			pinnedGCS := desktop.Integrity.GCSCRC32CAllowedPrefixes[0] + "2.41.1-12345/linux-arm/Antigravity.tar.gz"
			method, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version:   "2.41.1",
				Arch:      "arm64",
				URL:       pinnedGCS,
				GCSCRC32C: "4waSgw==",
			})
			if err != nil || method != tooladapter.VerifyGCSCRC32C {
				t.Errorf("VerifyArtifactPlan(%q, arm64 pinned GCS fallback) = (%q, %v), want (%q, nil)", toolID, method, err, tooladapter.VerifyGCSCRC32C)
			}
			// AMD64 (or unspecified arch) must NEVER fall back to GCS crc32c without a strong hash.
			pinnedAMD64 := desktop.Integrity.GCSCRC32CAllowedPrefixes[0] + "2.41.1-12345/linux-x64/Antigravity.tar.gz"
			if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version:   "2.41.1",
				Arch:      "amd64",
				URL:       pinnedAMD64,
				GCSCRC32C: "4waSgw==",
			}); err == nil {
				t.Errorf("VerifyArtifactPlan(%q) allowed GCS crc32c fallback on amd64 without strong hash", toolID)
			}
			if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version: "2.41.1",
				URL:     pinnedGCS,
			}); err == nil {
				t.Errorf("VerifyArtifactPlan(%q) allowed GCS crc32c fallback without specifying arm64 arch", toolID)
			}
			// Unpinned GCS bucket path must be rejected when strong hash is missing.
			if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version: "2.41.1",
				Arch:    "arm64",
				URL:     "https://storage.googleapis.com/unapproved-bucket/Antigravity.tar.gz",
			}); err == nil {
				t.Errorf("VerifyArtifactPlan(%q) allowed GCS crc32c fallback on unpinned bucket", toolID)
			}
			// Invalid base64 crc32c value must be rejected.
			if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version:   "2.41.1",
				Arch:      "arm64",
				URL:       pinnedGCS,
				GCSCRC32C: "not-valid-4-byte-b64",
			}); err == nil {
				t.Errorf("VerifyArtifactPlan(%q) accepted invalid GCSCRC32C header value", toolID)
			}
		} else {
			if _, err := desktop.VerifyArtifactPlan(tooladapter.DesktopArtifactRelease{
				Version: "1.0.0",
				URL:     validURL,
			}); err == nil {
				t.Errorf("VerifyArtifactPlan(%q) accepted missing strong hash without fallback policy", toolID)
			}
		}
	}
}

func runCLIArgs(t *testing.T, adapter tooladapter.ToolAdapter, fx Fixtures) {
	policy := adapter.CLIInvocation()
	if policy.EgressMode != tooladapter.EgressWarnOnly && policy.EgressMode != tooladapter.EgressFailClosed {
		t.Errorf("CLIInvocation().EgressMode = %q, want warn or fail-closed", policy.EgressMode)
	}
	if policy.GuestEnv["BROWSER"] != "/usr/local/bin/xdg-open" {
		t.Errorf("CLIInvocation().GuestEnv[BROWSER] = %q, want /usr/local/bin/xdg-open", policy.GuestEnv["BROWSER"])
	}

	// Standard info-only flags must bypass project sharing and egress checks.
	for _, infoArgs := range [][]string{{"--help"}, {"-h"}, {"--version"}} {
		got := adapter.AnalyzeCLIArgs(infoArgs)
		if !got.IsInfoOnly || !got.IsGlobal {
			t.Errorf("AnalyzeCLIArgs(%q): IsInfoOnly=%v IsGlobal=%v, want true/true", infoArgs, got.IsInfoOnly, got.IsGlobal)
		}
		if !slices.Equal(got.PassThroughArgs, infoArgs) {
			t.Errorf("AnalyzeCLIArgs(%q).PassThroughArgs = %q, want exact copy", infoArgs, got.PassThroughArgs)
		}
	}

	// Flags after "--" must never be interpreted as host control flags.
	postTerminator := []string{"--", "--help", "--add-dir", "/tmp/should-not-mount"}
	origCopy := slices.Clone(postTerminator)
	termAnalysis := adapter.AnalyzeCLIArgs(postTerminator)
	if !slices.Equal(postTerminator, origCopy) {
		t.Fatalf("AnalyzeCLIArgs mutated caller input slice: %q", postTerminator)
	}
	if termAnalysis.IsInfoOnly {
		t.Error("AnalyzeCLIArgs treated --help after '--' as IsInfoOnly")
	}
	if len(termAnalysis.ExtraDirs) != 0 {
		t.Errorf("AnalyzeCLIArgs granted ExtraDirs after '--': %+v", termAnalysis.ExtraDirs)
	}
	if termAnalysis.StopIndex != 0 {
		t.Errorf("AnalyzeCLIArgs StopIndex = %d, want 0", termAnalysis.StopIndex)
	}
	if !slices.Equal(termAnalysis.PassThroughArgs, origCopy) {
		t.Errorf("PassThroughArgs = %q, want %q", termAnalysis.PassThroughArgs, origCopy)
	}
	// Mutating PassThroughArgs must not mutate caller slice.
	termAnalysis.PassThroughArgs[0] = "MUTATED"
	if postTerminator[0] != "--" {
		t.Error("PassThroughArgs aliased caller slice")
	}

	for _, tc := range fx.CLICases {
		t.Run(tc.Name, func(t *testing.T) {
			input := slices.Clone(tc.Args)
			got := adapter.AnalyzeCLIArgs(input)
			if !slices.Equal(input, tc.Args) {
				t.Fatalf("AnalyzeCLIArgs mutated input: got %q, want %q", input, tc.Args)
			}
			if !slices.Equal(got.PassThroughArgs, tc.Args) {
				t.Errorf("PassThroughArgs = %q, want %q", got.PassThroughArgs, tc.Args)
			}
			if got.IsInfoOnly != tc.WantInfoOnly {
				t.Errorf("IsInfoOnly = %v, want %v", got.IsInfoOnly, tc.WantInfoOnly)
			}
			if got.IsGlobal != tc.WantGlobal {
				t.Errorf("IsGlobal = %v, want %v", got.IsGlobal, tc.WantGlobal)
			}
			if got.IsPrintMode != tc.WantPrintMode {
				t.Errorf("IsPrintMode = %v, want %v", got.IsPrintMode, tc.WantPrintMode)
			}
			var gotDirs []string
			for _, d := range got.ExtraDirs {
				gotDirs = append(gotDirs, d.Value)
			}
			if !slices.Equal(gotDirs, tc.WantExtraDirs) {
				t.Errorf("ExtraDirs = %q, want %q", gotDirs, tc.WantExtraDirs)
			}
			var gotPaths []string
			for _, p := range got.HostPaths {
				gotPaths = append(gotPaths, p.Value)
			}
			if !slices.Equal(gotPaths, tc.WantHostPaths) {
				t.Errorf("HostPaths = %q, want %q", gotPaths, tc.WantHostPaths)
			}
		})
	}
}

func runOAuth(t *testing.T, adapter tooladapter.ToolAdapter) {
	oauth := adapter.OAuth()
	if !oauth.UseIsolatedBrowser {
		t.Error("OAuth().UseIsolatedBrowser must be true")
	}
	if oauth.BrowserOpener != "/usr/local/bin/xdg-open" {
		t.Errorf("OAuth().BrowserOpener = %q, want /usr/local/bin/xdg-open", oauth.BrowserOpener)
	}
	assertValidHTTPSURL(t, "OAuth().BrowserEntryURL", oauth.BrowserEntryURL)
	if len(oauth.AllowedDomains) == 0 {
		t.Error("OAuth().AllowedDomains must not be empty")
	}
	for _, domain := range oauth.AllowedDomains {
		if !hostPattern.MatchString(domain) {
			t.Errorf("OAuth().AllowedDomains contains invalid domain %q", domain)
		}
	}
	if !oauth.FocusWorkbenchOnAuth {
		t.Error("OAuth().FocusWorkbenchOnAuth must be true")
	}
}

func runMCPSync(t *testing.T, adapter tooladapter.ToolAdapter, fx Fixtures) {
	spec := adapter.MCPSyncSpec()
	if strings.TrimSpace(spec.ManagedServerName) == "" {
		t.Fatal("MCPSyncSpec().ManagedServerName must not be empty")
	}
	if len(spec.Targets) == 0 {
		t.Fatal("MCPSyncSpec().Targets must not be empty")
	}
	for _, target := range spec.Targets {
		if target.Format != tooladapter.MCPFormatJSON && target.Format != tooladapter.MCPFormatTOML {
			t.Errorf("target %q has unsupported format %q", target.Name, target.Format)
		}
		if strings.TrimSpace(target.RelativePath) == "" || strings.HasPrefix(target.RelativePath, "/") {
			t.Errorf("target %q RelativePath = %q, want non-empty relative path", target.Name, target.RelativePath)
		}
		if strings.TrimSpace(target.RootKey) == "" {
			t.Errorf("target %q RootKey must not be empty", target.Name)
		}
		if target.Transport != "http" && target.Transport != "stdio-relay" {
			t.Errorf("target %q Transport = %q, want http or stdio-relay", target.Name, target.Transport)
		}
	}

	entryV1 := tooladapter.MCPServerEntry{
		Name:    spec.ManagedServerName,
		Type:    "http",
		URL:     "http://127.0.0.1:18962/",
		Headers: map[string]string{"Authorization": "Bearer token-v1"},
	}
	entryV2 := tooladapter.MCPServerEntry{
		Name:    spec.ManagedServerName,
		Type:    "http",
		URL:     "http://127.0.0.1:18962/",
		Headers: map[string]string{"Authorization": "Bearer token-v2"},
	}

	// 1. Fresh/empty config creates managed entry and is idempotent on repeat;
	// removing from empty/nil is a no-op.
	if emptyRemoved, err := adapter.RemoveManagedMCP(nil, entryV1); err != nil || emptyRemoved.Changed {
		t.Fatalf("RemoveManagedMCP(nil): changed=%v err=%v", emptyRemoved.Changed, err)
	}
	fresh, err := adapter.MergeManagedMCP(nil, entryV1)
	if err != nil {
		t.Fatalf("MergeManagedMCP(nil): %v", err)
	}
	if !fresh.Changed {
		t.Fatal("MergeManagedMCP(nil): Changed=false, want true")
	}
	if fx.AssertManagedPresent != nil {
		fx.AssertManagedPresent(t, fresh.Data, entryV1)
	}
	repeat, err := adapter.MergeManagedMCP(fresh.Data, entryV1)
	if err != nil {
		t.Fatalf("MergeManagedMCP(repeat): %v", err)
	}
	if repeat.Changed || !bytes.Equal(repeat.Data, fresh.Data) {
		t.Fatalf("MergeManagedMCP is not idempotent: changed=%v", repeat.Changed)
	}

	// 2. Preserves user settings and non-managed MCP servers, supports token rotation,
	// repeated idempotent merges, and clean remove/re-add round-trips.
	if len(fx.UserConfig) > 0 {
		// Removing when managed entry is absent must leave user config byte-identical.
		noopRemove, err := adapter.RemoveManagedMCP(fx.UserConfig, entryV1)
		if err != nil {
			t.Fatalf("RemoveManagedMCP(UserConfig without managed): %v", err)
		}
		if noopRemove.Changed || !bytes.Equal(noopRemove.Data, fx.UserConfig) {
			t.Fatal("RemoveManagedMCP modified UserConfig when managed entry was absent")
		}

		merged, err := adapter.MergeManagedMCP(fx.UserConfig, entryV1)
		if err != nil {
			t.Fatalf("MergeManagedMCP(UserConfig): %v", err)
		}
		if !merged.Changed {
			t.Fatal("MergeManagedMCP(UserConfig): Changed=false, want true")
		}
		if fx.AssertUserPreserved != nil {
			fx.AssertUserPreserved(t, merged.Data)
		}
		if fx.AssertManagedPresent != nil {
			fx.AssertManagedPresent(t, merged.Data, entryV1)
		}
		mergedRepeat, err := adapter.MergeManagedMCP(merged.Data, entryV1)
		if err != nil {
			t.Fatalf("MergeManagedMCP(UserConfig repeat): %v", err)
		}
		if mergedRepeat.Changed || !bytes.Equal(mergedRepeat.Data, merged.Data) {
			t.Fatalf("MergeManagedMCP(UserConfig) is not idempotent on repeat: changed=%v", mergedRepeat.Changed)
		}

		// Token rotation updates the owned entry in place and is idempotent on repeat.
		rotated, err := adapter.MergeManagedMCP(merged.Data, entryV2)
		if err != nil {
			t.Fatalf("MergeManagedMCP(rotate): %v", err)
		}
		if !rotated.Changed {
			t.Fatal("MergeManagedMCP(rotate): Changed=false, want true")
		}
		if fx.AssertUserPreserved != nil {
			fx.AssertUserPreserved(t, rotated.Data)
		}
		if fx.AssertManagedPresent != nil {
			fx.AssertManagedPresent(t, rotated.Data, entryV2)
		}
		rotatedRepeat, err := adapter.MergeManagedMCP(rotated.Data, entryV2)
		if err != nil {
			t.Fatalf("MergeManagedMCP(rotate repeat): %v", err)
		}
		if rotatedRepeat.Changed || !bytes.Equal(rotatedRepeat.Data, rotated.Data) {
			t.Fatalf("MergeManagedMCP(rotate) is not idempotent on repeat: changed=%v", rotatedRepeat.Changed)
		}

		// Removal removes only the managed entry and is idempotent.
		removed, err := adapter.RemoveManagedMCP(rotated.Data, entryV2)
		if err != nil {
			t.Fatalf("RemoveManagedMCP: %v", err)
		}
		if !removed.Changed {
			t.Fatal("RemoveManagedMCP: Changed=false, want true")
		}
		if fx.AssertUserPreserved != nil {
			fx.AssertUserPreserved(t, removed.Data)
		}
		if fx.AssertManagedAbsent != nil {
			fx.AssertManagedAbsent(t, removed.Data, spec.ManagedServerName)
		}
		removedAgain, err := adapter.RemoveManagedMCP(removed.Data, entryV2)
		if err != nil {
			t.Fatalf("RemoveManagedMCP(second): %v", err)
		}
		if removedAgain.Changed {
			t.Fatal("RemoveManagedMCP is not idempotent")
		}

		// Re-adding after removal succeeds cleanly and preserves user config.
		readded, err := adapter.MergeManagedMCP(removed.Data, entryV2)
		if err != nil {
			t.Fatalf("MergeManagedMCP(re-add): %v", err)
		}
		if !readded.Changed {
			t.Fatal("MergeManagedMCP(re-add): Changed=false, want true")
		}
		if fx.AssertUserPreserved != nil {
			fx.AssertUserPreserved(t, readded.Data)
		}
		if fx.AssertManagedPresent != nil {
			fx.AssertManagedPresent(t, readded.Data, entryV2)
		}
	}

	// 3. Never overwrites or removes a user-owned server with the same name.
	if len(fx.UserOwnedSameNameConfig) > 0 {
		mergeConflict, err := adapter.MergeManagedMCP(fx.UserOwnedSameNameConfig, entryV1)
		if err != nil {
			t.Fatalf("MergeManagedMCP(user-owned conflict): %v", err)
		}
		if mergeConflict.Changed || !bytes.Equal(mergeConflict.Data, fx.UserOwnedSameNameConfig) {
			t.Fatal("MergeManagedMCP overwrote a user-owned server with the same name")
		}
		removeConflict, err := adapter.RemoveManagedMCP(fx.UserOwnedSameNameConfig, entryV1)
		if err != nil {
			t.Fatalf("RemoveManagedMCP(user-owned conflict): %v", err)
		}
		if removeConflict.Changed || !bytes.Equal(removeConflict.Data, fx.UserOwnedSameNameConfig) {
			t.Fatal("RemoveManagedMCP deleted a user-owned server with the same name")
		}
	}

	// 4. Malformed config or wrong-typed root key is never corrupted or silently overwritten.
	if len(fx.MalformedConfig) > 0 {
		res, err := adapter.MergeManagedMCP(fx.MalformedConfig, entryV1)
		if !errors.Is(err, tooladapter.ErrMalformedConfig) || res.Changed || !bytes.Equal(res.Data, fx.MalformedConfig) {
			t.Fatalf("MergeManagedMCP(malformed): changed=%v err=%v", res.Changed, err)
		}
		res, err = adapter.RemoveManagedMCP(fx.MalformedConfig, entryV1)
		if !errors.Is(err, tooladapter.ErrMalformedConfig) || res.Changed || !bytes.Equal(res.Data, fx.MalformedConfig) {
			t.Fatalf("RemoveManagedMCP(malformed): changed=%v err=%v", res.Changed, err)
		}
	}
	if len(fx.MalformedRootKeyConfig) > 0 {
		res, err := adapter.MergeManagedMCP(fx.MalformedRootKeyConfig, entryV1)
		if !errors.Is(err, tooladapter.ErrMalformedConfig) || res.Changed || !bytes.Equal(res.Data, fx.MalformedRootKeyConfig) {
			t.Fatalf("MergeManagedMCP(malformed root key): changed=%v err=%v", res.Changed, err)
		}
		res, err = adapter.RemoveManagedMCP(fx.MalformedRootKeyConfig, entryV1)
		if !errors.Is(err, tooladapter.ErrMalformedConfig) || res.Changed || !bytes.Equal(res.Data, fx.MalformedRootKeyConfig) {
			t.Fatalf("RemoveManagedMCP(malformed root key): changed=%v err=%v", res.Changed, err)
		}
	}
}

func assertValidHTTPSURL(t *testing.T, label, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !hostPattern.MatchString(u.Host) {
		t.Errorf("%s = %q, want valid https URL", label, raw)
		return nil
	}
	return u
}
