package events_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/events"
)

// connect starts a server with the events extension x and returns a
// client connected to it in memory.
func connect(x *events.Extension) *client.Client {
	ctx := context.Background()
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	if err := s.Start(ctx); err != nil {
		panic(err)
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithEventsExtension())
	if err != nil {
		panic(err)
	}
	return c
}

// exampleReporter is the fatalReporter of an Example: it panics on failure, and
// runs nothing at cleanup, since the process is about to exit.
type exampleReporter struct{}

func (exampleReporter) Helper()                      {}
func (exampleReporter) Fatal(args ...any)            { panic(fmt.Sprint(args...)) }
func (exampleReporter) Fatalf(f string, args ...any) { panic(fmt.Sprintf(f, args...)) }
func (exampleReporter) Cleanup(func())               {}

// poll sends events/poll with params to a server with the events
// extension x, and returns the result.
func poll(x *events.Extension, params map[string]any) map[string]any {
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	if err := s.Start(context.Background()); err != nil {
		panic(err)
	}
	got := dial(exampleReporter{}, s).call("events/poll", params)
	if got.err != nil {
		fmt.Println("error:", got.err.Message)
	}
	return got.result
}

func ExampleDefine() {
	ctx := context.Background()
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	c := connect(x)
	defer func() { _ = c.Close() }()

	sub, err := c.SubscribeEvents(ctx, "deploy.finished", nil, "")
	if err != nil {
		panic(err)
	}
	defer sub.Close()
	if err := deploys.Emit(ctx, deployFinished{Service: "api"}); err != nil {
		panic(err)
	}

	event := <-sub.Events()
	fmt.Println(event.Name, string(event.Data))
	// Output: deploy.finished {"service":"api"}
}

// serviceFilter is the arguments of a deploy.finished subscription.
type serviceFilter struct {
	Service string `json:"service" mcpheader:"Service"`
}

func ExampleDefineFiltered() {
	ctx := context.Background()
	x := events.New()
	// A subscription names the service it wants, and gets only its deploys.
	deploys := events.DefineFiltered(x, "deploy.finished", func(_ context.Context, d deployFinished, f serviceFilter) (deployFinished, bool, error) {
		return d, d.Service == f.Service, nil
	})
	c := connect(x)
	defer func() { _ = c.Close() }()

	sub, err := c.SubscribeEvents(ctx, "deploy.finished", map[string]any{"service": "api"}, "")
	if err != nil {
		panic(err)
	}
	defer sub.Close()
	for _, service := range []string{"web", "api"} {
		if err := deploys.Emit(ctx, deployFinished{Service: service}); err != nil {
			panic(err)
		}
	}

	event := <-sub.Events()
	fmt.Println(string(event.Data))
	// Output: {"service":"api"}
}

