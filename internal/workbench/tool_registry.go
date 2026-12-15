package workbench

import (
	"fmt"

	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

func (s *Server) toolRegistry() *tooladapter.Registry {
	return tooladapter.DefaultRegistry()
}

func (s *Server) resolveToolAdapter(name string) (tooladapter.ToolAdapter, error) {
	return resolveToolAdapterFrom(s.toolRegistry(), name)
}

func resolveHostCLIToolAdapter(name string) (tooladapter.ToolAdapter, error) {
	return resolveToolAdapterFrom(tooladapter.DefaultRegistry(), name)
}

func resolveToolAdapterFrom(reg *tooladapter.Registry, name string) (tooladapter.ToolAdapter, error) {
	if name == "" {
		name = tooladapter.ClaudeToolID
	}
	adapter, ok := reg.Resolve(name)
	if !ok {
		return nil, fmt.Errorf("未知的内置工具：%s", name)
	}
	return adapter, nil
}

func claudeToolAdapter() tooladapter.ToolAdapter {
	adapter, ok := tooladapter.DefaultRegistry().ByID(tooladapter.ClaudeToolID)
	if !ok {
		return tooladapter.Claude()
	}
	return adapter
}
