//! The extension: its settings, its lifespan, and the `tools/call`
//! interceptor that decides whether a call runs as a task.

use std::{
    sync::{Arc, Mutex, PoisonError},
    time::Duration,
};

use docket::{Docket, Worker};
use fastmcp::{
    CancellationToken, Context, ProtocolError, ServerHandle,
    extension::{Method, ServerExtension, StartError, ToolCallNext},
    middleware::RequestError,
    protocol::{
        CallToolRequestParams, CallToolResponse, CreateTaskResult, ErrorCode, ErrorData,
        TASKS_EXTENSION_ID, Task, TaskStatus,
    },
    tools::{TaskConfig, TaskMode},
};
use tokio::task::JoinHandle;

use crate::{
    ids,
    leg::{self, Leg},
    methods,
    store::{self, LegState, Outcome, Refused, Store},
};

/// Python `FastMCP`'s defaults, and the limits it lacks: a task is kept 15
/// minutes after its last change, 10 tasks run at once, and the server
/// holds at most 1000 tasks, 100 of them for one caller.
const DEFAULT_TTL: Duration = Duration::from_mins(15);
const DEFAULT_CONCURRENCY: usize = 10;
const DEFAULT_MAX_TASKS: u64 = 1000;
const DEFAULT_MAX_TASKS_PER_CALLER: u64 = 100;

/// The `io.modelcontextprotocol/tasks` server extension, which runs the
/// calls of tools that declare a [`TaskConfig`] as background tasks on a
/// docket, as Python `FastMCP`'s `TasksExtension` does.
///
/// Register one with [`FastMCP::extension`](fastmcp::FastMCP::extension).
/// Its worker starts with the server's lifespan, so a server that runs
/// tasks must be started: `run_stdio`, `run_http`, and the in-memory
/// client start it, and an application that serves
/// [`http_service`](fastmcp::FastMCP::http_service) calls
/// [`FastMCP::start`](fastmcp::FastMCP::start).
#[derive(Debug)]
pub struct TasksExtension {
    url: String,
    name: Option<String>,
    worker_name: Option<String>,
    concurrency: usize,
    ttl: Duration,
    max_tasks: u64,
    max_tasks_per_caller: u64,
    live: Arc<Mutex<Option<Arc<Live>>>>,
}

/// What a started extension runs with.
#[derive(Debug)]
pub(crate) struct Live {
    pub(crate) server: ServerHandle,
    pub(crate) store: Store,
    /// Cancelled when the extension stops, which ends every running leg.
    pub(crate) stop: CancellationToken,
    worker: Mutex<Option<JoinHandle<docket::Result<()>>>>,
}

impl Default for TasksExtension {
    fn default() -> Self {
        Self::new()
    }
}

impl TasksExtension {
    /// An extension with Python `FastMCP`'s defaults, read from the same
    /// environment variables: `FASTMCP_DOCKET_URL` (`memory://`),
    /// `FASTMCP_DOCKET_NAME` (private for `memory://`, otherwise `fastmcp`),
    /// `FASTMCP_DOCKET_WORKER_NAME`,
    /// `FASTMCP_DOCKET_CONCURRENCY` (10), and
    /// `FASTMCP_DOCKET_EXECUTION_TTL` in seconds (900).  A value that does
    /// not parse is logged and the default used.  The builder methods
    /// override them.
    pub fn new() -> Self {
        Self::from_env(|name| std::env::var(name).ok())
    }