func ExampleDescription() {
	ctx := context.Background()
	x := events.New()
	events.Define[deployFinished](x, "deploy.finished", events.Description("A deploy finished."))
	c := connect(x)
	defer func() { _ = c.Close() }()

	types, err := c.ListEvents(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(types[0].Name, types[0].Description, types[0].Delivery)
	// Output: deploy.finished A deploy finished. [poll push]
}

func ExampleMeta() {
	ctx := context.Background()
	x := events.New()
	events.Define[deployFinished](x, "deploy.finished", events.Meta(map[string]any{"team": "platform"}))
	c := connect(x)
	defer func() { _ = c.Close() }()

	types, err := c.ListEvents(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(types[0].Meta)
	// Output: map[team:platform]
}

func ExampleTypeOption() {
	x := events.New()
	opts := []events.TypeOption{events.Description("A deploy finished.")}
	deploys := events.Define[deployFinished](x, "deploy.finished", opts...)
	fmt.Println(deploys.Name())
	// Output: deploy.finished
}

// announce emits a deploy of service as an event of type deploys.
func announce(deploys *events.Type[deployFinished], service string) error {
	return deploys.Emit(context.Background(), deployFinished{Service: service})
}

func ExampleType() {
	x := events.New()
	if err := announce(events.Define[deployFinished](x, "deploy.finished"), "api"); err != nil {
		panic(err)
	}
	fmt.Println(string(lastRecord(x).Data))
	// Output: {"service":"api"}
}

func ExampleType_Name() {
	deploys := events.Define[deployFinished](events.New(), "deploy.finished")
	fmt.Println(deploys.Name())
	// Output: deploy.finished
}

func ExampleType_Emit() {
	ctx := context.Background()
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	c := connect(x)
	defer func() { _ = c.Close() }()
	sub, err := c.SubscribeEvents(ctx, "deploy.finished", nil, "")
	if err != nil {
		panic(err)
	}
	defer sub.Close()

	// The ID and timestamp are generated when the options leave them out.
	err = deploys.Emit(ctx, deployFinished{Service: "api"},
		events.WithID("deploy-41"),
		events.WithTimestamp(time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)),
	)
	if err != nil {
		panic(err)
	}

	event := <-sub.Events()
	fmt.Println(event.ID, event.Timestamp)
	// Output: deploy-41 2026-12-10T09:30:00Z
}

func ExampleEmitOption() {
	deploys := events.Define[deployFinished](events.New(), "deploy.finished")
	opts := []events.EmitOption{events.WithID("deploy-41")}
	fmt.Println(deploys.Emit(context.Background(), deployFinished{Service: "api"}, opts...))
	// Output: <nil>
}

// lastRecord returns the newest deploy.finished record x's log holds.
func lastRecord(x *events.Extension) events.Record {
	read, err := x.Log().Read(context.Background(), "deploy.finished", "", 1)
	if err != nil {
		panic(err)
	}
	return read.Entries[0].Record
}

func ExampleWithID() {
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	if err := deploys.Emit(context.Background(), deployFinished{Service: "api"}, events.WithID("deploy-41")); err != nil {
		panic(err)
	}
	fmt.Println(lastRecord(x).ID)
	// Output: deploy-41
}

func ExampleWithTimestamp() {
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.FixedZone("EST", -5*3600))
	if err := deploys.Emit(context.Background(), deployFinished{Service: "api"}, events.WithTimestamp(at)); err != nil {
		panic(err)
	}
	fmt.Println(lastRecord(x).Timestamp)
	// Output: 2026-12-10 14:30:00 +0000 UTC
}

func ExampleWithMeta() {
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	if err := deploys.Emit(context.Background(), deployFinished{Service: "api"}, events.WithMeta(map[string]any{"region": "us-east"})); err != nil {
		panic(err)
	}
	fmt.Println(lastRecord(x).Meta)
	// Output: map[region:us-east]
}

// upstream is a stand-in for a system that keeps its own event history,
// such as a CI server's build list, where position n holds the deploys
// after the first n.
var upstream = []deployFinished{{Service: "api"}, {Service: "web"}}

// readUpstream serves deploy.finished from upstream. Its cursors are
// positions in upstream.
func readUpstream(_ context.Context, p events.Poll) (events.Batch[deployFinished], error) {
	from := len(upstream)
	if p.Cursor != "" {
		if _, err := fmt.Sscan(p.Cursor, &from); err != nil {
			return events.Batch[deployFinished]{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "bad cursor"}
		}
	}
	batch := events.Batch[deployFinished]{Cursor: strconv.Itoa(len(upstream))}
	for i, d := range upstream[min(from, len(upstream)):] {
		batch.Events = append(batch.Events, events.Event[deployFinished]{
			ID:        fmt.Sprint("deploy-", from+i+1),
			Timestamp: time.Date(2026, 12, 10, 9, from+i, 0, 0, time.UTC),
			Data:      d,
		})
	}
	return batch, nil
}

