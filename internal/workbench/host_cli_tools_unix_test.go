//go:build !windows

package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
	"github.com/gorilla/websocket"
)

func writeProbeBinary(t *testing.T, path string, exitCode int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/usr/bin/env python3
import sys, os, json
print(json.dumps({
  "argv": sys.argv[1:],
  "stdin": sys.stdin.read(),
  "cwd": os.getcwd(),
  "browser": os.getenv("BROWSER", ""),
  "colorterm": os.getenv("COLORTERM", ""),
}))
print("tool-stderr", file=sys.stderr)
sys.exit(%d)
`, exitCode)
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func TestHostCLICodexAndAgyPassThroughExtraDirsAndOAuthRouting(t *testing.T) {
	s := agentTestController(t)
	s.ready = true
	openTestEgressGate(t, s)

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(root, "project")
	extra := filepath.Join(root, "extra-lib")
	altRepo := filepath.Join(root, "alt-repo")
	for _, dir := range []string{proj, extra, altRepo} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Pre-populate projectShares so ensureProjectShare doesn't invoke real reverse-sshfs.
	s.projectShares = map[string]*projectShare{
		proj:    {},
		extra:   {},
		altRepo: {},
	}

	home := t.TempDir()
	writeProbeBinary(t, filepath.Join(home, ".local", "bin", "codex"), 19)
	writeProbeBinary(t, filepath.Join(home, ".local", "bin", "agy"), 23)

	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		return command
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()

	t.Setenv("COLORTERM", "truecolor")

	// 1. Codex: -p, --profile, --add-dir, -C, piped stdin/stdout, exit code, BROWSER env.
	codexArgs := []string{"-p", "work", "--profile", "fast", "--add-dir", extra, "-C", altRepo, "--", "two words", "中文", ""}
	var out, stderr bytes.Buffer
	pipeData := "diff --git a/main.go b/main.go\n+hello\n"
	code, err := cliExchange(ctx, client, hostCLIRequest{
		Tool:      "codex",
		Action:    "run",
		Args:      codexArgs,
		Directory: proj,
	}, strings.NewReader(pipeData), &out, &stderr, nil)
	if err != nil || code != 19 || stderr.String() != "tool-stderr\n" {
		t.Fatalf("codex run: code=%d err=%v stdout=%q stderr=%q", code, err, out.String(), stderr.String())
	}
	var got struct {
		Argv      []string `json:"argv"`
		Stdin     string   `json:"stdin"`
		Cwd       string   `json:"cwd"`
		Browser   string   `json:"browser"`
		Colorterm string   `json:"colorterm"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal codex probe: %v\nraw: %s", err, out.String())
	}
	wantCodexArgs := []string{"-p", "work", "--profile", "fast", "--add-dir", guestPath(extra), "-C", guestPath(altRepo), "--", "two words", "中文", ""}
	if !reflect.DeepEqual(got.Argv, wantCodexArgs) {
		t.Fatalf("codex argv = %q, want %q", got.Argv, wantCodexArgs)
	}
	if got.Stdin != pipeData || got.Cwd != proj || got.Browser != "/usr/local/bin/xdg-open" || got.Colorterm != "truecolor" {
		t.Fatalf("codex env/io mismatch: %+v", got)
	}
	// Project directory was automatically shared (matching `cage claude`), while
	// temporary extra dirs were detached after the process exited.
	if projects, err := s.projectPaths(); err != nil || !slices.Equal(projects, []string{proj}) {
		t.Fatalf("shared projects = %v, err=%v; want [%s]", projects, err, proj)
	}
	waitReleased := func(paths ...string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			allGone := true
			s.mu.Lock()
			for _, p := range paths {
				if s.projectShares[p] != nil {
					allGone = false
					break
				}
			}
			s.mu.Unlock()
			if allGone {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("temporary extra-dir mounts were not released after process exited: %v", paths)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitReleased(extra, altRepo)

	// 2. Antigravity (`agy`): -p, --profile, --add-dir, -C, piped stdin/stdout, exit code, BROWSER env.
	s.projectShares[extra] = &projectShare{}
	agyArgs := []string{"-p", "summarize diff", "--profile", "dev", "--add-dir", extra, "-C", "/guest/path", "--", "login"}
	out.Reset()
	stderr.Reset()
	code, err = cliExchange(ctx, client, hostCLIRequest{
		Tool:      "agy",
		Action:    "run",
		Args:      agyArgs,
		Directory: proj,
	}, strings.NewReader(pipeData), &out, &stderr, nil)
	if err != nil || code != 23 || stderr.String() != "tool-stderr\n" {
		t.Fatalf("agy run: code=%d err=%v stdout=%q stderr=%q", code, err, out.String(), stderr.String())
	}
	got = struct {
		Argv      []string `json:"argv"`
		Stdin     string   `json:"stdin"`
		Cwd       string   `json:"cwd"`
		Browser   string   `json:"browser"`
		Colorterm string   `json:"colorterm"`
	}{}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal agy probe: %v\nraw: %s", err, out.String())
	}
	wantAgyArgs := []string{"-p", "summarize diff", "--profile", "dev", "--add-dir", guestPath(extra), "-C", "/guest/path", "--", "login"}
	if !reflect.DeepEqual(got.Argv, wantAgyArgs) {
		t.Fatalf("agy argv = %q, want %q", got.Argv, wantAgyArgs)
	}
	if got.Stdin != pipeData || got.Cwd != proj || got.Browser != "/usr/local/bin/xdg-open" {
		t.Fatalf("agy env/io mismatch: %+v", got)
	}
	waitReleased(extra)

	// 3. OAuth login (`codex login` / `agy login`): routes through VM isolated browser & requests workbench focus.
	for _, tool := range []string{"codex", "agy"} {
		s.mu.Lock()
		s.hostCLIBrowser = hostCLIFocus{}
		s.mu.Unlock()
		out.Reset()
		stderr.Reset()
		code, err = cliExchange(ctx, client, hostCLIRequest{
			Tool:   tool,
			Action: "run",
			Args:   []string{"login"},
		}, strings.NewReader(""), &out, &stderr, nil)
		if err != nil {
			t.Fatalf("%s login failed: code=%d err=%v stderr=%s", tool, code, err, stderr.String())
		}
		s.mu.Lock()
		focus := s.hostCLIBrowser
		s.mu.Unlock()
		if focus.ID == "" {
			t.Fatalf("%s login did not request workbench browser focus", tool)
		}
		if !strings.Contains(stderr.String(), "隔离浏览器") {
			t.Fatalf("%s login missing VM browser OAuth notice: %q", tool, stderr.String())
		}
	}

	// 4. --help / --version are exempted even when Egress Gateway is closed.
	s.networkPaused = true
	for _, tc := range []struct {
		tool string
		args []string
	}{
		{"codex", []string{"--help"}},
		{"codex", []string{"--version"}},
		{"agy", []string{"--help"}},
		{"agy", []string{"--version"}},
	} {
		out.Reset()
		stderr.Reset()
		code, err = cliExchange(ctx, client, hostCLIRequest{
			Tool:   tc.tool,
			Action: "run",
			Args:   tc.args,
		}, strings.NewReader(""), &out, &stderr, nil)
		if err != nil {
			t.Fatalf("%s %v was blocked despite info-only exemption: code=%d err=%v stderr=%s", tc.tool, tc.args, code, err, stderr.String())
		}
	}
}

