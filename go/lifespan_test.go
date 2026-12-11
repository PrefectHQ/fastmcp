package fastmcp_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

var errRefused = errors.New("refused")

// lifespanServer returns a server with extensions a and b, both recording
// in j, with b failing to start or stop as given.
func lifespanServer(j *journal, startErr, stopErr error) *fastmcp.Server {
	return fastmcp.New("life",
		fastmcp.WithLogger(slog.New(slog.DiscardHandler)),
		withTestStateKey(),
		fastmcp.WithExtension(recordingExtension{id: "a", journal: j}),
		fastmcp.WithExtension(recordingExtension{id: "b", journal: j, startErr: startErr, stopErr: stopErr}))
}

// closedInput returns a reader at EOF, so Run over stdio stops at once.
func closedInput() io.ReadCloser {
	r, w := io.Pipe()
	_ = w.Close()
	return r
}

// nopWriteCloser discards what is written to it.
type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func TestRunStartsAndStopsExtensionsInOrder(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	cases := map[string]fastmcp.RunOption{
		"stdio": fastmcp.WithIO(closedInput(), nopWriteCloser{io.Discard}),
		"http":  fastmcp.WithListener(ln),
	}
	for name, transport := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var j journal

			if err := lifespanServer(&j, nil, nil).Run(stopped, transport); err != nil {
				t.Fatal(err)
			}

			if want := []string{"start a", "start b", "stop b", "stop a"}; !slices.Equal(j.list(), want) {
				t.Fatalf("got %q", j.list())
			}
		})
	}
}

func TestRunDoesNotServeWhenAnExtensionFailsToStart(t *testing.T) {
	t.Parallel()
	var j journal
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	err = lifespanServer(&j, errRefused, nil).Run(t.Context(), fastmcp.WithListener(ln))

	_, acceptErr := ln.Accept()
	want := []string{"start a", "start b", "stop a"}
	if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), `starting extension "b"`) ||
		!errors.Is(acceptErr, net.ErrClosed) || !slices.Equal(j.list(), want) {
		t.Fatalf("got %v, accept %v, journal %q", err, acceptErr, j.list())
	}
}

func TestRunClosesItsIOWhenAnExtensionFailsToStart(t *testing.T) {
	t.Parallel()
	var j journal
	r, w := io.Pipe()

	err := lifespanServer(&j, errRefused, nil).Run(t.Context(), fastmcp.WithIO(r, w))

	_, writeErr := w.Write([]byte("x"))
	if !errors.Is(err, errRefused) || !errors.Is(writeErr, io.ErrClosedPipe) {
		t.Fatalf("got %v, write %v", err, writeErr)
	}
}

func TestRunReturnsTheErrorsOfStopping(t *testing.T) {
	t.Parallel()
	var j journal
	stopped, stop := context.WithCancel(t.Context())
	stop()

	err := lifespanServer(&j, nil, errRefused).Run(stopped, fastmcp.WithIO(closedInput(), nopWriteCloser{io.Discard}))

	if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), `stopping extension "b"`) {
		t.Fatalf("got %v", err)
	}
}

func TestStartAndShutdownRunOnceAroundAnEmbeddedHandler(t *testing.T) {
	t.Parallel()
	var j journal
	s := lifespanServer(&j, nil, nil)
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	c := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)

	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	cs, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: web.URL, HTTPClient: ownClient(t)}, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	_ = cs.Close()
	web.Close()
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	if want := []string{"start a", "start b", "stop b", "stop a"}; !slices.Equal(j.list(), want) {
		t.Fatalf("got %q", j.list())
	}
}

