package client_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
	"github.com/prefectlabs/fastmcp-go/skills"
)

// transports connect a client to an SDK server, each over a different
// transport. Each one ends the server's side when the test ends.
var transports = []struct {
	name    string
	connect func(t *testing.T, s *mcp.Server) mcp.Transport
}{
	{"memory", memoryTransport},
	{"pipes", pipeTransport},
	{"http", httpTransport},
}

func memoryTransport(t *testing.T, s *mcp.Server) mcp.Transport {
	t.Helper()
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	serve(t, s, serverEnd)
	return clientEnd
}

func pipeTransport(t *testing.T, s *mcp.Server) mcp.Transport {
	t.Helper()
	toServer, fromClient := io.Pipe()
	fromServer, toClient := io.Pipe()
	serve(t, s, &mcp.IOTransport{Reader: toServer, Writer: toClient})
	return &mcp.IOTransport{Reader: fromServer, Writer: fromClient}
}

func httpTransport(t *testing.T, s *mcp.Server) mcp.Transport {
	t.Helper()
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(ts.Close)
	return client.HTTP(ts.URL, client.WithHTTPClient(ts.Client()))
}

func serve(t *testing.T, s *mcp.Server, transport mcp.Transport) {
	t.Helper()
	ss, err := s.Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
}

// legacyServer speaks only the protocol version before 2026-07-28.
func legacyServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "legacy", Version: "1"},
		&mcp.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
}

func connect(t *testing.T, s *fastmcp.Server, opts ...client.Option) *client.Client {
	t.Helper()
	c, err := client.Connect(t.Context(), s.InMemory(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func object() *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} }

func addTool(s *fastmcp.Server, name string, h mcp.ToolHandler) {
	s.MCP().AddTool(&mcp.Tool{Name: name, InputSchema: object()}, h)
}

func TestConnectNegotiates20260728(t *testing.T) {
	t.Parallel()
	for _, tr := range transports {
		t.Run(tr.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("notes", fastmcp.WithVersion("1.2.3"))
			c, err := client.Connect(t.Context(), tr.connect(t, s.MCP()))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })

			if c.ProtocolVersion() != "2026-07-28" {
				t.Fatalf("protocol version %q", c.ProtocolVersion())
			}
			if got := c.ServerInfo(); got.Name != "notes" || got.Version != "1.2.3" {
				t.Fatalf("server info %+v", got)
			}
		})
	}
}

func TestConnectRefusesAnOlderServer(t *testing.T) {
	t.Parallel()
	for _, tr := range transports {
		t.Run(tr.name, func(t *testing.T) {
			t.Parallel()

			c, err := client.Connect(t.Context(), tr.connect(t, legacyServer()))

			if !errors.Is(err, client.ErrUnsupportedProtocol) || !strings.Contains(err.Error(), "2025-11-25") {
				t.Fatalf("got %v, %v", c, err)
			}
		})
	}
}

func TestConnectFailsWhenTheCommandIsMissing(t *testing.T) {
	t.Parallel()

	_, err := client.Connect(t.Context(), client.Command("fastmcp-go-no-such-program"))

	if err == nil {
		t.Fatal("connected to a program that does not exist")
	}
}

func TestSessionIsTheConnectedSession(t *testing.T) {
	t.Parallel()
	c := connect(t, fastmcp.New("notes"))

	if c.Session().InitializeResult().ProtocolVersion != "2026-07-28" {
		t.Fatalf("session %+v", c.Session().InitializeResult())
	}
}

func capabilityTool(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	caps := req.ClientCapabilities()
	roots := caps.RootsV2 != nil     //nolint:staticcheck // SA1019: the SDK advertises roots unless told not to
	sampling := caps.Sampling != nil //nolint:staticcheck // SA1019: a caller may still declare sampling
	text := "roots=" + strconv.FormatBool(roots) + " elicitation=" + strconv.FormatBool(caps.Elicitation != nil) +
		" sampling=" + strconv.FormatBool(sampling) + " skills=" + strconv.FormatBool(caps.Extensions[skills.ExtensionID] != nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
}

func acceptYes(context.Context, string, *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"yes": true}}, nil
}

// callerCaps are capabilities a caller declares itself. Connect must not
// change them.
var callerCaps = &mcp.ClientCapabilities{Sampling: &mcp.SamplingCapabilities{}} //nolint:staticcheck // SA1019: a caller may still declare sampling

func TestClientAdvertisesOnlyTheCapabilitiesItHandles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []client.Option
		want string
	}{
		{"none", nil, "roots=false elicitation=false sampling=false skills=true"},
		{"elicitation", []client.Option{client.WithElicitationHandler(acceptYes)}, "roots=false elicitation=true sampling=false skills=true"},
		{"caller's capabilities", []client.Option{client.WithCapabilities(callerCaps)}, "roots=false elicitation=false sampling=true skills=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("caps")
			addTool(s, "caps", capabilityTool)
			c := connect(t, s, tc.opts...)

			got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)
			if err != nil || got != tc.want || callerCaps.Extensions != nil {
				t.Fatalf("got %q, %v; caller's capabilities %+v", got, err, callerCaps)
			}
		})
	}
}