func ExampleType_SetReader() {
	ctx := context.Background()
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	deploys.SetReader(readUpstream)
	c := connect(x)
	defer func() { _ = c.Close() }()

	// The subscription resumes from cursor "0", the start of upstream.
	sub, err := c.SubscribeEvents(ctx, "deploy.finished", nil, "0")
	if err != nil {
		panic(err)
	}
	defer sub.Close()

	for range 2 {
		event := <-sub.Events()
		fmt.Println(event.ID, string(event.Data), event.Cursor)
	}
	// Output:
	// deploy-1 {"service":"api"} 0
	// deploy-2 {"service":"web"} 2
}

func ExampleReader() {
	var read events.Reader[deployFinished] = readUpstream
	batch, err := read(context.Background(), events.Poll{Cursor: "1"})
	if err != nil {
		panic(err)
	}
	fmt.Println(batch.Events[0].Data.Service, batch.Cursor)
	// Output: web 2
}

func ExamplePoll() {
	x := events.New()
	deploys := events.DefineFiltered(x, "deploy.finished", func(_ context.Context, d deployFinished, f serviceFilter) (deployFinished, bool, error) {
		return d, d.Service == f.Service, nil
	})
	// A reader gets the subscription's arguments and limits, and may use
	// them to ask its upstream for less.
	deploys.SetReader(func(_ context.Context, p events.Poll) (events.Batch[deployFinished], error) {
		fmt.Println(p.Arguments, p.Cursor, p.MaxEvents)
		return events.Batch[deployFinished]{Cursor: p.Cursor}, nil
	})
	c := connect(x)
	defer func() { _ = c.Close() }()

	sub, err := c.SubscribeEvents(context.Background(), "deploy.finished", map[string]any{"service": "api"}, "7")
	if err != nil {
		panic(err)
	}
	sub.Close()
	// Output: map[service:api] 7 500
}

func ExampleBatch() {
	x := events.New(events.WithoutPush())
	deploys := events.Define[deployFinished](x, "deploy.finished")
	// HasMore asks the client to poll again at once, and NextPoll sets
	// when to poll otherwise.
	deploys.SetReader(func(context.Context, events.Poll) (events.Batch[deployFinished], error) {
		return events.Batch[deployFinished]{
			Events:   []events.Event[deployFinished]{{ID: "deploy-1", Data: deployFinished{Service: "api"}}},
			Cursor:   "1",
			NextPoll: time.Minute,
		}, nil
	})
	c := connect(x)
	defer func() { _ = c.Close() }()

	sub, err := c.SubscribeEvents(context.Background(), "deploy.finished", nil, "0")
	if err != nil {
		panic(err)
	}
	defer sub.Close()
	event := <-sub.Events()
	fmt.Println(event.ID, event.Cursor)
	// Output: deploy-1 1
}

func ExampleEvent() {
	event := events.Event[deployFinished]{
		ID:        "deploy-41",
		Timestamp: time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC),
		Data:      deployFinished{Service: "api"},
		Meta:      map[string]any{"region": "us-east"},
	}
	fmt.Println(event.ID, event.Data.Service)
	// Output: deploy-41 api
}

// subscriptionError subscribes to name from cursor and returns the
// JSON-RPC error code that ends the subscription.
func subscriptionError(x *events.Extension, name, cursor string) int64 {
	c := connect(x)
	defer func() { _ = c.Close() }()
	sub, err := c.SubscribeEvents(context.Background(), name, nil, cursor)
	if err == nil {
		<-sub.Done()
		err = sub.Err()
	}
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		panic(err)
	}
	return rpcErr.Code
}

func ExampleCodeNotFound() {
	code := subscriptionError(events.New(), "deploy.started", "")
	fmt.Println(code == events.CodeNotFound)
	// Output: true
}

// refusingReader returns a reader that fails every read with code.
func refusingReader(code int64) events.Reader[deployFinished] {
	return func(context.Context, events.Poll) (events.Batch[deployFinished], error) {
		return events.Batch[deployFinished]{}, &jsonrpc.Error{Code: code, Message: "refused"}
	}
}

func ExampleCodeForbidden() {
	x := events.New()
	// A reader refuses a subscriber its upstream no longer lets in. The
	// code is terminal: the subscription ends, and the client does not
	// retry.
	events.Define[deployFinished](x, "deploy.finished").SetReader(refusingReader(events.CodeForbidden))
	fmt.Println(subscriptionError(x, "deploy.finished", "0") == events.CodeForbidden)
	// Output: true
}

