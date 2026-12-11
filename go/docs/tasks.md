---
title: Background tasks
description: Run long tool calls as background tasks that a client polls, answers input for, and cancels, with the tasks extension that Python FastMCP's fastmcp-tasks serves.
---

A tool call normally holds its request open until the tool returns. For
work that takes minutes, the `tasks` package answers the call at once
with a task instead, and runs the tool in the background. The client asks
for the task's state with `tasks/get` until it ends, answers the task's
input requests with `tasks/update`, and can stop it with `tasks/cancel`.
This is the `io.modelcontextprotocol/tasks` extension (SEP-2663), as
Python FastMCP's `fastmcp-tasks` package serves it, and the Go
[client](client.md) and Python FastMCP's client both follow its tasks.

## Running a tool as a task

Register a `tasks.New` extension with `fastmcp.WithExtension`, and name
each tool that runs as a task with `tasks.Tool`. The tool's own code does
not change. What it reports with `fastmcp.Progress` becomes the task's
status message. The server must be started, by `Server.Start` or
`Server.Run`, before it runs tasks, and `Server.Shutdown` cancels the
tasks that are running and waits for their handlers to return:

```go
s := fastmcp.New("reports", fastmcp.WithExtension(tasks.New(
	tasks.Tool("report", tasks.Optional),
)))
fastmcp.AddTool(s, "report", func(ctx context.Context, in month) (string, error) {
	fastmcp.Progress(ctx, 1, 2, "counting")
	return "report for " + in.Month, nil
})

ctx := context.Background()
if err := s.Start(ctx); err != nil {
	log.Fatal(err)
}
c, err := client.Connect(ctx, s.InMemory())
if err != nil {
	log.Fatal(err)
}
// The client follows the task to its result.
res, err := c.CallTool(ctx, "report", month{"May"})
if err != nil {
	log.Fatal(err)
}
block, _ := res.Content[0].(*mcp.TextContent)
fmt.Println(block.Text)
```

A tool's mode decides when its calls become tasks. A client opts in by
declaring the tasks extension, as the Go client does on every transport.

| Mode | Client declares the extension | Client does not |
| --- | --- | --- |
| `tasks.Forbidden` | Runs at once | Runs at once |
| `tasks.Optional` | Runs as a task | Runs at once |
| `tasks.Required` | Runs as a task | Error -32021, naming the extension |

A tool that `tasks.Tool` does not name runs at once, as with
`tasks.Forbidden`. Before it makes a task, the extension checks what the
call would check, as Python FastMCP does: a tool that does not exist, a
tool the caller may not see, and arguments that do not match the tool's
input schema get the call's own error at once, with no task.

A mode follows its tool through the server's [transforms](transforms.md):
`tasks.Tool("report", tasks.Required)` applies to the tool a transform
renames to `rep`, in the tools list and on a call, as Python FastMCP's
task setting stays on a transformed tool. A mode given under the name the
transform serves applies first. This differs from Python FastMCP, where
the setting belongs to the tool: when a transform renames `a` to `b` and
so shadows a tool `b`, `tasks.Tool("b", tasks.Required)` applies to the
`b` the server now serves, whose handler is `a`'s.

Only the client's own call becomes a task. A call that a handler makes
with `fastmcp.CallTool`, such as a search transform's `call_tool`,
returns its result to that handler, so it runs at once whatever the
client declared, and a `tasks.Required` tool refuses it with a tool
error, as in Python FastMCP. `fastmcp.CalledInProcess(ctx)` reports
whether a call is one that a handler made.

## Input

A task's tool asks for input the way any tool does, with
`fastmcp.Elicit` or `fastmcp.NeedInput`. The task's status turns
`input_required`, and `tasks/get` returns its input requests under keys
that start with the task's ID. Once the client has answered every request
with `tasks/update`, the tool runs again from the top with the answers, as
a tool does in a second round of a call:

```go
s := fastmcp.New("deploys", fastmcp.WithExtension(tasks.New(
	tasks.Tool("deploy", tasks.Required),
)))
// The task asks for approval: its status turns input_required, and
// it runs again with the answer once the client sends it.
fastmcp.AddTool(s, "deploy", func(ctx context.Context, _ struct{}) (string, error) {
	answer, err := fastmcp.Elicit[approval](ctx, "approve", "Deploy to production?")
	if err != nil {
		return "", err
	}
	if !answer.Accepted() || !answer.Value.Approved {
		return "not deployed", nil
	}
	return "deployed", nil
})
```