// confirmTool asks for confirmation in its first round and reports the
// answer in its second.
func confirmTool(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	answer, ok := req.Params.InputResponses["confirm"].(*mcp.ElicitResult)
	if !ok {
		return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{
			"confirm": &mcp.ElicitParams{
				Message:         "Delete?",
				RequestedSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{"yes": {Type: "boolean"}}},
			},
		}}, nil
	}
	text := answer.Action + " " + strconv.FormatBool(answer.Content["yes"] == true)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
}

func TestElicitationHandlerAnswersInputRequests(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s := fastmcp.New("confirm")
			addTool(s, "delete", confirmTool)
			c := tr.Connect(t, s, client.WithTimeout(time.Minute), client.WithElicitationHandler(acceptYes))

			got, err := client.CallToolAs[string](t.Context(), c, "delete", nil)

			if err != nil || got != "accept true" {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

// catalog returns a server with three of each listable component, served
// one per page.
func catalog() *fastmcp.Server {
	s := fastmcp.New("catalog", fastmcp.WithPageSize(1))
	for _, n := range []string{"a", "b", "c"} {
		addTool(s, n, capabilityTool)
		s.MCP().AddResource(&mcp.Resource{Name: n, URI: "test://" + n}, readText)
		s.MCP().AddResourceTemplate(&mcp.ResourceTemplate{Name: n, URITemplate: "test://" + n + "/{id}"}, readText)
		s.MCP().AddPrompt(&mcp.Prompt{Name: n, Arguments: []*mcp.PromptArgument{{Name: "topic"}}}, greet)
	}
	return s
}

func readText(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "text of " + req.Params.URI}}}, nil
}

func greet(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{
		{Role: "user", Content: &mcp.TextContent{Text: "Review " + req.Params.Arguments["topic"]}},
	}}, nil
}

func names[T any](items []*T, name func(*T) string) []string {
	var out []string
	for _, item := range items {
		out = append(out, name(item))
	}
	return out
}

func TestListMethodsReturnEveryPage(t *testing.T) {
	t.Parallel()
	c := connect(t, catalog())
	ctx := t.Context()

	tools, toolsErr := c.ListTools(ctx)
	resources, resourcesErr := c.ListResources(ctx)
	templates, templatesErr := c.ListResourceTemplates(ctx)
	prompts, promptsErr := c.ListPrompts(ctx)

	if err := errors.Join(toolsErr, resourcesErr, templatesErr, promptsErr); err != nil {
		t.Fatal(err)
	}
	got := [][]string{
		names(tools, func(v *mcp.Tool) string { return v.Name }),
		names(resources, func(v *mcp.Resource) string { return v.Name }),
		names(templates, func(v *mcp.ResourceTemplate) string { return v.Name }),
		names(prompts, func(v *mcp.Prompt) string { return v.Name }),
	}
	abc := []string{"a", "b", "c"}
	if want := [][]string{abc, abc, abc, abc}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func closedClient(t *testing.T) *client.Client {
	t.Helper()
	c := connect(t, catalog())
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMethodsFailOnAClosedClient(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		call func(context.Context, *client.Client) error
	}{
		{"ListTools", func(ctx context.Context, c *client.Client) error { _, err := c.ListTools(ctx); return err }},
		{"ListResources", func(ctx context.Context, c *client.Client) error { _, err := c.ListResources(ctx); return err }},
		{"ListResourceTemplates", func(ctx context.Context, c *client.Client) error { _, err := c.ListResourceTemplates(ctx); return err }},
		{"ListPrompts", func(ctx context.Context, c *client.Client) error { _, err := c.ListPrompts(ctx); return err }},
		{"ReadResource", func(ctx context.Context, c *client.Client) error {
			_, err := c.ReadResource(ctx, "test://a")
			return err
		}},
		{"GetPrompt", func(ctx context.Context, c *client.Client) error { _, err := c.GetPrompt(ctx, "a", nil); return err }},
		{"CallTool", func(ctx context.Context, c *client.Client) error { _, err := c.CallTool(ctx, "a", nil); return err }},
		{"CallToolAs", func(ctx context.Context, c *client.Client) error {
			_, err := client.CallToolAs[string](ctx, c, "a", nil)
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.call(t.Context(), closedClient(t))

			if !errors.Is(err, mcp.ErrConnectionClosed) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestReadResourceReturnsTheContents(t *testing.T) {
	t.Parallel()
	c := connect(t, catalog())

	got, err := c.ReadResource(t.Context(), "test://b")

	if err != nil || got.Contents[0].Text != "text of test://b" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestGetPromptPassesArguments(t *testing.T) {
	t.Parallel()
	c := connect(t, catalog())

	got, err := c.GetPrompt(t.Context(), "a", map[string]string{"topic": "notes"})
	if err != nil {
		t.Fatal(err)
	}
	if text := textOf(got.Messages[0].Content); text != "Review notes" {
		t.Fatalf("got %q", text)
	}
}

// textOf returns the text of a text block. Any other block makes it panic,
// which fails the test.
func textOf(c mcp.Content) string {
	text, _ := c.(*mcp.TextContent)
	return text.Text
}
