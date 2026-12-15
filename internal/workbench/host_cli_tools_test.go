package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
)

func openTestEgressGate(t *testing.T, s *Server) *cage.EgressGate {
	t.Helper()
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	grantTestGate(t, gate)
	s.publishGate(gate.Status())
	return gate
}

func TestHostCLIBuiltInToolReportsConflictWithLegacyClaudeAccountName(t *testing.T) {
	s := agentTestController(t)
	// Persist raw legacy claude-accounts.json containing saved names colliding
	// with newly reserved Built-in Tool commands ("codex" and "AGY").
	raw := map[string]any{
		"last_number": 4,
		"accounts": []map[string]any{
			{
				"id":     strings.Repeat("a", 24),
				"number": 2,
				"name":   "codex",
				"label":  "Legacy Codex Account",
				"email":  "legacy-codex@example.test",
				"source": "managed",
				"status": "ready",
			},
			{
				"id":     strings.Repeat("b", 24),
				"number": 4,
				"name":   "AGY",
				"label":  "Legacy Agy Account",
				"email":  "legacy-agy@example.test",
				"source": "managed",
				"status": "ready",
			},
		},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.profile, "claude-accounts.json"), data, 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()

	// Running `cage codex` or `cage agy` must surface a clear, actionable conflict
	// diagnostic instead of silently misrouting or booting a cold VM.
	for _, tc := range []struct {
		tool   string
		number string
	}{
		{"codex", "#2"},
		{"agy", "#4"},
	} {
		code, err := HostCLIWithOptions(ctx, s.configPath, "run", []string{"-p", "hello"}, HostCLIOptions{Tool: tc.tool}, null, null, null)
		if code == 0 || err == nil {
			t.Fatalf("%s unexpectedly succeeded despite conflicting Claude account: code=%d err=%v", tc.tool, code, err)
		}
		msg := err.Error()
		for _, want := range []string{tc.tool, tc.number, "cage account rename " + tc.number, "cage account run " + tc.number} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s conflict diagnostic missing %q: %s", tc.tool, want, msg)
			}
		}
	}
	if s.jobs.snapshot().ID != "" || s.vmRunning() {
		t.Fatal("account name conflict unexpectedly booted the VM")
	}

	// Direct /api/host-cli WebSocket call must also reject on conflict.
	s.ready = true
	openTestEgressGate(t, s)
	client, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	var out, stderr bytes.Buffer
	code, err := cliExchange(ctx, client, hostCLIRequest{Tool: "codex", Action: "run", Args: []string{"--version"}}, strings.NewReader(""), &out, &stderr, nil)
	if code == 0 || err == nil || !strings.Contains(err.Error(), "cage account rename #2") {
		t.Fatalf("direct /api/host-cli codex conflict: code=%d err=%v stderr=%s", code, err, stderr.String())
	}

	// `cage account list` must also warn about the reserved-command collision.
	out.Reset()
	stderr.Reset()
	code, err = cliExchange(ctx, client, hostCLIRequest{Action: "accounts"}, strings.NewReader(""), &out, &stderr, nil)
	if code != 0 || err != nil {
		t.Fatalf("account list failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), "cage account rename") || !strings.Contains(out.String(), "codex") {
		t.Fatalf("account list did not report reserved tool name collision:\n%s", out.String())
	}

	// Renaming #2 resolves the codex conflict cleanly.
	out.Reset()
	code, err = cliExchange(ctx, client, hostCLIRequest{Action: "rename-account", Account: "#2", Name: "claude-work"}, strings.NewReader(""), &out, &stderr, nil)
	if code != 0 || err != nil {
		t.Fatalf("rename #2 failed: code=%d err=%v", code, err)
	}
	if conflict, err := s.conflictingClaudeAccountForTool("codex"); err != nil || conflict != nil {
		t.Fatalf("conflict persisted after rename: %+v %v", conflict, err)
	}
}

