package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

func TestWorkbenchResolvesClaudeViaToolAdapterRegistry(t *testing.T) {
	s := testServer(t)

	def, err := s.resolveToolAdapter("")
	if err != nil || def.Identity().ID != tooladapter.ClaudeToolID {
		t.Fatalf("resolveToolAdapter(\"\") = %v, %v", def, err)
	}
	explicit, err := s.resolveToolAdapter("claude")
	if err != nil || explicit.Identity().ID != tooladapter.ClaudeToolID {
		t.Fatalf("resolveToolAdapter(\"claude\") = %v, %v", explicit, err)
	}
	if _, err := s.resolveToolAdapter("nonexistent-tool"); err == nil {
		t.Fatal("resolveToolAdapter accepted unknown tool")
	}
}

func TestHostCLIRequestOmitsDefaultToolAndRejectsUnknownTool(t *testing.T) {
	plain, err := json.Marshal(hostCLIRequest{Action: "run", Args: []string{"-p", "hi"}, TTY: false})
	if err != nil || bytes.Contains(plain, []byte(`"Tool"`)) {
		t.Fatalf("default request wire format changed: %s %v", plain, err)
	}

	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	code, err := HostCLIWithOptions(
		context.Background(),
		filepath.Join(t.TempDir(), "config.json"),
		"run",
		[]string{"--version"},
		HostCLIOptions{Tool: "nonexistent-tool"},
		null, null, null,
	)
	if code != 2 || err == nil {
		t.Fatalf("HostCLIWithOptions accepted unknown tool: code=%d err=%v", code, err)
	}

	s := agentTestController(t)
	s.ready = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := agentConnect(ctx, s.configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()
	var out, stderr bytes.Buffer
	code, err = cliExchange(ctx, client, hostCLIRequest{Action: "run", Tool: "nonexistent-tool", Args: []string{"--version"}}, strings.NewReader(""), &out, &stderr, nil)
	if code == 0 || err == nil {
		t.Fatalf("host-cli websocket accepted unknown tool: code=%d err=%v stderr=%s", code, err, stderr.String())
	}
}
