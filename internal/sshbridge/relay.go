package sshbridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultBannerTimeout = 5 * time.Second
	defaultDialTimeout   = 10 * time.Second
	maxConnectLineBytes  = 1024
	maxSSHBannerBytes    = 255
)

// RelayOptions configures a host-side allowlisted SSH-only TCP relay.
type RelayOptions struct {
	// ListenAddr defaults to "127.0.0.1:0".
	ListenAddr string
	// Token is the per-session secret required in every CONNECT handshake.
	// If empty, a random 32-byte hex token is generated automatically.
	Token string
	// Allowlist is the initial set of permitted (Host, Port) destinations.
	Allowlist []Target
	// BannerTimeout bounds how long the relay waits for an upstream "SSH-" banner.
	BannerTimeout time.Duration
	// DialTimeout bounds upstream TCP dial time.
	DialTimeout time.Duration
	// DialUpstream optionally overrides upstream TCP dialing (used in boundary tests).
	// Loopback host rejection and allowlist checks ALWAYS run before DialUpstream.
	DialUpstream func(ctx context.Context, host string, port int) (net.Conn, error)
	// LookupIP optionally overrides DNS resolution (used in DNS-rebinding tests).
	LookupIP func(ctx context.Context, host string) ([]net.IP, error)
}

// Relay is a host-side loopback TCP server that accepts authenticated CONNECT requests
// from the Sandbox VM and forwards ONLY allowlisted, non-loopback SSH connections.
type Relay struct {
	ln            net.Listener
	token         string
	bannerTimeout time.Duration
	dialTimeout   time.Duration
	dialUpstream  func(ctx context.Context, host string, port int) (net.Conn, error)
	lookupIP      func(ctx context.Context, host string) ([]net.IP, error)

	mu        sync.RWMutex
	allowlist map[Target]struct{}
	closed    bool
	conns     map[net.Conn]struct{}

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// GenerateRelayToken returns a 32-byte cryptographically random hex token.
func GenerateRelayToken() (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// StartRelay binds a loopback TCP listener and starts serving SSH-only relay requests.
func StartRelay(opts RelayOptions) (*Relay, error) {
	listenAddr := opts.ListenAddr
	if listenAddr == "" {
		listenAddr = "127.0.0.1:0"
	}
	token := opts.Token
	if token == "" {
		var err error
		token, err = GenerateRelayToken()
		if err != nil {
			return nil, err
		}
	}
	bannerTimeout := opts.BannerTimeout
	if bannerTimeout <= 0 {
		bannerTimeout = defaultBannerTimeout
	}
	dialTimeout := opts.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Relay{
		ln:            ln,
		token:         token,
		bannerTimeout: bannerTimeout,
		dialTimeout:   dialTimeout,
		dialUpstream:  opts.DialUpstream,
		lookupIP:      opts.LookupIP,
		allowlist:     make(map[Target]struct{}),
		conns:         make(map[net.Conn]struct{}),
		ctx:           ctx,
		cancel:        cancel,
	}
	r.SetAllowlist(opts.Allowlist)
	r.wg.Add(1)
	go r.acceptLoop()
	return r, nil
}

// Addr returns the host loopback TCP address the relay is listening on.
func (r *Relay) Addr() string {
	if r == nil || r.ln == nil {
		return ""
	}
	return r.ln.Addr().String()
}

// Token returns the per-session authentication token.
func (r *Relay) Token() string {
	if r == nil {
		return ""
	}
	return r.token
}

// SetAllowlist replaces the live allowlist atomically. Any loopback or unspecified
// targets are excluded even if passed here.
func (r *Relay) SetAllowlist(targets []Target) {
	next := make(map[Target]struct{}, len(targets))
	for _, t := range targets {
		if t.Port < 1 || t.Port > 65535 {
			continue
		}
		if IsLoopbackOrUnspecifiedHost(t.Host) {
			continue
		}
		next[t.Canonical()] = struct{}{}
	}
	r.mu.Lock()
	r.allowlist = next
	r.mu.Unlock()
}

// Close stops accepting new connections and terminates active relay sessions.
func (r *Relay) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	active := make([]net.Conn, 0, len(r.conns))
	for c := range r.conns {
		active = append(active, c)
	}
	r.mu.Unlock()

	r.cancel()
	err := r.ln.Close()
	for _, c := range active {
		_ = c.Close()
	}
	r.wg.Wait()
	return err
}

func (r *Relay) trackConn(c net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.conns[c] = struct{}{}
	return true
}

func (r *Relay) untrackConn(c net.Conn) {
	r.mu.Lock()
	delete(r.conns, c)
	r.mu.Unlock()
}

func (r *Relay) acceptLoop() {
	defer r.wg.Done()
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		if !r.trackConn(conn) {
			_ = conn.Close()
			return
		}
		r.wg.Add(1)
		go func(c net.Conn) {
			defer r.wg.Done()
			defer r.untrackConn(c)
			defer c.Close()
			r.handleConn(c)
		}(conn)
	}
}

func (r *Relay) isAllowed(host string, port int) bool {
	if IsLoopbackOrUnspecifiedHost(host) {
		return false
	}
	key := (Target{Host: host, Port: port}).Canonical()
	r.mu.RLock()
	_, ok := r.allowlist[key]
	r.mu.RUnlock()
	return ok
}

