package sshbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

const ConfigFilename = "ssh-bridge.json"

// ConfigPath returns the dedicated Host SSH Bridge config path inside a Cage profile directory.
func ConfigPath(profileDir string) string {
	return filepath.Join(profileDir, ConfigFilename)
}

// KeysDir returns the dedicated host directory where users manually place private keys to sync.
func KeysDir(profileDir string) string {
	return filepath.Join(profileDir, "ssh", "keys")
}

// EnsureKeysDir creates the dedicated keys directory with 0700 / private host ACLs.
func EnsureKeysDir(profileDir string) (string, error) {
	dir := KeysDir(profileDir)
	if err := host.EnsurePrivateDir(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// LoadConfig reads ssh-bridge.json. When the file does not exist, Host SSH Bridge
// defaults to disabled with no approved aliases.
func LoadConfig(profileDir string) (Config, error) {
	cfg := Config{
		Enabled:         false,
		ApprovedAliases: []string{},
	}
	path := ConfigPath(profileDir)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if info.Size() > 256*1024 {
		return cfg, errors.New("ssh-bridge.json 超过大小限制")
	}
	if err := host.CheckPrivateFile(path); err != nil {
		return cfg, err
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 256*1024+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{ApprovedAliases: []string{}}, fmt.Errorf("ssh-bridge.json 格式无效：%w", err)
	}
	cfg.ApprovedAliases = cleanAliases(cfg.ApprovedAliases)
	if len(cfg.KnownAliases) > 0 {
		cfg.KnownAliases = cleanAliases(cfg.KnownAliases)
	}
	return cfg, nil
}

// SaveConfig atomically writes ssh-bridge.json with strict private file permissions.
func SaveConfig(profileDir string, cfg Config) error {
	cfg.ApprovedAliases = cleanAliases(cfg.ApprovedAliases)
	if len(cfg.KnownAliases) > 0 {
		cfg.KnownAliases = cleanAliases(cfg.KnownAliases)
	}
	if err := host.EnsurePrivateDir(profileDir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(profileDir, ".ssh-bridge-*")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = host.ProtectFile(tmpPath); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, ConfigPath(profileDir)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// SelectionUpdate describes a requested mutation to Host SSH Bridge config.
type SelectionUpdate struct {
	Enabled        *bool
	ApproveAll     bool
	ReplaceAliases *[]string
	AddAliases     []string
	RemoveAliases  []string
}

// ApplySelection validates and merges a SelectionUpdate onto current Config.
// Newly discovered host aliases are never auto-approved unless ApproveAll is explicitly requested.
func ApplySelection(current Config, parsed *ParsedHostConfig, update SelectionUpdate) (Config, error) {
	next := Config{
		Enabled:         current.Enabled,
		ApprovedAliases: slices.Clone(cleanAliases(current.ApprovedAliases)),
		KnownAliases:    slices.Clone(cleanAliases(current.KnownAliases)),
	}
	if update.Enabled != nil {
		next.Enabled = *update.Enabled
	}
	if update.ApproveAll {
		var all []string
		if parsed != nil {
			for _, a := range parsed.Aliases {
				all = append(all, a.Name)
			}
		}
		next.ApprovedAliases = cleanAliases(all)
	} else if update.ReplaceAliases != nil {
		replaced := cleanAliases(*update.ReplaceAliases)
		if err := ValidateApprovedAliases(parsed, replaced); err != nil {
			return Config{}, err
		}
		next.ApprovedAliases = replaced
	}
	if len(update.AddAliases) > 0 {
		added := cleanAliases(update.AddAliases)
		if err := ValidateApprovedAliases(parsed, added); err != nil {
			return Config{}, err
		}
		for _, a := range added {
			if !slices.Contains(next.ApprovedAliases, a) {
				next.ApprovedAliases = append(next.ApprovedAliases, a)
			}
		}
	}
	if len(update.RemoveAliases) > 0 {
		removeSet := make(map[string]bool, len(update.RemoveAliases))
		for _, a := range cleanAliases(update.RemoveAliases) {
			removeSet[a] = true
		}
		var kept []string
		for _, a := range next.ApprovedAliases {
			if !removeSet[a] {
				kept = append(kept, a)
			}
		}
		next.ApprovedAliases = cleanAliases(kept)
	}
	if parsed != nil {
		known := make([]string, 0, len(parsed.Aliases)+len(next.ApprovedAliases))
		for _, a := range parsed.Aliases {
			known = append(known, a.Name)
		}
		known = append(known, next.ApprovedAliases...)
		next.KnownAliases = cleanAliases(known)
	}
	return next, nil
}

// Inspect loads persisted config, parses host SSH config, checks user-placed keys in KeysDir,
// and returns the shared Status view plus the SyncPlan for currently approved aliases.
func Inspect(profileDir, hostConfigPath string) (Status, *SyncPlan, error) {
	if strings.TrimSpace(hostConfigPath) == "" {
		hostConfigPath = DefaultHostConfigPath()
	}
	cfg, err := LoadConfig(profileDir)
	if err != nil {
		return Status{}, nil, err
	}
	keysDir := KeysDir(profileDir)
	parsed, err := ParseHostConfig(hostConfigPath)
	if err != nil {
		return Status{}, nil, err
	}
	hostConfigFound := false
	if parsed.ConfigPath != "" {
		if info, statErr := os.Stat(parsed.ConfigPath); statErr == nil && !info.IsDir() {
			hostConfigFound = true
		}
	}

	plan, err := BuildSyncPlan(parsed, cfg.ApprovedAliases, keysDir)
	if err != nil {
		return Status{}, nil, err
	}

	approvedSet := make(map[string]bool, len(cfg.ApprovedAliases))
	for _, a := range cfg.ApprovedAliases {
		approvedSet[a] = true
	}
	knownSet := make(map[string]bool, len(cfg.KnownAliases))
	for _, a := range cfg.KnownAliases {
		knownSet[a] = true
	}
	trackNew := len(cfg.KnownAliases) > 0

	aliases := make([]AliasInfo, 0, len(parsed.Aliases))
	for _, a := range parsed.Aliases {
		item := a
		item.Approved = approvedSet[a.Name]
		if trackNew && !item.Approved && !knownSet[a.Name] {
			item.IsNew = true
		}
		if item.OriginalProxyCmd != "" {
			item.ProxyCommandWarning = fmt.Sprintf("宿主机 ProxyCommand (%s) 将在同步时替换为 Host SSH Bridge 中继指令", item.OriginalProxyCmd)
		}
		for _, keyName := range item.IdentityKeyNames {
			if _, ok := readRegularKeyFile(keysDir, keyName); !ok {
				item.MissingKeys = append(item.MissingKeys, keyName)
			}
		}
		aliases = append(aliases, item)
	}

	allowlist := []Target{}
	if cfg.Enabled {
		allowlist = plan.Allowlist
	}

	status := Status{
		Enabled:         cfg.Enabled,
		HostConfigPath:  parsed.ConfigPath,
		HostConfigFound: hostConfigFound,
		KeysDir:         keysDir,
		ApprovedAliases: cleanAliases(cfg.ApprovedAliases),
		Aliases:         aliases,
		Allowlist:       allowlist,
		Warnings:        plan.Warnings,
		MissingKeys:     plan.MissingKeys,
	}
	return status, plan, nil
}

func cleanAliases(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		a := strings.TrimSpace(raw)
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}
