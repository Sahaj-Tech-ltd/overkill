// Package stdio implements the agent side of Zed's Agent Client Protocol
// (https://agentclientprotocol.com): JSON-RPC 2.0, one JSON object per line,
// over the process's stdin and stdout. Editors such as Zed, JetBrains IDEs and
// T3 Code launch `overkill acp stdio` and drive Overkill's own agent through it.
//
// This is unrelated to the package's parent, internal/acp, which implements
// IBM's Agent Communication Protocol over HTTP (`overkill acp serve`). The
// two share a name only.
//
// The wire types follow ACP protocol version 1, the stable generation Zed
// and JetBrains speak. Clients that offer version 2 (T3 Code) negotiate down
// to 1, which they accept.
package stdio

import "encoding/json"

// ProtocolVersion is the ACP generation this agent implements.
const ProtocolVersion = 1

// JSON-RPC error codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603
	// CodeAuthRequired is ACP's "authentication required" code.
	CodeAuthRequired = -32000
	// CodeResourceNotFound is ACP's "resource not found" code.
	CodeResourceNotFound = -32002
)

// Implementation names a peer (agentInfo / clientInfo).
type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// InitializeRequest is the client's opening request. T3 Code sends v1 and v2
// fields together; only the v1 ones matter here.
type InitializeRequest struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	ClientInfo         *Implementation    `json:"clientInfo,omitempty"`
}

// ClientCapabilities is what the client offers to the agent.
type ClientCapabilities struct {
	FS struct {
		ReadTextFile  bool `json:"readTextFile"`
		WriteTextFile bool `json:"writeTextFile"`
	} `json:"fs"`
	Terminal bool `json:"terminal"`
}

// InitializeResponse is the agent's answer to initialize.
type InitializeResponse struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities AgentCapabilities `json:"agentCapabilities"`
	AuthMethods       []any             `json:"authMethods"`
	AgentInfo         Implementation    `json:"agentInfo"`
}

// AgentCapabilities advertises what this agent supports.
type AgentCapabilities struct {
	LoadSession         bool                `json:"loadSession"`
	PromptCapabilities  PromptCapabilities  `json:"promptCapabilities"`
	MCPCapabilities     MCPCapabilities     `json:"mcpCapabilities"`
	SessionCapabilities SessionCapabilities `json:"sessionCapabilities"`
}

// PromptCapabilities lists the prompt content block types accepted beyond
// text and resource_link (which every agent must accept).
type PromptCapabilities struct {
	Image           bool `json:"image"`
	Audio           bool `json:"audio"`
	EmbeddedContext bool `json:"embeddedContext"`
}

// MCPCapabilities lists MCP transports beyond stdio (always supported when
// mcpServers are honoured at all).
type MCPCapabilities struct {
	HTTP bool `json:"http"`
	SSE  bool `json:"sse"`
}

// SessionCapabilities advertises optional session methods. An empty object
// means supported; an absent key means not supported.
type SessionCapabilities struct {
	List   *struct{} `json:"list,omitempty"`
	Resume *struct{} `json:"resume,omitempty"`
	Close  *struct{} `json:"close,omitempty"`
}

// EnvVariable is a name/value pair (MCP server environment).
type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is one entry of session/new mcpServers. Type is empty for stdio.
type MCPServer struct {
	Type    string        `json:"type,omitempty"`
	Name    string        `json:"name"`
	Command string        `json:"command,omitempty"`
	Args    []string      `json:"args,omitempty"`
	Env     []EnvVariable `json:"env,omitempty"`
	URL     string        `json:"url,omitempty"`
}

// NewSessionRequest creates a session rooted at Cwd.
type NewSessionRequest struct {
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// LoadSessionRequest reopens a stored session (session/load and
// session/resume share this shape).
type LoadSessionRequest struct {
	SessionID  string      `json:"sessionId"`
	Cwd        string      `json:"cwd"`
	MCPServers []MCPServer `json:"mcpServers"`
}

// SessionMode is one selectable mode.
type SessionMode struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModeState is the modes field of session setup responses.
type SessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []SessionMode `json:"availableModes"`
}

