package tooladapter

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"strings"
)

func buildJSONServerObject(entry MCPServerEntry) map[string]any {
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
	typ := entry.Type
	if typ == "" {
		typ = "http"
	}
	obj := map[string]any{
		"type": typ,
		"url":  entry.URL,
	}
	if len(entry.Headers) > 0 {
		headers := make(map[string]any, len(entry.Headers))
		for k, v := range entry.Headers {
			headers[k] = v
		}
		obj["headers"] = headers
	}
	return obj
}

func jsonEntryOwnedByCage(current any, desired map[string]any) bool {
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

func parseJSONObject(existing []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		return map[string]any{}, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(existing, &doc); err != nil || doc == nil {
		return nil, ErrMalformedConfig
	}
	return doc, nil
}

// MergeManagedMCPJSON non-destructively adds or updates a managed MCP entry in a
// JSON config document under rootKey (e.g. "mcpServers"). Existing top-level keys,
// other MCP servers, and any user-owned server with the same name are preserved.
func MergeManagedMCPJSON(existing []byte, rootKey string, entry MCPServerEntry) (MCPSyncResult, error) {
	doc, err := parseJSONObject(existing)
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
	} else {
		servers = map[string]any{}
	}
	desired := buildJSONServerObject(entry)
	if current, exists := servers[entry.Name]; exists {
		if reflect.DeepEqual(current, desired) {
			return MCPSyncResult{Data: existing, Changed: false}, nil
		}
		if !jsonEntryOwnedByCage(current, desired) {
			return MCPSyncResult{Data: existing, Changed: false}, nil
		}
	}

	updatedServers := maps.Clone(servers)
	updatedServers[entry.Name] = desired
	doc[rootKey] = updatedServers

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return MCPSyncResult{Data: existing, Changed: false}, err
	}
	if bytes.Equal(existing, out) {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	return MCPSyncResult{Data: out, Changed: true}, nil
}

// RemoveManagedMCPJSON removes a Cage-owned managed MCP entry from a JSON config
// document under rootKey, preserving user-owned servers and all other settings.
func RemoveManagedMCPJSON(existing []byte, rootKey string, entry MCPServerEntry) (MCPSyncResult, error) {
	if len(bytes.TrimSpace(existing)) == 0 {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	doc, err := parseJSONObject(existing)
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
	desired := buildJSONServerObject(entry)
	if !jsonEntryOwnedByCage(current, desired) {
		return MCPSyncResult{Data: existing, Changed: false}, nil
	}
	delete(servers, entry.Name)
	if len(servers) == 0 {
		delete(doc, rootKey)
	} else {
		doc[rootKey] = servers
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return MCPSyncResult{Data: existing, Changed: false}, err
	}
	return MCPSyncResult{Data: out, Changed: true}, nil
}
