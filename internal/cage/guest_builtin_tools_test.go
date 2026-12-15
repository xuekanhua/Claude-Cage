package cage

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func agyArchive(t *testing.T, member, content string) ([]byte, string) {
	t.Helper()
	var buffer bytes.Buffer
	z := gzip.NewWriter(&buffer)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: member, Mode: 0755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	data := buffer.Bytes()
	return data, fmt.Sprintf("%x", sha512.Sum512(data))
}

func TestToolsUpdateAndSingleToolScriptsCoverAllThreeBuiltInCLIs(t *testing.T) {
	update := ToolsUpdateScriptFor(false)
	for _, want := range []string{"cage_install_tool claude", "cage_install_tool codex", "cage_install_tool agy"} {
		if !strings.Contains(update, want) {
			t.Errorf("ToolsUpdateScriptFor missing %q", want)
		}
	}

	codexScript := ToolInstallScriptFor("codex", false)
	if !strings.Contains(codexScript, "cage_install_tool codex") || strings.Contains(codexScript, "tls-max") {
		t.Fatalf("unexpected codex install script")
	}
	agyTLS := ToolInstallScriptFor("agy", true)
	if !strings.Contains(agyTLS, "cage_install_tool agy") || !strings.Contains(agyTLS, `tls-max = "1.2"`) {
		t.Fatalf("unexpected agy TLS1.2 install script")
	}
}

func TestGuestToolsInstallCodexViaNPMAndSkipsWhenUpToDate(t *testing.T) {
	skipGuestScriptOnWindows(t)
	dir := t.TempDir()
	binDir := filepath.Join(dir, "stubs")
	if err := os.MkdirAll(binDir, 0700); err != nil {
		t.Fatal(err)
	}
	jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq unavailable")
	}
	if err := os.Symlink(jqPath, filepath.Join(binDir, "jq")); err != nil {
		t.Fatal(err)
	}
	writeStub := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeStub("flock", "exit 0")
	writeStub("dpkg", `if [ "$1" = --print-architecture ]; then echo arm64; elif [ "$1" = --compare-versions ]; then test "$2" = "$4"; fi`)
	writeStub("npm", `
if [ "$1" = view ]; then
  printf '"0.177.4"\n'
  exit 0
fi
if [ "$1" = install ]; then
  printf '%s\n' "$*" >> "$HOME/npm-installs.log"
  mkdir -p "$HOME/.local/bin"
  cat > "$HOME/.local/bin/codex" <<'BIN'
#!/bin/sh
if [ "$1" = --version ]; then echo "codex-cli 0.177.4"; exit 0; fi
echo "codex-ran:$*"
BIN
  chmod 0755 "$HOME/.local/bin/codex"
  exit 0
fi
exit 1`)

	run := func() ([]byte, error) {
		script := "set -euo pipefail\nexport PATH=\"$HOME/.local/bin:$PATH\"\n" + ToolInstallPrelude() + "\ncage_install_tool codex\n"
		cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
		cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+binDir+":/usr/bin:/bin", "CAGE_SETUP_PROGRESS=1")
		return cmd.CombinedOutput()
	}

	out, err := run()
	if err != nil {
		t.Fatalf("first codex install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".local", "bin", "codex")); err != nil {
		t.Fatalf("codex binary not installed: %v", err)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "npm-installs.log"))
	if err != nil || !strings.Contains(string(logData), "@openai/codex@0.177.4") {
		t.Fatalf("unexpected npm install log: %q %v", logData, err)
	}

	// Second run should detect installed version 0.177.4 and skip reinstalling.
	out2, err := run()
	if err != nil {
		t.Fatalf("second codex install failed: %v\n%s", err, out2)
	}
	if !strings.Contains(string(out2), "codex already meets required version 0.177.4") {
		t.Fatalf("expected up-to-date notice, got: %s", out2)
	}
	logData2, _ := os.ReadFile(filepath.Join(dir, "npm-installs.log"))
	if string(logData2) != string(logData) {
		t.Fatalf("reinstalled codex when already up to date:\n%s", logData2)
	}
}

