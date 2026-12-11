package transform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// PromptsAsTools returns a transform that adds two tools, for clients that
// support only tools: list_prompts, which lists the server's prompts, and
// get_prompt, which renders one. Python FastMCP's PromptsAsTools. Both
// call the server the request reached, through its middleware, as a
// client's prompts/list and prompts/get would, so its auth checks and
// middleware apply. The tools take the place of any tools of the same
// names below the transform.
func PromptsAsTools() fastmcp.Transform {
	return &syntheticTools{tools: []fastmcp.Tool{
		fastmcp.NewTool("list_prompts", listPrompts, fastmcp.Description(listPromptsDescription)),
		fastmcp.NewTool("get_prompt", getPrompt, fastmcp.Description(getPromptDescription),
			fastmcp.InputSchema(argumentsSchema("The name of the prompt to get", "Optional arguments for the prompt"))),
	}}
}

const listPromptsDescription = "List all available prompts.\n\n" +
	"Returns JSON with prompt metadata including name, description,\nand optional arguments."

const getPromptDescription = "Get a prompt by name with optional arguments.\n\n" +
	"Returns the rendered prompt as JSON with a messages array.\n" +
	"Arguments should be provided as a dict mapping argument names\nto values."

type promptArgument struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Required    bool    `json:"required"`
}

type promptEntry struct {
	Name        string           `json:"name"`
	Description *string          `json:"description"`
	Arguments   []promptArgument `json:"arguments"`
}

func listPrompts(ctx context.Context, _ struct{}) (string, error) {
	prompts, err := fastmcp.ListPrompts(ctx)
	if err != nil {
		return "", err
	}
	out := make([]promptEntry, 0, len(prompts))
	for _, p := range prompts {
		e := promptEntry{Name: p.Name, Description: orNull(p.Description), Arguments: []promptArgument{}}
		for _, a := range p.Arguments {
			e.Arguments = append(e.Arguments, promptArgument{Name: a.Name, Description: orNull(a.Description), Required: a.Required})
		}
		out = append(out, e)
	}
	return indented(out), nil
}

type getPromptArgs struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type promptMessage struct {
	Role    mcp.Role `json:"role"`
	Content any      `json:"content"`
}

func getPrompt(ctx context.Context, args getPromptArgs) (string, error) {
	// Prompt arguments are strings on the wire; a model may send other
	// JSON values, which go as their JSON text.
	values := make(map[string]string, len(args.Arguments))
	for name, v := range args.Arguments {
		if s, ok := v.(string); ok {
			values[name] = s
			continue
		}
		raw, _ := json.Marshal(v)
		values[name] = string(raw)
	}
	res, err := fastmcp.GetPrompt(ctx, args.Name, values)
	if errors.Is(err, fastmcp.ErrNotFound) {
		return "", fastmcp.Errorf("unknown prompt %q", args.Name)
	}
	if err != nil {
		return "", err
	}
	messages := make([]promptMessage, 0, len(res.Messages))
	for _, m := range res.Messages {
		var content any = m.Content
		if text, ok := m.Content.(*mcp.TextContent); ok {
			content = text.Text
		}
		messages = append(messages, promptMessage{Role: m.Role, Content: content})
	}
	return indented(map[string]any{"messages": messages}), nil
}

// syntheticTools is a transform that adds tools of its own, in place of
// any of the same names below it.
type syntheticTools struct {
	fastmcp.BaseTransform
	tools []fastmcp.Tool
}

func (t *syntheticTools) ListTools(_ context.Context, tools []*mcp.Tool) ([]*mcp.Tool, error) {
	out := slices.DeleteFunc(slices.Clone(tools), func(tool *mcp.Tool) bool {
		_, ok := t.find(tool.Name)
		return ok
	})
	for _, tool := range t.tools {
		out = append(out, tool.Definition)
	}
	return out, nil
}

func (t *syntheticTools) GetTool(ctx context.Context, name string, next fastmcp.GetToolFunc) (fastmcp.Tool, bool) {
	if tool, ok := t.find(name); ok {
		return tool, true
	}
	return next(ctx, name)
}

func (t *syntheticTools) find(name string) (fastmcp.Tool, bool) {
	i := slices.IndexFunc(t.tools, func(tool fastmcp.Tool) bool { return tool.Definition.Name == name })
	if i < 0 {
		return fastmcp.Tool{}, false
	}
	return t.tools[i], true
}

// indented returns v as JSON indented by two spaces, as Python's
// json.dumps(indent=2) writes it, with "<", ">", and "&" as they are.
func indented(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// v is plain data and protocol types, which always encode.
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
