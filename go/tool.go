package fastmcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/schema"
)

// AddTool registers fn as the tool name on s. Tools can be added at any
// time, including while the server is serving. A tool registered under a
// name that is already registered replaces the earlier one, and the server
// logs a warning, unless [WithOnDuplicate] says otherwise.
//
// The input schema comes from In, which must be a struct (or struct{}):
// the json tag names each property, omitempty or omitzero makes it
// optional, the jsonschema tag describes it, and the default and enum tags
// set its default and allowed values. Unknown properties are refused.
// Before fn runs, the arguments get their defaults and are validated; a
// failure is a tool error whose text is the validator's message.
//
// What the client receives depends on Out:
//
//   - string: one text block, and no output schema.
//   - [*ToolResult]: the result as fn built it. A nil result has no content.
//   - [mcp.Content] or any type that implements it, such as the result of
//     [Text] or [Image]: one content block.
//   - []mcp.Content: those content blocks.
//   - any other type: an output schema built from Out, the value as
//     structuredContent, and the value's JSON as a text block.
//
// An error from fn is a tool error (isError) whose text is the error's
// message, unless the server masks it (see [WithMaskErrorDetails]). An
// error that is a *jsonrpc.Error, not one that wraps it, is sent as that
// JSON-RPC error; a wrapped one, such as an upstream server's error, is a
// tool error that masking hides. A panic in fn is a tool error too, and the
// server logs it with its stack. [Middleware] sees the error or panic as an
// error, and [errors.Is] and [errors.As] reach what fn returned; the server
// makes the tool error after the middleware. An error from [NeedInput], or
// a [*ToolResult] with InputRequests set, asks the client for input.
//
// AddTool panics when a schema cannot be built from In or Out, when the
// input schema's type is not "object", or when a schema given with
// [InputSchema] or [OutputSchema] does not resolve, when the page given
// with [UI] or [App] is not a ui:// URI, or when [App] sets a visibility
// other than [VisibleToModel] and [VisibleToApp].
func AddTool[In, Out any](s *Server, name string, fn func(context.Context, In) (Out, error), opts ...ToolOption) {
	cfg := newToolConfig(opts)
	if err := cmp.Or(cfg.validateApp(), cfg.checkTimeout()); err != nil {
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

	tool := &mcp.Tool{
		Name:        name,
		Title:       cfg.title,
		Description: cfg.description,
		Annotations: cfg.annotations,
		Meta:        cfg.wireMeta(),
		Icons:       cfg.icons,
		InputSchema: input.JSON(),
	}
	// The SDK reads a nil *jsonschema.Schema in this interface field as a
	// schema that is present and nil, and panics.
	if output != nil {
		tool.OutputSchema = output.JSON()
	}
	// Held until the component is registered, so that two adds of one key
	// cannot both pass admit.
	s.adding.Lock()
	defer s.adding.Unlock()
	t := &toolCall[In, Out]{server: s, name: name, fn: fn, input: input, convert: convert, timeout: cfg.timeout}
	if v := ComponentVersion(tool.Meta); v != "" {
		if s.versioned.add("tool", name, &versionEntry{version: v, def: tool, checks: cfg.auth, call: t.handle}) {
			s.linkApp(name, cfg)
			s.recordFalseHints(name, cfg.explicitFalse)
			s.changed("tool")
		}
		return
	}
	if !s.admit("tool", name) {
		return
	}
	s.linkApp(name, cfg)
	s.register("tool", name)
	s.recordFalseHints(name, cfg.explicitFalse)
	defer s.authorizeComponent("tool", name, cfg.auth, tool)()
	s.mcp.AddTool(s.registeredTool(tool), t.handle)
	s.changed("tool")
}

// buildSchema returns the schema given by an option, or else the derived
// one. A nil derive means the result has no schema.
func buildSchema(given *jsonschema.Schema, derive func() (*schema.Schema, error)) (*schema.Schema, error) {
	if given != nil {
		return schema.From(given)
	}
	if derive == nil {
		return nil, nil
	}
	return derive()
}

var contentType = reflect.TypeFor[mcp.Content]()

// resultConverter picks, once per tool, how a value of Out becomes a
// result, and how to derive its output schema (nil when it has none).
func resultConverter[Out any]() (func(Out) (*ToolResult, error), func() (*schema.Schema, error)) {
	out := reflect.TypeFor[Out]()
	switch {
	case out == reflect.TypeFor[string]():
		return func(v Out) (*ToolResult, error) {
			text, _ := any(v).(string)
			return contentResult(Text(text)), nil
		}, nil
	case out == reflect.TypeFor[*ToolResult]():
		return func(v Out) (*ToolResult, error) {
			if res, _ := any(v).(*ToolResult); res != nil {
				return res, nil
			}
			return contentResult(), nil
		}, nil
	case out.Implements(contentType):
		return func(v Out) (*ToolResult, error) {
			if block, _ := any(v).(mcp.Content); block != nil {
				return contentResult(block), nil
			}
			return contentResult(), nil
		}, nil
	case out == reflect.TypeFor[[]mcp.Content]():
		return func(v Out) (*ToolResult, error) {
			blocks, _ := any(v).([]mcp.Content)
			return contentResult(blocks...), nil
		}, nil
	}
	return structuredResult[Out], schema.For[Out]
}

// contentResult returns a result with the given blocks. Content is never
// nil, because the protocol requires the content array.
func contentResult(blocks ...mcp.Content) *ToolResult {
	return &ToolResult{Content: append([]mcp.Content{}, blocks...)}
}

// structuredResult sends v as raw structuredContent, and its JSON as text
// for clients that read only content.
func structuredResult[Out any](v Out) (*ToolResult, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &ToolResult{
		Content:           []mcp.Content{Text(string(raw))},
		StructuredContent: json.RawMessage(raw),
	}, nil
}

// toolCall is one registered tool: its handler and what it was registered
// with.
type toolCall[In, Out any] struct {
	server  *Server
	name    string
	fn      func(context.Context, In) (Out, error)
	input   *schema.Schema
	convert func(Out) (*ToolResult, error)
	// timeout limits fn, and is zero when the tool has no limit.
	timeout time.Duration
}

func (t *toolCall[In, Out]) handle(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	b := binding{Method: "tools/call", Name: t.name}
	args, err := t.decode(req.Params.Arguments)
	if err != nil {
		// The message describes the caller's mistake, so it is an *Error,
		// which masking does not hide, and the model can correct the call.
		return nil, &failure{call: b, err: &Error{err: err}}
	}
	b.Args = args
	ctx, r, err := begin(ctx, t.server, req, b, req.Params.InputResponses, req.Params.RequestState)
	if err != nil {
		return nil, err
	}

	res, err := protect(r, func() (*ToolResult, error) { return t.run(ctx, args) })
	// A failure goes out as an error, so that middleware sees it; the
	// dispatcher turns it into a tool error after the middleware.
	requests, state, err := r.finish(err)
	if err != nil {
		return nil, err
	}
	// finish seals a state for every input request, so a state means this
	// round asks for input; the SDK refuses content alongside it.
	if state != "" {
		return &ToolResult{InputRequests: requests, RequestState: state}, nil
	}
	return res, nil
}

// decode fills defaults, validates, and decodes the arguments into In.
// The error says the arguments are at fault, because the model reads it
// to correct its call.
func (t *toolCall[In, Out]) decode(raw json.RawMessage) (In, error) {
	var args In
	applied, err := t.input.Apply(raw)
	if err == nil {
		// A hand-written input schema can pass values that In cannot hold,
		// so decoding can still fail.
		err = json.Unmarshal(applied, &args)
	}
	if err != nil {
		return args, fmt.Errorf("invalid arguments: %w", err)
	}
	return args, nil
}

// run calls the handler and converts its result. A result that asks for
// input becomes a NeedInput error, so that finish seals the round state for
// it as it does for the handler's own NeedInput.
func (t *toolCall[In, Out]) run(ctx context.Context, args In) (*ToolResult, error) {
	out, err := t.callWithTimeout(ctx, args)
	if err != nil {
		return nil, err
	}
	res, err := t.convert(out)
	if err != nil {
		return nil, err
	}
	if res.RequestState != "" {
		// An unsealed state would reach the client, and the retry would
		// fail to unseal it.
		return nil, &jsonrpc.Error{
			Code:    jsonrpc.CodeInternalError,
			Message: fmt.Sprintf("fastmcp: tool %q set RequestState on its result; keep round state with fastmcp.SetState", t.name),
		}
	}
	if res.InputRequests != nil {
		return nil, NeedInput(res.InputRequests)
	}
	return res, nil
}

func errorResult(err error) *ToolResult {
	res := &ToolResult{}
	res.SetError(err)
	return res
}