func ExampleCodeUnsupported() {
	x := events.New()
	// A reader that cannot resume from a cursor refuses it.
	events.Define[deployFinished](x, "deploy.finished").SetReader(refusingReader(events.CodeUnsupported))
	fmt.Println(subscriptionError(x, "deploy.finished", "0") == events.CodeUnsupported)
	// Output: true
}

func ExampleCodeResourceExhausted() {
	x := events.New(events.WithoutPush())
	// A reader whose upstream is rate-limiting it asks the client to back
	// off.
	events.Define[deployFinished](x, "deploy.finished").SetReader(refusingReader(events.CodeResourceExhausted))
	fmt.Println(subscriptionError(x, "deploy.finished", "0") == events.CodeResourceExhausted)
	// Output: true
}

func ExampleCodeCallbackEndpointError() {
	// A server answers events/subscribe with this code when it cannot
	// verify the webhook callback URL; see [events.WithWebhooks].
	fmt.Println(events.CodeCallbackEndpointError)
	// Output: -32027
}

func ExampleExtensionID() {
	fmt.Println(events.ExtensionID)
	// Output: io.modelcontextprotocol/events
}

func ExampleNew() {
	ctx := context.Background()
	x := events.New(events.WithPollInterval(10 * time.Second))
	events.Define[deployFinished](x, "deploy.finished")
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	// Start runs the extension's Start, which runs its sources.
	if err := s.Start(ctx); err != nil {
		panic(err)
	}
	c, err := client.Connect(ctx, s.InMemory(), client.WithEventsExtension())
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	types, err := c.ListEvents(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(types[0].Name, types[0].Delivery)
	// Output: deploy.finished [poll push]
}

func ExampleOption() {
	opts := []events.Option{events.WithPollInterval(10 * time.Second), events.WithoutPush()}
	x := events.New(opts...)
	fmt.Println(x.Identifier())
	// Output: io.modelcontextprotocol/events
}

func ExampleWithPollInterval() {
	x := events.New(events.WithoutPush(), events.WithPollInterval(10*time.Second))
	events.Define[deployFinished](x, "deploy.finished")

	// Each poll's result tells the client when to poll next.
	fmt.Println(poll(x, map[string]any{"name": "deploy.finished"})["nextPollMs"])
	// Output: 10000
}

func ExampleWithoutPush() {
	ctx := context.Background()
	x := events.New(events.WithoutPush())
	events.Define[deployFinished](x, "deploy.finished")
	c := connect(x)
	defer func() { _ = c.Close() }()

	types, err := c.ListEvents(ctx)
	if err != nil {
		panic(err)
	}
	fmt.Println(types[0].Delivery)
	// Output: [poll]
}

func ExampleWithLog() {
	// Processes that share one log serve the same events, and run each
	// source in one process at a time.
	shared := events.NewMemoryLog(events.DefaultBuffer)
	first := events.New(events.WithLog(shared))
	second := events.New(events.WithLog(shared))
	if err := events.Define[deployFinished](first, "deploy.finished").Emit(context.Background(), deployFinished{Service: "api"}); err != nil {
		panic(err)
	}
	fmt.Println(string(lastRecord(second).Data))
	// Output: {"service":"api"}
}

func ExampleWithLogger() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	}))
	x := events.New(events.WithLogger(logger), events.WithoutPush())
	events.Define[deployFinished](x, "deploy.finished").SetReader(func(context.Context, events.Poll) (events.Batch[deployFinished], error) {
		return events.Batch[deployFinished]{}, errors.New("upstream unreachable")
	})

	poll(x, map[string]any{"name": "deploy.finished", "cursor": "0"})
	// Output:
	// level=ERROR msg="events: a request failed" event=deploy.finished error="upstream unreachable"
	// error: Internal server error
}

