//! [`EventsExtension`]: the event types a server offers, and the requests
//! that list, poll, stream, and subscribe to them.

use std::{
    collections::{BTreeMap, HashMap},
    sync::{Arc, Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use fastmcp::{
    AccessToken, CancellationToken, Context, RequestSnapshot, ServerHandle,
    extension::{Method, ServerExtension, StartError},
    protocol::JsonObject,
};
use schemars::{JsonSchema, generate::SchemaSettings};
use serde::{Serialize, de::DeserializeOwned};
use serde_json::{Value, json};
use tokio::sync::Notify;
use tokio_util::task::TaskTracker;

use crate::{
    BoxError, Error, EventError, EventLog, EventType, MemoryLog, Payload, RESOURCE_EXHAUSTED,
    log::SharedLog,
    registration::{Arguments, Filter, Registration},
    source::{Source, SourceFn},
    types::to_object,
    webhooks::Webhooks,
};

/// The identifier of the events extension (SEP-3415).
pub const EXTENSION_ID: &str = "io.modelcontextprotocol/events";

/// How long clients wait between polls, and how often a stream reads an
/// event type that has a reader, unless the builder sets another.
pub const DEFAULT_POLL_INTERVAL: Duration = Duration::from_secs(30);

/// The default cap on open streams per authenticated caller.
pub const DEFAULT_STREAMS_PER_CALLER: usize = 100;
/// The default cap on open streams in total.
pub const DEFAULT_MAX_STREAMS: usize = 10_000;

/// Serves the events extension (SEP-3415), as Python `FastMCP`'s
/// `EventsExtension` does: event types a client lists with `events/list`,
/// reads with `events/poll`, and subscribes to with `events/stream`, which
/// holds the request open and pushes each event as it arrives, or by
/// webhook with `events/subscribe` when the builder sets
/// [`webhooks`](EventsBuilder::webhooks).
///
/// Declare event types with [`event`](Self::event) and
/// [`filtered_event`](Self::filtered_event), and register the extension
/// with [`FastMCP::extension`](fastmcp::FastMCP::extension).  It is cheap to
/// clone, and every clone is the same extension, so the application keeps
/// one to declare types and emit events.
///
/// Events come from a reader that reads an upstream's history from a
/// cursor (see [`EventType::reader`]), or are recorded in the extension's
/// [`EventLog`] by [`EventType::emit`], directly or from a
/// [source](Self::source) the extension runs.  `events/poll` answers each
/// request on its own, so the server keeps no subscription state for it.
///
/// The server's lifespan runs the sources and the webhook sender.  Open
/// streams end when the server shuts down, with error -32000, which
/// clients read as a stream cut off and reopen from their cursor.
#[derive(Clone)]
pub struct EventsExtension {
    shared: Arc<Shared>,
}

impl std::fmt::Debug for EventsExtension {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let types = lock(&self.shared.types);
        f.debug_struct("EventsExtension")
            .field("types", &types.keys().collect::<Vec<_>>())
            .finish_non_exhaustive()
    }
}

/// Builds an [`EventsExtension`] with settings other than the defaults.
#[must_use]
pub struct EventsBuilder {
    poll_interval: Duration,
    push: bool,
    log: Option<SharedLog>,
    run_sources: bool,
    streams_per_caller: usize,
    max_streams: usize,
    webhooks: Option<Webhooks>,
}

impl std::fmt::Debug for EventsBuilder {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("EventsBuilder")
            .field("poll_interval", &self.poll_interval)
            .field("push", &self.push)
            .field("run_sources", &self.run_sources)
            .finish_non_exhaustive()
    }
}

impl EventsBuilder {
    /// How long clients wait between polls, and how often a stream reads an
    /// event type that has a reader.  The default is
    /// [`DEFAULT_POLL_INTERVAL`]; the shortest is one millisecond, so a
    /// stream never reads in a loop.
    pub fn poll_interval(mut self, interval: Duration) -> Self {
        self.poll_interval = interval.max(Duration::from_millis(1));
        self
    }

    /// Stops offering `events/stream`, for a host that cannot keep a
    /// response stream open.  `events/stream` then answers -32026.
    pub fn without_push(mut self) -> Self {
        self.push = false;
        self
    }

