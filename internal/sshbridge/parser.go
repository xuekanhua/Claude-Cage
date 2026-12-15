package sshbridge

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const maxIncludeDepth = 16

type directive struct {
	Key        string
	LowerKey   string
	Value      string
	SourceFile string
}

type hostSection struct {
	Patterns   []string
	SourceFile string
	Directives []directive
}

type resolvedAlias struct {
	Info       AliasInfo
	Directives []directive // ordered sanitized extra directives (excluding HostName/Port/User/ProxyJump/ProxyCommand/IdentityFile)
}

var strippedDirectives = map[string]bool{
	"usekeychain":          true,
	"applekeychain":        true,
	"keychainintegration":  true,
	"userknownhostsfile":   true,
	"globalknownhostsfile": true,
	"identityagent":        true,
	"localcommand":         true,
	"permitlocalcommand":   true,
	"proxyusefdpass":       true,
	"certificatefile":      true,
	"include":              true,
}

var multiValueDirectives = map[string]bool{
	"identityfile":  true,
	"sendenv":       true,
	"setenv":        true,
	"localforward":  true,
	"remoteforward": true,
}

var allowedExtraDirectives = map[string]bool{
	"identitiesonly":               true,
	"serveraliveinterval":          true,
	"serveralivecountmax":          true,
	"connecttimeout":               true,
	"forwardagent":                 true,
	"stricthostkeychecking":        true,
	"preferredauthentications":     true,
	"pubkeyauthentication":         true,
	"passwordauthentication":       true,
	"kbdinteractiveauthentication": true,
	"compression":                  true,
	"addkeystoagent":               true,
	"tcpkeepalive":                 true,
	"ipqos":                        true,
	"ciphers":                      true,
	"macs":                         true,
	"kexalgorithms":                true,
	"hostkeyalgorithms":            true,
	"pubkeyacceptedalgorithms":     true,
	"pubkeyacceptedkeytypes":       true,
	"batchmode":                    true,
	"connectionattempts":           true,
	"sendenv":                      true,
	"setenv":                       true,
	"requesttty":                   true,
	"hashknownhosts":               true,
	"checkhostip":                  true,
	"exitonforwardfailure":         true,
	"localforward":                 true,
	"remoteforward":                true,
	"dynamicforward":               true,
}

var defaultKeyCandidates = []string{"id_ed25519", "id_ecdsa", "id_rsa"}

// DefaultHostConfigPath returns ~/.ssh/config for the current user.
func DefaultHostConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".ssh", "config")
}

// ParseHostConfig parses an OpenSSH client config file and recursively expands Include directives.
// If configPath does not exist, it returns an empty ParsedHostConfig without error.
func ParseHostConfig(configPath string) (*ParsedHostConfig, error) {
	result := &ParsedHostConfig{
		ConfigPath: configPath,
		byName:     map[string]resolvedAlias{},
	}
	if strings.TrimSpace(configPath) == "" {
		return result, nil
	}
	absPath, err := filepath.Abs(configPath)
	if err != nil {
		return nil, err
	}
	result.ConfigPath = absPath
	if _, err := os.Stat(absPath); err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return nil, err
	}
	baseDir := filepath.Dir(absPath)
	visited := map[string]bool{}
	var sections []hostSection
	var included []string

	if err := parseFile(absPath, baseDir, 0, visited, &sections, &included); err != nil {
		return nil, err
	}
	result.IncludedFiles = included

	// Discover concrete named Host aliases in order of first appearance.
	seenAlias := map[string]bool{}
	var aliasOrder []string
	aliasSource := map[string]string{}
	for _, sec := range sections {
		for _, pat := range sec.Patterns {
			if !isConcreteAlias(pat) {
				continue
			}
			if !seenAlias[pat] {
				seenAlias[pat] = true
				aliasOrder = append(aliasOrder, pat)
				aliasSource[pat] = sec.SourceFile
			}
		}
	}

	for _, name := range aliasOrder {
		ra := resolveAlias(name, aliasSource[name], sections)
		result.Aliases = append(result.Aliases, ra.Info)
		result.byName[name] = ra
	}
	return result, nil
}

