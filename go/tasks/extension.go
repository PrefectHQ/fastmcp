package tasks

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	fastmcp "github.com/PrefectHQ/fastmcp/go"
)

// An Extension runs tool calls as background tasks under the tasks
// extension, as Python FastMCP's TasksExtension does with its memory://
// backend. Register it with [fastmcp.WithExtension], and start the server
// with [fastmcp.Server.Start] or [fastmcp.Server.Run], which start its
// worker.
//
// Tasks live in this process's memory: they are lost when the server
// stops, and several replicas of a server do not share them, so a client
// must reach the replica that created its task.
type Extension struct {
	fastmcp.BaseExtension
	cfg config

	mu    sync.Mutex
	tasks map[string]*task // by scope prefix and task ID
	// life is cancelled by Stop, which ends every running leg; it is nil
	// before Start and after Stop.
	life  context.Context
	stop  context.CancelFunc
	slots chan struct{}
	// legs counts the running legs of this life, so Stop waits for
	// them; each Start makes a new one, so a Stop that gave up waiting
	// cannot overlap the next life's legs.
	legs *sync.WaitGroup
}

// New returns a tasks extension configured by opts. It panics when an
// option has a value it cannot use, such as a mode that is not one of
// [Forbidden], [Optional], and [Required], or a TTL that is not positive.
func New(opts ...Option) *Extension {
	return &Extension{cfg: newConfig(opts)}
}

// Identifier returns [ExtensionID].
func (*Extension) Identifier() string { return ExtensionID }

// Methods returns tasks/get, tasks/update, and tasks/cancel.
func (e *Extension) Methods() []fastmcp.Method {
	return []fastmcp.Method{
		fastmcp.CustomMethod("tasks/get", e.get),
		fastmcp.CustomMethod("tasks/update", e.update),
		fastmcp.CustomMethod("tasks/cancel", e.cancel),
	}
}

// Start starts the worker, with no tasks.
func (e *Extension) Start(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.life, e.stop = context.WithCancel(context.Background())
	e.tasks = map[string]*task{}
	e.slots = make(chan struct{}, e.cfg.concurrency)
	e.legs = &sync.WaitGroup{}
	return nil
}

// Stop cancels every running task and waits for it to return, or for ctx
// to end, and forgets every task, as Python FastMCP's memory:// backend
// does when its server stops.
func (e *Extension) Stop(ctx context.Context) error {
	e.mu.Lock()
	legs := e.legs
	if e.stop != nil {
		e.stop()
	}
	for _, t := range e.tasks {
		e.clearExpiry(t)
	}
	e.life, e.stop, e.tasks, e.legs = nil, nil, nil, nil
	e.mu.Unlock()
	if legs == nil {
		return nil
	}

	waited := make(chan struct{})
	go func() {
		legs.Wait()
		close(waited)
	}()
	select {
	case <-waited:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("tasks: waiting for running tasks: %w", ctx.Err())
	}
}

// legKey marks the context of a task's leg, whose call every tasks
// extension it reaches, such as a mounted server's, passes on.
type legKey struct{}

// offerKey holds the [Extension] that a parent server's tasks extension
// offers to a mounted server's: the client's call reached the parent,
// which has no mode for the tool, so the extension of the server that
// serves the tool decides, by its own mode, and makes the task in the
// offering extension's table, where the client's tasks/get finds it.
type offerKey struct{}

// calledKey holds the name of the tool the client called, under which the
// offering extension's server finds the tool again for tasks/get.
type calledKey struct{}