func TestHostCLICodexAndAgyLazyInstallOnExistingVMWithoutRebuild(t *testing.T) {
	s := agentTestController(t)
	s.ready = true
	openTestEgressGate(t, s)

	proj, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.projectShares = map[string]*projectShare{proj: {done: make(chan struct{})}}
	if err := s.rememberSharedProject(proj); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	var codexInstalls, agyInstalls atomic.Int32
	s.installToolCLI = func(_ context.Context, adapter tooladapter.ToolAdapter, stderr io.Writer) error {
		switch adapter.Identity().ID {
		case tooladapter.CodexToolID:
			codexInstalls.Add(1)
			writeProbeBinary(t, filepath.Join(home, ".local", "bin", "codex"), 0)
			_, _ = io.WriteString(stderr, "installed codex\n")
			return nil
		case tooladapter.AntigravityToolID:
			agyInstalls.Add(1)
			writeProbeBinary(t, filepath.Join(home, ".local", "bin", "agy"), 0)
			_, _ = io.WriteString(stderr, "installed agy\n")
			return nil
		default:
			return fmt.Errorf("unexpected lazy install for %s", adapter.Identity().ID)
		}
	}

	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		return command
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()

	for _, tc := range []struct {
		tool     string
		args     []string
		counter  *atomic.Int32
	}{
		{"codex", []string{"-p", "work", "hello"}, &codexInstalls},
		{"agy", []string{"-p", "hello"}, &agyInstalls},
	} {
		var out, stderr bytes.Buffer
		// First invocation: missing binary -> lazy install triggers once and execution continues.
		code, err := cliExchange(ctx, client, hostCLIRequest{
			Tool:      tc.tool,
			Action:    "run",
			Args:      tc.args,
			Directory: proj,
		}, strings.NewReader(""), &out, &stderr, nil)
		if err != nil || code != 0 {
			t.Fatalf("first %s run failed: code=%d err=%v stdout=%q stderr=%q", tc.tool, code, err, out.String(), stderr.String())
		}
		if tc.counter.Load() != 1 {
			t.Fatalf("first %s run install count = %d, want 1", tc.tool, tc.counter.Load())
		}
		if !strings.Contains(stderr.String(), "按需自动安装") {
			t.Fatalf("first %s run missing lazy install notice: %q", tc.tool, stderr.String())
		}
		var probe struct {
			Argv []string `json:"argv"`
		}
		if err := json.Unmarshal(out.Bytes(), &probe); err != nil || !reflect.DeepEqual(probe.Argv, tc.args) {
			t.Fatalf("first %s run argv = %q (err=%v), want %q", tc.tool, probe.Argv, err, tc.args)
		}

		// Second invocation: binary already installed -> no second install.
		out.Reset()
		stderr.Reset()
		code, err = cliExchange(ctx, client, hostCLIRequest{
			Tool:      tc.tool,
			Action:    "run",
			Args:      []string{"--version"},
			Directory: proj,
		}, strings.NewReader(""), &out, &stderr, nil)
		if err != nil || code != 0 {
			t.Fatalf("second %s run failed: code=%d err=%v stderr=%q", tc.tool, code, err, stderr.String())
		}
		if tc.counter.Load() != 1 {
			t.Fatalf("second %s run unexpectedly reinstalled: count=%d", tc.tool, tc.counter.Load())
		}
	}
}

