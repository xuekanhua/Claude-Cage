package sshbridge_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func TestStore_DefaultOffAndNewHostAliasStaysUnchecked(t *testing.T) {
	tmp := t.TempDir()
	profileDir := filepath.Join(tmp, "profile")
	hostConfig := filepath.Join(tmp, "host-ssh", "config")

	writeFile(t, hostConfig, `
Host alpha
  HostName 10.0.0.1
  User dev
  IdentityFile ~/.ssh/alpha_key
`)

	// 1. Default state with no ssh-bridge.json must be disabled and empty.
	cfg, err := sshbridge.LoadConfig(profileDir)
	if err != nil {
		t.Fatalf("LoadConfig missing: %v", err)
	}
	if cfg.Enabled || len(cfg.ApprovedAliases) != 0 {
		t.Fatalf("expected default disabled & empty, got %+v", cfg)
	}

	status, _, err := sshbridge.Inspect(profileDir, hostConfig)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if status.Enabled {
		t.Fatalf("expected status.Enabled=false by default")
	}
	if len(status.Allowlist) != 0 {
		t.Fatalf("disabled bridge must have empty allowlist, got %+v", status.Allowlist)
	}
	if len(status.Aliases) != 1 || status.Aliases[0].Name != "alpha" || status.Aliases[0].Approved {
		t.Fatalf("unexpected aliases: %+v", status.Aliases)
	}

	// 2. Enable and approve alpha, persist to ssh-bridge.json.
	enabled := true
	parsed, err := sshbridge.ParseHostConfig(hostConfig)
	if err != nil {
		t.Fatal(err)
	}
	next, err := sshbridge.ApplySelection(cfg, parsed, sshbridge.SelectionUpdate{
		Enabled:    &enabled,
		AddAliases: []string{"alpha"},
	})
	if err != nil {
		t.Fatalf("ApplySelection: %v", err)
	}
	if err := sshbridge.SaveConfig(profileDir, next); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profileDir, "ssh-bridge.json")); err != nil {
		t.Fatalf("expected ssh-bridge.json persisted: %v", err)
	}

	// 3. Add a new Host beta to host ~/.ssh/config: beta must remain unchecked!
	writeFile(t, hostConfig, `
Host alpha
  HostName 10.0.0.1
  User dev
  IdentityFile ~/.ssh/alpha_key

Host beta
  HostName 10.0.0.2
  User ops
`)
	status2, plan2, err := sshbridge.Inspect(profileDir, hostConfig)
	if err != nil {
		t.Fatalf("Inspect after host edit: %v", err)
	}
	if !status2.Enabled {
		t.Fatalf("expected enabled=true")
	}
	if !slices.Equal(status2.ApprovedAliases, []string{"alpha"}) {
		t.Fatalf("expected only alpha approved, got %v", status2.ApprovedAliases)
	}
	for _, a := range status2.Aliases {
		if a.Name == "beta" && a.Approved {
			t.Fatalf("newly discovered alias beta must remain unchecked by default")
		}
		if a.Name == "beta" && !a.IsNew {
			t.Fatalf("newly discovered alias beta must be marked IsNew=true, got %+v", a)
		}
		if a.Name == "alpha" && !a.Approved {
			t.Fatalf("alpha should remain approved")
		}
		if a.Name == "alpha" && a.IsNew {
			t.Fatalf("previously known alias alpha must not be marked IsNew, got %+v", a)
		}
	}
	if len(plan2.Allowlist) != 1 || plan2.Allowlist[0].Host != "10.0.0.1" {
		t.Fatalf("allowlist should only contain alpha (10.0.0.1), got %+v", plan2.Allowlist)
	}

	// 4. Reject unknown alias explicitly.
	if _, err := sshbridge.ApplySelection(next, parsed, sshbridge.SelectionUpdate{
		AddAliases: []string{"does-not-exist"},
	}); err == nil {
		t.Fatalf("expected error for unknown alias")
	}
}