    fn from_env(var: impl Fn(&str) -> Option<String>) -> Self {
        fn setting<T>(
            var: &impl Fn(&str) -> Option<String>,
            name: &str,
            parse: impl FnOnce(&str) -> Option<T>,
        ) -> Option<T> {
            let value = var(name)?;
            let parsed = parse(value.trim());
            if parsed.is_none() {
                tracing::warn!(variable = name, "invalid docket setting, using the default");
            }
            parsed
        }
        let concurrency = setting(&var, "FASTMCP_DOCKET_CONCURRENCY", |value| {
            value.parse::<usize>().ok().filter(|n| *n > 0)
        });
        let ttl = setting(&var, "FASTMCP_DOCKET_EXECUTION_TTL", |value| {
            Duration::try_from_secs_f64(value.parse().ok()?)
                .ok()
                .filter(|ttl| ttl.as_millis() > 0)
        });
        Self {
            url: var("FASTMCP_DOCKET_URL").unwrap_or_else(|| "memory://".to_owned()),
            name: var("FASTMCP_DOCKET_NAME"),
            worker_name: var("FASTMCP_DOCKET_WORKER_NAME"),
            concurrency: concurrency.unwrap_or(DEFAULT_CONCURRENCY),
            ttl: ttl.unwrap_or(DEFAULT_TTL),
            max_tasks: DEFAULT_MAX_TASKS,
            max_tasks_per_caller: DEFAULT_MAX_TASKS_PER_CALLER,
            live: Arc::default(),
        }
    }

    /// The docket's URL: `memory://` for an in-process Redis, which keeps
    /// tasks in this process only, or `redis://`, `rediss://`, and the
    /// other URLs docket takes, so that replicas share tasks.
    #[must_use]
    pub fn url(mut self, url: impl Into<String>) -> Self {
        self.url = url.into();
        self
    }

    /// The docket's name.  Servers on one URL with one name share tasks.
    #[must_use]
    pub fn name(mut self, name: impl Into<String>) -> Self {
        self.name = Some(name.into());
        self
    }

    /// The name of this server's docket worker.  docket names it after the
    /// host and process by default.
    #[must_use]
    pub fn worker_name(mut self, name: impl Into<String>) -> Self {
        self.worker_name = Some(name.into());
        self
    }

    /// How many tasks this server's worker runs at once; the others wait,
    /// working, for a turn.
    #[must_use]
    pub fn concurrency(mut self, tasks: usize) -> Self {
        self.concurrency = tasks;
        self
    }

    /// How long a task is kept after its last change or its last
    /// `tasks/get`, which clients read as `ttlMs`.  After it, `tasks/get`
    /// answers that the task is not found.
    #[must_use]
    pub fn execution_ttl(mut self, ttl: Duration) -> Self {
        self.ttl = ttl;
        self
    }

    /// How many tasks the server holds at once. Every task counts until
    /// its record expires and its queued or running work ends.
    /// A call that would make one more is refused with error
    /// -32000.  The default is 1000; Python `FastMCP` has no limit.
    #[must_use]
    pub fn max_tasks(mut self, tasks: u64) -> Self {
        self.max_tasks = tasks;
        self
    }

    /// How many tasks one caller holds at once, as
    /// [`max_tasks`](Self::max_tasks) counts them.  A caller is a token's
    /// client ID and subject, and every caller without a token is one
    /// caller.  The default is 100.
    #[must_use]
    pub fn max_tasks_per_caller(mut self, tasks: u64) -> Self {
        self.max_tasks_per_caller = tasks;
        self
    }

    pub(crate) fn live(&self) -> Option<Arc<Live>> {
        self.live
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone()
    }

    fn check(&self) -> Result<(), String> {
        if self.concurrency == 0 || self.max_tasks == 0 || self.max_tasks_per_caller == 0 {
            return Err(
                "concurrency, max_tasks, and max_tasks_per_caller must each be at least 1"
                    .to_owned(),
            );
        }
        if self.ttl.as_millis() == 0 {
            return Err("the execution TTL must be at least one millisecond".to_owned());
        }
        Ok(())
    }
}

/// Marks a call that a server's tasks extension has decided on, so that
/// the tasks extension of a server mounted on it passes the call on: only
/// the client's own call becomes a task, on the server it called.
#[derive(Clone)]
pub(crate) struct Claimed(pub(crate) ServerHandle);