func TestGuestToolsInstallAgyVerifiesManifestOriginAndSHA512(t *testing.T) {
	skipGuestScriptOnWindows(t)
	binary := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1.5.31; exit 0; fi\necho agy-ok\n"
	archive, sum := agyArchive(t, "antigravity", binary)

	for _, mode := range []string{"valid", "bad-origin", "bad-sha512", "path-traversal", "encoded-traversal", "mixed-encoded-traversal"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			binDir := filepath.Join(dir, "stubs")
			if err := os.MkdirAll(binDir, 0700); err != nil {
				t.Fatal(err)
			}
			archivePath := filepath.Join(dir, "payload.tar.gz")
			if err := os.WriteFile(archivePath, archive, 0600); err != nil {
				t.Fatal(err)
			}
			jqPath, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq unavailable")
	}
	if err := os.Symlink(jqPath, filepath.Join(binDir, "jq")); err != nil {
		t.Fatal(err)
	}
	writeStub := func(name, body string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := exec.LookPath("shasum"); err == nil {
				writeStub("sha512sum", `exec shasum -a 512 "$@"`)
			} else if _, err := exec.LookPath("sha512sum"); err != nil {
				t.Skip("sha512sum unavailable")
			}
			writeStub("flock", "exit 0")
			writeStub("dpkg", `if [ "$1" = --print-architecture ]; then echo arm64; elif [ "$1" = --compare-versions ]; then test "$2" = "$4"; fi`)

			manifestURL := "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.31/linux-arm/cli_linux_arm64.tar.gz"
			manifestSum := sum
			if mode == "bad-origin" {
				manifestURL = "https://evil.example.com/cli_linux_arm64.tar.gz"
			}
			if mode == "bad-sha512" {
				manifestSum = strings.Repeat("0", 128)
			}
			if mode == "path-traversal" {
				manifestURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/../../other-bucket/cli_linux_arm64.tar.gz"
			}
			if mode == "encoded-traversal" {
				manifestURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/%2e%2e/other-bucket/cli_linux_arm64.tar.gz"
			}
			if mode == "mixed-encoded-traversal" {
				manifestURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/%2E./other-bucket/cli_linux_arm64.tar.gz"
			}
			manifestJSON := fmt.Sprintf(`{"version":"1.5.31","url":%q,"sha512":%q}`, manifestURL, manifestSum)
			if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifestJSON), 0600); err != nil {
				t.Fatal(err)
			}

			writeStub("curl", `set -eu
out=""
url=""
write_out=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --head) exit 0 ;;
    -o) shift; out="$1" ;;
    --write-out) shift; write_out="$1" ;;
    https://*) url="$1" ;;
  esac
  shift
done
case "$url" in
  https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_arm64.json)
    cat "$HOME/manifest.json"
    exit 0
    ;;
  https://storage.googleapis.com/antigravity-public/antigravity-cli/*)
    cp "$HOME/payload.tar.gz" "$out"
    if [ -n "$write_out" ]; then printf 200; fi
    exit 0
    ;;
esac
exit 22`)

			run := func() ([]byte, error) {
				script := "set -euo pipefail\nexport PATH=\"$HOME/.local/bin:$PATH\"\n" + ToolInstallPrelude() + "\ncage_install_tool agy\n"
				cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
				cmd.Env = append(os.Environ(), "HOME="+dir, "PATH="+binDir+":/usr/bin:/bin", "CAGE_SETUP_PROGRESS=1")
				return cmd.CombinedOutput()
			}

			out, err := run()
			binPath := filepath.Join(dir, ".local", "bin", "agy")
			if mode != "valid" {
				if err == nil {
					t.Fatalf("mode %s unexpectedly succeeded:\n%s", mode, out)
				}
				if _, statErr := os.Stat(binPath); !os.IsNotExist(statErr) {
					t.Fatalf("mode %s left binary installed", mode)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid agy install failed: %v\n%s", err, out)
			}
			got, err := os.ReadFile(binPath)
			if err != nil || string(got) != binary {
				t.Fatalf("installed agy mismatch: %q %v", got, err)
			}
			// Second run skips reinstall.
			out2, err := run()
			if err != nil || !strings.Contains(string(out2), "agy already meets required version 1.5.31") {
				t.Fatalf("second agy run: err=%v out=%s", err, out2)
			}
		})
	}
}