func ExampleExtension() {
	x := events.New()
	events.Define[deployFinished](x, "deploy.finished")
	s := fastmcp.New("ci", fastmcp.WithExtension(x))
	fmt.Println(s.Name())
	// Output: ci
}

func ExampleExtension_Identifier() {
	fmt.Println(events.New().Identifier())
	// Output: io.modelcontextprotocol/events
}

func ExampleExtension_Methods() {
	// events/list, events/poll and events/stream; webhook delivery adds
	// events/subscribe and events/unsubscribe.
	fmt.Println(len(events.New().Methods()), len(events.New(events.WithWebhooks(events.NewWebhooks())).Methods()))
	// Output: 3 5
}

func ExampleExtension_Log() {
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	if err := deploys.Emit(context.Background(), deployFinished{Service: "api"}); err != nil {
		panic(err)
	}
	fmt.Println(string(lastRecord(x).Data))
	// Output: {"service":"api"}
}

// pollUpstream is a stand-in for a call to an upstream system that
// returns the deploys after position.
func pollUpstream(position string) ([]deployFinished, string) {
	if position == "" {
		return []deployFinished{{Service: "api"}}, "build-1"
	}
	return nil, position
}

func ExampleExtension_Source() {
	ctx := context.Background()
	x := events.New()
	deploys := events.Define[deployFinished](x, "deploy.finished")
	saved := make(chan string)
	// The source emits what its upstream reports and saves its position
	// after it, so a restart, here or in another process, resumes there.
	x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
		found, position := pollUpstream(feed.Position)
		for _, d := range found {
			if err := deploys.Emit(ctx, d); err != nil {
				return err
			}
		}
		if err := feed.SavePosition(ctx, position); err != nil {
			return err
		}
		saved <- feed.Position
		<-ctx.Done()
		return nil
	})
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	fmt.Println(<-saved, string(lastRecord(x).Data))
	if err := x.Stop(ctx); err != nil {
		panic(err)
	}
	// Output: build-1 {"service":"api"}
}

func ExampleSourceFunc() {
	ctx, cancel := context.WithCancel(context.Background())
	// A source runs until its context ends. When it returns early, it is
	// run again after a backoff.
	var run events.SourceFunc = func(ctx context.Context, feed *events.Feed) error {
		fmt.Printf("source %s starts from %q\n", feed.Name, feed.Position)
		cancel()
		<-ctx.Done()
		return nil
	}
	x := events.New(events.WithoutSources())
	x.Source("ci", run)
	x.RunSources(ctx)
	// Output: source ci starts from ""
}

func ExampleFeed() {
	x := events.New()
	started := make(chan *events.Feed)
	x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
		started <- feed
		<-ctx.Done()
		return nil
	})
	ctx := context.Background()
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	feed := <-started
	fmt.Printf("%s %q\n", feed.Name, feed.Position)
	if err := x.Stop(ctx); err != nil {
		panic(err)
	}
	// Output: ci ""
}

func ExampleFeed_SavePosition() {
	x := events.New()
	done := make(chan error)
	x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
		done <- feed.SavePosition(ctx, "build-7")
		<-ctx.Done()
		return nil
	})
	ctx := context.Background()
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	if err := <-done; err != nil {
		panic(err)
	}
	position, err := x.Log().SourcePosition(ctx, "ci")
	if err != nil {
		panic(err)
	}
	fmt.Println(position)
	if err := x.Stop(ctx); err != nil {
		panic(err)
	}
	// Output: build-7
}

func ExampleExtension_Start() {
	x := events.New()
	ran := make(chan struct{})
	x.Source("ci", func(ctx context.Context, _ *events.Feed) error {
		close(ran)
		<-ctx.Done()
		return nil
	})
	// A server calls Start before it serves, and Stop after; this runs
	// the sources.
	ctx := context.Background()
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	<-ran
	fmt.Println("the source runs")
	if err := x.Stop(ctx); err != nil {
		panic(err)
	}
	// Output: the source runs
}

