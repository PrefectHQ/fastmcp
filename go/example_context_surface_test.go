package fastmcp_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// callProbe serves s in memory, calls its tool "probe", and prints the
// text it returns.
func callProbe(s *fastmcp.Server) {
	ctx := context.Background()
	c, err := client.Connect(ctx, s.InMemory())
	if err != nil {
		panic(err)
	}
	fmt.Println(client.CallToolAs[string](ctx, c, "probe", nil))
	_ = c.Close()
}

func ExampleTransport() {
	s := fastmcp.New("where")
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		return "reached over " + fastmcp.Transport(ctx), nil
	})

	callProbe(s)
	// Output: reached over memory <nil>
}

func ExampleRequestMeta() {
	snap := fastmcp.RequestSnapshot{Meta: map[string]any{"trace": "abc-123"}}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	fmt.Println(fastmcp.RequestMeta(ctx)["trace"])
	// Output: abc-123
}

func ExampleClientID() {
	snap := fastmcp.RequestSnapshot{Meta: map[string]any{"client_id": "dashboard"}}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	fmt.Println(fastmcp.ClientID(ctx))
	// Output: dashboard
}

func ExampleProtocolVersion() {
	snap := fastmcp.RequestSnapshot{Meta: map[string]any{mcp.MetaKeyProtocolVersion: "2026-07-28"}}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	fmt.Println(fastmcp.ProtocolVersion(ctx))
	// Output: 2026-07-28
}

func ExampleClientExtension() {
	caps := &mcp.ClientCapabilities{Extensions: map[string]any{"io.example/charts": map[string]any{"theme": "dark"}}}
	snap := fastmcp.RequestSnapshot{ClientCapabilities: caps}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	settings, declared := fastmcp.ClientExtension(ctx, "io.example/charts")
	_, other := fastmcp.ClientExtension(ctx, "io.example/maps")

	fmt.Println(settings["theme"], declared, other)
	// Output: dark true false
}

func ExampleClientSupportsExtension() {
	caps := &mcp.ClientCapabilities{Extensions: map[string]any{"io.example/charts": map[string]any{}}}
	snap := fastmcp.RequestSnapshot{ClientCapabilities: caps}
	ctx := fastmcp.Detach(context.Background(), snap, fastmcp.RequestSink{})

	fmt.Println(fastmcp.ClientSupportsExtension(ctx, "io.example/charts"), fastmcp.ClientSupportsExtension(ctx, "io.example/maps"))
	// Output: true false
}

func ExampleServerFrom() {
	s := fastmcp.New("registry")
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		server, ok := fastmcp.ServerFrom(ctx)
		return fmt.Sprint("found the server: ", ok && server == s), nil
	})

	callProbe(s)
	// Output: found the server: true <nil>
}

func ExampleSession() {
	s := fastmcp.New("sdk")
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		_, ok := fastmcp.Session(ctx)
		return fmt.Sprint("has a session: ", ok), nil
	})

	callProbe(s)
	// Output: has a session: true <nil>
}

func ExampleSendNotification() {
	err := fastmcp.SendNotification(context.Background(), "notifications/example", map[string]string{"state": "ready"})

	fmt.Println(err)
	// Output: fastmcp: the context is not in a request
}

func ExampleErrNoRequest() {
	_, err := fastmcp.ReadResource(context.Background(), "app://config")

	fmt.Println(errors.Is(err, fastmcp.ErrNoRequest))
	// Output: true
}

func ExampleLoggerNamed() {
	ctx := context.Background()

	logger := fastmcp.LoggerNamed(ctx, "importer")

	fmt.Println(logger.Enabled(ctx, slog.LevelError))
	// Output: false
}

// serverWithEverything has a tool, a resource, a template, and a prompt,
// and a tool, probe, that runs fn in a request.
func serverWithEverything(fn func(context.Context) (string, error)) *fastmcp.Server {
	s := fastmcp.New("everything")
	fastmcp.AddTool(s, "search", func(context.Context, struct{}) (string, error) { return "", nil })
	fastmcp.AddResource(s, "app://config", func(context.Context) (string, error) { return "debug=true", nil })
	fastmcp.AddResourceTemplate(s, "app://users/{name}", func(_ context.Context, in struct {
		Name string `json:"name"`
	},
	) (string, error) {
		return "user " + in.Name, nil
	})
	fastmcp.AddPrompt(s, "greet", func(_ context.Context, in struct {
		Who string `json:"who"`
	},
	) (string, error) {
		return "Hello, " + in.Who, nil
	})
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) { return fn(ctx) })
	return s
}

func listTools(ctx context.Context) (string, error) {
	tools, err := fastmcp.ListTools(ctx)
	return fmt.Sprint(len(tools), " tools"), err
}

func ExampleListTools() {
	callProbe(serverWithEverything(listTools))
	// Output: 2 tools <nil>
}

func ExampleListResources() {
	s := serverWithEverything(func(ctx context.Context) (string, error) {
		resources, err := fastmcp.ListResources(ctx)
		return fmt.Sprint(len(resources), " resource: ", resources[0].URI), err
	})

	callProbe(s)
	// Output: 1 resource: app://config <nil>
}

func ExampleListResourceTemplates() {
	s := serverWithEverything(func(ctx context.Context) (string, error) {
		templates, err := fastmcp.ListResourceTemplates(ctx)
		return fmt.Sprint(len(templates), " template: ", templates[0].URITemplate), err
	})

	callProbe(s)
	// Output: 1 template: app://users/{name} <nil>
}