    /// Keeps emitted events in `log` instead of the default [`MemoryLog`]
    /// of [`DEFAULT_BUFFER`](crate::DEFAULT_BUFFER) events per type, such as
    /// a log that replicas share.
    pub fn log(mut self, log: impl EventLog) -> Self {
        self.log = Some(Arc::new(log));
        self
    }

    /// Stops the server running the sources in its lifespan, for a host
    /// that cannot run work between requests; another process runs them
    /// with [`EventsExtension::run_sources`] against a shared log.
    pub fn without_sources(mut self) -> Self {
        self.run_sources = false;
        self
    }

    /// Caps the streams open at once: `per_caller` for each authenticated
    /// caller, keyed by the token's client ID, issuer, and subject, and
    /// `total` for the server.  A stream past either cap is refused with
    /// [`RESOURCE_EXHAUSTED`].  Zero turns a cap off.  Callers without a
    /// token count only toward the total.  The defaults are
    /// [`DEFAULT_STREAMS_PER_CALLER`] and [`DEFAULT_MAX_STREAMS`].
    pub fn stream_limits(mut self, per_caller: usize, total: usize) -> Self {
        self.streams_per_caller = per_caller;
        self.max_streams = total;
        self
    }

    /// Offers webhook delivery: `events/subscribe` and `events/unsubscribe`,
    /// and signed POSTs of each subscription's events.
    pub fn webhooks(mut self, webhooks: Webhooks) -> Self {
        self.webhooks = Some(webhooks);
        self
    }

    /// The extension.
    pub fn build(self) -> EventsExtension {
        EventsExtension {
            shared: Arc::new(Shared {
                poll_interval: self.poll_interval,
                push: self.push,
                log: self.log.unwrap_or_else(|| Arc::new(MemoryLog::default())),
                run_sources: self.run_sources,
                streams_per_caller: self.streams_per_caller,
                max_streams: self.max_streams,
                webhooks: self.webhooks,
                types: Mutex::default(),
                sources: Mutex::default(),
                streams: Mutex::default(),
                emitted: Arc::new(Notify::new()),
                server: Mutex::default(),
                running: Mutex::default(),
            }),
        }
    }
}

/// What every clone of an extension shares.
pub(crate) struct Shared {
    pub(crate) poll_interval: Duration,
    pub(crate) push: bool,
    pub(crate) log: SharedLog,
    run_sources: bool,
    streams_per_caller: usize,
    max_streams: usize,
    pub(crate) webhooks: Option<Webhooks>,
    types: Mutex<BTreeMap<String, Arc<Registration>>>,
    sources: Mutex<Vec<Source>>,
    /// Open streams, in total under `""` and per caller under its principal.
    streams: Mutex<HashMap<String, usize>>,
    /// Woken after each emit, for the webhook sender.
    pub(crate) emitted: Arc<Notify>,
    /// The server the extension was started with, for webhook delivery's
    /// contexts.
    server: Mutex<Option<ServerHandle>>,
    /// What `start` started, which `stop` ends.
    running: Mutex<Option<(CancellationToken, TaskTracker)>>,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    // Every value behind these locks changes in one statement, so a panic
    // cannot leave one half changed.
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

impl Default for EventsExtension {
    fn default() -> Self {
        Self::new()
    }
}

impl EventsExtension {
    /// An extension with the default settings.
    pub fn new() -> Self {
        Self::builder().build()
    }

    /// A builder for an extension with other settings.
    pub fn builder() -> EventsBuilder {
        EventsBuilder {
            poll_interval: DEFAULT_POLL_INTERVAL,
            push: true,
            log: None,
            run_sources: true,
            streams_per_caller: DEFAULT_STREAMS_PER_CALLER,
            max_streams: DEFAULT_MAX_STREAMS,
            webhooks: None,
        }
    }

    pub(crate) fn shared(&self) -> &Arc<Shared> {
        &self.shared
    }

    /// Declares the event type `name`, with payloads of type `T` and no
    /// subscription arguments.  Its description in `events/list` is `T`'s
    /// doc comment until [`EventType::description`] sets another.
    ///
    /// # Errors
    ///
    /// [`Error::DuplicateEvent`] when the name is taken, and
    /// [`Error::InvalidEvent`] when the name is empty or `T`'s schema is
    /// not an object's.
    pub fn event<T: Payload>(&self, name: impl Into<String>) -> Result<EventType<T>, Error> {
        self.define::<T>(name.into(), None)
    }

