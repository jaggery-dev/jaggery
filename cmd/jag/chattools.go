package main

// The house chat's tools: the read-only tools of the house's own MCP server
// (ai.local/mcp, the shared folders). The chat is an MCP client like any
// agent, so its reads go through the same checks and are logged by
// `jag files log` under "house chat". Write tools are never offered: a
// conversation the whole house shares shouldn't change files, even in a
// writable share.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jaggery-dev/jaggery/internal/agents"
	"github.com/jaggery-dev/jaggery/internal/chat"
	"github.com/jaggery-dev/jaggery/internal/version"
)

// chatToolbox opens a connection to the tools for one answer.
type chatToolbox interface {
	// Open lists the tools on offer; nil when there are none (no shares).
	Open(ctx context.Context) (chatToolSession, []chat.Tool, error)
}

type chatToolSession interface {
	Call(ctx context.Context, name, args string) string
	Close()
}

// maxToolRounds is how many times one answer may go back to the tools.
const maxToolRounds = 4

// mcpToolbox reaches this machine's own /mcp.
type mcpToolbox struct {
	endpoint string // http://127.0.0.1:7373/mcp
	// available reports whether the house shares any folder; no shares, no
	// tools, and no context spent on them.
	available func() bool
	// client is who the calls come from, in jag files log: "house chat",
	// or "agent/kitchen". Empty means the house chat.
	client string
	// only, when not nil, narrows the tools offered to these names.
	only []string
}

func (m mcpToolbox) who() string {
	if m.client == "" {
		return "house chat"
	}
	return m.client
}

func (m mcpToolbox) Open(ctx context.Context) (chatToolSession, []chat.Tool, error) {
	if m.available != nil && !m.available() {
		return nil, nil, nil
	}
	client := mcp.NewClient(&mcp.Implementation{Name: m.who(), Version: version.Version}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: m.endpoint}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("reaching the shared folders: %w", err)
	}
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		session.Close()
		return nil, nil, fmt.Errorf("listing the shared folders' tools: %w", err)
	}
	tools := readOnlyTools(res.Tools)
	// An agent allowed to write gets write_file too; the house chat never.
	if slices.Contains(m.only, agents.WriteFile) {
		for _, t := range res.Tools {
			if t.Name == agents.WriteFile {
				tools = append(tools, chat.Tool{Type: "function", Function: chat.ToolFunction{Name: t.Name, Description: t.Description, Parameters: toolParameters(t.InputSchema)}})
			}
		}
	}
	if m.only != nil {
		tools = slices.DeleteFunc(tools, func(t chat.Tool) bool { return !slices.Contains(m.only, t.Function.Name) })
	}
	if len(tools) == 0 {
		session.Close()
		return nil, nil, nil
	}
	allowed := map[string]bool{}
	for _, t := range tools {
		allowed[t.Function.Name] = true
	}
	return mcpToolSession{session, allowed, m.who()}, tools, nil
}

// readOnlyTools are the tools the server marks read-only, in OpenAI's shape.
func readOnlyTools(list []*mcp.Tool) []chat.Tool {
	var out []chat.Tool
	for _, t := range list {
		if t.Annotations == nil || !t.Annotations.ReadOnlyHint {
			continue
		}
		out = append(out, chat.Tool{Type: "function", Function: chat.ToolFunction{Name: t.Name, Description: t.Description, Parameters: toolParameters(t.InputSchema)}})
	}
	return out
}

// toolParameters is a tool's input schema as model runtimes accept it: an
// object with a properties object, even for a tool that takes nothing
// (Ollama refuses a schema without one).
func toolParameters(schema any) map[string]any {
	params := map[string]any{}
	if raw, err := json.Marshal(schema); err == nil {
		_ = json.Unmarshal(raw, &params)
	}
	if params == nil { // the schema was null
		params = map[string]any{}
	}
	params["type"] = "object"
	if p, ok := params["properties"].(map[string]any); !ok || p == nil {
		params["properties"] = map[string]any{}
	}
	return params
}

type mcpToolSession struct {
	s *mcp.ClientSession
	// allowed are the tools offered; a model can name any tool, so the
	// rest (write_file, delete_file) are refused here, not just left out.
	allowed map[string]bool
	who     string
}

func (m mcpToolSession) Close() { _ = m.s.Close() }

// Call runs a tool and returns what the model reads back: the text, or a
// note for content a chat model can't take (images, other files). Errors
// come back as text too, so the model can say what went wrong.
func (m mcpToolSession) Call(ctx context.Context, name, args string) string {
	if !m.allowed[name] {
		return fmt.Sprintf("%s can't use %s: it only reads the shared folders, with the tools it was offered.", m.who, name)
	}
	text, _ := callMCPTool(ctx, m.s, name, args)
	return text
}

// callMCPTool runs a tool and returns what the model reads back: the text,
// or a note for content a chat model can't take (images, other files).
// Errors come back as text too, so the model can say what went wrong;
// failed says there was one.
func callMCPTool(ctx context.Context, s *mcp.ClientSession, name, args string) (text string, failed bool) {
	var in map[string]any
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &in); err != nil {
			return "The tool's arguments weren't valid JSON: " + err.Error(), true
		}
	}
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: in})
	if err != nil {
		return "The tool failed: " + err.Error(), true
	}
	var b strings.Builder
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
		case *mcp.ImageContent:
			fmt.Fprintf(&b, "(an image, %s: this can't show images to the model)", c.MIMEType)
		case *mcp.EmbeddedResource:
			if c.Resource != nil && c.Resource.Text != "" {
				b.WriteString(c.Resource.Text)
			} else if c.Resource != nil {
				fmt.Fprintf(&b, "(a %s file: not text, so it can't be read here)", c.Resource.MIMEType)
			}
		default:
			b.WriteString("(content that can't be read here)")
		}
		b.WriteString("\n")
	}
	if res.IsError {
		return "The tool reported an error: " + b.String(), true
	}
	return b.String(), false
}

// lookedAt is how a tool call is shown to people: "read_file recipes/pasta.md".
func lookedAt(name, args string) string {
	var in map[string]any
	_ = json.Unmarshal([]byte(args), &in)
	var parts []string
	if n, ok := in["name"].(string); ok && n != "" {
		return name + " " + n // use_skill Meal planner
	}
	if a, ok := in["agent"].(string); ok && a != "" {
		return name + " " + a // ask_agent kitchen
	}
	if sk, ok := in["skill"].(string); ok && sk != "" {
		for _, k := range []string{"text", "item"} {
			if v, ok := in[k].(string); ok && v != "" {
				return fmt.Sprintf("%s %s: %s", name, sk, v) // add_entry Grocery: milk
			}
		}
		return name + " " + sk
	}
	for _, k := range []string{"share", "path", "query"} {
		if v, ok := in[k].(string); ok && v != "" {
			if k == "query" {
				v = fmt.Sprintf("%q", v)
			}
			parts = append(parts, v)
		}
	}
	where := strings.Join(parts, "/")
	if len(parts) == 3 || (len(parts) == 2 && in["query"] != nil) {
		where = strings.Join(parts[:len(parts)-1], "/") + " for " + parts[len(parts)-1]
	}
	return strings.TrimSpace(name + " " + where)
}
