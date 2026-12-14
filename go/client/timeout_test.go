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

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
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
		want      string
		wantErr   error
	}{
		{"memory", func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return s.InMemory() }, "accept true", nil},
		{"stdio", func(t *testing.T, s *fastmcp.Server) mcp.Transport {
			t.Helper()
			return pipeTransport(t, s.MCP())
		}, "accept true", nil},
		{"http", func(_ *testing.T, s *fastmcp.Server) mcp.Transport {
			hc := &http.Client{Transport: timeoutHTTP{s.Handler()}}
			return client.HTTP("http://localhost/mcp", client.WithHTTPClient(hc))
		}, "accept true", nil},
		{"opaque", func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return opaque{s.InMemory()} }, "", client.ErrTimeout},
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

				if got != tc.want || !errors.Is(err, tc.wantErr) {
					t.Fatalf("got %q, %v, want %q, %v", got, err, tc.want, tc.wantErr)
				}
			})
		})
	}
}