// InterceptToolCall runs the call as a task when its tool's mode and the
// client's request say so, and passes it on otherwise: a [Required] tool
// always runs as a task, an [Optional] one when the client declared the
// tasks extension on the request, and any other tool never. A Required
// tool called by a client that did not declare the extension gets the
// protocol's missing-capability error (-32021).
//
// Before it makes a task, it checks what the call would check: a tool
// that does not exist, or that the caller may not see, and arguments that
// do not match the tool's input schema, pass on to the call, which
// answers with its own error at once, as Python FastMCP does.
//
// Only the client's own call becomes a task. A call that a handler makes
// with [fastmcp.CallTool] (see [fastmcp.CalledInProcess]) is not the
// client's, and neither is a call that reaches a mounted server (see
// [fastmcp.Mounted]) unless the parent's tasks extension offers it. Such a
// call runs at once, and a Required tool refuses it, as in Python FastMCP.
func (e *Extension) InterceptToolCall(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler) (mcp.Result, error) {
	inProcess := fastmcp.CalledInProcess(ctx)
	if !inProcess && ctx.Value(legKey{}) != nil {
		return next(ctx, req)
	}
	name := req.Params.Name
	s, _ := fastmcp.ServerFrom(ctx)
	tc, configured := e.toolConfig(ctx, s, name)
	owner, offered := ctx.Value(offerKey{}).(*Extension)
	if inProcess || !offered && fastmcp.Mounted(ctx) {
		if !configured || tc.mode != Required {
			return next(ctx, req)
		}
		// A tool the caller may not see answers as unknown, so the
		// refusal does not show that it exists.
		if _, found := fastmcp.LookupTool(ctx, name); !found {
			return next(ctx, req)
		}
		return nil, fastmcp.Errorf("Tool %q only runs as a background task, which the client has to request by calling it directly.", name)
	}
	if !offered {
		owner = e
		ctx = context.WithValue(ctx, calledKey{}, name)
	}
	if !configured {
		return next(context.WithValue(ctx, offerKey{}, owner), req)
	}
	// This extension decides, so no mounted server's does.
	ctx = context.WithValue(ctx, offerKey{}, nil)
	if tc.mode == Forbidden {
		return next(ctx, req)
	}
	tool, found := fastmcp.LookupTool(ctx, name)
	if !found {
		return next(ctx, req)
	}
	if forbidden(ctx, name) {
		return next(ctx, req)
	}
	if !fastmcp.ClientSupportsExtension(ctx, ExtensionID) {
		if tc.mode == Required {
			return nil, missingCapability(fmt.Sprintf(
				"Tool %q requires the tasks extension (%s); the client did not declare it for this request.", name, ExtensionID))
		}
		return next(ctx, req)
	}
	if !validArguments(tool, req.Params.Arguments) {
		return next(ctx, req)
	}
	// A call whose Mcp-Param headers do not mirror its arguments is
	// refused before it becomes a task, so it leaves no task behind to
	// count against the limits.
	if err := fastmcp.CheckToolCallHeaders(ctx); err != nil {
		return nil, err
	}
	return owner.create(ctx, req, next, tc)
}

// A task setting belongs to the tool below the transforms. A rename can
// take another tool's name without taking that tool's setting.
func (e *Extension) toolConfig(ctx context.Context, s *fastmcp.Server, name string) (toolConfig, bool) {
	if s != nil {
		if below, ok := s.ToolNameBeforeTransforms(ctx, name); ok {
			name = below
		}
	}
	tc, ok := e.cfg.tools[name]
	return tc, ok
}

