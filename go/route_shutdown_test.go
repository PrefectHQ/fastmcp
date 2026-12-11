package fastmcp_test

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// stuckRoute returns a handler that closes started, then ignores its
// context until release closes, and records that it returned.
func stuckRoute(started, release chan struct{}, finished *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
		finished.Store(true)
	})
}

func TestRunWaitsForARouteHandlerThatIgnoresItsContext(t *testing.T) {
	t.Parallel()
	cases := map[string]func(s *fastmcp.Server, h http.Handler) []fastmcp.RunOption{
		"custom route": func(s *fastmcp.Server, h http.Handler) []fastmcp.RunOption {
			s.Handle("/stuck", h)
			return nil
		},
		"auth route": func(_ *fastmcp.Server, h http.Handler) []fastmcp.RunOption {
			tokens := notesTokens()
			tokens.routes = []fastmcp.AuthRoute{{Path: "/stuck", Handler: h}}
			return []fastmcp.RunOption{fastmcp.WithHandlerOptions(fastmcp.Auth(tokens))}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			logs := newLogRecorder()
			s := fastmcp.New("web", withTestStateKey(), logs.logger())
			started, release := make(chan struct{}), make(chan struct{})
			var finished atomic.Bool
			opts := setup(s, stuckRoute(started, release, &finished))
			ln := listen(t)
			done := runInBackground(ctx, s, append(opts, fastmcp.WithListener(ln), fastmcp.ShutdownTimeout(time.Nanosecond))...)
			url := logs.servingURL(t, done)
			client := ownClient(t)
			go func() {
				req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url[:len(url)-len("/mcp")]+"/stuck", nil)
				if resp, err := client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}()
			<-started

			cancel()
			logs.waitFor(t, done, "fastmcp: waiting for handlers to return")
			close(release)

			if err := <-done; !errors.Is(err, context.DeadlineExceeded) || !finished.Load() {
				t.Fatalf("Run returned %v; handler finished: %v", err, finished.Load())
			}
		})
	}
}