// ModelInfo is one model of the (unstable, still used by Zed and T3 Code)
// session model selector.
type ModelInfo struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// SessionModelState is the models field of session setup responses.
type SessionModelState struct {
	CurrentModelID  string      `json:"currentModelId"`
	AvailableModels []ModelInfo `json:"availableModels"`
}

// ConfigSelectOption is one value of a select config option.
type ConfigSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption is a session config option (mode and model selectors here).
type ConfigOption struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Description  string               `json:"description,omitempty"`
	Category     string               `json:"category,omitempty"`
	Type         string               `json:"type"`
	CurrentValue string               `json:"currentValue"`
	Options      []ConfigSelectOption `json:"options"`
}

// SessionSetup is the body shared by session/new, session/load and
// session/resume responses.
type SessionSetup struct {
	SessionID     string             `json:"sessionId,omitempty"`
	Modes         *SessionModeState  `json:"modes,omitempty"`
	Models        *SessionModelState `json:"models,omitempty"`
	ConfigOptions []ConfigOption     `json:"configOptions,omitempty"`
}

// ListSessionsRequest filters session/list.
type ListSessionsRequest struct {
	Cwd    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// SessionInfo is one session/list row.
type SessionInfo struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

// ListSessionsResponse answers session/list.
type ListSessionsResponse struct {
	Sessions   []SessionInfo `json:"sessions"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// SessionRef is the params of requests that only name a session
// (session/cancel, session/close).
type SessionRef struct {
	SessionID string `json:"sessionId"`
}

// SetModeRequest is session/set_mode.
type SetModeRequest struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

// SetModelRequest is session/set_model.
type SetModelRequest struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// SetConfigOptionRequest is session/set_config_option. Value is a string for
// select options (the only kind this agent exposes).
type SetConfigOptionRequest struct {
	SessionID string          `json:"sessionId"`
	ConfigID  string          `json:"configId"`
	Type      string          `json:"type,omitempty"`
	Value     json.RawMessage `json:"value"`
}

// SetConfigOptionResponse answers session/set_config_option.
type SetConfigOptionResponse struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// ContentBlock is a prompt or message content block. Only the fields of the
// block types this agent reads or writes are modelled.
type ContentBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MimeType string            `json:"mimeType,omitempty"`
	URI      string            `json:"uri,omitempty"`
	Name     string            `json:"name,omitempty"`
	Resource *EmbeddedResource `json:"resource,omitempty"`
}

// EmbeddedResource is the resource of a "resource" content block.
type EmbeddedResource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// PromptRequest is session/prompt.
type PromptRequest struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

// Stop reasons.
const (
	StopEndTurn         = "end_turn"
	StopMaxTokens       = "max_tokens"
	StopMaxTurnRequests = "max_turn_requests"
	StopRefusal         = "refusal"
	StopCancelled       = "cancelled"
)

// PromptResponse answers session/prompt when the turn ends.
type PromptResponse struct {
	StopReason string `json:"stopReason"`
}

// ToolCallLocation is a file a tool touches.
type ToolCallLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

// ToolCallContent is content produced by a tool call: a content block or a
// file diff.
type ToolCallContent struct {
	Type    string        `json:"type"`
	Content *ContentBlock `json:"content,omitempty"`
	Path    string        `json:"path,omitempty"`
	OldText *string       `json:"oldText,omitempty"`
	NewText *string       `json:"newText,omitempty"`
}

// MarshalJSON keeps oldText present (as null) on diffs for new files, as the
// schema describes, and omits diff fields from content entries.
func (c ToolCallContent) MarshalJSON() ([]byte, error) {
	if c.Type == "diff" {
		newText := ""
		if c.NewText != nil {
			newText = *c.NewText
		}
		return json.Marshal(struct {
			Type    string  `json:"type"`
			Path    string  `json:"path"`
			OldText *string `json:"oldText"`
			NewText string  `json:"newText"`
		}{c.Type, c.Path, c.OldText, newText})
	}
	type plain ToolCallContent
	return json.Marshal(plain(c))
}

// ToolCallFields is shared by tool_call / tool_call_update updates and the
// toolCall of permission requests.
type ToolCallFields struct {
	ToolCallID string             `json:"toolCallId"`
	Title      string             `json:"title,omitempty"`
	Kind       string             `json:"kind,omitempty"`
	Status     string             `json:"status,omitempty"`
	Content    []ToolCallContent  `json:"content,omitempty"`
	Locations  []ToolCallLocation `json:"locations,omitempty"`
	RawInput   any                `json:"rawInput,omitempty"`
	RawOutput  any                `json:"rawOutput,omitempty"`
}

// PlanEntry is one entry of a plan update.
type PlanEntry struct {
	Content  string `json:"content"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}

// AvailableCommandInput hints at a command's free-form argument.
type AvailableCommandInput struct {
	Hint string `json:"hint"`
}

// AvailableCommand is a slash command the client may offer.
type AvailableCommand struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Input       *AvailableCommandInput `json:"input,omitempty"`
}