// create starts a task for the call and returns its first state. The task
// is in the extension's table before create returns, so a tasks/get that
// follows finds it, as the extension requires. A call past MaxTasks or
// MaxTasksPerCaller is refused.
func (e *Extension) create(ctx context.Context, req *mcp.CallToolRequest, next fastmcp.ToolCallHandler, tc toolConfig) (mcp.Result, error) {
	snap, _ := fastmcp.Snapshot(ctx)
	params := *req.Params
	call := *req
	call.Params = &params
	now := time.Now()
	called, _ := ctx.Value(calledKey{}).(string)
	t := &task{
		id: newTaskID(), prefix: scopePrefix(ctx), called: called, created: now, updated: now,
		pollInterval: tc.pollInterval, leg: 1, state: legRunning,
		origin: ctx, next: next, req: &call, snap: snap,
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.life == nil {
		return nil, &jsonrpc.Error{
			Code:    jsonrpc.CodeInternalError,
			Message: "Background tasks need the tasks extension to be running; call Server.Start before serving, or serve with Server.Run.",
		}
	}
	if len(e.tasks) >= e.cfg.maxTasks {
		return nil, tooMany("Too many background tasks on this server: it holds %d, the most it may. Try again when some have ended and expired.", len(e.tasks))
	}
	held := 0
	for key := range e.tasks {
		if strings.HasPrefix(key, t.prefix+":") {
			held++
		}
	}
	if held >= e.cfg.maxPerCaller {
		return nil, tooMany("Too many background tasks for this caller: it holds %d, the most it may. Try again when some have ended and expired.", held)
	}
	e.tasks[t.prefix+":"+t.id] = t
	e.launch(t, &call)
	return &createResult{taskFields: t.fields(e.cfg.ttl), ResultType: "task"}, nil
}

// launch runs the task's current leg on its own goroutine. Legs share the
// extension's slots, so at most Concurrency run at once; a leg waiting for
// a slot is working. The leg's context keeps the values of the request
// that created the task, so the tool can reach its server, but not that
// request's cancellation: tasks/cancel and Stop end it. The caller holds
// e.mu.
//
// The request state of an input round lasts as long as the task is kept,
// so answers that arrive before the task expires work whatever the
// server's WithStateTTL is.
func (e *Extension) launch(t *task, req *mcp.CallToolRequest) {
	ctx, cancel := context.WithCancel(context.WithValue(context.WithoutCancel(t.origin), legKey{}, true))
	stopWithLife := context.AfterFunc(e.life, cancel)
	t.cancelLeg = cancel
	leg, slots, snap := t.leg, e.slots, t.snap
	sink := fastmcp.RequestSink{
		Progress: func(_ context.Context, _, _ float64, message string) {
			e.progress(t, leg, message)
		},
		StateTTL: e.cfg.ttl,
	}
	e.legs.Go(func() {
		defer stopWithLife()
		defer cancel()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
		}
		// A leg cancelled while it waited may also have won the slot,
		// because select picks among ready cases at random.
		if ctx.Err() != nil {
			return
		}
		res, err := runLeg(fastmcp.Detach(ctx, snap, sink), t.next, req)
		e.finish(t, leg, res, err)
	})
}

// runLeg runs a leg's call. A panic in it is logged with its stack and
// fails the task with the error the server sends for a panic in a call it
// serves, masked as the server masks errors, as the server does for a
// call in the foreground: nothing above the leg's goroutine recovers, so
// the panic would end the process.
func runLeg(ctx context.Context, next fastmcp.ToolCallHandler, req *mcp.CallToolRequest) (res mcp.Result, err error) {
	defer func() {
		if p := recover(); p != nil {
			// A leg's context comes from a request, so it has a server.
			s, _ := fastmcp.ServerFrom(ctx)
			s.Logger().Error("fastmcp: a request panicked",
				"method", "tools/call", "panic", fmt.Sprint(p), "stack", string(debug.Stack()))
			res, err = s.ErrorResponse(req, fmt.Errorf("fastmcp: the request panicked: %v", p))
		}
	}()
	return next(ctx, req)
}

// progress keeps a running leg's last progress message, which tasks/get
// reports as the task's statusMessage, as Python FastMCP reports Docket's.
func (e *Extension) progress(t *task, leg int, message string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if message != "" && t.leg == leg && t.state == legRunning {
		t.message = message
		t.updated = time.Now()
	}
}

// finish records how leg ended, unless the task was cancelled, or the
// extension stopped, while it ran.
func (e *Extension) finish(t *task, leg int, res mcp.Result, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.tasks[t.prefix+":"+t.id] != t || t.leg != leg || t.cancelled {
		return
	}
	t.record(res, err)
	t.updated = time.Now()
	e.setExpiry(t)
}