func TestHostCLICodexInteractiveTTYSharesSessionLifecycle(t *testing.T) {
	s := agentTestController(t)
	s.ready = true
	openTestEgressGate(t, s)

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.projectShares = map[string]*projectShare{dir: {}}
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin", "codex")
	if err := os.MkdirAll(filepath.Dir(bin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf 'codex-tty-ready\\n'\nwhile read -r line; do printf 'codex-saw<%s>\\n' \"$line\"; done\n"), 0700); err != nil {
		t.Fatal(err)
	}
	mobileTestSSHRewrite(t, s, home, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, func(command string) string {
		return command
	})
	t.Cleanup(s.terminals.close)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()

	u, _ := url.Parse(c.origin)
	headers := http.Header{"Origin": {c.origin}, hostCLIHeader: {hostCLIProof(c.record.Token)}}
	for _, cookie := range c.client.Jar.Cookies(u) {
		headers.Add("Cookie", cookie.String())
	}
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(c.origin, "http")+"/api/host-cli", headers)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })

	if err := ws.WriteJSON(hostCLIRequest{Tool: "codex", Action: "run", Directory: dir, TTY: true, Cols: 80, Rows: 24}); err != nil {
		t.Fatal(err)
	}
	readTerminalViewerUntil(t, ws, "codex-tty-ready")

	s.terminals.mu.Lock()
	var session *terminalSession
	for _, entry := range s.terminals.sessions {
		session = entry
	}
	s.terminals.mu.Unlock()
	if session == nil || session.kind != "codex" || !strings.HasPrefix(session.title, "Codex ") {
		t.Fatalf("unexpected codex TTY session: %+v", session)
	}
}
