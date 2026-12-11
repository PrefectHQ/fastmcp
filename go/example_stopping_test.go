package fastmcp_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type watchParams struct{ mcp.ParamsBase }

type watchResult struct {
	mcp.ResultBase
	Reason string `json:"reason"`
}

// watchExtension serves watch/wait, which holds its request open until
// the server shuts down or the client goes away.
type watchExtension struct {
	fastmcp.BaseExtension
	waiting chan struct{}
}

func (*watchExtension) Identifier() string { return "com.example/watch" }

func (w *watchExtension) Methods() []fastmcp.Method {
	return []fastmcp.Method{fastmcp.CustomMethod("watch/wait", w.wait)}
}

func (w *watchExtension) wait(ctx context.Context, _ *watchParams) (*watchResult, error) {
	close(w.waiting)
	select {
	case <-fastmcp.Stopping(ctx):
		return &watchResult{Reason: "server stopping"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func ExampleStopping() {
	watch := &watchExtension{waiting: make(chan struct{})}
	s := fastmcp.New("watcher", fastmcp.WithExtension(watch))
	ctx := context.Background()
	if err := s.Start(ctx); err != nil {
		panic(err)
	}

	sdk := mcp.NewClient(&mcp.Implementation{Name: "watcher", Version: "1.0.0"}, nil)
	if err := mcp.AddSendingCustomMethod[*watchParams, *watchResult](sdk, "watch/wait"); err != nil {
		panic(err)
	}
	cs, err := sdk.Connect(ctx, s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		panic(err)
	}
	defer func() { _ = cs.Close() }()
	result := make(chan *watchResult, 1)
	go func() {
		res, _ := mcp.CallCustomMethod[*watchParams, *watchResult](ctx, cs, "watch/wait", &watchParams{})
		result <- res
	}()
	<-watch.waiting

	// Shutdown closes Stopping's channel, then waits for the handler.
	if err := s.Shutdown(ctx); err != nil {
		panic(err)
	}
	fmt.Println((<-result).Reason)
	// Output: server stopping
}

type deployParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type deployResult struct {
	mcp.ResultBase
	Deployed string `json:"deployed"`
}

// deploySchema marks the region argument, so a Streamable HTTP client
// sends it in an Mcp-Param-Region header too.
var deploySchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"region": map[string]any{"type": "string", "x-mcp-header": "Region"},
	},
}

func ExampleCheckRequestHeaders() {
	deploy := fastmcp.CustomMethod("deploy/run", func(ctx context.Context, p *deployParams) (*deployResult, error) {
		// Over HTTP, a request whose Mcp-Name is not p.Name, or whose
		// Mcp-Param-Region does not mirror the region argument, fails
		// here with -32020 and status 400.
		if err := fastmcp.CheckRequestHeaders(ctx, p.Name, deploySchema, p.Arguments); err != nil {
			return nil, err
		}
		return &deployResult{Deployed: p.Name}, nil
	})
	s := fastmcp.New("deployer", fastmcp.WithExtension(&namedMethods{id: "com.example/deploy", methods: []fastmcp.Method{deploy}}))

	sdk := mcp.NewClient(&mcp.Implementation{Name: "deployer", Version: "1.0.0"}, nil)
	if err := mcp.AddSendingCustomMethod[*deployParams, *deployResult](sdk, "deploy/run"); err != nil {
		panic(err)
	}
	ctx := context.Background()
	cs, err := sdk.Connect(ctx, s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		panic(err)
	}
	defer func() { _ = cs.Close() }()
	res, err := mcp.CallCustomMethod[*deployParams, *deployResult](ctx, cs, "deploy/run",
		&deployParams{Name: "api", Arguments: json.RawMessage(`{"region":"us-west1"}`)})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Deployed)
	// Output: api
}

// namedMethods is an extension that serves methods and nothing else.
type namedMethods struct {
	fastmcp.BaseExtension
	id      string
	methods []fastmcp.Method
}

func (n *namedMethods) Identifier() string        { return n.id }
func (n *namedMethods) Methods() []fastmcp.Method { return n.methods }