    /// Declares the event type `name`, with payloads of type `T` and
    /// subscription arguments of type `A`, whose schema `events/list`
    /// lists as the type's input schema.  Mark an argument with
    /// `#[schemars(extend("x-mcp-header" = "Repo"))]` to have clients send
    /// it in an `Mcp-Param-Repo` header, which the server checks.
    ///
    /// `filter` runs for each event and subscription, and returns what that
    /// subscription receives: the event as it is, a changed copy, or `None`
    /// to skip it, as a Python event model's `for_subscription` does.  It
    /// gets the request's context, or during webhook delivery a context
    /// whose [`access_token`](Context::access_token) is the subscriber's,
    /// so it can keep each caller to its own events.  An error reaches the
    /// client as a reader's does: an [`EventError`] with
    /// [`FORBIDDEN`](crate::FORBIDDEN), [`NOT_FOUND`](crate::NOT_FOUND), or
    /// [`UNSUPPORTED`](crate::UNSUPPORTED) ends a stream or webhook
    /// subscription, and any other error reaches the client as an internal
    /// error.
    ///
    /// # Errors
    ///
    /// The errors of [`event`](Self::event), and [`Error::InvalidEvent`]
    /// when `A`'s schema is not an object's or an `x-mcp-header`
    /// annotation is invalid.
    pub fn filtered_event<T, A, F>(
        &self,
        name: impl Into<String>,
        filter: F,
    ) -> Result<EventType<T>, Error>
    where
        T: Payload,
        A: Serialize + DeserializeOwned + JsonSchema + Send + Sync + 'static,
        F: Fn(&Context, T, &A) -> Result<Option<T>, BoxError> + Send + Sync + 'static,
    {
        let name = name.into();
        let schema = schema_for::<A>();
        check_arguments(&name, &schema)?;
        let known = known_properties(&schema);
        let arguments: Arguments = Arc::new(move |raw: &JsonObject| {
            // Python refuses an argument its hook has no parameter for, and
            // serde would drop it without a word.
            if let Some(extra) = known
                .as_ref()
                .and_then(|known| raw.keys().find(|k| !known.contains(*k)))
            {
                return Err(format!("{extra}: Unexpected keyword argument"));
            }
            let arguments: A =
                serde_json::from_value(Value::Object(raw.clone())).map_err(|e| e.to_string())?;
            to_object(&arguments)
        });
        let filter: Filter = Arc::new(move |ctx: &Context, data: JsonObject, raw: &JsonObject| {
            let event: T = serde_json::from_value(Value::Object(data))?;
            // `raw` came out of `A` in `arguments`, so it reads back.
            let arguments: A = serde_json::from_value(Value::Object(raw.clone()))?;
            let Some(kept) = filter(ctx, event, &arguments)? else {
                return Ok(None);
            };
            Ok(Some(to_object(&kept)?))
        });
        self.define::<T>(name.clone(), Some((schema, arguments, filter)))
    }

    fn define<T: Payload>(
        &self,
        name: String,
        input: Option<(JsonObject, Arguments, Filter)>,
    ) -> Result<EventType<T>, Error> {
        let payload = schema_for::<T>();
        check_payload(&name, &payload)?;
        let mut types = lock(&self.shared.types);
        if types.contains_key(&name) {
            return Err(Error::DuplicateEvent(name));
        }
        let registration = Arc::new(Registration::new(
            name.clone(),
            payload,
            input,
            Arc::clone(&self.shared.log),
            Arc::clone(&self.shared.emitted),
        ));
        types.insert(name, Arc::clone(&registration));
        Ok(EventType::new(registration))
    }

    /// The event type named `name`.
    pub(crate) fn registration(&self, name: &str) -> Option<Arc<Registration>> {
        lock(&self.shared.types).get(name).cloned()
    }

    /// Every event type, sorted by name.
    pub(crate) fn registrations(&self) -> Vec<Arc<Registration>> {
        lock(&self.shared.types).values().cloned().collect()
    }

