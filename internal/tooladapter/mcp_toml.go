package tooladapter

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

func buildTOMLServerObject(entry MCPServerEntry) map[string]any {
	if entry.Type == "stdio" || (entry.URL == "" && entry.Command != "") {
		obj := map[string]any{
			"command": entry.Command,
		}
		if len(entry.Args) > 0 {
			args := make([]any, len(entry.Args))
			for i, a := range entry.Args {
				args[i] = a
			}
			obj["args"] = args
		}
		return obj
	}
	obj := map[string]any{
		"url": entry.URL,
	}
	if len(entry.Headers) > 0 {
		headers := make(map[string]any, len(entry.Headers))
		for k, v := range entry.Headers {
			headers[k] = v
		}
		obj["http_headers"] = headers
	}
	return obj
}

func tomlEntryOwnedByCage(current any, desired map[string]any) bool {
	m, ok := current.(map[string]any)
	if !ok {
		return false
	}
	if wantURL, ok := desired["url"].(string); ok && wantURL != "" {
		gotURL, _ := m["url"].(string)
		return gotURL == wantURL
	}
	if wantArgs, ok := desired["args"].([]any); ok && len(wantArgs) > 0 {
		rawArgs, ok := m["args"].([]any)
		if !ok || len(rawArgs) != len(wantArgs) {
			return false
		}
		return reflect.DeepEqual(rawArgs, wantArgs)
	}
	return false
}

func parseTOMLObject(existing []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := toml.Unmarshal(existing, &doc); err != nil || doc == nil {
		return nil, ErrMalformedConfig
	}
	return doc, nil
}

func formatTOMLKey(k string) string {
	if k != "" {
		bare := true
		for _, r := range k {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-') {
				bare = false
				break
			}
		}
		if bare {
			return k
		}
	}
	return strconv.Quote(k)
}

func renderTOMLServerSection(rootKey, name string, entry MCPServerEntry) string {
	var b strings.Builder
	section := formatTOMLKey(rootKey) + "." + formatTOMLKey(name)
	fmt.Fprintf(&b, "[%s]\n", section)
	if entry.Type == "stdio" || (entry.URL == "" && entry.Command != "") {
		fmt.Fprintf(&b, "command = %s\n", strconv.Quote(entry.Command))
		if len(entry.Args) > 0 {
			quoted := make([]string, len(entry.Args))
			for i, a := range entry.Args {
				quoted[i] = strconv.Quote(a)
			}
			fmt.Fprintf(&b, "args = [%s]\n", strings.Join(quoted, ", "))
		}
		return b.String()
	}
	fmt.Fprintf(&b, "url = %s\n", strconv.Quote(entry.URL))
	if len(entry.Headers) > 0 {
		fmt.Fprintf(&b, "\n[%s.http_headers]\n", section)
		keys := make([]string, 0, len(entry.Headers))
		for k := range entry.Headers {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s = %s\n", formatTOMLKey(k), strconv.Quote(entry.Headers[k]))
		}
	}
	return b.String()
}

func parseTOMLKeyPath(inner string) []string {
	inner = strings.TrimSpace(inner)
	if inner == "" {
		return nil
	}
	var segments []string
	for len(inner) > 0 {
		inner = strings.TrimSpace(inner)
		if inner == "" {
			break
		}
		switch inner[0] {
		case '"':
			end := 1
			esc := false
			for end < len(inner) {
				if esc {
					esc = false
				} else if inner[end] == '\\' {
					esc = true
				} else if inner[end] == '"' {
					break
				}
				end++
			}
			if end >= len(inner) {
				return nil
			}
			unq, err := strconv.Unquote(inner[:end+1])
			if err != nil {
				return nil
			}
			segments = append(segments, unq)
			inner = strings.TrimSpace(inner[end+1:])
		case '\'':
			end := strings.IndexByte(inner[1:], '\'')
			if end < 0 {
				return nil
			}
			segments = append(segments, inner[1:1+end])
			inner = strings.TrimSpace(inner[end+2:])
		default:
			dot := strings.IndexByte(inner, '.')
			var raw string
			if dot < 0 {
				raw = strings.TrimSpace(inner)
				inner = ""
			} else {
				raw = strings.TrimSpace(inner[:dot])
				inner = strings.TrimSpace(inner[dot:])
			}
			if raw == "" {
				return nil
			}
			segments = append(segments, raw)
		}
		if strings.HasPrefix(inner, ".") {
			inner = inner[1:]
			if strings.TrimSpace(inner) == "" {
				return nil
			}
		} else if inner != "" {
			return nil
		}
	}
	return segments
}