func (r *Relay) handleConn(client net.Conn) {
	_ = client.SetReadDeadline(time.Now().Add(r.bannerTimeout))
	clientReader := bufio.NewReaderSize(client, 4096)
	line, err := readBoundedLine(clientReader, maxConnectLineBytes)
	_ = client.SetReadDeadline(time.Time{})
	if err != nil {
		writeRelayErr(client, "invalid handshake")
		return
	}
	fields := strings.Fields(line)
	if len(fields) != 4 || fields[0] != "CONNECT" {
		writeRelayErr(client, "invalid request")
		return
	}
	host := fields[1]
	port, err := strconv.Atoi(fields[2])
	if err != nil || port < 1 || port > 65535 {
		writeRelayErr(client, "invalid port")
		return
	}
	presentedToken := fields[3]
	if subtle.ConstantTimeCompare([]byte(presentedToken), []byte(r.token)) != 1 {
		writeRelayErr(client, "unauthorized")
		return
	}
	if IsLoopbackOrUnspecifiedHost(host) {
		writeRelayErr(client, "loopback target denied")
		return
	}
	if !r.isAllowed(host, port) {
		writeRelayErr(client, "target not allowed")
		return
	}

	dialCtx, dialCancel := context.WithTimeout(r.ctx, r.dialTimeout)
	upstream, err := r.dialSafeUpstream(dialCtx, host, port)
	dialCancel()
	if err != nil {
		writeRelayErr(client, err.Error())
		return
	}
	defer upstream.Close()
	if !r.trackConn(upstream) {
		writeRelayErr(client, "relay closing")
		return
	}
	defer r.untrackConn(upstream)

	// Verify upstream responds with a genuine RFC 4253 "SSH-" protocol banner
	// before acknowledging OK or forwarding any client bytes.
	_ = upstream.SetReadDeadline(time.Now().Add(r.bannerTimeout))
	upstreamReader := bufio.NewReaderSize(upstream, 4096)
	banner, err := readSSHBanner(upstreamReader)
	if err != nil {
		writeRelayErr(client, "not an SSH server")
		return
	}
	_ = upstream.SetReadDeadline(time.Time{})
	_ = client.SetDeadline(time.Time{})

	if _, err := io.WriteString(client, "OK\n"); err != nil {
		return
	}
	if _, err := client.Write(banner); err != nil {
		return
	}

	// Bidirectional stream with half-close propagation.
	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(upstream, clientReader)
		closeWrite(upstream)
	}()
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(client, upstreamReader)
		closeWrite(client)
	}()
	pipeWG.Wait()
}

func (r *Relay) dialSafeUpstream(ctx context.Context, host string, port int) (net.Conn, error) {
	if r.dialUpstream != nil {
		return r.dialUpstream(ctx, host, port)
	}
	cleanHost := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(host), "["), "]")
	var ips []net.IP
	if addr, err := netip.ParseAddr(cleanHost); err == nil {
		unmapped := addr.Unmap()
		if unmapped.IsLoopback() || unmapped.IsUnspecified() {
			return nil, errors.New("loopback target denied")
		}
		ips = []net.IP{net.IP(unmapped.AsSlice())}
	} else {
		lookup := r.lookupIP
		if lookup == nil {
			lookup = func(ctx context.Context, h string) ([]net.IP, error) {
				return net.DefaultResolver.LookupIP(ctx, "ip", h)
			}
		}
		resolved, err := lookup(ctx, cleanHost)
		if err != nil {
			return nil, fmt.Errorf("resolve failed: %v", err)
		}
		if len(resolved) == 0 {
			return nil, errors.New("no addresses resolved")
		}
		for _, ip := range resolved {
			if isDisallowedIP(ip) {
				return nil, errors.New("loopback target denied")
			}
		}
		ips = resolved
	}

	dialer := &net.Dialer{Timeout: r.dialTimeout}
	var lastErr error
	for _, ip := range ips {
		addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("dial failed")
	}
	return nil, lastErr
}

// IsLoopbackOrUnspecifiedHost reports whether host refers to localhost, loopback, or unspecified addresses.
func IsLoopbackOrUnspecifiedHost(host string) bool {
	h := normalizeHost(host)
	if h == "" {
		return true
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		unmapped := addr.Unmap()
		return unmapped.IsLoopback() || unmapped.IsUnspecified()
	}
	return false
}

func isDisallowedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	unmapped := addr.Unmap()
	return unmapped.IsLoopback() || unmapped.IsUnspecified()
}

func readBoundedLine(r *bufio.Reader, maxLen int) (string, error) {
	var buf bytes.Buffer
	for {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '\n' {
			return strings.TrimRight(buf.String(), "\r"), nil
		}
		if buf.Len() >= maxLen {
			return "", errors.New("line too long")
		}
		buf.WriteByte(b)
	}
}

func readSSHBanner(r *bufio.Reader) ([]byte, error) {
	var buf bytes.Buffer
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		buf.WriteByte(b)
		if b == '\n' {
			line := buf.Bytes()
			if len(line) < 5 || !bytes.HasPrefix(line, []byte("SSH-")) {
				return nil, errors.New("invalid SSH banner")
			}
			return line, nil
		}
		if buf.Len() >= maxSSHBannerBytes {
			return nil, errors.New("SSH banner too long")
		}
	}
}

func writeRelayErr(conn net.Conn, reason string) {
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	reason = strings.ReplaceAll(strings.ReplaceAll(reason, "\r", " "), "\n", " ")
	_, _ = io.WriteString(conn, "ERR "+reason+"\n")
}

func closeWrite(conn net.Conn) {
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}
