package fastmcp

import (
	"context"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PrefectHQ/fastmcp/go/internal/must"
	"github.com/PrefectHQ/fastmcp/go/internal/schema"
)

// The descriptions of the session tools are Python FastMCP's, so a model
// reads the same instructions from either server.
const (
	createSessionDescription = "Create a new session and return its identifier.\n\n" +
		"Mints an unguessable `uuid4`, records an initial session owned by the current\n" +
		"principal, and returns the id as a string. Store it and pass it back as a\n" +
		"`session_id` argument on later calls to persist state across a session — only\n" +
		"an id created this way resolves. State is keyed by the authenticated\n" +
		"principal, so the id organizes sessions within a user; on an unauthenticated\n" +
		"connection the id is the only thing standing between callers, which is why it\n" +
		"is unguessable."
	endSessionDescription = "End a session and delete all of its state.\n\n" +
		"Validates the id like any other resolution (an unknown or foreign id is\n" +
		"rejected), then deletes the session's key so the id no longer resolves."
)

// endSessionArgs are the arguments of the end_session tool.
type endSessionArgs struct {
	SessionID SessionID `json:"session_id"`
}

// sessionTool is one of the session tools: its definition, and its call
// on the server that serves it.
type sessionTool struct {
	def  *mcp.Tool
	call func(s *Server) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error)
}

// newSessionTool builds a session tool from fn, as AddTool builds a tool
// whose handler returns a string.
func newSessionTool[In any](name, description string, fn func(context.Context, In) (string, error)) sessionTool {
	input := must.Value(schema.ForInput[In]())
	// A string and its wrapper have fixed schemas, so resultShape cannot fail.
	convert, output, _ := resultShape[string](nil)
	return sessionTool{
		def: &mcp.Tool{Name: name, Description: description, InputSchema: input.JSON(), OutputSchema: output.JSON()},
		call: func(s *Server) func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return (&toolCall[In, string]{server: s, name: name, fn: fn, input: input, convert: convert}).handle
		},
	}
}

// sessionTools returns the tools SessionProvider serves, in the order it
// lists them. They are built on first use, after the package's init has
// registered the SessionID description that end_session's schema carries.
var sessionTools = sync.OnceValue(func() []sessionTool {
	return []sessionTool{
		newSessionTool("create_session", createSessionDescription, func(ctx context.Context, _ struct{}) (string, error) {
			id, err := CreateSession(ctx)
			return string(id), err
		}),
		newSessionTool("end_session", endSessionDescription, func(ctx context.Context, args endSessionArgs) (string, error) {
			if err := EndSession(ctx, args.SessionID); err != nil {
				return "", err
			}
			return "session ended", nil
		}),
	}
})

// SessionProvider returns a provider that serves two tools, as Python
// FastMCP's SessionProvider does: create_session, which calls
// [CreateSession] and returns the new session's ID, and end_session, which
// takes a session_id and calls [EndSession]. Add it to a server whose
// tools take a [SessionID] argument, so a model has a way to get one:
//
//	s.AddProvider(fastmcp.SessionProvider())
//
// The tools keep sessions in the store of the server that serves them, as
// the tools that take the ID do. Without the provider no ID can be
// created, so every [GetSession] fails.
func SessionProvider() Provider { return sessionProvider{} }

type sessionProvider struct{ BaseProvider }

func (sessionProvider) ListTools(context.Context) ([]*mcp.Tool, error) {
	tools := make([]*mcp.Tool, len(sessionTools()))
	for i, t := range sessionTools() {
		def := *t.def
		tools[i] = &def
	}
	return tools, nil
}

func (sessionProvider) CallTool(ctx context.Context, req *mcp.CallToolRequest) (mcp.Result, bool, error) {
	for _, t := range sessionTools() {
		if t.def.Name != req.Params.Name {
			continue
		}
		s, err := ownerOf(ctx)
		if err != nil {
			return nil, true, err
		}
		res, err := t.call(s)(ctx, req)
		if err != nil {
			return nil, true, err
		}
		return res, true, nil
	}
	return nil, false, nil
}
