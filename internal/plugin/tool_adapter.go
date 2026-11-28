package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ToolAdapter exposes a plugin-registered tool through the agent's
// internal/tools.Tool interface. Tool name format: plugin:<plugin>:<tool>.
type ToolAdapter struct {
	manager *Manager
	plugin  string
	tool    string
	full    string
}

// NewToolAdapter wraps a single plugin tool for registration in the agent.
func NewToolAdapter(m *Manager, plugin, tool string) *ToolAdapter {
	return &ToolAdapter{
		manager: m,
		plugin:  plugin,
		tool:    tool,
		full:    "plugin:" + plugin + ":" + tool,
	}
}

func (a *ToolAdapter) Name() string { return a.full }

// Available hides the tool while its plugin is stopped or disabled.
func (a *ToolAdapter) Available() bool { _, ok := a.manager.lookupTool(a.plugin, a.tool); return ok }

// Description is the plugin's description of the tool.
func (a *ToolAdapter) Description() string {
	if d, ok := a.manager.lookupTool(a.plugin, a.tool); ok {
		desc := strings.TrimSpace(d.Description)
		if desc == "" {
			desc = "Tool from the " + a.plugin + " plugin."
		}
		return desc + " (plugin " + a.plugin + ")"
	}
	return "Plugin tool is unavailable"
}

// Schema is the plugin's argument schema, or an empty object schema.
func (a *ToolAdapter) Schema() json.RawMessage {
	if d, ok := a.manager.lookupTool(a.plugin, a.tool); ok && len(d.ArgsSchema) > 0 && json.Valid(d.ArgsSchema) {
		return append(json.RawMessage(nil), d.ArgsSchema...)
	}
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// RiskLevel is the plugin's declared risk (low, medium or high). Undeclared
// or unknown values count as medium: a plugin tool runs code on this
// computer, so sessions that ask before writes ask before it runs.
func (a *ToolAdapter) RiskLevel() string {
	if d, ok := a.manager.lookupTool(a.plugin, a.tool); ok {
		switch level := strings.ToLower(strings.TrimSpace(d.RiskLevel)); level {
		case "low", "medium", "high":
			return level
		}
	}
	return "medium"
}

func (a *ToolAdapter) Execute(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
	raw, err := a.manager.CallTool(ctx, a.plugin, a.tool, input)
	if err != nil {
		b, mErr := json.Marshal(map[string]any{"error": err.Error()})
		if mErr != nil {
			// json.Marshal only fails on unserializable types;
			// a string error message is always serializable.
			// Return the marshal error so it isn't silently swallowed.
			return nil, fmt.Errorf("tool_adapter: marshal error response: %w (original: %w)", mErr, err)
		}
		return b, nil
	}
	// Pass through whatever the plugin returned. Most plugins respond with a
	// JSON object; if the response isn't valid JSON, wrap it as a string.
	if json.Valid(raw) {
		return raw, nil
	}
	return json.Marshal(map[string]any{"text": string(raw)})
}
