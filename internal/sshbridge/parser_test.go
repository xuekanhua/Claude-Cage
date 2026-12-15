package sshbridge_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestParseAndBuildSyncPlan_RecursiveIncludeAndSanitization(t *testing.T) {
	tmp := t.TempDir()
	hostSSHDir := filepath.Join(tmp, "host-ssh")
	keysDir := filepath.Join(tmp, "cage-keys")
	if err := os.MkdirAll(keysDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Host private key exists ONLY in host ~/.ssh (must NEVER be copied!).
	writeFile(t, filepath.Join(hostSSHDir, "secret_only_in_host"), "HOST-SECRET-DO-NOT-COPY")
	// User manually placed prod_key in ~/.claude-cage/ssh/keys/.
	writeFile(t, filepath.Join(keysDir, "prod_key"), "CAGE-PLACED-PROD-KEY")
	// Symlink inside keysDir pointing to host ~/.ssh must be rejected/ignored.
	if err := os.Symlink(filepath.Join(hostSSHDir, "secret_only_in_host"), filepath.Join(keysDir, "symlink_key")); err != nil {
		t.Fatal(err)
	}

	// Main config with recursive Include (glob + nested include + cycle).
	writeFile(t, filepath.Join(hostSSHDir, "config"), `
Include conf.d/*.conf
Include nonexistent/*.conf

Host *
  UseKeychain yes
  AddKeysToAgent yes
  ServerAliveInterval 60
  UserKnownHostsFile ~/.ssh/host_known_hosts
  IdentityAgent "~/Library/Group Containers/2BUA8C4S2C.com.1password/t/agent.sock"

Host prod
  HostName 10.20.30.40
  Port 2222
  User deploy
  UseKeychain yes
  IdentityFile ~/.ssh/prod_key
  IdentitiesOnly yes

Host with-proxycmd
  HostName git.internal.corp
  User git
  ProxyCommand cloudflared access ssh --hostname %h
  IdentityFile ~/.ssh/secret_only_in_host
  IdentityFile ~/.ssh/symlink_key
`)

	writeFile(t, filepath.Join(hostSSHDir, "conf.d", "01-jump.conf"), `
Include nested/02-app.conf

Host bastion
  HostName bastion.internal.corp
  Port 2200
  User ops
  IdentityFile ~/.ssh/bastion_key
`)

	writeFile(t, filepath.Join(hostSSHDir, "conf.d", "nested", "02-app.conf"), `
# Self-referencing cycle must not loop forever.
Include ../../config

Host app-behind-jump
  HostName 10.99.0.15
  Port 22
  User app
  ProxyJump bastion
  IdentityFile ~/.ssh/prod_key
`)

	parsed, err := sshbridge.ParseHostConfig(filepath.Join(hostSSHDir, "config"))
	if err != nil {
		t.Fatalf("ParseHostConfig failed: %v", err)
	}

	// Wildcard "Host *" must not appear as a selectable alias.
	var names []string
	for _, a := range parsed.Aliases {
		names = append(names, a.Name)
	}
	for _, want := range []string{"prod", "with-proxycmd", "bastion", "app-behind-jump"} {
		if !slices.Contains(names, want) {
			t.Fatalf("expected alias %q in %v", want, names)
		}
	}
	if slices.Contains(names, "*") {
		t.Fatalf("wildcard '*' must not be surfaced as selectable alias: %v", names)
	}

	// Approve prod, with-proxycmd, and app-behind-jump (note: bastion is NOT directly approved,
	// but MUST be pulled into allowlist & guest config as a ProxyJump hop!).
	plan, err := sshbridge.BuildSyncPlan(parsed, []string{"prod", "with-proxycmd", "app-behind-jump"}, keysDir)
	if err != nil {
		t.Fatalf("BuildSyncPlan failed: %v", err)
	}

	// 1. macOS-only & host-state directives must be stripped from rendered guest config.
	for _, forbidden := range []string{"UseKeychain", "UserKnownHostsFile", "IdentityAgent", "cloudflared"} {
		if strings.Contains(plan.GuestConfig, forbidden) {
			t.Errorf("guest config must not contain %q:\n%s", forbidden, plan.GuestConfig)
		}
	}

	// 2. Safe directives preserved (e.g. ServerAliveInterval 60, IdentitiesOnly yes).
	if !strings.Contains(plan.GuestConfig, "ServerAliveInterval 60") {
		t.Errorf("expected inherited ServerAliveInterval 60 in guest config:\n%s", plan.GuestConfig)
	}
	if !strings.Contains(plan.GuestConfig, "IdentitiesOnly yes") {
		t.Errorf("expected IdentitiesOnly yes in guest config:\n%s", plan.GuestConfig)
	}

	// 3. ProxyJump chain preserved AND jump hop (bastion) included in both guest config & allowlist.
	if !strings.Contains(plan.GuestConfig, "ProxyJump bastion") {
		t.Errorf("expected ProxyJump bastion preserved in guest config:\n%s", plan.GuestConfig)
	}
	if !strings.Contains(plan.GuestConfig, "Host bastion") {
		t.Errorf("expected jump hop Host bastion rendered in guest config:\n%s", plan.GuestConfig)
	}
	wantTargets := []sshbridge.Target{
		{Host: "10.20.30.40", Port: 2222},
		{Host: "git.internal.corp", Port: 22},
		{Host: "bastion.internal.corp", Port: 2200},
		{Host: "10.99.0.15", Port: 22},
	}
	for _, wt := range wantTargets {
		if !slices.Contains(plan.Allowlist, wt) {
			t.Errorf("expected allowlist to contain %+v, got %+v", wt, plan.Allowlist)
		}
	}

	// 4. Incompatible local ProxyCommand replaced with bridge ProxyCommand + structured warning.
	if !strings.Contains(plan.GuestConfig, "cage-bridge-proxy.py") {
		t.Errorf("expected bridge ProxyCommand in guest config:\n%s", plan.GuestConfig)
	}
	foundProxyWarning := false
	for _, w := range plan.Warnings {
		if w.Code == sshbridge.WarningProxyCommandReplaced && w.Alias == "with-proxycmd" && strings.Contains(w.Original, "cloudflared") {
			foundProxyWarning = true
		}
	}
	if !foundProxyWarning {
		t.Errorf("expected structured ProxyCommand replacement warning, got %+v", plan.Warnings)
	}

	// 5. IdentityFile rewritten to guest dedicated path; ONLY keys manually placed in keysDir synced.
	if !strings.Contains(plan.GuestConfig, "IdentityFile ~/.ssh/cage-keys/prod_key") {
		t.Errorf("expected rewritten IdentityFile for prod_key:\n%s", plan.GuestConfig)
	}
	if strings.Contains(plan.GuestConfig, "/host-ssh/") {
		t.Errorf("host ~/.ssh path leaked into guest config:\n%s", plan.GuestConfig)
	}
	if string(plan.Keys["prod_key"]) != "CAGE-PLACED-PROD-KEY" {
		t.Errorf("expected prod_key synced from keysDir, got keys=%v", plan.Keys)
	}
	if _, leaked := plan.Keys["secret_only_in_host"]; leaked {
		t.Fatalf("host ~/.ssh private key must NEVER be synced!")
	}
	if _, leaked := plan.Keys["symlink_key"]; leaked {
		t.Fatalf("symlink inside keysDir must NEVER be followed/synced!")
	}

	// 6. Missing keys reported non-blockingly with target keysDir hint.
	missingNames := map[string]bool{}
	for _, mk := range plan.MissingKeys {
		missingNames[mk.KeyName] = true
		if mk.KeysDir != keysDir {
			t.Errorf("expected MissingKey.KeysDir=%q, got %q", keysDir, mk.KeysDir)
		}
		if mk.ExpectedHostPath != filepath.Join(keysDir, mk.KeyName) {
			t.Errorf("unexpected ExpectedHostPath: %+v", mk)
		}
	}
	for _, wantMissing := range []string{"secret_only_in_host", "symlink_key", "bastion_key"} {
		if !missingNames[wantMissing] {
			t.Errorf("expected missing key %q in %+v", wantMissing, plan.MissingKeys)
		}
	}
	if missingNames["prod_key"] {
		t.Errorf("prod_key exists in keysDir and must not be reported missing")
	}
}

func TestBuildSyncPlan_MultiHopRawProxyJumpAndUnapprovedIsolation(t *testing.T) {
	tmp := t.TempDir()
	hostSSHDir := filepath.Join(tmp, "host-ssh")
	keysDir := filepath.Join(tmp, "cage-keys")
	if err := os.MkdirAll(keysDir, 0700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(hostSSHDir, "config"), `
Host unapproved-db
  HostName 10.0.9.9
  Port 2222

Host deep-server
  HostName 10.0.5.5
  User admin
  ProxyJump ops@10.0.1.1:2201,10.0.2.2
`)

	parsed, err := sshbridge.ParseHostConfig(filepath.Join(hostSSHDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := sshbridge.BuildSyncPlan(parsed, []string{"deep-server"}, keysDir)
	if err != nil {
		t.Fatal(err)
	}

	// Unapproved host must not appear in guest config or allowlist.
	if strings.Contains(plan.GuestConfig, "unapproved-db") || strings.Contains(plan.GuestConfig, "10.0.9.9") {
		t.Fatalf("unapproved alias leaked into guest config:\n%s", plan.GuestConfig)
	}
	for _, target := range plan.Allowlist {
		if target.Host == "10.0.9.9" {
			t.Fatalf("unapproved host leaked into allowlist: %+v", plan.Allowlist)
		}
	}

	// All ProxyJump raw hops + final target must be in allowlist.
	for _, wt := range []sshbridge.Target{
		{Host: "10.0.1.1", Port: 2201},
		{Host: "10.0.2.2", Port: 22},
		{Host: "10.0.5.5", Port: 22},
	} {
		if !slices.Contains(plan.Allowlist, wt) {
			t.Errorf("expected allowlist to contain %+v, got %+v", wt, plan.Allowlist)
		}
	}
	// First raw hop must get a synthetic Host block with bridge ProxyCommand so OpenSSH routes it through the bridge.
	if !strings.Contains(plan.GuestConfig, "Host 10.0.1.1") {
		t.Errorf("expected synthetic Host block for raw ProxyJump hop 10.0.1.1:\n%s", plan.GuestConfig)
	}
}

func TestBuildSyncPlan_FiltersLoopbackAndUnspecifiedTargetsFromAllowlist(t *testing.T) {
	tmp := t.TempDir()
	hostSSHDir := filepath.Join(tmp, "host-ssh")
	keysDir := filepath.Join(tmp, "cage-keys")
	if err := os.MkdirAll(keysDir, 0700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(hostSSHDir, "config"), `
Host local-v4
  HostName 127.0.0.1
  Port 2222

Host local-name
  HostName localhost

Host local-sub
  HostName dev.localhost

Host local-v6
  HostName ::1

Host unspec-v4
  HostName 0.0.0.0

Host unspec-v6
  HostName ::

Host valid-via-loopback-jump
  HostName 10.20.30.40
  Port 2200
  ProxyJump 127.0.0.1:2222
`)

	parsed, err := sshbridge.ParseHostConfig(filepath.Join(hostSSHDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := sshbridge.BuildSyncPlan(parsed, []string{
		"local-v4", "local-name", "local-sub", "local-v6", "unspec-v4", "unspec-v6", "valid-via-loopback-jump",
	}, keysDir)
	if err != nil {
		t.Fatal(err)
	}

	want := []sshbridge.Target{{Host: "10.20.30.40", Port: 2200}}
	if !slices.Equal(plan.Allowlist, want) {
		t.Fatalf("BuildSyncPlan allowlist = %+v, want only non-loopback target %+v", plan.Allowlist, want)
	}
}
