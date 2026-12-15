package workbench

import (
	_ "embed"
	"slices"

	"github.com/Lee-xeo/Claude-Cage/internal/hostbridge"
	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

//go:embed codex-desktop-resolve.py
var codexDesktopResolve string

//go:embed antigravity-desktop-resolve.py
var antigravityDesktopResolve string

// builtinDesktopApp is the Workbench API summary of a first-class Built-in
// Guest Desktop App backed by a ToolAdapter (Codex Desktop, Antigravity App).
type builtinDesktopApp struct {
	ToolID        string `json:"tool_id"`
	Plugin        string `json:"plugin"`
	AppID         string `json:"app_id"`
	Title         string `json:"title"`
	BrowserURL    string `json:"browser_url"`
	MultiInstance bool   `json:"multi_instance"`
}

func builtinDesktopPluginName(appID string) string {
	return appID + "-app"
}

func builtinDesktopResolver(toolID string) ([]byte, string) {
	switch toolID {
	case tooladapter.CodexToolID:
		return []byte(codexDesktopResolve), "py"
	case tooladapter.AntigravityToolID:
		return []byte(antigravityDesktopResolve), "py"
	default:
		return nil, ""
	}
}

// builtinDesktopAppsList returns the single-account built-in Guest Desktop Apps
// (Codex Desktop, Antigravity) registered in the ToolAdapter registry. Claude
// Desktop keeps its dedicated multi-account / multi-instance desktop flow.
func builtinDesktopAppsList() []builtinDesktopApp {
	adapters := tooladapter.DefaultRegistry().All()
	apps := make([]builtinDesktopApp, 0, len(adapters))
	for _, adapter := range adapters {
		spec := adapter.DesktopApp()
		if spec.MultiInstance || spec.AppID == "" {
			continue
		}
		if body, _ := builtinDesktopResolver(adapter.Identity().ID); len(body) == 0 {
			continue
		}
		apps = append(apps, builtinDesktopApp{
			ToolID:        adapter.Identity().ID,
			Plugin:        builtinDesktopPluginName(spec.AppID),
			AppID:         spec.AppID,
			Title:         spec.Title,
			BrowserURL:    spec.BrowserFallbackURL,
			MultiInstance: spec.MultiInstance,
		})
	}
	return apps
}

// builtinDesktopAppTarget resolves a first-class built-in Guest Desktop App
// directly from the ToolAdapter registry without requiring an external plugin.
// Canonical plugin namespaces ("codex-app"/"codex", "antigravity-app"/"antigravity")
// preserve existing Sandbox VM instance IDs; "builtin"/<app> aliases to the same
// canonical target and instance ID.
func builtinDesktopAppTarget(plugin, app string) (desktopAppTarget, bool) {
	for _, adapter := range tooladapter.DefaultRegistry().All() {
		spec := adapter.DesktopApp()
		if spec.MultiInstance || spec.AppID == "" || spec.AppID != app {
			continue
		}
		canonicalPlugin := builtinDesktopPluginName(spec.AppID)
		if plugin != canonicalPlugin && plugin != "builtin" {
			continue
		}
		resolverBody, resolverKind := builtinDesktopResolver(adapter.Identity().ID)
		if len(resolverBody) == 0 {
			continue
		}
		return desktopAppTarget{
			plugin: canonicalPlugin,
			app: hostbridge.DesktopApp{
				ID:       spec.AppID,
				Title:    spec.Title,
				Command:  slices.Clone(spec.Command),
				Schemes:  slices.Clone(spec.Schemes),
				Packages: slices.Clone(spec.Packages),
				Source: hostbridge.AppSource{
					Type:  spec.SourceType,
					Hosts: slices.Clone(spec.AllowedHTTPSHosts),
				},
			},
			id:           desktopAppInstance(canonicalPlugin, spec.AppID),
			builtin:      true,
			urlPrefixes:  slices.Clone(spec.AllowedURLPrefixes),
			integrity:    spec.Integrity,
			resolverBody: resolverBody,
			resolverKind: resolverKind,
		}, true
	}
	return desktopAppTarget{}, false
}