func TestAServerWithoutExtensionsStartsAndShutsDown(t *testing.T) {
	t.Parallel()
	s := fastmcp.New("plain")

	err := errors.Join(s.Start(t.Context()), s.Shutdown(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
}

// recordingProvider records its lifespan in a journal, and fails to start
// when told to.
type recordingProvider struct {
	fastmcp.BaseProvider
	name     string
	journal  *journal
	startErr error
}

func (p recordingProvider) Start(context.Context) error {
	p.journal.add("start " + p.name)
	return p.startErr
}

func (p recordingProvider) Stop(context.Context) error {
	p.journal.add("stop " + p.name)
	return nil
}

func TestProvidersStartAfterExtensionsAndStopBeforeThem(t *testing.T) {
	t.Parallel()
	var j journal
	s := lifespanServer(&j, nil, nil)
	s.AddProvider(recordingProvider{name: "p", journal: &j})
	s.AddProvider(recordingProvider{name: "q", journal: &j})

	err := errors.Join(s.Start(t.Context()), s.Shutdown(t.Context()))

	want := []string{"start a", "start b", "start p", "start q", "stop q", "stop p", "stop b", "stop a"}
	if err != nil || !slices.Equal(j.list(), want) {
		t.Fatalf("got %v, journal %q", err, j.list())
	}
}

func TestAProviderThatFailsToStartStopsTheRest(t *testing.T) {
	t.Parallel()
	var j journal
	s := lifespanServer(&j, nil, nil)
	s.AddProvider(recordingProvider{name: "p", journal: &j})
	s.AddProvider(recordingProvider{name: "q", journal: &j, startErr: errRefused})

	err := s.Start(t.Context())

	want := []string{"start a", "start b", "start p", "start q", "stop p", "stop b", "stop a"}
	if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), "starting provider") || !slices.Equal(j.list(), want) {
		t.Fatalf("got %v, journal %q", err, j.list())
	}
}

func TestAProviderAddedAfterStartIsNotStarted(t *testing.T) {
	t.Parallel()
	var j journal
	s := fastmcp.New("late")

	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.AddProvider(recordingProvider{name: "late", journal: &j})
	if err := s.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	if len(j.list()) != 0 {
		t.Fatalf("got %q", j.list())
	}
}

// hangingServer returns a started server whose extension "a" records in j,
// with a tool call in progress that runs until release is called or the
// test ends.
func hangingServer(t *testing.T, j *journal, logger *slog.Logger) (s *fastmcp.Server, release func()) {
	t.Helper()
	s = fastmcp.New("hanging", fastmcp.WithLogger(logger), withTestStateKey(),
		fastmcp.WithExtension(recordingExtension{id: "a", journal: j}))
	entered, released := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(released) })
	fastmcp.AddTool(s, "hang", func(context.Context, struct{}) (string, error) {
		close(entered)
		<-released
		return "", nil
	})
	cs := connect(t, s)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	called := make(chan struct{})
	go func() {
		defer close(called)
		_, _ = cs.CallTool(context.WithoutCancel(t.Context()), &mcp.CallToolParams{Name: "hang"})
	}()
	t.Cleanup(func() {
		release()
		<-called
	})
	<-entered
	return s, release
}

func TestShutdownStopsWaitingForHandlersWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	var j journal
	s, _ := hangingServer(t, &j, slog.New(slog.DiscardHandler))
	ended, end := context.WithCancel(t.Context())
	end()

	err := s.Shutdown(ended)

	if !errors.Is(err, context.Canceled) || !slices.Equal(j.list(), []string{"start a", "stop a"}) {
		t.Fatalf("got %v, journal %q", err, j.list())
	}
}

// signalHandler is a slog handler that closes waiting when the server logs
// that it is waiting for handlers.
type signalHandler struct {
	slog.Handler
	once    *sync.Once
	waiting chan struct{}
}

func (signalHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h signalHandler) Handle(_ context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "waiting for handlers") {
		h.once.Do(func() { close(h.waiting) })
	}
	return nil
}