// SessionUpdate is the update of a session/update notification. Only the
// fields of its SessionUpdate kind are encoded.
type SessionUpdate struct {
	SessionUpdate string
	// agent_message_chunk, agent_thought_chunk, user_message_chunk
	Content *ContentBlock
	// tool_call, tool_call_update
	ToolCall *ToolCallFields
	// plan
	Entries []PlanEntry
	// available_commands_update
	AvailableCommands []AvailableCommand
	// current_mode_update
	CurrentModeID string
	// config_option_update
	ConfigOptions []ConfigOption
	// session_info_update
	Title     string
	UpdatedAt string
}

// MarshalJSON encodes the update in its kind's wire shape.
func (u SessionUpdate) MarshalJSON() ([]byte, error) {
	out := map[string]any{"sessionUpdate": u.SessionUpdate}
	switch u.SessionUpdate {
	case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk":
		out["content"] = u.Content
	case "tool_call", "tool_call_update":
		if u.ToolCall != nil {
			data, err := json.Marshal(u.ToolCall)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(data, &out); err != nil {
				return nil, err
			}
			if u.SessionUpdate == "tool_call" {
				out["title"] = u.ToolCall.Title
			}
		}
	case "plan":
		entries := u.Entries
		if entries == nil {
			entries = []PlanEntry{}
		}
		out["entries"] = entries
	case "available_commands_update":
		commands := u.AvailableCommands
		if commands == nil {
			commands = []AvailableCommand{}
		}
		out["availableCommands"] = commands
	case "current_mode_update":
		out["currentModeId"] = u.CurrentModeID
	case "config_option_update":
		options := u.ConfigOptions
		if options == nil {
			options = []ConfigOption{}
		}
		out["configOptions"] = options
	case "session_info_update":
		if u.Title != "" {
			out["title"] = u.Title
		}
		if u.UpdatedAt != "" {
			out["updatedAt"] = u.UpdatedAt
		}
	}
	return json.Marshal(out)
}

// SessionNotification is the params of session/update.
type SessionNotification struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// Permission option kinds.
const (
	PermissionAllowOnce    = "allow_once"
	PermissionAllowAlways  = "allow_always"
	PermissionRejectOnce   = "reject_once"
	PermissionRejectAlways = "reject_always"
)

// PermissionOption is one choice offered in session/request_permission.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// RequestPermissionRequest is the agent's session/request_permission.
type RequestPermissionRequest struct {
	SessionID string             `json:"sessionId"`
	ToolCall  ToolCallFields     `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

// RequestPermissionResponse is the client's answer.
type RequestPermissionResponse struct {
	Outcome struct {
		Outcome  string `json:"outcome"` // "selected" or "cancelled"
		OptionID string `json:"optionId,omitempty"`
	} `json:"outcome"`
}