    /// Registers `source`, an async function that listens to an outside
    /// stream and emits what it hears, under `name`.  The extension runs
    /// each source once for the server's lifespan, not once per
    /// subscriber, and restarts it with a backoff whenever it fails or
    /// returns.  Replicas that share a log take turns through it: one runs
    /// a source at a time, and another takes over if that one goes away.
    ///
    /// The function gets an [`EventFeed`](crate::EventFeed) with the
    /// position it last saved upstream, so it resumes where it left off.
    ///
    /// # Errors
    ///
    /// [`Error::DuplicateSource`] when the name is taken.
    pub fn source<F, Fut>(&self, name: impl Into<String>, source: F) -> Result<(), Error>
    where
        F: Fn(crate::EventFeed) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<(), BoxError>> + Send + 'static,
    {
        let name = name.into();
        let mut sources = lock(&self.shared.sources);
        if sources.iter().any(|s| s.name == name) {
            return Err(Error::DuplicateSource(name));
        }
        let run: SourceFn = Arc::new(move |feed| Box::pin(source(feed)));
        sources.push(Source { name, run });
        Ok(())
    }

    /// Runs every source until the returned future is dropped, outside the
    /// server's lifespan: for a worker process that feeds a shared log
    /// while the replicas that serve clients are built
    /// [`without_sources`](EventsBuilder::without_sources).
    pub async fn run_sources(&self) {
        let cancel = CancellationToken::new();
        let tracker = TaskTracker::new();
        let _stop = cancel.clone().drop_guard();
        self.start_sources(&cancel, &tracker);
        tracker.close();
        tracker.wait().await;
    }

    fn start_sources(&self, cancel: &CancellationToken, tracker: &TaskTracker) {
        let sources = lock(&self.shared.sources).clone();
        for source in sources {
            let log = Arc::clone(&self.shared.log);
            tracker.spawn(crate::source::supervise(log, source, cancel.clone()));
        }
    }

    /// A context for work done on behalf of a webhook subscriber, whose
    /// [`access_token`](Context::access_token) is the subscriber's identity
    /// with an empty token string, since bearer tokens are not kept at
    /// rest.  `None` before the extension starts.
    pub(crate) fn subscriber_context(
        &self,
        identity: Option<&AccessToken>,
        cancel: CancellationToken,
    ) -> Option<Context> {
        let server = lock(&self.shared.server).clone()?;
        let snapshot: RequestSnapshot = serde_json::from_value(json!({
            "requestId": 0,
            "method": "events/deliver",
            "meta": {},
            "httpHeaders": null,
            "accessToken": identity,
        }))
        .ok()?;
        Context::detached(&server, snapshot, (), cancel).ok()
    }

