package workbench

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

type fakeDesktopGuest struct {
	run func(ctx context.Context, script string) ([]byte, error)
}

func (f fakeDesktopGuest) Run(ctx context.Context, script string) ([]byte, error) {
	return f.run(ctx, script)
}
func (f fakeDesktopGuest) Quick(ctx context.Context, script string) ([]byte, error) {
	return f.run(ctx, script)
}
func (f fakeDesktopGuest) QuickInput(ctx context.Context, script string, _ []byte, _ int) ([]byte, string, error) {
	out, err := f.run(ctx, script)
	return out, "", err
}
func (f fakeDesktopGuest) Command(ctx context.Context, _ string) *exec.Cmd {
	return exec.CommandContext(ctx, "true")
}

func TestStatusExposesBuiltinDesktopApps(t *testing.T) {
	s := testServer(t)
	w := request(s, "GET", "/api/status", s.origin, "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/status: %d %s", w.Code, w.Body.String())
	}
	var payload struct {
		AccountDesktopsSupported bool                 `json:"account_desktops_supported"`
		BuiltinDesktopApps       []builtinDesktopApp  `json:"builtin_desktop_apps"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if len(payload.BuiltinDesktopApps) != 2 {
		t.Fatalf("builtin_desktop_apps = %+v, want 2 entries (codex, antigravity)", payload.BuiltinDesktopApps)
	}
	codex := payload.BuiltinDesktopApps[0]
	if codex.ToolID != "codex" || codex.Plugin != "codex-app" || codex.AppID != "codex" ||
		codex.Title != "Codex Desktop" || codex.BrowserURL != tooladapter.CodexBrowserURL || codex.MultiInstance {
		t.Fatalf("unexpected codex built-in app: %+v", codex)
	}
	agy := payload.BuiltinDesktopApps[1]
	if agy.ToolID != "antigravity" || agy.Plugin != "antigravity-app" || agy.AppID != "antigravity" ||
		agy.Title != "Antigravity" || agy.BrowserURL != tooladapter.AntigravityBrowserURL || agy.MultiInstance {
		t.Fatalf("unexpected antigravity built-in app: %+v", agy)
	}
}

func TestBuiltinDesktopAppsStartStopStatusAndPresetWithoutInstalledPlugins(t *testing.T) {
	s := testServer(t)
	// No market plugins installed, and even explicitly disabled in HostPluginsOff:
	// built-in Codex Desktop & Antigravity App must remain first-class.
	s.mu.Lock()
	s.preferences.HostPluginsOff = "codex-app,antigravity-app"
	s.preferences.DisplayPreset = DisplayPresetFast
	s.mu.Unlock()
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}

	codexID := desktopAppInstance("codex-app", "codex")
	agyID := desktopAppInstance("antigravity-app", "antigravity")

	// Status & vnc-credentials go through fake guest SSH.
	s.desktopAppGuest = fakeDesktopGuest{
		run: func(ctx context.Context, script string) ([]byte, error) {
			switch {
			case strings.Contains(script, codexID) && strings.Contains(script, "APP_STATE"):
				return json.Marshal(desktopAppState{ID: codexID, Installed: true, Version: "26.1212.32238", Running: true})
			case strings.Contains(script, agyID) && strings.Contains(script, "base-display-scale"):
				return []byte("pw1234561 1"), nil
			default:
				return json.Marshal(desktopAppState{ID: agyID, Installed: false})
			}
		},
	}

	w := request(s, "GET", "/api/desktop-apps/codex-app/codex/status", s.origin, "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("codex status: %d %s", w.Code, w.Body.String())
	}
	var st desktopAppState
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.ID != codexID || !st.Installed || !st.Running {
		t.Fatalf("unexpected codex status: %+v (%v)", st, err)
	}

	// Display preset is coupled on vnc-credentials for built-in apps.
	w = request(s, "GET", "/api/desktop-apps/antigravity-app/antigravity/vnc-credentials", s.origin, "", true)
	if w.Code != http.StatusOK {
		t.Fatalf("antigravity vnc-credentials: %d %s", w.Code, w.Body.String())
	}
	var creds map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &creds); err != nil || creds["display_preset"] != DisplayPresetFast || creds["password"] != "pw123456" {
		t.Fatalf("unexpected vnc-credentials: %+v (%v)", creds, err)
	}

	// Start/stop work via canonical paths AND builtin/ aliases with identical instance IDs.
	called := make(chan string, 4)
	s.desktopAppOpRunner = func(ctx context.Context, target desktopAppTarget, action string) error {
		called <- target.plugin + "/" + target.app.ID + ":" + target.id + ":" + action
		return nil
	}
	for _, tc := range []struct {
		path       string
		wantTarget string
		wantCall   string
	}{
		{"/api/desktop-apps/codex-app/codex/start", "codex-app/codex", "codex-app/codex:" + codexID + ":start"},
		{"/api/desktop-apps/builtin/codex/stop", "codex-app/codex", "codex-app/codex:" + codexID + ":stop"},
		{"/api/desktop-apps/antigravity-app/antigravity/start", "antigravity-app/antigravity", "antigravity-app/antigravity:" + agyID + ":start"},
		{"/api/desktop-apps/builtin/antigravity/stop", "antigravity-app/antigravity", "antigravity-app/antigravity:" + agyID + ":stop"},
	} {
		resp := request(s, "POST", tc.path, s.origin, "{}", true)
		if resp.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", tc.path, resp.Code, resp.Body.String())
		}
		var reply desktopAppOpReply
		if err := json.Unmarshal(resp.Body.Bytes(), &reply); err != nil || reply.Target != tc.wantTarget {
			t.Fatalf("POST %s reply = %+v (%v), want target %q", tc.path, reply, err, tc.wantTarget)
		}
		select {
		case got := <-called:
			if got != tc.wantCall {
				t.Fatalf("POST %s ran %q, want %q", tc.path, got, tc.wantCall)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("POST %s did not invoke runner", tc.path)
		}
		// Wait for op goroutine to finish before next opposite action.
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			id := codexID
			if strings.Contains(tc.wantTarget, "antigravity") {
				id = agyID
			}
			if busy, _, _, _ := s.desktopAppOps.snapshot(id); !busy {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	// Claude Desktop multi-account / multi-instance routes remain intact and unaffected.
	_ = os.Remove(filepath.Join(s.instanceDir(), "cage-running.json"))
	claudeResp := request(s, "GET", "/api/claude-desktop", s.origin, "", true)
	if claudeResp.Code != http.StatusConflict {
		t.Fatalf("GET /api/claude-desktop (stopped VM) = %d %s, want 409", claudeResp.Code, claudeResp.Body.String())
	}
	instancesResp := request(s, "GET", "/api/desktop-instances", s.origin, "", true)
	if instancesResp.Code != http.StatusOK {
		t.Fatalf("GET /api/desktop-instances regressed: %d %s", instancesResp.Code, instancesResp.Body.String())
	}
}

func TestBuiltinDesktopAppInstallPlanUsesAdapterIntegrityAndHosts(t *testing.T) {
	s := testServer(t)

	codexTarget, ok := s.desktopAppTarget("codex-app", "codex")
	if !ok {
		t.Fatal("desktopAppTarget(codex-app, codex) not found")
	}
	codexPlan, err := prepareDesktopAppInstall(codexTarget, reviewedDesktopApps[codexTarget.plugin])
	if err != nil {
		t.Fatalf("prepareDesktopAppInstall(codex): %v", err)
	}
	if codexPlan.unreviewedPlugin != "" {
		t.Fatalf("built-in codex flagged as unreviewed: %q", codexPlan.unreviewedPlugin)
	}
	if codexPlan.allowedAPTAppID != "" {
		t.Fatalf("codex .deb install should isolate third-party APT sources, got allowedAPTAppID=%q", codexPlan.allowedAPTAppID)
	}
	if !slices.Equal(codexPlan.httpsHosts, []string{"persistent.oaistatic.com"}) {
		t.Fatalf("codex httpsHosts = %v", codexPlan.httpsHosts)
	}
	for _, want := range []string{
		"app_source=deb",
		"app_require_strong_hash=1",
		"app_allow_gcs_crc32c=0",
		"app_url_prefixes=https://persistent.oaistatic.com/codex-app-prod/linux/deb/",
	} {
		if !strings.Contains(codexPlan.script, want) {
			t.Errorf("codex install script missing %q", want)
		}
	}

	agyTarget, ok := s.desktopAppTarget("antigravity-app", "antigravity")
	if !ok {
		t.Fatal("desktopAppTarget(antigravity-app, antigravity) not found")
	}
	agyPlan, err := prepareDesktopAppInstall(agyTarget, reviewedDesktopApps[agyTarget.plugin])
	if err != nil {
		t.Fatalf("prepareDesktopAppInstall(antigravity): %v", err)
	}
	if agyPlan.unreviewedPlugin != "" {
		t.Fatalf("built-in antigravity flagged as unreviewed: %q", agyPlan.unreviewedPlugin)
	}
	if !slices.Equal(agyPlan.httpsHosts, []string{"antigravity-hub-auto-updater-974169037036.us-central1.run.app", "storage.googleapis.com"}) {
		t.Fatalf("antigravity httpsHosts = %v", agyPlan.httpsHosts)
	}
	for _, want := range []string{
		"app_source=archive",
		"app_require_strong_hash=1",
		"app_allow_gcs_crc32c=1",
		"app_gcs_crc32c_arches=arm64",
		"app_gcs_crc32c_prefixes=https://storage.googleapis.com/antigravity-public/antigravity-hub/",
	} {
		if !strings.Contains(agyPlan.script, want) {
			t.Errorf("antigravity install script missing %q", want)
		}
	}
}

func TestBuiltinDesktopAppResolversParseOfficialFormats(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("python3 resolver tests run on unix hosts")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	// Test Codex Packages parser picks highest version and requires SHA256.
	codexHarness := `
import importlib.util, json, sys
spec = importlib.util.spec_from_loader("codex_resolve", loader=None)
mod = importlib.util.module_from_spec(spec)
exec(sys.stdin.read(), mod.__dict__)

packages = """Package: chatgpt
Version: 26.1000.1
Architecture: arm64
Filename: pool/main/c/chatgpt/chatgpt_26.1000.1_arm64.deb
SHA256: ` + strings.Repeat("1", 64) + `

Package: chatgpt
Version: 26.1212.32238
Architecture: arm64
Filename: pool/main/c/chatgpt/chatgpt_26.1212.32238_arm64.deb
SHA256: ` + strings.Repeat("a", 64) + `
"""
res = mod.select_package(packages, "arm64")
assert res["version"] == "26.1212.32238", res
assert res["url"] == "https://persistent.oaistatic.com/codex-app-prod/linux/deb/pool/main/c/chatgpt/chatgpt_26.1212.32238_arm64.deb", res
assert res["sha256"] == "` + strings.Repeat("a", 64) + `", res

# Missing SHA256 must fail.
no_sha = """Package: chatgpt
Version: 26.1212.32238
Architecture: arm64
Filename: pool/main/c/chatgpt/chatgpt_26.1212.32238_arm64.deb
"""
try:
    mod.select_package(no_sha, "arm64")
    raise AssertionError("expected failure without SHA256")
except ValueError:
    pass
print("CODEX_OK")
`
	cmd := exec.Command("python3", "-I", "-c", codexHarness)
	cmd.Stdin = strings.NewReader(codexDesktopResolve)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "CODEX_OK") {
		t.Fatalf("codex resolver test failed: %v\n%s", err, out)
	}

	// Test Antigravity release parser: prefers strong hash when present, emits pinned Antigravity.tar.gz without hash on ARM64 fallback.
	agyHarness := `
import importlib.util, json, sys
spec = importlib.util.spec_from_loader("agy_resolve", loader=None)
mod = importlib.util.module_from_spec(spec)
exec(sys.stdin.read(), mod.__dict__)

# 1. Manifest without strong hash (current ARM64 /releases format)
releases_no_sha = [
    {"version": "2.40.0", "execution_id": "111"},
    {"version": "2.41.1", "execution_id": "6030960702128128"},
]
res = mod.select_release(releases_no_sha, "arm64")
assert res["version"] == "2.41.1", res
assert res["url"] == "https://storage.googleapis.com/antigravity-public/antigravity-hub/2.41.1-6030960702128128/linux-arm/Antigravity.tar.gz", res
assert "sha512" not in res and "sha256" not in res, res

# 2. Manifest with strong sha512 hash for linux-arm
sha512_val = "` + strings.Repeat("f", 128) + `"
releases_with_sha = [
    {"version": "2.42.0", "execution_id": "7000", "platforms": {"linux-arm": {"sha512": sha512_val}}},
]
res2 = mod.select_release(releases_with_sha, "arm64")
assert res2["version"] == "2.42.0", res2
assert res2["sha512"] == sha512_val, res2
print("AGY_OK")
`
	cmd = exec.Command("python3", "-I", "-c", agyHarness)
	cmd.Stdin = strings.NewReader(antigravityDesktopResolve)
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "AGY_OK") {
		t.Fatalf("antigravity resolver test failed: %v\n%s", err, out)
	}
}

func TestLinuxAppInstallIntegrityBoundaries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("linux-app-install.sh runs in bash on unix")
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}

	resolveStart := strings.Index(linuxAppInstall, "resolve() {")
	pkgStart := strings.Index(linuxAppInstall, "\npackage=")
	if resolveStart < 0 || pkgStart < 0 || pkgStart <= resolveStart {
		t.Fatal("resolve/download section not found in linux-app-install.sh")
	}
	helpers := linuxAppInstall[resolveStart:pkgStart]

	payload := []byte("123456789") // Known Castagnoli CRC-32C = 0xe3069283 -> base64 "4waSgw=="
	sum256 := sha256.Sum256(payload)
	hex256 := hex.EncodeToString(sum256[:])
	sum512 := sha512.Sum512(payload)
	hex512 := hex.EncodeToString(sum512[:])

	runCase := func(t *testing.T, target desktopAppTarget, arch, releaseJSON, gcsHeaders string) (string, error) {
		t.Helper()
		home := t.TempDir()
		temporary := t.TempDir()
		dest := filepath.Join(home, "artifact.bin")
		// Override resolver with a stub script printing releaseJSON.
		resolverScript := "import sys; sys.stdout.write(" + strconvQuote(releaseJSON) + ")\n"
		target.resolverBody = []byte(resolverScript)
		target.resolverKind = "py"
		target.resolverArgs = nil
		vars, err := desktopAppVariables(target)
		if err != nil {
			t.Fatal(err)
		}
		script := `set -euo pipefail
arch=` + arch + `
temporary=` + temporary + `
sleep() { :; }
timeout() { shift; "$@"; }
cage_curl_download() {
  local part="$1"
  printf '%s' '123456789' > "$part"
  printf '200'
  return 0
}
cage_gcs_head() {
  echo "HEAD_CALLED" >> "$HOME/head-calls"
  printf '%s' "$TEST_GCS_HEADERS"
}
` + vars + "\n" + helpers + `
resolve
download "$DEST"
printf 'SUCCESS alg=%s\n' "${release_verify_alg:-}"
`
		cmd := exec.Command(shell, "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Env = append(os.Environ(), "HOME="+home, "DEST="+dest, "TEST_GCS_HEADERS="+gcsHeaders)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	s := testServer(t)
	codexTarget, ok := s.desktopAppTarget("codex-app", "codex")
	if !ok {
		t.Fatal("missing built-in codex target")
	}
	agyTarget, ok := s.desktopAppTarget("antigravity-app", "antigravity")
	if !ok {
		t.Fatal("missing built-in antigravity target")
	}

	codexURL := "https://persistent.oaistatic.com/codex-app-prod/linux/deb/pool/main/c/chatgpt/chatgpt_26.1212.32238_arm64.deb"
	agyURL := "https://storage.googleapis.com/antigravity-public/antigravity-hub/2.41.1-6030960702128128/linux-arm/Antigravity.tar.gz"
	validGCSHeader := "HTTP/2 200\r\nx-goog-hash: crc32c=4waSgw==, md5=deadbeef\r\ncontent-length: 9\r\n\r\n"

	// 1. Codex valid SHA-256 passes.
	out, err := runCase(t, codexTarget, "arm64", `{"version":"26.1212.32238","url":"`+codexURL+`","sha256":"`+hex256+`"}`, "")
	if err != nil || !strings.Contains(out, "SUCCESS alg=sha256") {
		t.Fatalf("codex valid sha256 failed: %v\n%s", err, out)
	}

	// 2. Codex missing SHA-256 is rejected (never relaxes to crc32c or no-check).
	out, err = runCase(t, codexTarget, "arm64", `{"version":"26.1212.32238","url":"`+codexURL+`"}`, validGCSHeader)
	if err == nil {
		t.Fatalf("codex missing sha256 unexpectedly succeeded:\n%s", out)
	}

	// 3. Codex mismatched SHA-256 is rejected.
	out, err = runCase(t, codexTarget, "arm64", `{"version":"26.1212.32238","url":"`+codexURL+`","sha256":"`+strings.Repeat("0", 64)+`"}`, "")
	if err == nil {
		t.Fatalf("codex mismatched sha256 unexpectedly succeeded:\n%s", out)
	}

	// 4. Codex wrong prefix on same host is rejected.
	out, err = runCase(t, codexTarget, "arm64", `{"version":"26.1212.32238","url":"https://persistent.oaistatic.com/other/chatgpt.deb","sha256":"`+hex256+`"}`, "")
	if err == nil {
		t.Fatalf("codex wrong prefix unexpectedly succeeded:\n%s", out)
	}

	// 5. Antigravity strong SHA-512 passes and prefers SHA-512 over crc32c (without invoking GCS HEAD).
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"`+agyURL+`","sha512":"`+hex512+`"}`, "")
	if err != nil || !strings.Contains(out, "SUCCESS alg=sha512") || strings.Contains(out, "HEAD_CALLED") {
		t.Fatalf("antigravity valid sha512 failed: %v\n%s", err, out)
	}

	// 6. Antigravity ARM64 fallback without strong hash on pinned GCS URL passes when x-goog-hash crc32c matches.
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"`+agyURL+`"}`, validGCSHeader)
	if err != nil || !strings.Contains(out, "SUCCESS alg=gcs-crc32c") {
		t.Fatalf("antigravity valid GCS crc32c failed: %v\n%s", err, out)
	}

	// 6b. Antigravity AMD64 MUST reject missing strong hash even with pinned GCS URL and valid crc32c header.
	agyAMD64URL := "https://storage.googleapis.com/antigravity-public/antigravity-hub/2.41.1-6030960702128128/linux-x64/Antigravity.tar.gz"
	out, err = runCase(t, agyTarget, "amd64", `{"version":"2.41.1","url":"`+agyAMD64URL+`"}`, validGCSHeader)
	if err == nil {
		t.Fatalf("antigravity amd64 missing strong hash unexpectedly fell back to crc32c:\n%s", out)
	}
	// 6c. Antigravity AMD64 with valid SHA-512 passes.
	out, err = runCase(t, agyTarget, "amd64", `{"version":"2.41.1","url":"`+agyAMD64URL+`","sha512":"`+hex512+`"}`, "")
	if err != nil || !strings.Contains(out, "SUCCESS alg=sha512") {
		t.Fatalf("antigravity amd64 valid sha512 failed: %v\n%s", err, out)
	}

	// 7. Antigravity ARM64 fallback rejects mismatched GCS crc32c.
	badGCSHeader := "HTTP/2 200\r\nx-goog-hash: crc32c=" + base64.StdEncoding.EncodeToString([]byte{0, 0, 0, 0}) + "\r\n\r\n"
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"`+agyURL+`"}`, badGCSHeader)
	if err == nil {
		t.Fatalf("antigravity mismatched crc32c unexpectedly succeeded:\n%s", out)
	}

	// 8. Antigravity ARM64 fallback rejects missing x-goog-hash header.
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"`+agyURL+`"}`, "HTTP/2 200\r\ncontent-length: 9\r\n\r\n")
	if err == nil {
		t.Fatalf("antigravity missing crc32c header unexpectedly succeeded:\n%s", out)
	}

	// 9. Antigravity rejects unpinned GCS bucket when strong hash is missing.
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"https://storage.googleapis.com/unapproved-bucket/Antigravity.tar.gz"}`, validGCSHeader)
	if err == nil {
		t.Fatalf("antigravity unpinned GCS bucket unexpectedly succeeded:\n%s", out)
	}

	// 10. Antigravity rejects path-traversal URL escaping pinned GCS prefix.
	out, err = runCase(t, agyTarget, "arm64", `{"version":"2.41.1","url":"https://storage.googleapis.com/antigravity-public/antigravity-hub/../../evil/Antigravity.tar.gz"}`, validGCSHeader)
	if err == nil {
		t.Fatalf("antigravity path-traversal URL unexpectedly succeeded:\n%s", out)
	}
}