// parseTOMLTableHeader parses a TOML standard table header line (e.g. "[a.b]")
// into its unquoted path segments. Returns nil if the line is not a table header.
func parseTOMLTableHeader(line string) []string {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "[[") {
		return nil
	}
	// Find closing ']' outside quotes.
	inDouble, inSingle, escaped := false, false, false
	closeIdx := -1
	for i := 1; i < len(trimmed); i++ {
		ch := trimmed[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case ']':
			closeIdx = i
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 {
		return nil
	}
	rest := strings.TrimSpace(trimmed[closeIdx+1:])
	if rest != "" && !strings.HasPrefix(rest, "#") {
		return nil
	}
	return parseTOMLKeyPath(trimmed[1:closeIdx])
}

// parseTOMLAssignmentKey parses the dotted key path before '=' on a TOML key-value line.
func parseTOMLAssignmentKey(line string) []string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
		return nil
	}
	inDouble, inSingle, escaped := false, false, false
	eqIdx := -1
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			continue
		}
		switch ch {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '=':
			eqIdx = i
		}
		if eqIdx >= 0 {
			break
		}
	}
	if eqIdx <= 0 {
		return nil
	}
	return parseTOMLKeyPath(trimmed[:eqIdx])
}

// advanceTOMLMultilineState updates the active triple-quoted string delimiter
// (`"""`, `'''`, or `""`) across one line of TOML text.
func advanceTOMLMultilineState(line, active string) string {
	i := 0
	for i < len(line) {
		if active != "" {
			if active == `"""` && line[i] == '\\' {
				i += 2
				continue
			}
			if strings.HasPrefix(line[i:], active) {
				active = ""
				i += 3
				continue
			}
			i++
			continue
		}
		switch line[i] {
		case '#':
			return ""
		case '"':
			if strings.HasPrefix(line[i:], `"""`) {
				active = `"""`
				i += 3
				continue
			}
			i++
			for i < len(line) {
				if line[i] == '\\' {
					i += 2
					continue
				}
				if line[i] == '"' {
					i++
					break
				}
				i++
			}
		case '\'':
			if strings.HasPrefix(line[i:], `'''`) {
				active = `'''`
				i += 3
				continue
			}
			i++
			for i < len(line) && line[i] != '\'' {
				i++
			}
			if i < len(line) {
				i++
			}
		default:
			i++
		}
	}
	return active
}

func stripTOMLServerSections(existing []byte, rootKey, name string) string {
	lines := strings.Split(strings.ReplaceAll(string(existing), "\r\n", "\n"), "\n")
	var kept []string
	var pending []string
	var currentTable []string
	skipping := false
	multiline := ""

	for _, line := range lines {
		if multiline != "" {
			if !skipping {
				kept = append(kept, line)
			}
			multiline = advanceTOMLMultilineState(line, multiline)
			continue
		}
		trimmed := strings.TrimSpace(line)
		isArrayHeader := strings.HasPrefix(trimmed, "[[")
		var segs []string
		if !isArrayHeader {
			segs = parseTOMLTableHeader(line)
		}
		if isArrayHeader || len(segs) > 0 {
			nextSkipping := !isArrayHeader && len(segs) >= 2 && segs[0] == rootKey && segs[1] == name
			if skipping && !nextSkipping && len(pending) > 0 {
				kept = append(kept, pending...)
			}
			pending = nil
			skipping = nextSkipping
			if isArrayHeader {
				currentTable = nil
			} else {
				currentTable = segs
			}
			if !skipping {
				kept = append(kept, line)
			}
			continue
		}
		if skipping {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				pending = append(pending, line)
			} else {
				pending = nil
			}
			multiline = advanceTOMLMultilineState(line, "")
			continue
		}
		// Remove single-line inline/dotted assignments targeting rootKey.name
		// at top-level or inside [rootKey].
		if keyPath := parseTOMLAssignmentKey(line); len(keyPath) > 0 {
			fullPath := make([]string, 0, len(currentTable)+len(keyPath))
			fullPath = append(fullPath, currentTable...)
			fullPath = append(fullPath, keyPath...)
			if len(fullPath) >= 2 && fullPath[0] == rootKey && fullPath[1] == name {
				multiline = advanceTOMLMultilineState(line, "")
				continue
			}
		}
		kept = append(kept, line)
		multiline = advanceTOMLMultilineState(line, "")
	}
	result := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if result == "" {
		return ""
	}
	return result + "\n"
}