    /// Takes a place for a stream of the caller in `ctx`, and returns the
    /// guard that gives it back, or -32025 when the caller or the server is
    /// at its cap.
    pub(crate) fn open_stream(&self, ctx: &Context) -> Result<StreamPlace, EventError> {
        let caller = ctx.access_token().map(|token| principal(&token));
        let mut streams = lock(&self.shared.streams);
        let total = streams.get("").copied().unwrap_or_default();
        if self.shared.max_streams > 0 && total >= self.shared.max_streams {
            return Err(EventError::new(
                RESOURCE_EXHAUSTED,
                "This server has as many event streams open as it allows",
            ));
        }
        let own = caller
            .as_ref()
            .map_or(0, |c| streams.get(c).copied().unwrap_or_default());
        if caller.is_some()
            && self.shared.streams_per_caller > 0
            && own >= self.shared.streams_per_caller
        {
            return Err(EventError::new(
                RESOURCE_EXHAUSTED,
                "This client has as many event streams open as it allows",
            ));
        }
        let keys: Vec<String> = std::iter::once(String::new()).chain(caller).collect();
        for key in &keys {
            *streams.entry(key.clone()).or_default() += 1;
        }
        Ok(StreamPlace {
            shared: Arc::clone(&self.shared),
            keys,
        })
    }
}

/// A place an open stream holds, given back when it is dropped.
pub(crate) struct StreamPlace {
    shared: Arc<Shared>,
    keys: Vec<String>,
}

impl Drop for StreamPlace {
    fn drop(&mut self) {
        let mut streams = lock(&self.shared.streams);
        for key in &self.keys {
            let count = streams.entry(key.clone()).or_default();
            *count = count.saturating_sub(1);
            if *count == 0 {
                streams.remove(key);
            }
        }
    }
}

/// Who a token represents, as Python's `current_principal` writes it: the
/// compact JSON of its client ID, issuer, and subject.
pub(crate) fn principal(token: &AccessToken) -> String {
    crate::webhooks::principal(token)
}

/// The draft 2020-12 schema for `T`, with subschemas inlined and the root
/// `$schema` and `title` removed, as fastmcp writes a tool's.
fn schema_for<T: JsonSchema>() -> JsonObject {
    let settings = SchemaSettings::draft2020_12().with(|s| s.inline_subschemas = true);
    let schema = settings.into_generator().into_root_schema_for::<T>();
    let mut object: JsonObject = serde_json::from_value(schema.to_value()).unwrap_or_default();
    object.remove("$schema");
    object.remove("title");
    object
}

fn check_arguments(name: &str, schema: &JsonObject) -> Result<(), Error> {
    let invalid = |reason: String| Error::InvalidEvent {
        name: name.to_owned(),
        reason,
    };
    if !is_object(schema) {
        return Err(invalid(
            "the arguments must have an object schema".to_owned(),
        ));
    }
    if let Some(problem) = crate::wire::annotation_problem(schema) {
        return Err(invalid(format!(
            "an x-mcp-header annotation is invalid: {problem}"
        )));
    }
    Ok(())
}

fn check_payload(name: &str, schema: &JsonObject) -> Result<(), Error> {
    let invalid = |reason: &str| Error::InvalidEvent {
        name: name.to_owned(),
        reason: reason.to_owned(),
    };
    if name.is_empty() {
        return Err(invalid("the name is empty"));
    }
    if !is_object(schema) {
        return Err(invalid("the payload must have an object schema"));
    }
    Ok(())
}

/// The argument names a schema allows, or `None` when it allows any, as a
/// type with a flattened map does.
fn known_properties(schema: &JsonObject) -> Option<Vec<String>> {
    if schema
        .get("additionalProperties")
        .is_some_and(|extra| extra != &json!(false))
    {
        return None;
    }
    let properties = schema.get("properties").and_then(Value::as_object);
    Some(properties.map_or_else(Vec::new, |p| p.keys().cloned().collect()))
}

fn is_object(schema: &JsonObject) -> bool {
    schema.get("type") == Some(&json!("object"))
}

impl ServerExtension for EventsExtension {
    fn identifier(&self) -> &str {
        EXTENSION_ID
    }

    fn methods(&self) -> Vec<Method> {
        let mut methods = vec![
            Method::new("events/list", {
                let events = self.clone();
                move |ctx, params| {
                    let events = events.clone();
                    async move { Ok::<_, fastmcp::ProtocolError>(events.list(ctx, params)) }
                }
            }),
            Method::new("events/poll", {
                let events = self.clone();
                move |ctx, params| {
                    let events = events.clone();
                    async move { events.poll(ctx, params).await }
                }
            }),
            Method::new("events/stream", {
                let events = self.clone();
                move |ctx, params| {
                    let events = events.clone();
                    async move { events.stream(ctx, params).await }
                }
            }),
        ];
        if let Some(webhooks) = &self.shared.webhooks {
            methods.extend(webhooks.methods(self));
        }
        methods
    }

    #[expect(
        clippy::unused_async_trait_impl,
        reason = "the extension seam is async for extensions that set up I/O"
    )]
    async fn start(&self, server: ServerHandle) -> Result<(), StartError> {
        *lock(&self.shared.server) = Some(server);
        let cancel = CancellationToken::new();
        let tracker = TaskTracker::new();
        if self.shared.run_sources {
            self.start_sources(&cancel, &tracker);
        }
        if let Some(webhooks) = &self.shared.webhooks {
            webhooks.start(self, &cancel, &tracker);
        }
        tracker.close();
        *lock(&self.shared.running) = Some((cancel, tracker));
        Ok(())
    }

    async fn stop(&self) {
        let running = lock(&self.shared.running).take();
        if let Some((cancel, tracker)) = running {
            cancel.cancel();
            tracker.wait().await;
        }
    }
}

#[cfg(test)]
mod tests;
