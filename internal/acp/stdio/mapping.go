package stdio

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/providers"
)

// maxToolText bounds tool output echoed back as tool call content.
const maxToolText = 32 << 10

// toolArgs is the union of argument fields the mapping inspects.
type toolArgs struct {
	Action     string `json:"action"`
	Path       string `json:"path"`
	Content    string `json:"content"`
	Old        string `json:"old"`
	New        string `json:"new"`
	Pattern    string `json:"pattern"`
	Query      string `json:"query"`
	Command    string `json:"command"`
	URL        string `json:"url"`
	WorkingDir string `json:"working_dir"`
	Title      string `json:"title"`
}

func parseToolArgs(raw string) toolArgs {
	var args toolArgs
	_ = json.Unmarshal([]byte(raw), &args)
	return args
}

// rawInput decodes tool arguments for the client's display; invalid JSON is
// passed through as a string.
func rawInput(raw string) any {
	if strings.TrimSpace(raw) == "" {
		return map[string]any{}
	}
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return raw
	}
	return v
}

// toolKind maps an Overkill tool call onto ACP's tool kinds.
func toolKind(name string, args toolArgs) string {
	switch name {
	case "fs":
		switch args.Action {
		case "read", "stat":
			return "read"
		case "glob":
			return "search"
		case "write", "edit", "mkdir":
			return "edit"
		}
		return "other"
	case "patch":
		return "edit"
	case "shell", "bash", "pty_shell", "git", "pipeline_run", "test_validate":
		return "execute"
	case "grep", "code_search", "symbol_lookup", "find_references", "find_callers", "repo_map",
		"lsp_symbols", "lsp_references", "lsp_definition", "journal_search", "learnings_search", "memory_recall":
		return "search"
	case "read_file_slice", "lsp_hover", "git_history", "git_blame", "git_show_commit", "arch_read":
		return "read"
	case "web", "query_docs", "resolve_library_id":
		return "fetch"
	case "plan_set", "plan_check", "plan_status", "plan_clear", "slice_decompose":
		return "think"
	}
	if strings.HasPrefix(name, "browser_") || strings.HasPrefix(name, "devbrowser_") {
		return "fetch"
	}
	return "other"
}

// toolTitle is a short human-readable description of the call.
func toolTitle(name string, args toolArgs) string {
	clip := func(s string, n int) string {
		s = strings.Join(strings.Fields(s), " ")
		if len(s) > n {
			return s[:n] + "…"
		}
		return s
	}
	switch name {
	case "fs":
		switch args.Action {
		case "read":
			return "Read " + args.Path
		case "write":
			return "Write " + args.Path
		case "edit":
			return "Edit " + args.Path
		case "glob":
			return "Find " + args.Pattern
		case "mkdir":
			return "Create directory " + args.Path
		case "stat":
			return "Inspect " + args.Path
		}
	case "shell", "bash", "pty_shell":
		if args.Command != "" {
			return "Run " + clip(args.Command, 120)
		}
	case "grep":
		if args.Pattern != "" {
			return "Search for " + clip(args.Pattern, 80)
		}
	case "web":
		if args.URL != "" {
			return "Fetch " + args.URL
		}
	case "patch":
		if args.Path != "" {
			return "Patch " + args.Path
		}
		return "Apply patch"
	}
	return name
}

// absPath resolves a tool path against the session workspace.
func absPath(cwd, p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(cwd, p)
}

func toolLocations(cwd, name string, args toolArgs) []ToolCallLocation {
	if (name == "fs" || name == "patch" || name == "read_file_slice") && args.Path != "" && args.Action != "glob" {
		return []ToolCallLocation{{Path: absPath(cwd, args.Path)}}
	}
	return nil
}

// toolDiff returns diff content for file-changing calls, built from the
// arguments (whole new file for writes, the replaced snippet for edits).
func toolDiff(cwd, name string, args toolArgs) []ToolCallContent {
	if name != "fs" || args.Path == "" {
		return nil
	}
	path := absPath(cwd, args.Path)
	switch args.Action {
	case "write":
		text := args.Content
		return []ToolCallContent{{Type: "diff", Path: path, NewText: &text}}
	case "edit":
		oldText, newText := args.Old, args.New
		return []ToolCallContent{{Type: "diff", Path: path, OldText: &oldText, NewText: &newText}}
	}
	return nil
}

func textContent(text string) ToolCallContent {
	if len(text) > maxToolText {
		text = text[:maxToolText] + fmt.Sprintf("\n… [%d more bytes]", len(text)-maxToolText)
	}
	return ToolCallContent{Type: "content", Content: &ContentBlock{Type: "text", Text: text}}
}