impl ServerExtension for TasksExtension {
    fn identifier(&self) -> &str {
        TASKS_EXTENSION_ID
    }

    fn methods(&self) -> Vec<Method> {
        methods::all(&self.live)
    }

    /// Runs the call as a task when its tool's mode and the client's
    /// request say so, and passes it on otherwise.  It first finds the
    /// tool the call would reach, so a tool the caller may not see, and
    /// arguments that do not fit the tool's input schema, get the call's
    /// own error at once, with no task, as in Python.
    async fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> Result<CallToolResponse, RequestError> {
        let server = ctx.server().clone();
        if ctx
            .get::<Claimed>()
            .is_some_and(|claimed| claimed.0 != server)
        {
            return next.run(params, ctx).await;
        }
        ctx.insert(Claimed(server.clone()));
        let Some(found) = server.find_tool(&params.name, &ctx).await else {
            return next.run(params, ctx).await;
        };
        if !found.task.supports_tasks() {
            return next.run(params, ctx).await;
        }
        if !ctx.client_supports_extension(TASKS_EXTENSION_ID) {
            if found.task.mode() == TaskMode::Required {
                let message = format!(
                    "Tool '{}' requires the tasks extension ({TASKS_EXTENSION_ID}); the client did not declare it for this request.",
                    params.name
                );
                return Err(missing_capability(message).into());
            }
            return next.run(params, ctx).await;
        }
        // A handler can deserialize values outside its advertised bounds.
        // Passing those to dispatch would run a required task inline.
        if let Some(problem) = found.argument_problem(params.arguments.as_ref()) {
            return Err(RequestError::new(problem));
        }
        let live = self
            .live()
            .ok_or_else(|| ProtocolError::internal(NOT_RUNNING))?;
        let version = fastmcp::auth::Component::Tool(&found.definition).version();
        Ok(create(&live, params, &ctx, found.task, version).await?)
    }

    async fn start(&self, server: ServerHandle) -> Result<(), StartError> {
        self.check()?;
        // All workers on the same docket can claim its jobs. Unrelated
        // servers in one process can have different tools, even a parent
        // and child that mount those tools under different names.
        let name = self.name.clone().unwrap_or_else(|| {
            if self.url == "memory://" {
                format!("fastmcp-{}", ids::task_id())
            } else {
                "fastmcp".to_owned()
            }
        });
        let docket = Docket::builder(name, &self.url)
            .execution_ttl(self.ttl)
            .connect()
            .await?;
        let store = Store {
            docket: docket.clone(),
            ttl: self.ttl,
            max_tasks: self.max_tasks,
            max_per_caller: self.max_tasks_per_caller,
        };
        let live = Arc::new(Live {
            server,
            store,
            stop: CancellationToken::new(),
            worker: Mutex::default(),
        });
        // The handler holds the extension weakly, since the docket it is
        // registered on is part of the extension.
        let handler = Arc::downgrade(&live);
        docket.register(move |run, leg: Leg| leg::run(handler.upgrade(), run, leg));
        let mut worker = Worker::new(docket).concurrency(self.concurrency);
        if let Some(name) = &self.worker_name {
            worker = worker.name(name);
        }
        let running = tokio::spawn(run_worker(worker, live.stop.clone()));
        *live.worker.lock().unwrap_or_else(PoisonError::into_inner) = Some(running);
        *self.live.lock().unwrap_or_else(PoisonError::into_inner) = Some(live);
        Ok(())
    }

    /// Stops the worker: every running task's tool is cancelled, and the
    /// stop waits for each to return.  A task it stopped reports that it
    /// failed.
    async fn stop(&self) {
        let live = self
            .live
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .take();
        let Some(live) = live else {
            return;
        };
        live.stop.cancel();
        let worker = live
            .worker
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .take();
        if let Some(worker) = worker {
            let _ = worker.await;
        }
        if self.name.is_none() && self.url == "memory://" {
            // Store errors are logged at the source. Shutdown has no
            // request on which to return a protocol error.
            let _ = live.store.clear_private().await;
        }
    }
}

