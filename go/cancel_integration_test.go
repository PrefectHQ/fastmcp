package fastmcp_test

import (
	"context"
	"errors"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/fastmcptest"
)

// blockingServer has a tool that reports on started when it begins, then
// waits for its request's context to end and reports why on ended.
func blockingServer(started chan<- struct{}, ended chan<- error) *fastmcp.Server {
	s := fastmcp.New("blocking", withTestStateKey(), quiet())
	fastmcp.AddTool(s, "block", func(ctx context.Context, _ struct{}) (string, error) {
		started <- struct{}{}
		<-ctx.Done()
		ended <- ctx.Err()
		return "", ctx.Err()
	})
	return s
}

func TestCancelingACallCancelsTheHandlerOnEveryTransport(t *testing.T) {
	t.Parallel()
	for _, tr := range fastmcptest.Transports() {
		t.Run(tr.Name, func(t *testing.T) {
			t.Parallel()
			started, ended := make(chan struct{}, 1), make(chan error, 1)
			c := tr.Connect(t, blockingServer(started, ended))
			ctx, cancel := context.WithCancel(t.Context())
			called := make(chan error, 1)
			go func() {
				_, err := c.CallTool(ctx, "block", nil)
				called <- err
			}()

			<-started
			cancel()

			if err := <-called; !errors.Is(err, context.Canceled) {
				t.Fatalf("call returned %v", err)
			}
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Fatalf("handler's context ended with %v", err)
			}
		})
	}
}
