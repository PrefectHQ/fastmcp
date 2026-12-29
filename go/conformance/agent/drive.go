package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PrefectHQ/fastmcp/go/client"
)

type command struct {
	Do     string          `json:"do"`
	URL    string          `json:"url"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type params struct {
	Name      string                 `json:"name"`
	URI       string                 `json:"uri"`
	Arguments json.RawMessage        `json:"arguments"`
	Ref       *mcp.CompleteReference `json:"ref"`
	Argument  struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"argument"`
}

type update struct {
	Progress float64 `json:"progress"`
	Total    float64 `json:"total"`
	Message  string  `json:"message"`
}

// driver runs one client, and connects a new one on each connect command.
type driver struct {
	client *client.Client

	mu      sync.Mutex
	updates []update
}

// drive answers each JSON command on in with one JSON line on out.
func drive(ctx context.Context, in io.Reader, out io.Writer) error {
	var d driver
	defer d.close()
	lines := bufio.NewScanner(in)
	lines.Buffer(nil, 16<<20)
	answers := json.NewEncoder(out)
	for lines.Scan() {
		var c command
		if err := json.Unmarshal(lines.Bytes(), &c); err != nil {
			return err
		}
		if err := answers.Encode(reply(d.do(ctx, c))); err != nil {
			return err
		}
	}
	return lines.Err()
}

func reply(result any, err error) map[string]any {
	var refused *jsonrpc.Error
	switch {
	case err == nil:
		return map[string]any{"result": result}
	case errors.As(err, &refused):
		return map[string]any{"error": map[string]any{"code": refused.Code, "message": refused.Message}}
	default:
		return map[string]any{"raised": err.Error()}
	}
}

func (d *driver) close() {
	if d.client != nil {
		_ = d.client.Close()
		d.client = nil
	}
}

func (d *driver) do(ctx context.Context, c command) (any, error) {
	if c.Do == "connect" {
		return d.connect(ctx, c.URL)
	}
	if d.client == nil {
		return nil, errors.New("connect first")
	}
	var p params
	if err := json.Unmarshal(c.Params, &p); err != nil {
		return nil, err
	}
	return d.send(ctx, c.Method, p)
}

func (d *driver) connect(ctx context.Context, url string) (any, error) {
	d.close()
	connected, err := client.Connect(ctx, client.HTTP(url),
		client.WithElicitationHandler(func(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
			return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"name": "Ada"}}, nil
		}),
		client.WithProgressHandler(func(_ context.Context, progress, total float64, message string) {
			d.mu.Lock()
			defer d.mu.Unlock()
			d.updates = append(d.updates, update{progress, total, message})
		}),
	)
	if err != nil {
		return nil, err
	}
	d.client = connected
	era := "legacy"
	if connected.ProtocolVersion() == "2026-07-28" {
		era = "modern"
	}
	return map[string]any{"era": era}, nil
}

// send makes the client call that a user would write for an MCP method.
func (d *driver) send(ctx context.Context, method string, p params) (any, error) {
	switch method {
	case "tools/list":
		tools, err := d.client.ListTools(ctx)
		return map[string]any{"tools": tools}, err
	case "tools/call":
		return d.callTool(ctx, p)
	case "resources/list":
		resources, err := d.client.ListResources(ctx)
		return map[string]any{"resources": resources}, err
	case "resources/templates/list":
		templates, err := d.client.ListResourceTemplates(ctx)
		return map[string]any{"resourceTemplates": templates}, err
	case "resources/read":
		return d.client.ReadResource(ctx, p.URI)
	case "prompts/list":
		prompts, err := d.client.ListPrompts(ctx)
		return map[string]any{"prompts": prompts}, err
	case "prompts/get":
		var arguments map[string]string
		if len(p.Arguments) > 0 {
			if err := json.Unmarshal(p.Arguments, &arguments); err != nil {
				return nil, err
			}
		}
		return d.client.GetPrompt(ctx, p.Name, arguments)
	case "completion/complete":
		return d.client.Complete(ctx, p.Ref, p.Argument.Name, p.Argument.Value, nil)
	}
	return nil, fmt.Errorf("no client call for %s", method)
}

func (d *driver) callTool(ctx context.Context, p params) (any, error) {
	d.mu.Lock()
	d.updates = nil
	d.mu.Unlock()
	arguments := p.Arguments
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	result, err := d.client.CallToolRaw(ctx, p.Name, arguments)
	if err != nil {
		return nil, err
	}
	// The client runs progress handlers on another goroutine, so the result can
	// get here first and nothing says when the handlers have caught up.
	time.Sleep(10 * time.Millisecond)
	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.updates) == 0 {
		return fields, nil
	}
	answer := map[string]any{"progress": d.updates}
	for key, value := range fields {
		answer[key] = value
	}
	return answer, nil
}
