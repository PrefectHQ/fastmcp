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
	handlerOpts     []HandlerOption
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
// are cut off: their connections close and their handlers' contexts end.
// Run still waits for each handler to return, so a handler that ignores
// its context delays Run's return. The default is 5 seconds.
func ShutdownTimeout(d time.Duration) RunOption {
	return func(c *runConfig) { c.shutdownTimeout = d }
}

// WithHandlerOptions makes [Server.Run] build its HTTP handler with opts,
// as [Server.Handler] does. Over stdio it has no effect.
func WithHandlerOptions(opts ...HandlerOption) RunOption {
	return func(c *runConfig) { c.handlerOpts = append(c.handlerOpts, opts...) }
}

// Run serves the server until ctx ends, and returns nil when it stops for
// that reason. Run does not return while any handler of the server is still
// running, so a program may close what its handlers use once Run returns;
// it logs a message when it has to wait for one.
//
// Run installs no signal handler. Pass a context from
// [os/signal.NotifyContext] that ends on [os.Interrupt] and
// [syscall.SIGTERM], so that both Ctrl-C and a container runtime's stop
// shut the server down.
//
// Run serves stdio on standard input and output by default, and returns
// when the client closes its end, once it has answered every request it
// read before then. The environment can select HTTP:
//
//   - FASTMCP_TRANSPORT is "stdio", "http", or "streamable-http".
//   - FASTMCP_HOST and FASTMCP_PORT give the address, by default
//     127.0.0.1 and 8000.
//   - FASTMCP_STREAMABLE_HTTP_PATH gives the MCP endpoint, by default /mcp.
//   - FASTMCP_HTTP_ALLOWED_HOSTS and FASTMCP_HTTP_ALLOWED_ORIGINS are JSON
//     arrays of strings that [AllowedHosts] and [AllowedOrigins] replace.
//   - FASTMCP_HTTP_HOST_ORIGIN_PROTECTION is true, false, or auto, and
//     [HostOriginProtection] replaces it. Auto is the default; see
//     [Server.Handler] for what it checks. Run logs a warning when a
//     non-loopback bind with no list leaves the Host check off.
//
// The options [HTTP], [WithListener], and [WithIO] override the transport
// and address from the environment.
//
// Over HTTP, Run serves [Server.Handler] at the endpoint path and answers
// 404 Not Found for every other path.
//
// Run calls [Server.Start] before it serves, and returns its error without
// serving when an extension or provider fails to start. Once serving stops and every
// handler has returned, it calls [Server.Shutdown] and returns that error
// too.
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
	// release closes what the caller handed Run, for when Run returns
	// before it serves.
	var serve func() error
	var release func()
	switch cfg.transport {
	case "", "stdio":
		serve = func() error { return s.runStdio(ctx, cfg) }
		release = func() { _, _ = cfg.reader.Close(), cfg.writer.Close() }
	case "http", "streamable-http":
		path := cmp.Or(s.getenv("FASTMCP_STREAMABLE_HTTP_PATH"), "/mcp")
		serve = func() error { return s.runHTTP(ctx, cfg, path) }
		release = func() {
			if cfg.listener != nil {
				_ = cfg.listener.Close()
			}
		}
	default:
		return fmt.Errorf(`fastmcp: FASTMCP_TRANSPORT is %q; want "stdio", "http", or "streamable-http"`, cfg.transport)
	}
	if err := s.Start(ctx); err != nil {
		release()
		return err
	}
	err := serve()
	// Shutdown waits for the handlers before it stops the extensions and
	// providers they may use; ctx has ended by now, so stopping needs a live context.
	return errors.Join(err, s.Shutdown(context.WithoutCancel(ctx)))
}

// listenerHost returns the host ln listens on.
func listenerHost(ln net.Listener) string {
	host, _, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return ln.Addr().String()
	}
	return host
}

func (s *Server) runStdio(ctx context.Context, cfg runConfig) error {
	err := s.MCP().Run(ctx, newStdioCalls().transport(cfg.reader, cfg.writer))
	// The context never ends, so the wait returns only once the handlers
	// have, and never fails.
	_ = s.waitForHandlers(context.WithoutCancel(ctx))
	// The SDK returns the context's error when ctx ends, which is how a
	// caller asks Run to stop, not a failure.
	if err != nil && !errors.Is(err, ctx.Err()) {
		return fmt.Errorf("fastmcp: serving stdio: %w", err)
	}
	return nil
}

func (s *Server) runHTTP(ctx context.Context, cfg runConfig, path string) error {
	// Read the settings before listening, so a bad one leaves no listener
	// open. A listener passed to WithListener is closed either way.
	envOpts, err := s.handlerSettings()
	if err != nil {
		if cfg.listener != nil {
			_ = cfg.listener.Close()
		}
		return err
	}
	ln := cfg.listener
	if ln == nil {
		ln, err = (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.addr)
		if err != nil {
			return fmt.Errorf("fastmcp: %w", err)
		}
	}
	hc := newHandlerConfig(append(envOpts, cfg.handlerOpts...))
	if hc.protection == protectionDefault && hc.hosts == nil && hc.origins == nil && !isLoopback(listenerHost(ln)) {
		s.logger().Warn("fastmcp: the Host check is off for connections that do not arrive on a loopback address, because the server binds a non-loopback address and has no allowlist, " +
			"and the Origin check only requires an Origin to match the Host; " +
			"set " + envAllowedHosts + " and " + envAllowedOrigins + " (or AllowedHosts and AllowedOrigins) to turn the full checks on")
	}
	h := s.handler(hc)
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
		serveErr := srv.Serve(ln)
		// Serve returns ErrServerClosed once Shutdown starts, which is
		// how Run stops it, not a failure.
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		served <- serveErr
	}()
	s.logger().Info("fastmcp: serving MCP over HTTP", "url", "http://"+ln.Addr().String()+path)

	select {
	case serveErr := <-served:
		return fmt.Errorf("fastmcp: serving HTTP: %w", serveErr)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.shutdownTimeout)
	defer cancel()
	err = srv.Shutdown(shutdownCtx)
	// Shutdown waits for requests in progress but does not end them, so
	// Close cuts off the connections of any still running at the timeout.
	_ = srv.Close()
	// Closing a connection cancels its handler's context but does not stop
	// a handler that ignores it, and Run must not return while one runs.
	// The context never ends, so the wait never fails.
	_ = s.waitForHandlers(context.WithoutCancel(ctx))
	// Receiving from served means Serve does not outlive Run.
	if err = errors.Join(err, <-served); err != nil {
		return fmt.Errorf("fastmcp: shutting down HTTP: %w", err)
	}
	return nil
}
