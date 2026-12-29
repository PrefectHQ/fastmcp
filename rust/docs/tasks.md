---
title: Background tasks
description: Run a tool in the background and let the client poll, answer questions, or cancel it.
---

Use a task when a call may outlast the request that starts it. Add
`fastmcp-sdk-tasks` from the same revision as `fastmcp-sdk`. Register
`TasksExtension` on the server and mark the tool with `#[tool(task)]`.

```rust,no_run
use fastmcp::{FastMCP, tool, tools};
use fastmcp_tasks::TasksExtension;

/// Count the lines in the input.
#[tool(task)]
fn count_lines(text: String) -> usize {
    text.lines().count()
}

#[tokio::main]
async fn main() -> Result<(), fastmcp::Error> {
    FastMCP::new("reports")
        .tool(tools::of::<count_lines>())
        .extension(TasksExtension::new())
        .run_stdio()
        .await
}
```

## Choose a mode

By default a call runs directly. With `#[tool(task)]` or `Tool::task(true)`,
the server starts a task when the client declares
`io.modelcontextprotocol/tasks` on the request. Other clients get the
direct result. Use `#[tool(task = fastmcp::tools::TaskConfig::required())]`
to reject calls that lack the capability with error `-32021`.

The server that handles the request needs the extension even when the
tool belongs to a mounted server. Clients can discover the extension on
the server. The `tools/list` response omits `execution.taskSupport`, so
tell clients which tools require it.

[Renaming a tool](transforms.md) keeps its task mode and poll interval.
Submit the name and arguments that `tools/list` advertises. The worker
applies the same transforms as a direct call.

## Follow a task

The call returns a task ID. Poll `tasks/get` with that ID. The default
poll interval is five seconds. Set a different interval on the tool with
`TaskConfig::optional().poll_interval(duration)`. A completed task
includes the tool result, including any `isError` result. A failed task
includes the protocol error. To stop a task, send `tasks/cancel`.

When the status is `input_required`, answer the keys in `inputRequests`
with `tasks/update`. After all answers arrive, the server runs the tool
from the beginning with the answers. Ask for input before making changes
that should happen only once. Each run looks up the tool again and checks
the original caller's access. A replacement tool must also allow tasks.
The server checks the current caller's access before accepting an answer
or returning a status, question, failure, or result.

If a worker stops or loses its result, the next poll reports a failure
once the server can read the task store again. When a server accepts
answers, another replica can see the update before the new run reaches
the queue. Replicas allow five seconds for that submission. If the run
is still missing, the task fails. Check the tool's effects before retrying
the call. It may have finished its work before losing the result.

Each question has a fixed deadline. The server signs the input state
when it asks and gives that state the configured task lifetime, 15 minutes
by default. Polling extends the Redis record's lifetime. It cannot extend
the deadline in the signature. The worker checks when the server recorded
the last answer. An answer recorded before the deadline stays valid even
if the worker picks it up later.

## Run workers

The server starts a worker with its [lifespan](running.md). If you embed
`http_service` in your own application, call `FastMCP::start` and keep the
returned handle until shutdown.

The default `memory://` docket is private to each server lifespan. This
keeps a mounted server's worker from picking up calls that only the
parent can route. Set the same docket name explicitly to share tasks in
one process.

For replicas, configure the same Redis URL, docket name, server name, and
tool registrations. Set `FASTMCP_REQUEST_STATE_KEY` to the same secret
of at least 32 bytes across replicas of a server. Do the same for each
mounted server. By default each server signs input state with its own
random key, so a worker on another replica cannot verify the answer. See
[elicitation](elicitation.md) for key rotation.

Protect Redis as you would your bearer tokens. The records include
unencrypted HTTP headers, credentials, tool arguments, answers, and
results.

| Setting | Default |
| --- | --- |
| `FASTMCP_DOCKET_URL` | `memory://` |
| `FASTMCP_DOCKET_NAME` | Private for `memory://`, otherwise `fastmcp` |
| `FASTMCP_DOCKET_WORKER_NAME` | Docket chooses a worker name |
| `FASTMCP_DOCKET_CONCURRENCY` | 10 tasks per worker |
| `FASTMCP_DOCKET_EXECUTION_TTL` | 900 seconds |

Set concurrency to a positive integer and the TTL to at least one
millisecond. Invalid environment settings fall back to the defaults.
Polling or changing a task refreshes its lifetime. All records count
until they expire, including completed and cancelled tasks. If the record
expires while work is queued or running, that work still counts until
the worker drains it or Docket confirms cancellation.

By default the server holds 1,000 tasks overall and 100 per caller. A caller is a
client ID and subject pair. Anonymous clients share one limit. Set
`max_tasks` and `max_tasks_per_caller` on the extension to change the
limits. The server rejects new tasks over either limit with `-32000`.
