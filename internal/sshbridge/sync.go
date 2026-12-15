package sshbridge

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"al.essio.dev/pkg/shellescape"
)

//go:embed guest_sync.py
var guestSyncScript string

//go:embed guest_proxy.py
var guestProxyScript string

// GuestRunner is the narrow seam used to push SSH config & keys into the Sandbox VM
// over the existing VM SSH control channel (satisfied by workbench.Guest).
type GuestRunner interface {
	QuickInput(ctx context.Context, script string, input []byte, limit int) (stdout []byte, stderr string, err error)
}

// GuestSyncPayload is serialized as JSON over stdin to the guest sync script so keys
// and tokens never appear in process arguments.
type GuestSyncPayload struct {
	Enabled       bool
	GuestConfig   string
	RelayEndpoint string
	RelayToken    string
	Keys          map[string][]byte
}

// GuestSyncResult reports the guest work user's home and synced state after atomic write.
type GuestSyncResult struct {
	WorkHome   string   `json:"work_home"`
	SocketPath string   `json:"socket_path"`
	SyncedKeys []string `json:"synced_keys"`
}

type wireGuestSyncPayload struct {
	Enabled       bool              `json:"enabled"`
	GuestConfig   string            `json:"guest_config,omitempty"`
	ProxyScript   string            `json:"proxy_script,omitempty"`
	RelayEndpoint string            `json:"relay_endpoint,omitempty"`
	RelayToken    string            `json:"relay_token,omitempty"`
	Keys          map[string]string `json:"keys,omitempty"`
}

// SyncGuest atomically writes (or removes, when Enabled is false) the Host SSH Bridge
// config, relay helper, token, and user-placed keys inside the guest WorkUser's $HOME/.ssh/
// with strict 0700/0600 permissions while leaving known_hosts untouched.
func SyncGuest(ctx context.Context, guest GuestRunner, payload GuestSyncPayload) (GuestSyncResult, error) {
	wire := wireGuestSyncPayload{
		Enabled:       payload.Enabled,
		GuestConfig:   payload.GuestConfig,
		RelayEndpoint: payload.RelayEndpoint,
		RelayToken:    payload.RelayToken,
	}
	if payload.Enabled {
		wire.ProxyScript = guestProxyScript
		if len(payload.Keys) > 0 {
			wire.Keys = make(map[string]string, len(payload.Keys))
			for name, data := range payload.Keys {
				wire.Keys[name] = base64.StdEncoding.EncodeToString(data)
			}
		}
	}
	raw, err := json.Marshal(wire)
	if err != nil {
		return GuestSyncResult{}, err
	}
	cmd := "exec /usr/bin/python3 -I -c " + shellescape.Quote(guestSyncScript)
	stdout, stderr, err := guest.QuickInput(ctx, cmd, raw, 32<<10)
	if err != nil {
		detail := strings.TrimSpace(stderr)
		if detail != "" {
			return GuestSyncResult{}, fmt.Errorf("sync guest ssh config: %w (%s)", err, detail)
		}
		return GuestSyncResult{}, fmt.Errorf("sync guest ssh config: %w", err)
	}
	var res GuestSyncResult
	if err := json.Unmarshal(stdout, &res); err != nil {
		return GuestSyncResult{}, fmt.Errorf("parse guest ssh sync result: %w", err)
	}
	return res, nil
}