func parseFile(path, baseDir string, depth int, visited map[string]bool, sections *[]hostSection, included *[]string) error {
	if depth > maxIncludeDepth {
		return nil
	}
	canonical := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		canonical = resolved
	}
	if visited[canonical] {
		return nil
	}
	visited[canonical] = true
	defer delete(visited, canonical)

	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()

	*included = append(*included, path)

	// Top-level directives before any Host/Match belong to an implicit "Host *" section.
	current := hostSection{Patterns: []string{"*"}, SourceFile: path}
	inMatch := false
	flush := func() {
		if !inMatch && len(current.Directives) > 0 {
			*sections = append(*sections, current)
		} else if !inMatch && len(current.Patterns) > 0 && !(len(current.Patterns) == 1 && current.Patterns[0] == "*") {
			// Preserve empty concrete Host blocks (e.g., Host mybox with defaults from Host *).
			*sections = append(*sections, current)
		}
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val := splitDirective(line)
		if key == "" {
			continue
		}
		lower := strings.ToLower(key)
		switch lower {
		case "host":
			flush()
			inMatch = false
			current = hostSection{
				Patterns:   splitPatterns(val),
				SourceFile: path,
			}
		case "match":
			flush()
			inMatch = true
			current = hostSection{SourceFile: path}
		case "include":
			if inMatch {
				continue
			}
			// Flush directives accumulated before Include so ordering matches OpenSSH.
			savedPatterns := current.Patterns
			flush()
			current = hostSection{Patterns: savedPatterns, SourceFile: path}
			for _, pat := range splitPatterns(val) {
				matches := expandIncludePattern(pat, baseDir, filepath.Dir(path))
				for _, m := range matches {
					if err := parseFile(m, baseDir, depth+1, visited, sections, included); err != nil {
						return err
					}
				}
			}
		default:
			if inMatch {
				continue
			}
			current.Directives = append(current.Directives, directive{
				Key:        key,
				LowerKey:   lower,
				Value:      stripQuotes(val),
				SourceFile: path,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

func expandIncludePattern(pattern, baseDir, currentDir string) []string {
	p := expandTilde(stripQuotes(pattern))
	if filepath.IsAbs(p) {
		return globRegularFiles(p)
	}
	if matches := globRegularFiles(filepath.Join(baseDir, p)); len(matches) > 0 {
		return matches
	}
	if currentDir != "" && currentDir != baseDir {
		return globRegularFiles(filepath.Join(currentDir, p))
	}
	return nil
}

func globRegularFiles(p string) []string {
	matches, err := filepath.Glob(p)
	if err != nil || len(matches) == 0 {
		// If no wildcard and exact file exists, return it directly.
		if info, statErr := os.Stat(p); statErr == nil && !info.IsDir() {
			return []string{p}
		}
		return nil
	}
	sort.Strings(matches)
	var files []string
	for _, m := range matches {
		if info, statErr := os.Stat(m); statErr == nil && !info.IsDir() {
			files = append(files, m)
		}
	}
	return files
}

func expandTilde(p string) string {
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

func splitDirective(line string) (string, string) {
	// OpenSSH allows either whitespace or '=' between keyword and argument.
	i := 0
	for i < len(line) && line[i] != ' ' && line[i] != '\t' && line[i] != '=' {
		i++
	}
	key := line[:i]
	rest := strings.TrimSpace(line[i:])
	if strings.HasPrefix(rest, "=") {
		rest = strings.TrimSpace(rest[1:])
	}
	return key, rest
}

func splitPatterns(val string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(val); i++ {
		ch := val[i]
		switch {
		case ch == '"':
			inQuote = !inQuote
		case (ch == ' ' || ch == '\t') && !inQuote:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(ch)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func stripQuotes(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func isConcreteAlias(pat string) bool {
	if pat == "" || strings.HasPrefix(pat, "!") {
		return false
	}
	if strings.ContainsAny(pat, "*? \t\r\n") {
		return false
	}
	return true
}

func hostSectionMatches(patterns []string, alias string) bool {
	matched := false
	for _, pat := range patterns {
		if strings.HasPrefix(pat, "!") {
			if wildcardMatch(pat[1:], alias) {
				return false
			}
			continue
		}
		if wildcardMatch(pat, alias) {
			matched = true
		}
	}
	return matched
}

// wildcardMatch implements OpenSSH '*' and '?' glob matching on a string.
func wildcardMatch(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		switch {
		case pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]):
			pi++
			si++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = si
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		default:
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}

func resolveAlias(alias, sourceFile string, sections []hostSection) resolvedAlias {
	info := AliasInfo{
		Name:       alias,
		HostName:   alias,
		Port:       22,
		SourceFile: sourceFile,
	}
	seenSingle := map[string]bool{}
	seenStripped := map[string]bool{}
	seenIdentity := map[string]bool{}
	var extras []directive

	for _, sec := range sections {
		if !hostSectionMatches(sec.Patterns, alias) {
			continue
		}
		for _, d := range sec.Directives {
			if strippedDirectives[d.LowerKey] {
				if !seenStripped[d.Key] {
					seenStripped[d.Key] = true
					info.StrippedDirectives = append(info.StrippedDirectives, d.Key)
				}
				continue
			}
			switch d.LowerKey {
			case "hostname":
				if !seenSingle["hostname"] {
					seenSingle["hostname"] = true
					hn := strings.ReplaceAll(d.Value, "%h", alias)
					hn = strings.ReplaceAll(hn, "%n", alias)
					info.HostName = hn
				}
			case "port":
				if !seenSingle["port"] {
					if p, err := strconv.Atoi(d.Value); err == nil && p >= 1 && p <= 65535 {
						seenSingle["port"] = true
						info.Port = p
					}
				}
			case "user":
				if !seenSingle["user"] {
					seenSingle["user"] = true
					info.User = d.Value
				}
			case "proxyjump":
				if !seenSingle["proxyjump"] {
					seenSingle["proxyjump"] = true
					if !strings.EqualFold(d.Value, "none") {
						info.ProxyJump = d.Value
					}
				}
			case "proxycommand":
				if !seenSingle["proxycommand"] {
					seenSingle["proxycommand"] = true
					if !strings.EqualFold(d.Value, "none") {
						info.OriginalProxyCmd = d.Value
					}
				}
			case "identityfile":
				if !seenIdentity[d.Value] {
					seenIdentity[d.Value] = true
					info.IdentityFiles = append(info.IdentityFiles, d.Value)
					if keyName, ok := sanitizeKeyName(d.Value); ok {
						if !slices.Contains(info.IdentityKeyNames, keyName) {
							info.IdentityKeyNames = append(info.IdentityKeyNames, keyName)
						}
					}
				}
			default:
				if !allowedExtraDirectives[d.LowerKey] {
					continue
				}
				if !multiValueDirectives[d.LowerKey] {
					if seenSingle[d.LowerKey] {
						continue
					}
					seenSingle[d.LowerKey] = true
				}
				extras = append(extras, d)
			}
		}
	}

	return resolvedAlias{
		Info:       info,
		Directives: extras,
	}
}

func sanitizeKeyName(rawPath string) (string, bool) {
	cleaned := strings.TrimSpace(stripQuotes(rawPath))
	if cleaned == "" {
		return "", false
	}
	// Support both Unix and Windows separators in SSH config paths.
	cleaned = strings.ReplaceAll(cleaned, `\`, `/`)
	cleaned = strings.TrimRight(cleaned, "/")
	idx := strings.LastIndex(cleaned, "/")
	base := cleaned
	if idx >= 0 {
		base = cleaned[idx+1:]
	}
	if base == "" || base == "." || base == ".." || strings.ContainsAny(base, " \t\r\n/\\") {
		return "", false
	}
	return base, true
}

type jumpHop struct {
	User string
	Host string
	Port int // 0 means unspecified (inherit from alias or default 22)
}

func parseProxyJump(spec string) []jumpHop {
	var hops []jumpHop
	for _, raw := range strings.Split(spec, ",") {
		part := strings.TrimSpace(raw)
		if part == "" || strings.EqualFold(part, "none") {
			continue
		}
		var hop jumpHop
		if at := strings.LastIndex(part, "@"); at >= 0 {
			hop.User = part[:at]
			part = part[at+1:]
		}
		if strings.HasPrefix(part, "[") {
			// [ipv6]:port or [ipv6]
			if end := strings.Index(part, "]"); end > 0 {
				hop.Host = part[1:end]
				rest := part[end+1:]
				if strings.HasPrefix(rest, ":") {
					if p, err := strconv.Atoi(rest[1:]); err == nil && p >= 1 && p <= 65535 {
						hop.Port = p
					}
				}
			}
		} else if h, portStr, err := net.SplitHostPort(part); err == nil {
			hop.Host = h
			if p, convErr := strconv.Atoi(portStr); convErr == nil && p >= 1 && p <= 65535 {
				hop.Port = p
			}
		} else {
			hop.Host = part
		}
		if hop.Host != "" {
			hops = append(hops, hop)
		}
	}
	return hops
}

// BuildSyncPlan constructs the sanitized guest SSH config, relay allowlist, synced keys
// (read strictly from keysDir without ever touching host ~/.ssh), warnings, and missing-key hints.
func BuildSyncPlan(parsed *ParsedHostConfig, approvedAliases []string, keysDir string) (*SyncPlan, error) {
	plan := &SyncPlan{
		Allowlist:   []Target{},
		Keys:        map[string][]byte{},
		KeyNames:    []string{},
		Warnings:    []Warning{},
		MissingKeys: []MissingKey{},
	}
	if parsed == nil {
		return plan, nil
	}

	renderedAliases := map[string]bool{}
	syntheticHosts := map[string]bool{}
	allowSet := map[Target]bool{}
	missingSet := map[string]bool{}

	addAllow := func(host string, port int) {
		if !isSafeHostToken(host) || IsLoopbackOrUnspecifiedHost(host) {
			return
		}
		if port <= 0 || port > 65535 {
			port = 22
		}
		t := Target{Host: host, Port: port}
		canon := t.Canonical()
		if !allowSet[canon] {
			allowSet[canon] = true
			plan.Allowlist = append(plan.Allowlist, t)
		}
	}

	var configBlocks []string

	var processAlias func(alias string, visiting map[string]bool)
	processAlias = func(alias string, visiting map[string]bool) {
		if renderedAliases[alias] || visiting[alias] {
			return
		}
		ra, ok := parsed.byName[alias]
		if !ok {
			return
		}
		visiting[alias] = true
		defer delete(visiting, alias)
		renderedAliases[alias] = true

		info := ra.Info
		addAllow(info.HostName, info.Port)

		if info.OriginalProxyCmd != "" {
			plan.Warnings = append(plan.Warnings, Warning{
				Code:     WarningProxyCommandReplaced,
				Alias:    info.Name,
				Original: info.OriginalProxyCmd,
				Message:  fmt.Sprintf("已将 %s 的宿主机 ProxyCommand (%s) 替换为 Host SSH Bridge 中继指令", info.Name, info.OriginalProxyCmd),
			})
		}

		// Resolve ProxyJump hops recursively so every hop is both in the allowlist
		// and routable inside the guest via the bridge.
		var rawSyntheticHops []jumpHop
		if info.ProxyJump != "" {
			for _, hop := range parseProxyJump(info.ProxyJump) {
				if hopAlias, exists := parsed.byName[hop.Host]; exists {
					processAlias(hopAlias.Info.Name, visiting)
					// If the ProxyJump explicitly overrode the port, allow that port too.
					if hop.Port > 0 && hop.Port != hopAlias.Info.Port {
						addAllow(hopAlias.Info.HostName, hop.Port)
					}
				} else {
					port := hop.Port
					if port == 0 {
						port = 22
					}
					addAllow(hop.Host, port)
					rawSyntheticHops = append(rawSyntheticHops, jumpHop{Host: hop.Host, Port: port})
				}
			}
		}

		// Collect keys strictly from keysDir; never touch host ~/.ssh.
		var rewrittenKeyNames []string
		if len(info.IdentityFiles) > 0 {
			for _, orig := range info.IdentityFiles {
				keyName, ok := sanitizeKeyName(orig)
				if !ok {
					continue
				}
				if !slices.Contains(rewrittenKeyNames, keyName) {
					rewrittenKeyNames = append(rewrittenKeyNames, keyName)
				}
				data, found := readRegularKeyFile(keysDir, keyName)
				if found {
					if _, exists := plan.Keys[keyName]; !exists {
						plan.Keys[keyName] = data
						plan.KeyNames = append(plan.KeyNames, keyName)
					}
					if pubData, pubFound := readRegularKeyFile(keysDir, keyName+".pub"); pubFound {
						pubName := keyName + ".pub"
						if _, exists := plan.Keys[pubName]; !exists {
							plan.Keys[pubName] = pubData
							plan.KeyNames = append(plan.KeyNames, pubName)
						}
					}
				} else {
					mkKey := info.Name + "\x00" + keyName
					if !missingSet[mkKey] {
						missingSet[mkKey] = true
						plan.MissingKeys = append(plan.MissingKeys, MissingKey{
							Alias:            info.Name,
							KeyName:          keyName,
							OriginalPath:     orig,
							ExpectedHostPath: filepath.Join(keysDir, keyName),
							KeysDir:          keysDir,
						})
					}
				}
			}
		} else {
			// No explicit IdentityFile: pick up any default key the user placed in keysDir.
			for _, cand := range defaultKeyCandidates {
				if data, found := readRegularKeyFile(keysDir, cand); found {
					rewrittenKeyNames = append(rewrittenKeyNames, cand)
					if _, exists := plan.Keys[cand]; !exists {
						plan.Keys[cand] = data
						plan.KeyNames = append(plan.KeyNames, cand)
					}
					if pubData, pubFound := readRegularKeyFile(keysDir, cand+".pub"); pubFound {
						pubName := cand + ".pub"
						if _, exists := plan.Keys[pubName]; !exists {
							plan.Keys[pubName] = pubData
							plan.KeyNames = append(plan.KeyNames, pubName)
						}
					}
				}
			}
		}

		// Render Host block.
		var b strings.Builder
		fmt.Fprintf(&b, "Host %s\n", info.Name)
		if isSafeHostToken(info.HostName) {
			fmt.Fprintf(&b, "  HostName %s\n", info.HostName)
		}
		if info.Port > 0 && info.Port != 22 {
			fmt.Fprintf(&b, "  Port %d\n", info.Port)
		}
		if info.User != "" && isSafeValueToken(info.User) {
			fmt.Fprintf(&b, "  User %s\n", info.User)
		}
		for _, keyName := range rewrittenKeyNames {
			fmt.Fprintf(&b, "  IdentityFile %s/%s\n", GuestKeysRelDir, keyName)
		}
		for _, d := range ra.Directives {
			if isSafeDirectiveLine(d.Key, d.Value) {
				fmt.Fprintf(&b, "  %s %s\n", d.Key, d.Value)
			}
		}
		if info.ProxyJump != "" && isSafeValueToken(info.ProxyJump) {
			fmt.Fprintf(&b, "  ProxyJump %s\n", info.ProxyJump)
		} else {
			fmt.Fprintf(&b, "  ProxyCommand %s\n", DefaultProxyCommand)
		}
		configBlocks = append(configBlocks, b.String())

		// Emit synthetic Host blocks for raw IP/hostname ProxyJump hops so OpenSSH
		// routes the jump connection through the bridge ProxyCommand.
		for _, rh := range rawSyntheticHops {
			if !isSafeHostToken(rh.Host) || renderedAliases[rh.Host] || syntheticHosts[rh.Host] {
				continue
			}
			syntheticHosts[rh.Host] = true
			var sb strings.Builder
			fmt.Fprintf(&sb, "Host %s\n", rh.Host)
			fmt.Fprintf(&sb, "  HostName %s\n", rh.Host)
			if rh.Port > 0 && rh.Port != 22 {
				fmt.Fprintf(&sb, "  Port %d\n", rh.Port)
			}
			fmt.Fprintf(&sb, "  ProxyCommand %s\n", DefaultProxyCommand)
			configBlocks = append(configBlocks, sb.String())
		}
	}

	for _, alias := range approvedAliases {
		processAlias(alias, map[string]bool{})
	}

	sort.Strings(plan.KeyNames)
	plan.GuestConfig = strings.Join(configBlocks, "\n")
	return plan, nil
}

// readRegularKeyFile reads keysDir/<name> ONLY if it is a regular non-symlink file inside keysDir.
func readRegularKeyFile(keysDir, name string) ([]byte, bool) {
	if strings.TrimSpace(keysDir) == "" || name == "" {
		return nil, false
	}
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, false
	}
	path := filepath.Join(keysDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false
	}
	// Reject symlinks, directories, FIFOs, devices — prevents symlink escape into ~/.ssh!
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	// Cap key file size at 256 KiB to avoid reading accidental huge files.
	if info.Size() == 0 || info.Size() > 256*1024 {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return data, true
}

func isSafeHostToken(s string) bool {
	if s == "" || strings.ContainsAny(s, " \t\r\n;\"'`$|&<>()") {
		return false
	}
	return true
}

func isSafeValueToken(s string) bool {
	if s == "" || strings.ContainsAny(s, "\r\n") {
		return false
	}
	return true
}

func isSafeDirectiveLine(key, val string) bool {
	if key == "" || val == "" {
		return false
	}
	return !strings.ContainsAny(key, " \t\r\n") && !strings.ContainsAny(val, "\r\n")
}

// ValidateApprovedAliases checks that every requested alias exists in the parsed host SSH config.
func ValidateApprovedAliases(parsed *ParsedHostConfig, aliases []string) error {
	if parsed == nil {
		if len(aliases) > 0 {
			return errors.New("未找到宿主机 SSH 配置中的任何别名")
		}
		return nil
	}
	var unknown []string
	for _, a := range aliases {
		if _, ok := parsed.byName[a]; !ok {
			unknown = append(unknown, a)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("宿主机 SSH 配置中不存在以下 Host 别名：%s", strings.Join(unknown, ", "))
	}
	return nil
}
