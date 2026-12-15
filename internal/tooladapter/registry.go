package tooladapter

import (
	"errors"
	"fmt"
	"strings"
	"sync"
)

// Registry holds registered Built-in Tool adapters indexed by canonical ID and
// Host CLI Bridge command name.
type Registry struct {
	mu      sync.RWMutex
	order   []ToolAdapter
	byID    map[string]ToolAdapter
	byCLI   map[string]ToolAdapter
}

var (
	defaultRegistryOnce sync.Once
	defaultRegistryInst *Registry
)

// DefaultRegistry returns the process-wide registry of Built-in Tool adapters.
func DefaultRegistry() *Registry {
	defaultRegistryOnce.Do(func() {
		reg, err := NewRegistry(Claude(), Codex(), Antigravity())
		if err != nil {
			panic(err)
		}
		defaultRegistryInst = reg
	})
	return defaultRegistryInst
}

// NewRegistry creates a Registry populated with the given adapters in order.
func NewRegistry(adapters ...ToolAdapter) (*Registry, error) {
	r := &Registry{
		byID:  make(map[string]ToolAdapter, len(adapters)),
		byCLI: make(map[string]ToolAdapter, len(adapters)),
	}
	for _, a := range adapters {
		if err := r.Register(a); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func normalizeKey(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

// Register adds a ToolAdapter to the registry, rejecting nil adapters, empty
// identifiers, or duplicate IDs / CLI command aliases.
func (r *Registry) Register(adapter ToolAdapter) error {
	if adapter == nil {
		return errors.New("tooladapter: cannot register nil adapter")
	}
	id := adapter.Identity()
	idKey := normalizeKey(id.ID)
	cliKey := normalizeKey(id.CLICommand)
	if idKey == "" {
		return errors.New("tooladapter: adapter ID must not be empty")
	}
	if cliKey == "" {
		return fmt.Errorf("tooladapter: adapter %q CLI command must not be empty", id.ID)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byID == nil {
		r.byID = make(map[string]ToolAdapter)
	}
	if r.byCLI == nil {
		r.byCLI = make(map[string]ToolAdapter)
	}
	if _, exists := r.byID[idKey]; exists {
		return fmt.Errorf("tooladapter: duplicate adapter ID %q", id.ID)
	}
	if _, exists := r.byCLI[cliKey]; exists {
		return fmt.Errorf("tooladapter: duplicate CLI command %q", id.CLICommand)
	}
	r.byID[idKey] = adapter
	r.byCLI[cliKey] = adapter
	r.order = append(r.order, adapter)
	return nil
}

// ByID looks up a registered ToolAdapter by canonical tool ID.
func (r *Registry) ByID(id string) (ToolAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.byID[normalizeKey(id)]
	return a, ok
}

// ByCLICommand looks up a registered ToolAdapter by its Host CLI Bridge command name.
func (r *Registry) ByCLICommand(command string) (ToolAdapter, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.byCLI[normalizeKey(command)]
	return a, ok
}

// Resolve looks up a ToolAdapter by either canonical ID or CLI command alias.
func (r *Registry) Resolve(name string) (ToolAdapter, bool) {
	if a, ok := r.ByID(name); ok {
		return a, true
	}
	return r.ByCLICommand(name)
}

// All returns all registered adapters in registration order.
func (r *Registry) All() []ToolAdapter {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ToolAdapter, len(r.order))
	copy(out, r.order)
	return out
}

// ReservedCLICommands returns the CLI command aliases of all registered adapters
// in registration order.
func (r *Registry) ReservedCLICommands() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.order))
	for _, a := range r.order {
		out = append(out, a.Identity().CLICommand)
	}
	return out
}

// ManagedMCPTargets returns all managed MCP targets declared across every
// registered Built-in Tool adapter in registration order.
func (r *Registry) ManagedMCPTargets() []ManagedMCPTarget {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []ManagedMCPTarget
	for _, a := range r.order {
		id := a.Identity().ID
		spec := a.MCPSyncSpec()
		for _, t := range spec.Targets {
			var globs []string
			if len(t.ProfileGlobs) > 0 {
				globs = append([]string(nil), t.ProfileGlobs...)
			}
			out = append(out, ManagedMCPTarget{
				ToolID:       id,
				ServerName:   spec.ManagedServerName,
				Name:         t.Name,
				Format:       t.Format,
				RelativePath: t.RelativePath,
				ProfileGlobs: globs,
				Transport:    t.Transport,
				RootKey:      t.RootKey,
			})
		}
	}
	return out
}