A client may answer some of the requests in one `tasks/update` and the
rest in another; the task waits for all of them. Answers to keys the task
did not ask for are ignored. The next round runs with the headers of the
call that created the task, except that the access token and the
`Authorization` header are those of the caller that sent the last
answers. Answers work for as long as the task is kept, whatever the
server's `fastmcp.WithStateTTL` is.

## How a task ends

| The tool | The task |
| --- | --- |
| Returns a result | `completed`, with the result |
| Returns an error | `completed`, with a result that has `isError: true`, as a call that is not a task |
| Returns a `*jsonrpc.Error` | `failed`, with the error's code, message, and data |
| Panics | `failed`, with the error the server sends for a panic in a call: `fastmcp: the request panicked: ...`, or `Internal server error` with `fastmcp.WithMaskErrorDetails`; the server logs the panic and its stack |
| Is cancelled with `tasks/cancel` | `cancelled`; the tool's context is cancelled |

Cancelling a task that has ended changes nothing. A task is kept for its
time to live after its last change, 15 minutes unless `tasks.TTL` says
otherwise; after that `tasks/get` answers that the task is not found. A
caller finds only the tasks that a caller with the same OAuth client ID
and subject created, and a caller with no token finds only the tasks of
other callers with no token. Over HTTP, a `tasks/*` request whose
`Mcp-Name` header names another task than its `taskId` is refused with
error -32020 and HTTP status 400, as `fastmcp.CheckRequestHeaders` refuses
it; a request without the header passes, as in Python FastMCP.

A task call whose `Mcp-Param-*` headers do not mirror its arguments is
refused with error -32020 and HTTP status 400 before a task is made, so
it counts against no limit. Once a task has completed, `tasks/get` finds
its tool again before it returns the result, as Python FastMCP does: when
the caller can no longer see the tool, it answers error -32603,
`Component not found for task: tool:<name>`. A tool the caller may not
see answers a task call as an unknown tool, on a mounted server too.

## Options

| Option | Default | What it sets |
| --- | --- | --- |
| `tasks.TTL(d)` | 15 minutes | How long a task is kept after its last change. |
| `tasks.Concurrency(n)` | 10 | How many tasks run at once; the rest wait their turn. |
| `tasks.PollInterval(d)` | 5 seconds | A tool option: how often a client should poll that tool's tasks. |
| `tasks.MaxTasks(n)` | 1000 | How many tasks the server holds at once, in every state, until each one's time to live ends. |
| `tasks.MaxTasksPerCaller(n)` | 100 | How many of those one caller holds. Every caller without a token is one caller. |

The first three are the defaults of Python FastMCP's tasks extension.
Python FastMCP has no limit on how many tasks it holds; the last two keep
one caller from filling the server's memory. A call past either limit is
refused with error -32000 and a message that says which limit it hit.

## What tools/list shows

The tools/list a client gets marks each tool that runs as a task with
`execution.taskSupport`, `"optional"` or `"required"`, as Python
FastMCP's `to_mcp_tool` does. A `tasks.Forbidden` tool, a tool with no
mode, and a tool whose provider [forbids tasks](#providers-that-forbid-tasks)
have no `execution` field. A mounted server's tool shows the mode its
calls run by, as the next section describes.

## Mounted servers

A server that [mounts](extending.md#mounting-servers) another runs the
mounted server's tasks too, as in Python FastMCP. When the client's call
reaches the parent and the parent's tasks extension has no `tasks.Tool`
for the tool, the mounted server's extension decides by its own mode,
under the tool's own name there, and the parent's extension holds the
task, where the client's `tasks/get` finds it. A `tasks.Tool` on the
parent, under the name with the namespace, wins. When the parent has no
tasks extension, the mounted server's tools run at once, and a
`tasks.Required` tool refuses the call with a tool error, because the
client cannot poll a server that does not serve the extension.

## Providers that forbid tasks

A [provider](extending.md#providers) that implements `tasks.Forbidder`
forbids tasks for the tools it names, and a call of such a tool runs at
once, as a `tasks.Forbidden` tool's does, whatever mode `tasks.Tool`
gives it. `fastmcp.ProxyProvider` is one, as Python FastMCP's proxy
forbids tasks for the tools it proxies: the proxied server runs the
call, so a task here would only wait on it. The extension asks the provider that serves the tool,
through namespaces, renames, and mounted servers, and passes the
provider's own name for the tool.

```go
func (relay) ForbidsTasks(context.Context, string) bool { return true }
```

## Limits

Tasks live in the server's memory, as with Python FastMCP's `memory://`
backend. A server that stops forgets them, and replicas behind a load
balancer do not share them, so serve tasks from one process. The server
does not send `notifications/tasks/status`; clients poll.