/// Report terminal errors immediately. The server joins the worker only
/// on shutdown, which might be much later.
async fn run_worker(worker: Worker, stop: CancellationToken) -> docket::Result<()> {
    let result = worker.run_until(stop.cancelled_owned()).await;
    if let Err(error) = &result {
        tracing::error!(%error, "the tasks extension's worker stopped");
    }
    result
}

/// Makes the task for a call: its record, then its first leg on the
/// docket.  The record is written before the result returns, so a
/// `tasks/get` that follows finds the task.
async fn create(
    live: &Live,
    params: CallToolRequestParams,
    ctx: &Context,
    config: TaskConfig,
    tool_version: Option<&str>,
) -> Result<CallToolResponse, ProtocolError> {
    let keyspace = ids::keyspace(ctx);
    let id = ids::task_id();
    let key = live.store.record_key(&keyspace, &id);
    let base = format!("{keyspace}:{id}:tool:{}", ids::quote(&params.name));
    let now = ids::now_micros();
    let poll_ms = u64::try_from(config.interval().as_millis()).unwrap_or(u64::MAX);
    let snapshot = serde_json::to_string(&ctx.snapshot()).map_err(store::store_failed)?;
    let fields = [
        ("version", "1".to_owned()),
        ("id", id.clone()),
        ("name", params.name.to_string()),
        ("tool_version", tool_version.unwrap_or_default().to_owned()),
        ("created", now.to_string()),
        ("updated", now.to_string()),
        ("poll", poll_ms.to_string()),
        ("leg", "1".to_owned()),
        ("base", base.clone()),
        ("arguments", store::json_field(params.arguments.as_ref())),
        ("snapshot", snapshot),
        ("state", LegState::Running.as_str().to_owned()),
    ];
    match live.store.create(&keyspace, &key, &fields).await? {
        Some(Refused::Server(held)) => return Err(too_many("on this server", held)),
        Some(Refused::Caller(held)) => return Err(too_many("for this caller", held)),
        None => {}
    }
    leg::enqueue(live, &key, &base, 1).await?;
    let task = Task::new(id, TaskStatus::Working, ids::iso(now), ids::iso(now))
        .with_ttl_ms(u64::try_from(live.store.ttl.as_millis()).unwrap_or(u64::MAX))
        .with_poll_interval_ms(poll_ms);
    Ok(CallToolResponse::Task(CreateTaskResult::new(task)))
}

/// A call refused past one of the limits, with the code
/// `RateLimitingMiddleware` refuses a request over its limit with.
fn too_many(whose: &str, held: u64) -> ProtocolError {
    let message = format!(
        "Too many background tasks {whose}: it holds {held}, the most it may. Try again when some have ended and expired."
    );
    ErrorData::new(ErrorCode(-32000), message, None).into()
}

/// The protocol's error for a request that needs the client to declare the
/// tasks extension.
pub(crate) fn missing_capability(message: String) -> ProtocolError {
    let data = serde_json::json!({
        "requiredCapabilities": { "extensions": { TASKS_EXTENSION_ID: {} } }
    });
    ErrorData::new(
        ErrorCode::MISSING_REQUIRED_CLIENT_CAPABILITY,
        message,
        Some(data),
    )
    .into()
}

/// The error for a task call that reaches an extension that has not
/// started, which a server that serves has done.
const NOT_RUNNING: &str =
    "Background tasks need the tasks extension to be running; start the server before it serves.";

/// The record of a task that failed before any leg ran.
pub(crate) fn failed_outcome(error: &ProtocolError) -> Outcome {
    let error = ErrorData::from(error.clone());
    let value = serde_json::to_value(error).unwrap_or_default();
    Outcome::Error(value.as_object().cloned().unwrap_or_default())
}

#[cfg(test)]
mod tests;
