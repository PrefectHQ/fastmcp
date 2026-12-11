package fastmcp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

type holdResult struct {
	mcp.ResultBase
	Stopped bool `json:"stopped"`
}

// holdingServer returns a server with a test/hold method that holds its
// request open until the server stops, or its context ends, and reports
// which, and a channel that receives once each call has started holding.
func holdingServer(opts ...fastmcp.ServerOption) (*fastmcp.Server, <-chan struct{}) {
	holding := make(chan struct{}, 4)
	hold := fastmcp.CustomMethod("test/hold", func(ctx context.Context, _ *echoParams) (*holdResult, error) {
		holding <- struct{}{}
		select {
		case <-fastmcp.Stopping(ctx):
			return &holdResult{Stopped: true}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	opts = append(opts, fastmcp.WithExtension(recordingExtension{id: "com.example/hold", methods: []fastmcp.Method{hold}, journal: &journal{}}))
	return fastmcp.New("holding", append([]fastmcp.ServerOption{withTestStateKey()}, opts...)...), holding
}

// callHold connects to target and calls test/hold in the background. The
// channel receives the call's result, or nil when it failed.
func callHold(t *testing.T, target mcp.Transport) <-chan *holdResult {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*echoParams, *holdResult](c, "test/hold"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), target, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	got := make(chan *holdResult, 1)
	go func() {
		res, _ := mcp.CallCustomMethod[*echoParams, *holdResult](t.Context(), cs, "test/hold", &echoParams{})
		got <- res
	}()
	return got
}

func TestShutdownEndsAHandlerThatWaitsForStopping(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, s *fastmcp.Server) mcp.Transport{
		"memory": func(_ *testing.T, s *fastmcp.Server) mcp.Transport { return s.InMemory() },
		"http handler": func(t *testing.T, s *fastmcp.Server) mcp.Transport {
			t.Helper()
			srv := httptest.NewServer(s.Handler())
			t.Cleanup(srv.Close)
			return &mcp.StreamableClientTransport{Endpoint: srv.URL, MaxRetries: -1, HTTPClient: ownClient(t)}
		},
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, holding := holdingServer()
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			got := callHold(t, target(t, s))
			<-holding

			if err := s.Shutdown(t.Context()); err != nil {
				t.Fatalf("Shutdown: %v", err)
			}

			if res := <-got; res == nil || !res.Stopped {
				t.Fatalf("the call returned %+v, want stopped", res)
			}
		})
	}
}

func TestRunOverHTTPEndsAHandlerThatWaitsForStoppingBeforeTheShutdownTimeout(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	s, holding := holdingServer(logs.logger())
	ctx, cancel := context.WithCancel(t.Context())
	done := runInBackground(ctx, s, fastmcp.WithListener(listen(t)), fastmcp.ShutdownTimeout(time.Hour))
	url := logs.servingURL(t, done)
	got := callHold(t, &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1, HTTPClient: ownClient(t)})
	<-holding

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res := <-got; res == nil || !res.Stopped {
		t.Fatalf("the call returned %+v, want stopped", res)
	}
}

func TestShuttingDownTheHTTPServerOfHandlerEndsAHandlerThatWaitsForStopping(t *testing.T) {
	t.Parallel()
	s, holding := holdingServer(quiet())
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ln := listen(t)
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: time.Minute}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	got := callHold(t, &mcp.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String(), MaxRetries: -1, HTTPClient: ownClient(t)})
	<-holding

	// docs/running.md's order: the HTTP server first, then Shutdown.
	err := srv.Shutdown(t.Context())

	if res := <-got; err != nil || res == nil || !res.Stopped {
		t.Fatalf("http.Server.Shutdown = %v; the call returned %+v, want stopped", err, res)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve = %v", err)
	}
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRunOverStdioEndsAHandlerThatWaitsForStopping(t *testing.T) {
	t.Parallel()
	s, holding := holdingServer(quiet())
	ctx, cancel := context.WithCancel(t.Context())
	r, w, target := stdioPipes()
	done := runInBackground(ctx, s, fastmcp.WithIO(r, w))
	callHold(t, target)
	<-holding

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestStoppingIsOpenAgainAfterARestart(t *testing.T) {
	t.Parallel()
	stopped := make(chan bool, 1)
	probe := fastmcp.CustomMethod("test/probe", func(ctx context.Context, _ *echoParams) (*holdResult, error) {
		select {
		case <-fastmcp.Stopping(ctx):
			stopped <- true
		default:
			stopped <- false
		}
		return &holdResult{}, nil
	})
	s := fastmcp.New("restarted", fastmcp.WithExtension(recordingExtension{id: "com.example/probe", methods: []fastmcp.Method{probe}, journal: &journal{}}))
	for range 2 {
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := s.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.WithoutCancel(t.Context())) })
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcp.AddSendingCustomMethod[*echoParams, *holdResult](c, "test/probe"); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), s.InMemory(), &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, err := mcp.CallCustomMethod[*echoParams, *holdResult](t.Context(), cs, "test/probe", &echoParams{}); err != nil {
		t.Fatal(err)
	}

	if <-stopped {
		t.Fatal("Stopping is closed on a server that started again")
	}
}

func TestStoppingIsNilOutsideARequest(t *testing.T) {
	t.Parallel()
	if ch := fastmcp.Stopping(t.Context()); ch != nil {
		t.Fatalf("Stopping = %v, want nil", ch)
	}
}
