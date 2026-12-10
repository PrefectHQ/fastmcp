package fastmcptest_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// overHTTPServer has one tool that reports whether its request came over
// HTTP, the only transport with request headers.
func overHTTPServer() *fastmcp.Server {
	s := fastmcp.New("transports", fastmcp.WithStateKey([]byte(strings.Repeat("k", 32))))
	fastmcp.AddTool(s, "over_http", func(ctx context.Context, _ struct{}) (string, error) {
		return strconv.FormatBool(fastmcp.Headers(ctx) != nil), nil
	})
	return s
}

func TestTransportsServeOverEachTransport(t *testing.T) {
	t.Parallel()
	wantOverHTTP := map[string]string{"memory": "false", "stdio": "false", "http": "true"}
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			c := tr.Connect(t, overHTTPServer())

			got, err := client.CallToolAs[string](t.Context(), c, "over_http", nil)

			if want := wantOverHTTP[tr.Name]; err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestTransportsConnectTwoClientsToOneServer(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			s := overHTTPServer()
			first, second := tr.Connect(t, s), tr.Connect(t, s)

			firstTools, firstErr := first.ListTools(t.Context())
			secondTools, secondErr := second.ListTools(t.Context())

			if firstErr != nil || secondErr != nil || len(firstTools) != 1 || len(secondTools) != 1 {
				t.Fatalf("got %v, %v and %v, %v", firstTools, firstErr, secondTools, secondErr)
			}
		})
	}
}

func TestTransportConnectFailsTheTestWhenConnectingFails(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			tb := &fakeTB{TB: t, ctx: ctx}
			done := make(chan struct{})

			go func() {
				defer close(done)
				tr.Connect(tb, overHTTPServer())
			}()
			<-done

			if want := "fastmcptest: connecting to the server: "; !strings.HasPrefix(tb.fatal, want) {
				t.Fatalf("got %q, want a message starting %q", tb.fatal, want)
			}
		})
	}
}