func ExampleListPrompts() {
	s := serverWithEverything(func(ctx context.Context) (string, error) {
		prompts, err := fastmcp.ListPrompts(ctx)
		return fmt.Sprint(len(prompts), " prompt: ", prompts[0].Name), err
	})

	callProbe(s)
	// Output: 1 prompt: greet <nil>
}

func userPage(ctx context.Context) (string, error) {
	result, err := fastmcp.ReadResource(ctx, "app://users/ada")
	if err != nil {
		return "", err
	}
	return result.Contents[0].Text, nil
}

func ExampleReadResource() {
	callProbe(serverWithEverything(userPage))
	// Output: user ada <nil>
}

func renderedGreeting(ctx context.Context) (string, error) {
	result, err := fastmcp.GetPrompt(ctx, "greet", map[string]string{"who": "Ada"})
	if err != nil {
		return "", err
	}
	text, _ := result.Messages[0].Content.(*mcp.TextContent)
	return text.Text, nil
}

func ExampleGetPrompt() {
	callProbe(serverWithEverything(renderedGreeting))
	// Output: Hello, Ada <nil>
}

// printSnapshot is a snapshot of a request with a bearer token and a
// session cookie, which the examples print.
func printSnapshot() fastmcp.RequestSnapshot {
	return fastmcp.RequestSnapshot{
		ID:     "7",
		Method: "tools/call",
		Header: http.Header{"Authorization": {"Bearer abc"}, "Cookie": {"session=xyz"}, "X-Trace": {"t1"}},
		AccessToken: &fastmcp.VerifiedToken{
			Token: "abc", ClientID: "dashboard", Scopes: []string{"read"}, Subject: "ada",
		},
	}
}

func ExampleRequestSnapshot_String() {
	fmt.Println(printSnapshot().String())
	// Output: RequestSnapshot{ID:7 Method:tools/call Meta:map[] Header:map[Authorization:[<redacted>] Cookie:[<redacted>] X-Trace:[t1]] ClientCapabilities:<nil> AccessToken:VerifiedToken{Token:<redacted> ClientID:dashboard Scopes:[read] ExpiresAt:0001-01-01 00:00:00 +0000 UTC Resource: Subject:ada Claims:map[] OriginalClientID:}}
}

func ExampleRequestSnapshot_Format() {
	snap := printSnapshot()

	// Every verb prints the same redacted text, so %#v and %d cannot be
	// used to get at a credential.
	fmt.Println(fmt.Sprintf("%v", snap) == fmt.Sprintf("%#v", snap), fmt.Sprintf("%v", snap) == fmt.Sprintf("%d", snap))
	// Output: true true
}

// withoutTime drops the time of a log record, so that an example's output
// is the same on every run.
func withoutTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return a
}

func ExampleRequestSnapshot_LogValue() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: withoutTime}))

	logger.Info("detached", "request", printSnapshot())
	// Output: level=INFO msg=detached request.id=7 request.method=tools/call request.header="map[Authorization:[<redacted>] Cookie:[<redacted>] X-Trace:[t1]]" request.accessToken.clientID=dashboard request.accessToken.scopes=[read] request.accessToken.subject=ada request.accessToken.expiresAt=0001-01-01T00:00:00.000Z request.accessToken.resource=""
}

func ExampleVerifiedToken_String() {
	token := &fastmcp.VerifiedToken{Token: "abc", ClientID: "dashboard", Subject: "ada"}

	fmt.Println(token.String())
	// Output: VerifiedToken{Token:<redacted> ClientID:dashboard Scopes:[] ExpiresAt:0001-01-01 00:00:00 +0000 UTC Resource: Subject:ada Claims:map[] OriginalClientID:}
}

func ExampleVerifiedToken_Format() {
	token := &fastmcp.VerifiedToken{Token: "abc", ClientID: "dashboard"}

	fmt.Println(fmt.Sprintf("%v", token) == token.String(), fmt.Sprintf("%#v", token) == token.String())
	// Output: true true
}

func ExampleVerifiedToken_LogValue() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: withoutTime}))

	logger.Info("verified", "token", &fastmcp.VerifiedToken{Token: "abc", ClientID: "dashboard", Subject: "ada"})
	// Output: level=INFO msg=verified token.clientID=dashboard token.scopes=[] token.subject=ada token.expiresAt=0001-01-01T00:00:00.000Z token.resource=""
}

func ExampleMasksErrorDetails() {
	s := fastmcp.New("masked", fastmcp.WithMaskErrorDetails())
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		return fmt.Sprint("masking: ", fastmcp.MasksErrorDetails(ctx)), nil
	})

	callProbe(s)
	// Output: masking: true <nil>
}

func ExampleErrShutdown() {
	s := fastmcp.New("stopping")
	ctxs := make(chan context.Context, 1)
	fastmcp.AddTool(s, "probe", func(ctx context.Context, _ struct{}) (string, error) {
		ctxs <- fastmcp.Detach(context.WithoutCancel(ctx), fastmcp.RequestSnapshot{}, fastmcp.RequestSink{})
		return "kept the context", nil
	})
	callProbe(s)
	_ = s.Start(context.Background())
	_ = s.Shutdown(context.Background())

	_, err := fastmcp.ListTools(<-ctxs)

	fmt.Println(errors.Is(err, fastmcp.ErrShutdown))
	// Output:
	// kept the context <nil>
	// true
}