// MergeManagedMCPTOML non-destructively adds or updates a managed MCP entry in
// a TOML config document under rootKey (e.g. "mcp_servers"). User comments,
// top-level keys, other MCP servers, and any user-owned server with the same
// name are preserved.
func MergeManagedMCPTOML(existing []byte, rootKey string, entry MCPServerEntry) (MCPSyncResult, error) {
	doc, err := parseTOMLObject(existing)
	if err != nil {
		return MCPSyncResult{Data: existing, Changed: false}, err
	}
	if strings.TrimSpace(entry.Name) == "" {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}

	rawServers, hasRoot := doc[rootKey]
	var servers map[string]any
	if hasRoot && rawServers != nil {
		var ok bool
		servers, ok = rawServers.(map[string]any)
		if !ok {
			return MCPSyncResult{Data: existing, Changed: false}, ErrMalformedConfig
		}
	}
	desired := buildTOMLServerObject(entry)
	if servers != nil {
		if current, exists := servers[entry.Name]; exists {
			if reflect.DeepEqual(current, desired) {
				return MCPSyncResult{Data: existing, Changed: false}, nil
			}
			if !tomlEntryOwnedByCage(current, desired) {
				return MCPSyncResult{Data: existing, Changed: false}, nil
			}
		}
	}

	base := stripTOMLServerSections(existing, rootKey, entry.Name)
	section := renderTOMLServerSection(rootKey, entry.Name, entry)
	var out string
	if base == "" {
		out = section
	} else {
		out = base + "\n" + section
	}
	outBytes := []byte(out)
	if _, err := parseTOMLObject(outBytes); err != nil {
		return MCPSyncResult{Data: existing, Changed: false}, err
	}
	if bytes.Equal(existing, outBytes) {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	return MCPSyncResult{Data: outBytes, Changed: true}, nil
}

// RemoveManagedMCPTOML removes a Cage-owned managed MCP entry from a TOML
// config document under rootKey, preserving user-owned servers, comments, and
// all other settings.
func RemoveManagedMCPTOML(existing []byte, rootKey string, entry MCPServerEntry) (MCPSyncResult, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	doc, err := parseTOMLObject(existing)
	if err != nil {
		return MCPSyncResult{Data: existing, Changed: false}, err
	}
	rawServers, hasRoot := doc[rootKey]
	if !hasRoot || rawServers == nil {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	servers, ok := rawServers.(map[string]any)
	if !ok {
		return MCPSyncResult{Data: existing, Changed: false}, ErrMalformedConfig
	}
	current, exists := servers[entry.Name]
	if !exists {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	desired := buildTOMLServerObject(entry)
	if !tomlEntryOwnedByCage(current, desired) {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	outBytes := []byte(stripTOMLServerSections(existing, rootKey, entry.Name))
	if len(outBytes) > 0 {
		if _, err := parseTOMLObject(outBytes); err != nil {
			return MCPSyncResult{Data: existing, Changed: false}, err
		}
	}
	if bytes.Equal(existing, outBytes) {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	return MCPSyncResult{Data: outBytes, Changed: true}, nil
}
