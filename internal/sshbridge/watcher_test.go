package sshbridge_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func waitForSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for watcher event: %s", label)
	}
}

func drainSignals(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func TestWatcher_ConfigIncludeKeysAndDebounce(t *testing.T) {
	tmp := t.TempDir()
	sshDir := filepath.Join(tmp, "host-ssh")
	incDir := filepath.Join(sshDir, "conf.d")
	hostConfig := filepath.Join(sshDir, "config")
	incFile := filepath.Join(incDir, "work.conf")
	keysDir := filepath.Join(tmp, "profile", "ssh", "keys")

	writeFile(t, incFile, "Host work\n  HostName 10.1.0.10\n")
	writeFile(t, hostConfig, "Include conf.d/*.conf\n\nHost prod\n  HostName 10.1.0.1\n")
	if err := os.MkdirAll(keysDir, 0700); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	notify := make(chan struct{}, 16)
	w, err := sshbridge.NewWatcher(sshbridge.WatcherOptions{
		HostConfigPath: hostConfig,
		KeysDir:        keysDir,
		Debounce:       60 * time.Millisecond,
		OnChange: func(_ context.Context) {
			calls.Add(1)
			select {
			case notify <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	defer func() { _ = w.Close() }()

	// 1. Rapid burst of writes to host SSH config should coalesce via debounce.
	for _, port := range []string{"2201", "2202", "2203"} {
		writeFile(t, hostConfig, "Include conf.d/*.conf\n\nHost prod\n  HostName 10.1.0.1\n  Port "+port+"\n")
		time.Sleep(10 * time.Millisecond)
	}
	waitForSignal(t, notify, "host config edit")
	time.Sleep(150 * time.Millisecond)
	if got := calls.Load(); got > 2 {
		t.Fatalf("expected rapid edits to debounce, got %d callbacks", got)
	}
	drainSignals(notify)

	// 2. Editing an Include'd file triggers OnChange.
	writeFile(t, incFile, "Host work\n  HostName 10.1.0.20\n")
	waitForSignal(t, notify, "included file edit")
	drainSignals(notify)

	// 3. Adding a private key into dedicated keysDir triggers OnChange.
	writeFile(t, filepath.Join(keysDir, "prod_key"), "PRIVATE-KEY")
	waitForSignal(t, notify, "keys dir file add")
	drainSignals(notify)

	// 4. Close stops watcher cleanly; subsequent writes do not trigger callbacks.
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	before := calls.Load()
	writeFile(t, filepath.Join(keysDir, "prod_key"), "PRIVATE-KEY-2")
	time.Sleep(150 * time.Millisecond)
	if after := calls.Load(); after != before {
		t.Fatalf("watcher fired after Close: before=%d after=%d", before, after)
	}
}

func TestWatcher_MissingDirectoriesCreatedLater(t *testing.T) {
	tmp := t.TempDir()
	hostConfig := filepath.Join(tmp, "missing-ssh", "config")
	keysDir := filepath.Join(tmp, "profile", "ssh", "keys")

	notify := make(chan struct{}, 16)
	w, err := sshbridge.NewWatcher(sshbridge.WatcherOptions{
		HostConfigPath: hostConfig,
		KeysDir:        keysDir,
		Debounce:       50 * time.Millisecond,
		OnChange: func(_ context.Context) {
			select {
			case notify <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("NewWatcher with missing directories must succeed, got: %v", err)
	}
	defer func() { _ = w.Close() }()

	// Creating ~/.ssh/config later should fire OnChange and promote ~/.ssh into watched dirs.
	writeFile(t, hostConfig, "Host late\n  HostName 10.9.0.1\n")
	waitForSignal(t, notify, "late ssh config creation")
	drainSignals(notify)

	// Creating keysDir and adding a key later should also fire OnChange.
	writeFile(t, filepath.Join(keysDir, "late_key"), "KEY-DATA")
	waitForSignal(t, notify, "late keys dir creation")
}