func ExampleExtension_Stop() {
	x := events.New()
	started := make(chan struct{})
	x.Source("ci", func(ctx context.Context, _ *events.Feed) error {
		close(started)
		<-ctx.Done()
		fmt.Println("the source stopped")
		return nil
	})
	ctx := context.Background()
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	<-started
	// Stop ends the sources and waits for them, until stopCtx ends.
	stopCtx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := x.Stop(stopCtx); err != nil {
		panic(err)
	}
	// Output: the source stopped
}

func ExampleWithoutSources() {
	// The server does not run the sources, so a worker process runs
	// them with RunSources.
	x := events.New(events.WithoutSources())
	x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
		fmt.Println("running", feed.Name)
		<-ctx.Done()
		return nil
	})
	ctx := context.Background()
	if err := x.Start(ctx); err != nil {
		panic(err)
	}
	if err := x.Stop(ctx); err != nil {
		panic(err)
	}
	fmt.Println("the server ran no source")
	// Output: the server ran no source
}

func ExampleExtension_RunSources() {
	x := events.New(events.WithoutSources())
	ctx, cancel := context.WithCancel(context.Background())
	x.Source("ci", func(ctx context.Context, feed *events.Feed) error {
		fmt.Println("running", feed.Name)
		cancel()
		<-ctx.Done()
		return nil
	})
	// RunSources returns once ctx ends and every source has returned.
	x.RunSources(ctx)
	// Output: running ci
}

func ExampleDefaultPollInterval() {
	x := events.New(events.WithoutPush())
	events.Define[deployFinished](x, "deploy.finished")

	res := poll(x, map[string]any{"name": "deploy.finished"})
	fmt.Println(res["nextPollMs"] == float64(events.DefaultPollInterval.Milliseconds()))
	// Output: true
}

func ExampleDefaultBuffer() {
	// The default log keeps the newest DefaultBuffer events of each type.
	l := events.NewMemoryLog(events.DefaultBuffer)
	fmt.Println(l.Append(context.Background(), "deploy.finished", events.Record{ID: "deploy-1", Data: json.RawMessage(`{}`)}))
	// Output: <nil>
}

func ExampleNewMemoryLog() {
	ctx := context.Background()
	// This log keeps the newest two events of each type.
	l := events.NewMemoryLog(2)
	start, _ := l.Head(ctx, "deploy.finished")
	for _, id := range []string{"deploy-1", "deploy-2", "deploy-3"} {
		if err := l.Append(ctx, "deploy.finished", events.Record{ID: id, Data: json.RawMessage(`{}`)}); err != nil {
			panic(err)
		}
	}
	read, _ := l.Read(ctx, "deploy.finished", start, 10)
	fmt.Println(len(read.Entries), read.Truncated)
	// Output: 2 true
}

func ExampleMemoryLog() {
	x := events.New(events.WithLog(events.NewMemoryLog(100)))
	fmt.Println(x.Log() != nil)
	// Output: true
}

func ExampleMemoryLog_Append() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	err := l.Append(ctx, "deploy.finished", events.Record{ID: "deploy-1", Timestamp: time.Now(), Data: json.RawMessage(`{"service":"api"}`)})
	fmt.Println(err)
	// Output: <nil>
}

func ExampleMemoryLog_Head() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	head, _ := l.Head(ctx, "deploy.finished")
	if err := l.Append(ctx, "deploy.finished", events.Record{ID: "deploy-1", Data: json.RawMessage(`{}`)}); err != nil {
		panic(err)
	}
	// The head is the position after the newest event, so reading from it
	// gets only what comes later.
	read, _ := l.Read(ctx, "deploy.finished", head, 10)
	fmt.Println(read.Entries[0].Record.ID)
	// Output: deploy-1
}

func ExampleMemoryLog_Read() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	for _, id := range []string{"deploy-1", "deploy-2", "deploy-3"} {
		if err := l.Append(ctx, "deploy.finished", events.Record{ID: id, Data: json.RawMessage(`{}`)}); err != nil {
			panic(err)
		}
	}
	// An empty cursor reads from the oldest event the log holds.
	read, _ := l.Read(ctx, "deploy.finished", "", 2)
	fmt.Println(read.Entries[0].Record.ID, read.Entries[1].Record.ID, read.More)
	// Output: deploy-1 deploy-2 true
}

