package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
	"github.com/PrefectHQ/fastmcp/go/client"
)

// patientServer serves "hang", which returns only when its call is
// cancelled, and "delete", which asks for confirmation first.
func patientServer() *fastmcp.Server {
	s := fastmcp.New("patient")
	addTool(s, "hang", func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	addTool(s, "delete", confirmTool)
	return s
}

// slowYes answers yes after three seconds of thought.
func slowYes(ctx context.Context, message string, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
	time.Sleep(3 * time.Second)
	return acceptYes(ctx, message, params)
}

func TestWithTimeoutCancelsARequestTheServerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := connect(t, patientServer(), client.WithTimeout(time.Second))

		_, err := c.CallTool(t.Context(), "hang", nil)

		if !errors.Is(err, client.ErrTimeout) {
			t.Fatalf("got %v", err)
		}
	})
}

// Network I/O keeps synctest's clock from advancing. Pass the HTTP
// transport's requests straight to the server inside the same bubble.
type timeoutHTTP struct{ http.Handler }

func (h timeoutHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer func() { _ = req.Body.Close() }()
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func TestWithTimeoutBoundsEachRoundOfAnInputRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		transport func(*testing.T, *fastmcp.Server) mcp.Transport
	}{
		{"memory", func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return s.InMemory() }},
		{"stdio", func(t *testing.T, s *fastmcp.Server) mcp.Transport {
			t.Helper()
			return pipeTransport(t, s.MCP())
		}},
		{"http", func(_ *testing.T, s *fastmcp.Server) mcp.Transport {
			hc := &http.Client{Transport: timeoutHTTP{s.Handler()}}
			return client.HTTP("http://localhost/mcp", client.WithHTTPClient(hc))
		}},
		{"opaque", func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return opaque{s.InMemory()} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c, err := client.Connect(t.Context(), tc.transport(t, patientServer()),
					client.WithTimeout(time.Second), client.WithElicitationHandler(slowYes))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = c.Close() }()

				got, err := client.CallToolAs[string](t.Context(), c, "delete", nil)

				if got != "accept true" || err != nil {
					t.Fatalf("got %q, %v", got, err)
				}
			})
		})
	}
}

func opaqueConfirmClient(t *testing.T, handler mcp.ToolHandler) *client.Client {
	t.Helper()
	s := fastmcp.New("confirm")
	addTool(s, "delete", handler)
	c, err := client.Connect(t.Context(), opaque{s.InMemory()},
		client.WithTimeout(time.Second), client.WithElicitationHandler(slowYes))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestOpaqueTransportGivesEachInputRoundItsOwnTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := opaqueConfirmClient(t, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			time.Sleep(750 * time.Millisecond)
			return confirmTool(ctx, req)
		})

		got, err := client.CallToolAs[string](t.Context(), c, "delete", nil)
		if got != "accept true" || err != nil {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

func waitAfterConfirmation(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if len(req.Params.InputResponses) == 0 {
		return confirmTool(ctx, req)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestOpaqueTransportTimesOutWaitingForTheNextResponse(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := opaqueConfirmClient(t, waitAfterConfirmation)
		start := time.Now()
		_, err := c.CallTool(t.Context(), "delete", nil)
		if elapsed := time.Since(start); !errors.Is(err, client.ErrTimeout) || elapsed != 4*time.Second {
			t.Fatalf("got %v after %v, want a timeout one second after the handler finishes", err, elapsed)
		}
	})
}