// describeToolCall builds the static fields of a tool call.
func describeToolCall(cwd, id, name, arguments string) ToolCallFields {
	args := parseToolArgs(arguments)
	return ToolCallFields{
		ToolCallID: id,
		Title:      toolTitle(name, args),
		Kind:       toolKind(name, args),
		Locations:  toolLocations(cwd, name, args),
		RawInput:   rawInput(arguments),
		Content:    toolDiff(cwd, name, args),
	}
}

// fileURIPath converts a file:// URI to a local path ("" otherwise).
func fileURIPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" {
		p = strings.TrimPrefix(p, "/")
	}
	return filepath.FromSlash(p)
}

// promptInput converts ACP prompt blocks into the agent's text input and
// image attachments. Embedded text resources are inlined; resource links
// become @path mentions (which the agent resolves) or plain references.
func promptInput(blocks []ContentBlock) (string, []providers.Attachment, *RPCError) {
	var text strings.Builder
	var attachments []providers.Attachment
	add := func(s string) {
		if s == "" {
			return
		}
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(s)
	}
	for i, block := range blocks {
		switch block.Type {
		case "text":
			add(block.Text)
		case "image":
			data, err := base64.StdEncoding.DecodeString(block.Data)
			if err != nil || len(data) == 0 {
				return "", nil, &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("prompt[%d]: image data must be base64", i)}
			}
			mime := block.MimeType
			if mime == "" {
				mime = "image/png"
			}
			attachments = append(attachments, providers.Attachment{Kind: providers.AttachmentImage, MediaType: mime, Data: data})
		case "resource_link":
			if p := fileURIPath(block.URI); p != "" {
				add("@" + p)
			} else {
				add(fmt.Sprintf("[%s](%s)", block.Name, block.URI))
			}
		case "resource":
			if block.Resource == nil {
				return "", nil, &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("prompt[%d]: resource block without resource", i)}
			}
			name := block.Resource.URI
			if p := fileURIPath(name); p != "" {
				name = p
			}
			if block.Resource.Text != "" {
				add(fmt.Sprintf("<context ref=%q>\n%s\n</context>", name, block.Resource.Text))
			} else {
				add(fmt.Sprintf("[binary resource %s (%s) omitted]", name, block.Resource.MimeType))
			}
		case "audio":
			return "", nil, &RPCError{Code: CodeInvalidParams, Message: "audio prompts are not supported"}
		default:
			return "", nil, &RPCError{Code: CodeInvalidParams, Message: fmt.Sprintf("prompt[%d]: unsupported content type %q", i, block.Type)}
		}
	}
	if strings.TrimSpace(text.String()) == "" && len(attachments) == 0 {
		return "", nil, &RPCError{Code: CodeInvalidParams, Message: "prompt is empty"}
	}
	return text.String(), attachments, nil
}

// replayHistory converts stored messages into the session/update stream a
// client expects from session/load.
func replayHistory(cwd string, messages []providers.Message) []SessionUpdate {
	var updates []SessionUpdate
	for _, m := range messages {
		switch m.Role {
		case "user":
			if m.Content != "" {
				updates = append(updates, SessionUpdate{SessionUpdate: "user_message_chunk", Content: &ContentBlock{Type: "text", Text: m.Content}})
			}
			for _, att := range m.Attachments {
				if att.Kind == providers.AttachmentImage {
					updates = append(updates, SessionUpdate{SessionUpdate: "user_message_chunk", Content: &ContentBlock{Type: "image", MimeType: att.MediaType, Data: base64.StdEncoding.EncodeToString(att.Data)}})
				}
			}
		case "assistant":
			if m.Content != "" {
				updates = append(updates, SessionUpdate{SessionUpdate: "agent_message_chunk", Content: &ContentBlock{Type: "text", Text: m.Content}})
			}
			for _, call := range m.ToolCalls {
				fields := describeToolCall(cwd, call.ID, call.Name, call.Arguments)
				fields.Status = "completed"
				updates = append(updates, SessionUpdate{SessionUpdate: "tool_call", ToolCall: &fields})
			}
		case "tool":
			if m.ToolCallID == "" {
				continue
			}
			status := "completed"
			if strings.HasPrefix(m.Content, "error: ") {
				status = "failed"
			}
			updates = append(updates, SessionUpdate{SessionUpdate: "tool_call_update", ToolCall: &ToolCallFields{ToolCallID: m.ToolCallID, Status: status, Content: []ToolCallContent{textContent(m.Content)}}})
		}
	}
	return updates
}