func ExampleMemoryLog_Wait() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	head, _ := l.Head(ctx, "deploy.finished")
	go func() {
		_ = l.Append(ctx, "deploy.finished", events.Record{ID: "deploy-1", Data: json.RawMessage(`{}`)})
	}()
	// Wait returns once the log holds an event after head.
	if err := l.Wait(ctx, "deploy.finished", head); err != nil {
		panic(err)
	}
	read, _ := l.Read(ctx, "deploy.finished", head, 10)
	fmt.Println(read.Entries[0].Record.ID)
	// Output: deploy-1
}

func ExampleMemoryLog_SaveSourcePosition() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	if err := l.SaveSourcePosition(ctx, "ci", "build-7"); err != nil {
		panic(err)
	}
	position, _ := l.SourcePosition(ctx, "ci")
	fmt.Println(position)
	// Output: build-7
}

func ExampleMemoryLog_SourcePosition() {
	position, _ := events.NewMemoryLog(10).SourcePosition(context.Background(), "ci")
	fmt.Printf("%q\n", position)
	// Output: ""
}

func ExampleMemoryLog_HoldSource() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	first, _ := l.HoldSource(ctx, "ci", "process-1", time.Minute)
	second, _ := l.HoldSource(ctx, "ci", "process-2", time.Minute)
	renewed, _ := l.HoldSource(ctx, "ci", "process-1", time.Minute)
	fmt.Println(first, second, renewed)
	// Output: true false true
}

func ExampleLog() {
	var l events.Log = events.NewMemoryLog(10)
	head, _ := l.Head(context.Background(), "deploy.finished")
	fmt.Println(head != "")
	// Output: true
}

func ExampleRecord() {
	r := events.Record{
		ID:        "deploy-1",
		Timestamp: time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC),
		Data:      json.RawMessage(`{"service":"api"}`),
	}
	data, _ := json.Marshal(r)
	fmt.Println(string(data))
	// Output: {"event_id":"deploy-1","timestamp":"2026-12-10T09:30:00Z","data":{"service":"api"}}
}

func ExampleLogEntry() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	if err := l.Append(ctx, "deploy.finished", events.Record{ID: "deploy-1", Data: json.RawMessage(`{}`)}); err != nil {
		panic(err)
	}
	read, _ := l.Read(ctx, "deploy.finished", "", 10)
	entry := read.Entries[0]
	head, _ := l.Head(ctx, "deploy.finished")
	fmt.Println(entry.Record.ID, entry.Cursor == head)
	// Output: deploy-1 true
}

func ExampleLogRead() {
	ctx := context.Background()
	l := events.NewMemoryLog(10)
	read, _ := l.Read(ctx, "deploy.finished", "not-a-cursor", 10)
	// A cursor the log cannot place reads from the oldest event, and says
	// events may have been missed.
	fmt.Println(len(read.Entries), read.Truncated, read.More)
	// Output: 0 true false
}

func ExampleWithStreamLimits() {
	// Each authenticated caller may hold 10 streams open, and the server
	// 500 in all; a stream past either cap is refused with -32025.
	x := events.New(events.WithStreamLimits(10, 500))
	events.Define[deployFinished](x, "deploy.finished")
	fmt.Println(x.Identifier())
	// Output: io.modelcontextprotocol/events
}

func ExampleDefaultStreamsPerCaller() {
	fmt.Println(events.DefaultStreamsPerCaller, events.DefaultMaxStreams)
	// Output: 100 10000
}

func ExampleDefaultMaxStreams() {
	// Zero or less turns a cap off: here, only the per-caller cap holds.
	x := events.New(events.WithStreamLimits(events.DefaultStreamsPerCaller, 0))
	fmt.Println(x.Identifier())
	// Output: io.modelcontextprotocol/events
}
