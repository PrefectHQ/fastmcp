package client_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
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

func TestWithTimeoutBoundsEachRoundOfAnInputRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		transport func(*fastmcp.Server) mcp.Transport
		want      error
	}{
		{"per round", func(s *fastmcp.Server) mcp.Transport { return s.InMemory() }, nil},
		{"whole request over an opaque transport", func(s *fastmcp.Server) mcp.Transport { return opaque{s.InMemory()} }, client.ErrTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c, err := client.Connect(t.Context(), tc.transport(patientServer()),
					client.WithTimeout(time.Second), client.WithElicitationHandler(slowYes))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = c.Close() }()

				_, err = c.CallTool(t.Context(), "delete", nil)

				if !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
			})
		})
	}
}

func TestWithTimeoutBoundsEachRoundOnEveryTransport(t *testing.T) {
	t.Parallel()
	// The handler takes twice the limit, which counts against no round.
	// The limit leaves the server time to answer under a loaded race
	// detector.
	slow := func(ctx context.Context, message string, params *mcp.ElicitParams) (*mcp.ElicitResult, error) {
		time.Sleep(2 * time.Second)
		return acceptYes(ctx, message, params)
	}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, patientServer(), client.WithTimeout(time.Second), client.WithElicitationHandler(slow))

			if _, err := c.CallTool(t.Context(), "delete", nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}