// setExpiry forgets t TTL after now, which is when it stopped running.
// The caller holds e.mu.
func (e *Extension) setExpiry(t *task) {
	e.clearExpiry(t)
	generation := t.generation
	t.expiry = time.AfterFunc(e.cfg.ttl, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.tasks[t.prefix+":"+t.id] == t && t.generation == generation {
			delete(e.tasks, t.prefix+":"+t.id)
		}
	})
}

// clearExpiry keeps t until setExpiry is called again. The caller holds
// e.mu.
func (e *Extension) clearExpiry(t *task) {
	t.generation++
	if t.expiry != nil {
		t.expiry.Stop()
		t.expiry = nil
	}
}

// lookup returns the task with id that the caller in ctx created, after
// the checks every tasks/* request gets: the client declared the tasks
// extension on it, and its Mcp-Name header, if any, names the task. The
// caller holds e.mu.
func (e *Extension) lookup(ctx context.Context, id string) (*task, error) {
	if !fastmcp.ClientSupportsExtension(ctx, ExtensionID) {
		return nil, missingCapability(fmt.Sprintf(
			"This request targets the tasks extension (%s); the client did not declare it for this request.", ExtensionID))
	}
	if err := checkTaskName(ctx, id); err != nil {
		return nil, err
	}
	t, ok := e.tasks[scopePrefix(ctx)+":"+id]
	if !ok {
		return nil, notFound(id)
	}
	return t, nil
}

// get answers tasks/get with the task, its result inline once it has
// completed.
func (e *Extension) get(ctx context.Context, p *taskParams) (*getResult, error) {
	e.mu.Lock()
	t, err := e.lookup(ctx, p.TaskID)
	if err != nil {
		e.mu.Unlock()
		return nil, err
	}
	view, name := t.view(e.cfg.ttl), t.called
	e.mu.Unlock()
	// Python FastMCP finds a completed task's tool again before it
	// returns the result, and refuses when the caller can no longer see
	// the tool, so a result does not outlive the caller's access to it.
	if view.Status == statusCompleted {
		if _, found := fastmcp.LookupTool(ctx, name); !found {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Component not found for task: tool:" + name}
		}
	}
	return view, nil
}

// update answers tasks/update: it records the answers to the task's
// outstanding input requests, and once every request has an answer, runs
// the next leg with them. Answers to keys the task is not waiting on are
// ignored, so a repeated update does nothing, as the extension requires.
// The next leg runs with the access token and Authorization header of
// the caller who answered, which is the same caller as the creator,
// because lookup finds only the creator's tasks, with a token the server
// has just verified.
func (e *Extension) update(ctx context.Context, p *updateParams) (*ackResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, err := e.lookup(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	if t.cancelled {
		return ack(), nil
	}
	matched, complete, err := t.answer(p.InputResponses)
	if err != nil {
		return nil, err
	}
	if !matched || !complete {
		return ack(), nil
	}
	token, _ := fastmcp.AccessToken(ctx)
	t.snap.AccessToken = token
	// The leg's Authorization header names the same token, for a tool
	// that sends it on.
	if t.snap.Header != nil {
		header := t.snap.Header.Clone()
		header.Del("Authorization")
		if values := fastmcp.AllHeaders(ctx).Values("Authorization"); len(values) > 0 {
			header["Authorization"] = values
		}
		t.snap.Header = header
	}
	req := t.nextCall()
	t.leg++
	t.state, t.message, t.requests, t.toolKeys, t.answers = legRunning, "", nil, nil, nil
	t.updated = time.Now()
	e.clearExpiry(t)
	e.launch(t, req)
	return ack(), nil
}

// cancel answers tasks/cancel. A task that has not ended is cancelled: its
// running leg's context is cancelled, its input requests are dropped, and
// tasks/get reports it cancelled from now on, whatever the leg does. A
// task that has ended stays as it ended.
func (e *Extension) cancel(ctx context.Context, p *taskParams) (*ackResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, err := e.lookup(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	if t.ended() {
		return ack(), nil
	}
	t.cancelled = true
	t.requests, t.toolKeys = nil, nil
	t.cancelLeg()
	t.updated = time.Now()
	e.setExpiry(t)
	return ack(), nil
}
