package fastmcp

import (
	"context"
	"net"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/internal/push"
)

// InMemory returns a transport that connects a client to this server
// within the process. Each call of the transport's Connect method starts a
// new session. Like [Server.Handler], it does not run the lifespans of the
// server's extensions and providers; call [Server.Start] and
// [Server.Shutdown] around it.
func (s *Server) InMemory() *InMemoryTransport {
	s.markServing()
	return &InMemoryTransport{s, s.mcp, s.pushTimeout()}
}

// An InMemoryTransport connects a client to a [Server] within the process;
// [Server.InMemory] returns one. Its connections carry newline-delimited
// JSON-RPC messages, as those of [mcp.IOTransport] do, so the client
// package can read from them the notifications that a handler sends with
// [SendNotification], which go-sdk's client has no handler for.
type InMemoryTransport struct {
	owner       *Server
	server      *mcp.Server
	pushTimeout time.Duration
}

// Connect connects the server to one end of an in-memory pipe and returns
// the other end. The session ends when the client closes its end, not when
// ctx ends, because ctx only bounds connecting.
func (t *InMemoryTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	// This builds the pair that mcp.NewInMemoryTransports builds, a
	// net.Pipe under mcp.IOTransport on each side, but with the server's
	// writes going through a push.LineWriter, which go-sdk's own in-memory
	// transport does not expose.
	t.owner.warnUnlessStarted()
	serverEnd, clientEnd := net.Pipe()
	lines := push.NewLineWriter(serverEnd, t.pushTimeout)
	server := &mcp.IOTransport{Reader: serverEnd, Writer: lines}
	must.Value(t.server.Connect(withTransport(push.WithLineWriter(context.WithoutCancel(ctx), lines), transportInMemory), server, nil))
	return (&mcp.IOTransport{Reader: clientEnd, Writer: clientEnd}).Connect(ctx)
}
