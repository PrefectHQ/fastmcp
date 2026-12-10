package fastmcptest

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
)

// A Transport is one way a client reaches a server in a test. Get them
// from [Transports].
type Transport struct {
	// Name is "memory", "stdio", or "http", for use as a subtest name.
	Name string
	// target starts whatever serves s over this transport, stops it when
	// tb ends, and returns the client's side.
	target func(tb testing.TB, s *fastmcp.Server) mcp.Transport
}

// Transports returns every transport a client reaches a server over: in
// memory, stdio, and Streamable HTTP. Stdio runs [fastmcp.Server.Run] on a
// pair of pipes, and HTTP serves [fastmcp.Server.Handler] from an
// [httptest.Server]. Range over them to run one test on each:
//
//	for _, tr := range fastmcptest.Transports() {
//		t.Run(tr.Name, func(t *testing.T) {
//			t.Parallel()
//			c := tr.Connect(t, newServer())
//			// ...
//		})
//	}
func Transports() []Transport {
	return []Transport{
		{"memory", func(_ testing.TB, s *fastmcp.Server) mcp.Transport { return s.InMemory() }},
		{"stdio", stdioTarget},
		{"http", httpTarget},
	}
}

// Connect serves s over the transport and connects a client to it, with
// opts. When the test ends it closes the client and stops serving. It
// fails the test when the connection fails. Each call serves s anew, so
// two clients of one server are two calls with the same s.
func (tr Transport) Connect(tb testing.TB, s *fastmcp.Server, opts ...client.Option) *client.Client {
	tb.Helper()
	return connectTo(tb, tr.target(tb, s), opts)
}

// stdioTarget runs s on one end of two pipes and returns a transport over
// the other end. Run serves one session, so each call starts its own Run.
func stdioTarget(tb testing.TB, s *fastmcp.Server) mcp.Transport {
	tb.Helper()
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Run returns nil when the client closes its end or the test's
		// context ends, and a broken pipe shows up as a failed client
		// call, so its result adds nothing.
		_ = s.Run(tb.Context(), fastmcp.WithIO(serverIn, serverOut))
	}()
	// Waiting for Run means no server goroutine outlives the test.
	tb.Cleanup(func() { <-done })
	return &mcp.IOTransport{Reader: clientIn, Writer: clientOut}
}

// httpTarget serves s's stateless handler from a test HTTP server on a
// free loopback port.
func httpTarget(tb testing.TB, s *fastmcp.Server) mcp.Transport {
	tb.Helper()
	srv := httptest.NewServer(s.Handler())
	tb.Cleanup(srv.Close)
	return client.HTTP(srv.URL, client.WithHTTPClient(srv.Client()))
}

// connectTo connects a client to target and closes it when tb ends.
func connectTo(tb testing.TB, target mcp.Transport, opts []client.Option) *client.Client {
	tb.Helper()
	c, err := client.Connect(tb.Context(), target, opts...)
	if err != nil {
		tb.Fatalf("fastmcptest: connecting to the server: %v", err)
	}
	tb.Cleanup(func() { _ = c.Close() })
	return c
}
