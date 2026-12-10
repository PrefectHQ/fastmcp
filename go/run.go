package fastmcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A RunOption configures [Server.Run].
type RunOption func(*runConfig)

type runConfig struct {
	// transport is "stdio" or "http", or empty when no option chose one
	// and the environment decides.
	transport       string
	addr            string
	listener        net.Listener
	reader          io.ReadCloser
	writer          io.WriteCloser
	shutdownTimeout time.Duration
}

// HTTP makes [Server.Run] serve Streamable HTTP on addr, such as
// "127.0.0.1:8000", in place of the transport and address the environment
// selects.
func HTTP(addr string) RunOption {
	return func(c *runConfig) { c.transport, c.addr = "http", addr }
}

// WithListener makes [Server.Run] serve Streamable HTTP on ln, in place of
// the transport and address the environment selects. Run closes ln when it
// returns.
func WithListener(ln net.Listener) RunOption {
	return func(c *runConfig) { c.transport, c.listener = "http", ln }
}

// WithIO makes [Server.Run] serve stdio-style newline-delimited JSON-RPC on
// r and w in place of standard input and output, and in place of the
// transport the environment selects. Run closes r and w when it returns.
func WithIO(r io.ReadCloser, w io.WriteCloser) RunOption {
	return func(c *runConfig) { c.transport, c.reader, c.writer = "stdio", r, w }
}

// ShutdownTimeout sets how long [Server.Run] waits for HTTP requests in
// progress to finish after its context ends. Requests still running then
// are cut off. The default is 5 seconds.
func ShutdownTimeout(d time.Duration) RunOption {
	return func(c *runConfig) { c.shutdownTimeout = d }
}

// Run serves the server until ctx ends, and returns nil when it stops for
// that reason. Run installs no signal handler; pass a context from
// [os/signal.NotifyContext] to stop on an interrupt.
//
// Run serves stdio on standard input and output by default, and returns
// when the client closes its end. The environment can select HTTP:
//
//   - FASTMCP_TRANSPORT is "stdio", "http", or "streamable-http".
//   - FASTMCP_HOST and FASTMCP_PORT give the address, by default
//     127.0.0.1 and 8000.
//   - FASTMCP_STREAMABLE_HTTP_PATH gives the MCP endpoint, by default /mcp.
//
// The options [HTTP], [WithListener], and [WithIO] override the transport
// and address from the environment. Over HTTP, Run serves [Server.Handler]
// at the endpoint path and answers 404 Not Found for every other path.
func (s *Server) Run(ctx context.Context, opts ...RunOption) error {
	cfg := runConfig{
		transport:       s.getenv("FASTMCP_TRANSPORT"),
		addr:            net.JoinHostPort(cmp.Or(s.getenv("FASTMCP_HOST"), "127.0.0.1"), cmp.Or(s.getenv("FASTMCP_PORT"), "8000")),
		reader:          os.Stdin,
		writer:          os.Stdout,
		shutdownTimeout: 5 * time.Second,
	}
	for _, o := range opts {
		o(&cfg)
	}
	switch cfg.transport {
	case "", "stdio":
		return s.runStdio(ctx, cfg)
	case "http", "streamable-http":
		return s.runHTTP(ctx, cfg, cmp.Or(s.getenv("FASTMCP_STREAMABLE_HTTP_PATH"), "/mcp"))
	}
	return fmt.Errorf(`fastmcp: FASTMCP_TRANSPORT is %q; want "stdio", "http", or "streamable-http"`, cfg.transport)
}

func (s *Server) runStdio(ctx context.Context, cfg runConfig) error {
	err := s.MCP().Run(ctx, &mcp.IOTransport{Reader: cfg.reader, Writer: cfg.writer})
	// The SDK returns the context's error when ctx ends, which is how a
	// caller asks Run to stop, not a failure.
	if err != nil && !errors.Is(err, ctx.Err()) {
		return fmt.Errorf("fastmcp: serving stdio: %w", err)
	}
	return nil
}

func (s *Server) runHTTP(ctx context.Context, cfg runConfig, path string) error {
	ln := cfg.listener
	if ln == nil {
		var err error
		ln, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.addr)
		if err != nil {
			return fmt.Errorf("fastmcp: %w", err)
		}
	}
	h := s.Handler()
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// An exact comparison, because a ServeMux pattern would panic
			// on a path from the environment that is not a valid pattern.
			if r.URL.Path != path {
				http.NotFound(w, r)
				return
			}
			h.ServeHTTP(w, r)
		}),
		// Bounds how long a client may take to send its headers, so a
		// slow client cannot hold a connection open forever.
		ReadHeaderTimeout: 10 * time.Second,
	}

	served := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		// Serve returns ErrServerClosed once Shutdown starts, which is
		// how Run stops it, not a failure.
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		served <- err
	}()
	s.logger().Info("fastmcp: serving MCP over HTTP", "url", "http://"+ln.Addr().String()+path)

	select {
	case err := <-served:
		return fmt.Errorf("fastmcp: serving HTTP: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.shutdownTimeout)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	// Shutdown waits for requests in progress but does not end them, so
	// Close cuts off any still running at the timeout, and Run does not
	// return while they run on.
	_ = srv.Close()
	// Receiving from served means Serve does not outlive Run.
	if err = errors.Join(err, <-served); err != nil {
		return fmt.Errorf("fastmcp: shutting down HTTP: %w", err)
	}
	return nil
}