func TestBackgroundClaudeAccountSavePreservesReservedCommandConflictUntilRenamed(t *testing.T) {
	s := testServer(t)
	raw := map[string]any{
		"last_number": 4,
		"accounts": []map[string]any{
			{
				"id":     strings.Repeat("a", 24),
				"number": 2,
				"name":   "codex",
				"label":  "Legacy Codex Account",
				"email":  "legacy-codex@example.test",
				"source": "managed",
				"status": "ready",
			},
			{
				"id":     strings.Repeat("b", 24),
				"number": 4,
				"name":   "AGY",
				"label":  "Legacy Agy Account",
				"email":  "legacy-agy@example.test",
				"source": "managed",
				"status": "ready",
			},
		},
	}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.profile, "claude-accounts.json"), data, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate a background quota refresh: load, mutate quota, and save back to disk.
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatalf("loadClaudeAccounts: %v", err)
	}
	now := time.Now()
	list.Accounts[0].mergeQuota(&claudeQuota{
		ObservedAt: now.Unix(),
		FiveHour:   &claudeWindow{UsedPercentage: 12, ResetsAt: now.Add(time.Hour).Unix()},
	}, now)
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatalf("saveClaudeAccounts: %v", err)
	}

	// Conflict detection must survive background saves for both codex and agy.
	for _, tc := range []struct {
		tool   string
		number uint32
	}{
		{"codex", 2},
		{"agy", 4},
	} {
		adapter, err := s.resolveToolAdapter(tc.tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.checkToolAccountConflict(adapter); err == nil {
			t.Fatalf("background save defeated checkToolAccountConflict for %q", tc.tool)
		}
		conflict, err := s.conflictingClaudeAccountForTool(tc.tool)
		if err != nil || conflict == nil || conflict.Number != tc.number {
			t.Fatalf("conflictingClaudeAccountForTool(%q) = (%+v, %v), want account #%d", tc.tool, conflict, err, tc.number)
		}
	}

	// Explicit rename via list.change (Workbench UI path) clears the conflict cleanly.
	list, err = s.loadClaudeAccounts()
	if err != nil {
		t.Fatal(err)
	}
	newName := "claude-work"
	if err := list.change(claudeAccountInput{Action: "update", ID: strings.Repeat("a", 24), Name: &newName}); err != nil {
		t.Fatalf("list.change rename: %v", err)
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	if conflict, err := s.conflictingClaudeAccountForTool("codex"); err != nil || conflict != nil {
		t.Fatalf("codex conflict persisted after explicit rename: %+v %v", conflict, err)
	}
	// Unrenamed agy account must still report its conflict.
	if conflict, err := s.conflictingClaudeAccountForTool("agy"); err != nil || conflict == nil {
		t.Fatalf("unrenamed agy conflict lost after renaming codex account: %+v %v", conflict, err)
	}
}

func TestHostCLICodexAndAgyFailClosedOnEgressAndExemptHelpVersion(t *testing.T) {
	s := agentTestController(t)
	s.ready = true
	markTestVMRunning(t, s)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()

	// Closed egress gate: normal codex and agy runs must fail closed on HostCLIWithOptions.
	for _, tc := range []struct {
		tool string
		args []string
	}{
		{"codex", []string{"-p", "work", "explain main.go"}},
		{"agy", []string{"-p", "explain main.go"}},
	} {
		code, err := HostCLIWithOptions(ctx, s.configPath, "run", tc.args, HostCLIOptions{Tool: tc.tool}, null, null, null)
		if code == 0 || err == nil || !strings.Contains(err.Error(), "出口网关") {
			t.Fatalf("%s with closed egress: code=%d err=%v", tc.tool, code, err)
		}
	}

	// Paused network: must fail closed with paused diagnostic on both client and server.
	s.networkPaused = true
	for _, tool := range []string{"codex", "agy"} {
		code, err := HostCLIWithOptions(ctx, s.configPath, "run", []string{"exec", "hi"}, HostCLIOptions{Tool: tool}, null, null, null)
		if code == 0 || err == nil || !strings.Contains(err.Error(), "暂停联网") {
			t.Fatalf("%s with paused network: code=%d err=%v", tool, code, err)
		}
	}

	// Direct /api/host-cli WebSocket call must also enforce fail-closed on the server side.
	client, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	for _, tool := range []string{"codex", "agy"} {
		var out, stderr bytes.Buffer
		code, err := cliExchange(ctx, client, hostCLIRequest{Tool: tool, Action: "run", Directory: t.TempDir(), Args: []string{"-p", "hi"}}, strings.NewReader(""), &out, &stderr, nil)
		if code == 0 || err == nil || !strings.Contains(err.Error(), "暂停联网") {
			t.Fatalf("server /api/host-cli %s paused egress: code=%d err=%v", tool, code, err)
		}
	}
	if projects, err := s.projectPaths(); err != nil || len(projects) != 0 {
		t.Fatalf("fail-closed run shared a project: %v %v", projects, err)
	}
}

func TestToolsUpdateHTTPSHostsCoversAllThreeBuiltInTools(t *testing.T) {
	hosts := toolsUpdateHTTPSHosts()
	for _, want := range []string{
		"registry.npmjs.org",
		"cdn.npmmirror.com",
		"antigravity-cli-auto-updater-974169037036.us-central1.run.app",
		"storage.googleapis.com",
	} {
		if !slices.Contains(hosts, want) {
			t.Errorf("toolsUpdateHTTPSHosts() = %q, missing %q", hosts, want)
		}
	}
}
