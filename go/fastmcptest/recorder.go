package fastmcptest

import (
	"context"
	"fmt"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/prefectlabs/fastmcp-go/client"
)

// A Recorder collects the log and progress notifications a client
// receives. Notifications arrive on their own goroutine, so a test calls
// [Recorder.Wait] instead of sleeping. Create one with [NewRecorder].
type Recorder struct {
	mu sync.Mutex
	// 2026-07-28 deprecates logging, but servers still send log messages
	// to clients that ask for them.
	logs     []*mcp.LoggingMessageParams //nolint:staticcheck // SA1019: see above
	progress []*mcp.ProgressNotificationParams
	// arrived is closed and replaced each time a notification arrives,
	// which wakes every waiter.
	arrived chan struct{}
}

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder {
	return &Recorder{arrived: make(chan struct{})}
}

// Options returns the client options that send notifications to r. Pass
// them to [Connect] or [client.Connect].
func (r *Recorder) Options() []client.Option {
	return []client.Option{
		client.WithLogHandler(func(_ context.Context, message *mcp.LoggingMessageParams) { //nolint:staticcheck // SA1019: see Recorder.logs
			r.record(func() { r.logs = append(r.logs, message) })
		}),
		client.WithProgressHandler(func(_ context.Context, progress, total float64, message string) {
			p := &mcp.ProgressNotificationParams{Progress: progress, Total: total, Message: message}
			r.record(func() { r.progress = append(r.progress, p) })
		}),
	}
}

func (r *Recorder) record(add func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	add()
	close(r.arrived)
	r.arrived = make(chan struct{})
}

// Logs returns the log messages received so far, in order of arrival.
func (r *Recorder) Logs() []*mcp.LoggingMessageParams { //nolint:staticcheck // SA1019: see Recorder.logs
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*mcp.LoggingMessageParams(nil), r.logs...) //nolint:staticcheck // SA1019: see Recorder.logs
}

// Progress returns the progress notifications received so far, in order of
// arrival.
func (r *Recorder) Progress() []*mcp.ProgressNotificationParams {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*mcp.ProgressNotificationParams(nil), r.progress...)
}

// Wait blocks until at least n notifications, log and progress together,
// have arrived, or until ctx ends.
func (r *Recorder) Wait(ctx context.Context, n int) error {
	for {
		r.mu.Lock()
		got, arrived := len(r.logs)+len(r.progress), r.arrived
		r.mu.Unlock()
		if got >= n {
			return nil
		}
		select {
		case <-arrived:
		case <-ctx.Done():
			return fmt.Errorf("fastmcptest: %d of %d notifications arrived: %w", got, n, context.Cause(ctx))
		}
	}
}
