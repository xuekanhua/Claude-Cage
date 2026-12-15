package sshbridge_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

func startFakeTCPUpstream(t *testing.T, handler func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				handler(c)
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func dialRelay(t *testing.T, relayAddr, connectLine string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relayAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.WriteString(conn, connectLine+"\n"); err != nil {
		t.Fatalf("write connect line: %v", err)
	}
	r := bufio.NewReader(conn)
	resp, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read relay response: %v", err)
	}
	return conn, r, strings.TrimSpace(resp)
}

func TestRelay_AllowlistLoopbackDenyAndSSHBannerVerification(t *testing.T) {
	var sshDials atomic.Int32
	sshUpstream := startFakeTCPUpstream(t, func(c net.Conn) {
		sshDials.Add(1)
		_, _ = io.WriteString(c, "SSH-2.0-FakeOpenSSH_9.6\r\n")
		line, err := bufio.NewReader(c).ReadString('\n')
		if err == nil {
			_, _ = io.WriteString(c, "ECHO:"+line)
		}
	})

	httpUpstream := startFakeTCPUpstream(t, func(c net.Conn) {
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nhi")
	})

	silentUpstream := startFakeTCPUpstream(t, func(c net.Conn) {
		time.Sleep(2 * time.Second)
	})

	token := "test-relay-secret-token-0123456789abcdef"
	relay, err := sshbridge.StartRelay(sshbridge.RelayOptions{
		Token:         token,
		BannerTimeout: 250 * time.Millisecond,
		Allowlist: []sshbridge.Target{
			{Host: "prod.internal", Port: 2222},
			{Host: "bastion.internal", Port: 2200},
			{Host: "http-disguised.internal", Port: 22},
			{Host: "silent.internal", Port: 22},
			// Even if loopback somehow enters allowlist, Relay MUST hard-deny it.
			{Host: "localhost", Port: 22},
			{Host: "127.0.0.1", Port: 22},
			{Host: "::1", Port: 22},
		},
		DialUpstream: func(ctx context.Context, host string, port int) (net.Conn, error) {
			switch fmt.Sprintf("%s:%d", host, port) {
			case "prod.internal:2222", "bastion.internal:2200":
				return (&net.Dialer{}).DialContext(ctx, "tcp", sshUpstream)
			case "http-disguised.internal:22":
				return (&net.Dialer{}).DialContext(ctx, "tcp", httpUpstream)
			case "silent.internal:22":
				return (&net.Dialer{}).DialContext(ctx, "tcp", silentUpstream)
			default:
				return nil, fmt.Errorf("unexpected upstream dial: %s:%d", host, port)
			}
		},
	})
	if err != nil {
		t.Fatalf("StartRelay: %v", err)
	}
	t.Cleanup(func() { _ = relay.Close() })

	// 1. Allowlisted SSH target succeeds, replays SSH- banner, and streams bidirectionally.
	conn, r, resp := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT prod.internal 2222 %s", token))
	if resp != "OK" {
		t.Fatalf("expected OK for allowlisted SSH target, got %q", resp)
	}
	banner, err := r.ReadString('\n')
	if err != nil || strings.TrimSpace(banner) != "SSH-2.0-FakeOpenSSH_9.6" {
		t.Fatalf("expected replayed SSH banner, got %q err=%v", banner, err)
	}
	if _, err := io.WriteString(conn, "SSH-2.0-Client\r\n"); err != nil {
		t.Fatal(err)
	}
	echo, err := r.ReadString('\n')
	if err != nil || strings.TrimSpace(echo) != "ECHO:SSH-2.0-Client" {
		t.Fatalf("expected echoed SSH payload, got %q err=%v", echo, err)
	}

	// 2. ProxyJump hop target in allowlist succeeds.
	_, r2, resp2 := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT bastion.internal 2200 %s", token))
	if resp2 != "OK" {
		t.Fatalf("expected OK for ProxyJump hop target, got %q", resp2)
	}
	banner2, err := r2.ReadString('\n')
	if err != nil || !strings.HasPrefix(banner2, "SSH-2.0-") {
		t.Fatalf("expected SSH banner from ProxyJump hop, got %q err=%v", banner2, err)
	}

	dialsBeforeDenied := sshDials.Load()

	// 3. Invalid token rejected.
	_, _, respBadTok := dialRelay(t, relay.Addr(), "CONNECT prod.internal 2222 wrong-token")
	if !strings.HasPrefix(respBadTok, "ERR ") {
		t.Fatalf("expected ERR for bad token, got %q", respBadTok)
	}

	// 4. Unlisted target & unlisted port rejected.
	for _, req := range []string{
		fmt.Sprintf("CONNECT evil.example.com 22 %s", token),
		fmt.Sprintf("CONNECT prod.internal 80 %s", token),
	} {
		_, _, respUnlisted := dialRelay(t, relay.Addr(), req)
		if !strings.HasPrefix(respUnlisted, "ERR ") {
			t.Fatalf("expected ERR for unlisted %q, got %q", req, respUnlisted)
		}
	}

	// 5. Loopback and unspecified targets hard-denied even when present in allowlist.
	for _, host := range []string{"localhost", "LOCALHOST.", "foo.localhost", "127.0.0.1", "127.0.1.1", "::1", "0.0.0.0", "::"} {
		_, _, respLoop := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT %s 22 %s", host, token))
		if !strings.HasPrefix(respLoop, "ERR ") {
			t.Fatalf("expected ERR for loopback host %q, got %q", host, respLoop)
		}
	}

	if sshDials.Load() != dialsBeforeDenied {
		t.Fatalf("denied requests must not dial upstream: before=%d after=%d", dialsBeforeDenied, sshDials.Load())
	}

	// 6. Non-SSH HTTP upstream rejected on banner check.
	_, _, respHTTP := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT http-disguised.internal 22 %s", token))
	if !strings.HasPrefix(respHTTP, "ERR ") {
		t.Fatalf("expected ERR for non-SSH HTTP server, got %q", respHTTP)
	}

	// 7. Silent non-SSH upstream rejected on banner timeout.
	_, _, respSilent := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT silent.internal 22 %s", token))
	if !strings.HasPrefix(respSilent, "ERR ") {
		t.Fatalf("expected ERR for silent non-SSH server, got %q", respSilent)
	}

	// 8. Live allowlist update removes prod.internal and adds new target.
	relay.SetAllowlist([]sshbridge.Target{{Host: "bastion.internal", Port: 2200}})
	_, _, respRevoked := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT prod.internal 2222 %s", token))
	if !strings.HasPrefix(respRevoked, "ERR ") {
		t.Fatalf("expected ERR after revoking prod.internal from allowlist, got %q", respRevoked)
	}
}

func TestRelay_DeniesDNSResolvingToLoopback(t *testing.T) {
	token := "dns-rebind-test-token"
	relay, err := sshbridge.StartRelay(sshbridge.RelayOptions{
		Token:     token,
		Allowlist: []sshbridge.Target{{Host: "rebind.internal", Port: 22}},
		LookupIP: func(ctx context.Context, host string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		},
	})
	if err != nil {
		t.Fatalf("StartRelay: %v", err)
	}
	t.Cleanup(func() { _ = relay.Close() })

	_, _, resp := dialRelay(t, relay.Addr(), fmt.Sprintf("CONNECT rebind.internal 22 %s", token))
	if !strings.HasPrefix(resp, "ERR ") {
		t.Fatalf("expected ERR when DNS resolves to 127.0.0.1, got %q", resp)
	}
}
