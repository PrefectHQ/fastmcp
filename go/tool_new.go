package fastmcp

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// NewTool returns fn as a [Tool] that no server registers, for a
// [Transform] or a [Provider] to serve. Python FastMCP's
// Tool.from_function. Its definition and its handler are what [AddTool]
// would register: the input schema comes from In, the arguments get
// their defaults and are validated before fn runs, and an error or a
// panic in fn is a tool error that [WithMaskErrorDetails] masks. fn runs
// as a handler of the server whose request reaches it, so the context
// functions work in it; outside a request, Call returns [ErrNoRequest].
//
// NewTool panics where AddTool does. Options that need a server's
// registry do not apply: the tool's auth checks, [UI], and [App], which
// it refuses, as there is no registry to enforce them in.
func NewTool[In, Out any](name string, fn func(context.Context, In) (Out, error), opts ...ToolOption) Tool {
	cfg := newToolConfig(opts)
	if cfg.ui != "" || cfg.app != nil || len(cfg.auth) > 0 {
		panic(fmt.Sprintf("fastmcp: NewTool %q: auth checks, UI, and App need a server's registry; use AddTool", name))
	}
	if err := cfg.checkTimeout(); err != nil {
		panic(fmt.Sprintf("fastmcp: tool %q: %v", name, err))
	}
	input, err := buildSchema(cfg.inputSchema, schema.For[In])
	if err != nil {
		panic(fmt.Sprintf("fastmcp: tool %q: input schema: %v", name, err))
	}
	if !input.IsObject() {
		panic(fmt.Sprintf(`fastmcp: tool %q: the input schema's type must be "object"`, name))
	}
	convert, derive := resultConverter[Out]()
	output, err := buildSchema(cfg.outputSchema, derive)
	if err != nil {
		panic(fmt.Sprintf("fastmcp: tool %q: output schema: %v", name, err))
	}
	def := &mcp.Tool{
		Name:        name,
		Title:       cfg.title,
		Description: cfg.description,
		Annotations: cfg.annotations,
		Meta:        cfg.wireMeta(),
		Icons:       cfg.icons,
		InputSchema: input.JSON(),
	}
	if output != nil {
		def.OutputSchema = output.JSON()
	}
	return Tool{Definition: def, Call: func(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, error) {
		r, ok := requestFrom(ctx)
		if !ok {
			return nil, ErrNoRequest
		}
		t := &toolCall[In, Out]{server: r.server, name: name, fn: fn, input: input, convert: convert, timeout: cfg.timeout}
		res, err := t.handle(ctx, req)
		return orNil(res), err
	}}
}

// orNil returns res as an [mcp.Result], and nil when res is a nil
// pointer, which an interface would otherwise hold as a result.
func orNil(res *mcp.CallToolResult) mcp.Result {
	if res == nil {
		return nil
	}
	return res
}
