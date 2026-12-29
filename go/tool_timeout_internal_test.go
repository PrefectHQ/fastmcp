package fastmcp

import (
	"context"
	"log/slog"
	"testing"
)

// fakeSource is a request source that records what reaches it.
type fakeSource struct {
	requestSource
	handler slog.Handler
	sent    int
}

func (f *fakeSource) logHandler(context.Context, string) slog.Handler { return f.handler }

func (f *fakeSource) progress(context.Context, float64, float64, string) { f.sent++ }

// recordingHandler counts the records it is given.
type recordingHandler struct {
	slog.Handler
	records *int
}

func (h recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h recordingHandler) Handle(context.Context, slog.Record) error {
	*h.records++
	return nil
}

func (h recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h recordingHandler) WithGroup(string) slog.Handler { return h }

func TestAGatedSourceWithoutALogHandlerHasNone(t *testing.T) {
	t.Parallel()
	g := &gatedSource{requestSource: &fakeSource{}}

	if g.logHandler(t.Context(), "") != nil {
		t.Fatal("got a handler where there is nowhere to log")
	}
}

func TestAGatedSourceSendsUntilItIsClosed(t *testing.T) {
	t.Parallel()
	records := 0
	inner := &fakeSource{handler: recordingHandler{records: &records}}
	g := &gatedSource{requestSource: inner}
	logger := slog.New(g.logHandler(t.Context(), "").WithAttrs(nil).WithGroup("g"))

	g.progress(t.Context(), 1, 2, "open")
	logger.Info("open")
	g.close()
	g.progress(t.Context(), 1, 2, "closed")
	logger.Info("closed")
	// A logger checks Enabled first, but a record can reach Handle that
	// was enabled before the close.
	_ = g.logHandler(t.Context(), "").Handle(t.Context(), slog.Record{})

	if inner.sent != 1 || records != 1 || logger.Handler().Enabled(t.Context(), slog.LevelError) {
		t.Fatalf("progress %d, records %d, enabled after close %v",
			inner.sent, records, logger.Handler().Enabled(t.Context(), slog.LevelError))
	}
}