func TestStartAndShutdownWaitForAShutdownInProgressOnlyUntilTheirContextEnds(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fastmcp.Server, context.Context) error{
		"start":    (*fastmcp.Server).Start,
		"shutdown": (*fastmcp.Server).Shutdown,
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var j journal
			waiting := make(chan struct{})
			s, _ := hangingServer(t, &j, slog.New(signalHandler{slog.DiscardHandler, &sync.Once{}, waiting}))
			shutdown, cancelShutdown := context.WithCancel(t.Context())
			shut := make(chan error, 1)
			go func() { shut <- s.Shutdown(shutdown) }()
			<-waiting
			ended, end := context.WithCancel(t.Context())
			end()

			err := call(s, ended)
			cancelShutdown()

			if !errors.Is(err, context.Canceled) || !errors.Is(<-shut, context.Canceled) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestStartCalledDuringAShutdownRunsOnceItFinishes(t *testing.T) {
	t.Parallel()
	var j journal
	waiting := make(chan struct{})
	s, release := hangingServer(t, &j, slog.New(signalHandler{slog.DiscardHandler, &sync.Once{}, waiting}))
	shut := make(chan error, 1)
	go func() { shut <- s.Shutdown(t.Context()) }()
	<-waiting
	started := make(chan error, 1)
	go func() { started <- s.Start(t.Context()) }()

	release()

	err := errors.Join(<-shut, <-started)
	if want := []string{"start a", "stop a", "start a"}; err != nil || !slices.Equal(j.list(), want) {
		t.Fatalf("got %v, journal %q", err, j.list())
	}
}

// requestOverHTTP connects a client to s's handler.
func requestOverHTTP(t *testing.T, s *fastmcp.Server) {
	t.Helper()
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	connectHTTP(t, web.URL)
}

// notStartedWarnings counts the warnings that a server with extensions
// logs after serve, which builds a handler or a connection from it, and
// the optional start, which runs before.
func notStartedWarnings(t *testing.T, start bool, serve func(*fastmcp.Server)) int {
	t.Helper()
	logs := newLogRecorder()
	var j journal
	s := fastmcp.New("life", logs.logger(), withTestStateKey(), fastmcp.WithExtension(recordingExtension{id: "a", journal: &j}))
	if start {
		if err := s.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Shutdown(context.WithoutCancel(t.Context())) })
	}
	serve(s)
	return logs.warnings()
}

// serveEach sends s one client over each of the transports named, "http"
// for its handler and "memory" for InMemory, in order.
func serveEach(t *testing.T, s *fastmcp.Server, transports ...string) {
	t.Helper()
	for _, name := range transports {
		if name == "http" {
			requestOverHTTP(t, s)
		} else {
			connect(t, s)
		}
	}
}

func TestHandlerAndInMemoryWarnOnceWhenExtensionsWereNeverStarted(t *testing.T) {
	t.Parallel()
	for name, transports := range map[string][]string{
		"Handler":           {"http", "http"},
		"InMemory":          {"memory", "memory"},
		"Handler, InMemory": {"http", "memory"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got := notStartedWarnings(t, false, func(s *fastmcp.Server) { serveEach(t, s, transports...) })

			if got != 1 {
				t.Fatalf("got %d warnings", got)
			}
		})
	}
}

func TestHandlerDoesNotWarnWhenTheLifespanStarted(t *testing.T) {
	t.Parallel()

	got := notStartedWarnings(t, true, func(s *fastmcp.Server) { serveEach(t, s, "http", "memory") })

	if got != 0 {
		t.Fatalf("got %d warnings", got)
	}
}

func TestHandlerDoesNotWarnWithoutExtensionsOrWithOnlySkills(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	plain := fastmcp.New("plain", logs.logger(), withTestStateKey())
	skilled := fastmcp.New("skilled", logs.logger(), withTestStateKey())
	skilled.AddSkill(newSkill(t, "tidy", nil))

	requestOverHTTP(t, plain)
	requestOverHTTP(t, skilled)

	if got := logs.warnings(); got != 0 {
		t.Fatalf("got %d warnings", got)
	}
}

func TestBuildingAHandlerBeforeStartDoesNotWarn(t *testing.T) {
	t.Parallel()
	logs := newLogRecorder()
	var j journal
	s := fastmcp.New("life", logs.logger(), withTestStateKey(), fastmcp.WithExtension(recordingExtension{id: "a", journal: &j}))
	web := httptest.NewServer(s.Handler())
	t.Cleanup(web.Close)
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.WithoutCancel(t.Context())) })

	connectHTTP(t, web.URL)

	if got := logs.warnings(); got != 0 {
		t.Fatalf("got %d warnings", got)
	}
}
