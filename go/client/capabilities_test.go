//nolint:staticcheck // SA1019: sampling and roots are deprecated in 2026-07-28 and still supported; see SEP-2577.
package client_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// declaredCapabilities connects with opts and returns the client
// capabilities the server saw, as JSON.
func declaredCapabilities(t *testing.T, opts ...client.Option) string {
	t.Helper()
	s := fastmcp.New("caps")
	addTool(s, "caps", func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		caps := req.ClientCapabilities()
		caps.Extensions = nil
		data, err := json.Marshal(caps)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, err
	})
	c := connect(t, s, opts...)
	got, err := client.CallToolAs[string](t.Context(), c, "caps", nil)
	if err != nil {
		t.Fatal(err)
	}
	// A server that re-marshals the capabilities writes an empty roots
	// object even when the client declared none; it is not on the wire.
	return strings.Replace(got, `"roots":{},`, "", 1)
}

func TestHandlerOptionsFillInOnlyWhatTheCapabilitiesLeaveUnset(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		opts []client.Option
		want string
	}{
		{
			"sampling tools fills in tools",
			[]client.Option{client.WithCapabilities(&mcp.ClientCapabilities{Sampling: &mcp.SamplingCapabilities{}}), client.WithSamplingToolsHandler(sampleAnswerWithTools)},
			`{"sampling":{"tools":{}}}`,
		},
		{
			"sampling keeps the caller's tools",
			[]client.Option{client.WithCapabilities(&mcp.ClientCapabilities{Sampling: &mcp.SamplingCapabilities{Context: &mcp.SamplingContextCapabilities{}}}), client.WithSamplingToolsHandler(sampleAnswerWithTools)},
			`{"sampling":{"context":{},"tools":{}}}`,
		},
		{
			"roots keeps the caller's value",
			[]client.Option{client.WithCapabilities(&mcp.ClientCapabilities{RootsV2: &mcp.RootCapabilities{ListChanged: true}}), client.WithRoots()},
			`{"roots":{"listChanged":true}}`,
		},
		{
			"elicitation declares form and URL modes",
			[]client.Option{client.WithElicitationHandler(acceptYes)},
			`{"elicitation":{"form":{},"url":{}}}`,
		},
		{
			"elicitation keeps the caller's value",
			[]client.Option{client.WithCapabilities(&mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}), client.WithElicitationHandler(acceptYes)},
			`{"elicitation":{"url":{}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := declaredCapabilities(t, tc.opts...)

			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestConnectRefusesBothSamplingHandlers(t *testing.T) {
	t.Parallel()
	both := client.WithClientOptions(func(o *mcp.ClientOptions) {
		o.CreateMessageHandler = func(context.Context, *mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) { return nil, nil }
		o.CreateMessageWithToolsHandler = func(context.Context, *mcp.CreateMessageWithToolsRequest) (*mcp.CreateMessageWithToolsResult, error) {
			return nil, nil
		}
	})

	_, err := client.Connect(t.Context(), fastmcp.New("x").InMemory(), both)

	if err == nil {
		t.Fatal("connected with two sampling handlers")
	}
}

// withoutSubscriptions returns a transport to an SDK server that does not
// advertise resource subscriptions.
func withoutSubscriptions() mcp.Transport {
	s := mcp.NewServer(&mcp.Implementation{Name: "plain", Version: "1"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{"2026-07-28"},
	})
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := s.Connect(context.Background(), serverEnd, nil); err != nil {
		panic(err)
	}
	return clientEnd
}

func TestSubscribeFailsWhenTheServerCannotSubscribe(t *testing.T) {
	t.Parallel()
	c, err := client.Connect(t.Context(), withoutSubscriptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })

	err = c.Subscribe(t.Context(), "test://a")

	if err == nil {
		t.Fatal("Subscribe succeeded against a server that does not advertise resources.subscribe")
	}
}
