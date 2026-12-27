//! The per-request [`Context`] that handlers receive.

mod access_token;
mod extract;
#[cfg(feature = "http-server")]
mod headers;
mod inprocess;
mod kind;
mod logging;
mod meta;
mod progress;
mod redact;
mod sink;
mod snapshot;
mod transport;
mod values;

pub use access_token::AccessToken;
pub use extract::FromContext;
pub use kind::RequestKind;
pub use logging::{LogLevel, Logger};
pub use sink::ContextSink;
pub use snapshot::RequestSnapshot;
pub use transport::TransportKind;

/// Inherited by nested calls, even when the application supplied values
/// on a detached context before any middleware ran.
#[derive(Clone, Copy)]
pub(crate) struct InsertedData;

use std::{
    borrow::Cow,
    fmt::Write,
    sync::{Arc, LazyLock, Mutex},
    time::Duration,
};

use rmcp::{RoleServer, service::RequestContext};
use serde_json::Value;
use sha2::{Digest, Sha256};
use tokio_util::sync::CancellationToken;

use self::{sink::DynSink, values::Values};
use crate::{
    Error,
    elicitation::{Round, state::Codec},
    protocol,
    server::{Frozen, ServerHandle},
};

/// What a handler knows about the request it is serving, and how it talks
/// back to the client.
///
/// A tool, resource, or prompt handler receives one by taking a `Context`
/// parameter, and so do middleware, extension methods, and interceptors.
/// Clones share the same request.
///
/// A context serves a live request, or a [detached](Context::detached) one:
/// a snapshot of a request that a background task restores after the
/// request has had its response.  A detached context reads the request's
/// details from the snapshot, and sends log messages and progress to a
/// [`ContextSink`] instead of the client.
#[derive(Clone)]
pub struct Context {
    inner: Arc<Inner>,
    /// A source can ask the server about a file while loading. It can
    /// see local skills, without waiting on its own result.
    pub(crate) source_catalog: Option<Arc<crate::skills::Catalog>>,
    pub(crate) dispatch: crate::visibility::Dispatch,
    // A mounted server dispatches by its own names. A continuation must
    // also belong to the public name used to reach the outermost mount.
    pub(crate) mounted_as: Option<Arc<str>>,
    /// The URI template selected for a provider read, in the provider's
    /// namespace. A mount can report it without running auth checks again.
    pub(crate) provider_template: Option<String>,
    /// A task leg must check the mode of the tool it actually dispatches.
    /// Mounts and retries keep the flag. A handler's own calls start fresh.
    pub(crate) task_leg: bool,
    pub(crate) task_version: Option<TaskVersion>,
    /// The same child can serve several parents and direct clients. Their
    /// response caches must stay separate even without version filters.
    pub(crate) mounted: bool,
    pub(crate) version_mount: Option<Arc<crate::versions::Mount>>,
    /// Cancelled when a time limit ends the call this context runs.  It is
    /// not part of `inner` because each attempt of a call, such as one a
    /// retry starts, has a limit of its own.
    expired: CancellationToken,
}

/// The spelling registered for a task's tool. `None` means the task
/// started with an unversioned tool.
#[derive(Clone, Debug)]
pub(crate) struct TaskVersion(pub(crate) Option<String>);

struct Inner {
    source: Source,
    server: ServerHandle,
    shutdown: CancellationToken,
    kind: RequestKind,
    method: Cow<'static, str>,
    component: String,
    server_name: String,
    arguments_digest: String,
    codec: Arc<Codec>,
    input_responses: Option<protocol::InputResponses>,
    request_state: Option<String>,
    transport: Option<TransportKind>,
    /// How many in-process calls deep this request is: 0 for a request
    /// from a client.
    depth: usize,
    /// Shared with the contexts made from this one for the same request, so
    /// a value a middleware stores reaches the handler.  An in-process call
    /// has a layer of its own over its caller's.
    values: Arc<Values>,
    round: Mutex<Round>,
    /// Values can cross a mount, but its catalog belongs to that server
    /// alone. A fresh context for a child starts a fresh snapshot.
    skills: crate::skills::RequestCatalog,
    /// The request's HTTP headers without credentials, filtered on the
    /// first call to [`Context::http_headers`].
    #[cfg(feature = "http-server")]
    http_headers: std::sync::OnceLock<Option<http::HeaderMap>>,
    /// Every header of the request, with the credentials marked sensitive,
    /// built on the first call to [`Context::all_http_headers`].
    #[cfg(feature = "http-server")]
    all_http_headers: std::sync::OnceLock<Option<http::HeaderMap>>,
}

/// Where a context reads its request from and sends its notifications.
#[derive(Clone)]
enum Source {
    /// A request the server is answering now, whose peer reaches the client.
    Live(RequestContext<RoleServer>),
    /// A request that has had its response, restored from a snapshot.
    Detached {
        snapshot: Arc<RequestSnapshot>,
        sink: Arc<dyn DynSink>,
        cancel: CancellationToken,
    },
}

/// The parts of a request that a [`Context`] keeps.
pub(crate) struct Incoming<'a> {
    pub(crate) method: Cow<'static, str>,
    pub(crate) component: &'a str,
    pub(crate) arguments: Option<&'a protocol::JsonObject>,
    pub(crate) input_responses: Option<protocol::InputResponses>,
    pub(crate) request_state: Option<String>,
}

impl<'a> Incoming<'a> {
    /// A request for `method` that names no component.
    pub(crate) fn method(method: impl Into<Cow<'static, str>>) -> Self {
        Self {
            method: method.into(),
            component: "",
            arguments: None,
            input_responses: None,
            request_state: None,
        }
    }

    /// The request names `component`, with `arguments`.
    pub(crate) fn on(
        mut self,
        component: &'a str,
        arguments: Option<&'a protocol::JsonObject>,
    ) -> Self {
        self.component = component;
        self.arguments = arguments;
        self
    }

    /// The request carries the answers to earlier input requests.
    pub(crate) fn answering(
        mut self,
        input_responses: Option<protocol::InputResponses>,
        request_state: Option<String>,
    ) -> Self {
        self.input_responses = input_responses;
        self.request_state = request_state;
        self
    }
}

impl Context {
    /// The context of a live request.
    ///
    /// # Errors
    ///
    /// Returns [`Error::RequestStateKey`] when the server's request-state
    /// key cannot be used.
    pub(crate) fn new(
        context: RequestContext<RoleServer>,
        frozen: &Frozen,
        request: Incoming<'_>,
    ) -> Result<Self, Error> {
        let parts = Parts {
            server: frozen.server.clone(),
            shutdown: frozen.shutdown.clone(),
            codec: frozen.server.codec()?,
            values: Arc::default(),
            transport: frozen.transport,
            depth: 0,
        };
        Ok(Self::build(Source::Live(context), parts, request))
    }

    /// A context for a request that has had its response, restored from
    /// `snapshot`: a background task runs a tool with one.  Log messages
    /// and progress go to `sink`, and [`Context::cancelled`] returns when
    /// `cancel` is cancelled.
    ///
    /// The context starts as the snapshot's request.  Running a tool with
    /// it through [`ToolCallNext::run`](crate::extension::ToolCallNext::run)
    /// or [`ServerHandle::call_tool`] makes it the context of that call,
    /// with the call's arguments and input answers.
    ///
    /// # Errors
    ///
    /// Returns [`Error::RequestStateKey`] when the server's request-state
    /// key cannot be used.
    pub fn detached(
        server: &ServerHandle,
        snapshot: RequestSnapshot,
        sink: impl ContextSink,
        cancel: CancellationToken,
    ) -> Result<Self, Error> {
        let parts = Parts {
            server: server.clone(),
            shutdown: CancellationToken::new(),
            codec: server.codec()?,
            values: Arc::default(),
            transport: snapshot.transport,
            depth: 0,
        };
        let method = Cow::Owned(snapshot.method.clone());
        let source = Source::Detached {
            snapshot: Arc::new(snapshot),
            sink: Arc::new(sink),
            cancel,
        };
        Ok(Self::build(source, parts, Incoming::method(method)))
    }

    fn build(source: Source, parts: Parts, request: Incoming<'_>) -> Self {
        let server_name = parts.server.name();
        Self {
            source_catalog: None,
            expired: CancellationToken::new(),
            provider_template: None,
            dispatch: crate::visibility::Dispatch::default(),
            mounted_as: None,
            task_leg: false,
            task_version: None,
            mounted: false,
            version_mount: None,
            inner: Arc::new(Inner {
                source,
                server: parts.server,
                shutdown: parts.shutdown,
                kind: RequestKind::of(&request.method),
                method: request.method,
                component: request.component.to_owned(),
                server_name,
                arguments_digest: arguments_digest(request.arguments),
                codec: parts.codec,
                input_responses: request.input_responses,
                request_state: request.request_state,
                transport: parts.transport,
                depth: parts.depth,
                values: parts.values,
                round: Mutex::default(),
                skills: crate::skills::RequestCatalog::new(),
                #[cfg(feature = "http-server")]
                http_headers: std::sync::OnceLock::new(),
                #[cfg(feature = "http-server")]
                all_http_headers: std::sync::OnceLock::new(),
            }),
        }
    }

    /// Pins a task lookup or worker invocation to its original tool,
    /// regardless of later registrations or a polling request's metadata.
    #[doc(hidden)]
    #[must_use]
    pub fn for_task_version(mut self, version: Option<String>) -> Self {
        self.task_version = Some(TaskVersion(version));
        self
    }

    pub(crate) fn requested_version(&self) -> Option<crate::versions::VersionSpec> {
        if self.inner.depth != 0 {
            return None;
        }
        crate::versions::VersionSpec::requested(self.meta())
    }

    /// This request's context for one call: `request`'s component,
    /// arguments, and input answers, with everything else from this one.
    /// Values stored with [`Context::insert`] are shared with it.
    pub(crate) fn for_call(&self, request: Incoming<'_>) -> Self {
        let values = Arc::clone(&self.inner.values);
        let mut call = self.for_call_with(request, self.inner.depth, values);
        call.task_version.clone_from(&self.task_version);
        call.version_mount.clone_from(&self.version_mount);
        call.mounted_as.clone_from(&self.mounted_as);
        call
    }

    /// A context for an in-process call `depth` calls deep, which stores
    /// values in a layer of its own over this request's.
    pub(crate) fn for_nested_call(&self, request: Incoming<'_>, depth: usize) -> Self {
        let values = Arc::new(Values::over(&self.inner.values));
        self.for_call_with(request, depth, values)
    }

    fn for_call_with(&self, request: Incoming<'_>, depth: usize, values: Arc<Values>) -> Self {
        let inner = &self.inner;
        let parts = Parts {
            server: inner.server.clone(),
            shutdown: inner.shutdown.clone(),
            codec: Arc::clone(&inner.codec),
            values,
            transport: inner.transport,
            depth,
        };
        let mut call = Self::build(inner.source.clone(), parts, request);
        call.mounted = self.mounted;
        call.expired = self.expired.child_token();
        call
    }

    /// This context with a time limit of its own: expiring it makes
    /// [`is_cancelled`](Self::is_cancelled) true for it and the contexts of
    /// the calls made from it, and leaves this context alone.
    pub(crate) fn with_limit(&self) -> (Self, CancellationToken) {
        let expired = self.expired.child_token();
        let limited = Self {
            expired: expired.clone(),
            ..self.clone()
        };
        (limited, expired)
    }

    /// This request's context inside `server`, a server mounted on the one
    /// answering it: the same request, client, values, and cancellation,
    /// with `server`'s registry, options, and request-state key, so a
    /// mounted server's handlers and middleware see their own server.
    ///
    /// # Errors
    ///
    /// Returns [`Error::RequestStateKey`] when `server`'s request-state key
    /// cannot be used.
    pub(crate) fn for_server(
        &self,
        server: &ServerHandle,
        request: Incoming<'_>,
    ) -> Result<Self, Error> {
        let inner = &self.inner;
        let parts = Parts {
            server: server.clone(),
            shutdown: inner.shutdown.clone(),
            codec: server.codec()?,
            values: Arc::clone(&inner.values),
            transport: inner.transport,
            depth: inner.depth,
        };
        let mut ctx = Self::build(inner.source.clone(), parts, request);
        ctx.mounted = true;
        ctx.expired = self.expired.child_token();
        ctx.mounted_as = Some(
            self.mounted_as
                .clone()
                .unwrap_or_else(|| Arc::from(self.dispatch.name(self.component()))),
        );
        ctx.task_leg = self.task_leg;
        ctx.task_version.clone_from(&self.task_version);
        Ok(ctx)
    }

    /// The JSON-RPC id of the request.
    pub fn request_id(&self) -> protocol::RequestId {
        match &self.inner.source {
            Source::Live(request) => request.id.clone(),
            Source::Detached { snapshot, .. } => snapshot.request_id.clone(),
        }
    }

    /// The JSON-RPC method of the request, such as `tools/call`.
    pub fn method(&self) -> &str {
        &self.inner.method
    }

    /// The kind of request, from its method.
    pub fn kind(&self) -> RequestKind {
        self.inner.kind
    }

    /// The server that is answering the request, whose live registry a
    /// handler can read and change.
    pub fn server(&self) -> &ServerHandle {
        &self.inner.server
    }

    /// The protocol version the request was made with.
    pub fn protocol_version(&self) -> protocol::ProtocolVersion {
        let version = match &self.inner.source {
            Source::Live(request) => request.protocol_version(),
            Source::Detached { snapshot, .. } => snapshot.meta.protocol_version(),
        };
        version.unwrap_or(protocol::ProtocolVersion::V_2026_07_28)
    }

    /// The capabilities the client declared with this request, or none when
    /// it declared none.  A handler reads them to ask only for input the
    /// client can give, such as sampling when `sampling` is set.
    pub fn client_capabilities(&self) -> protocol::ClientCapabilities {
        let capabilities = match &self.inner.source {
            Source::Live(request) => request.client_capabilities(),
            Source::Detached { snapshot, .. } => snapshot.meta.client_capabilities(),
        };
        capabilities.unwrap_or_default()
    }

    pub(crate) fn skill_catalog(&self) -> &crate::skills::RequestCatalog {
        &self.inner.skills
    }

    /// The request's `_meta`.
    pub fn meta(&self) -> &protocol::RequestMetaObject {
        match &self.inner.source {
            Source::Live(request) => &request.meta,
            Source::Detached { snapshot, .. } => &snapshot.meta,
        }
    }

    /// The peer that reaches the client, for a live request, to send it
    /// what [`Context`] has no method for, such as an extension's
    /// notifications.  `None` for a detached context.
    pub fn peer(&self) -> Option<&rmcp::Peer<RoleServer>> {
        match &self.inner.source {
            Source::Live(request) => Some(&request.peer),
            Source::Detached { .. } => None,
        }
    }

    /// Stores a value for the rest of this request, where any clone of this
    /// context can read it with [`Context::get`].  A second value of the
    /// same type replaces the first.
    pub fn insert<T: Send + Sync + 'static>(&self, value: T) {
        self.insert_internal(InsertedData);
        self.prevent_caching();
        self.insert_internal(value);
    }

    /// Framework bookkeeping does not supply request data to handlers.
    pub(crate) fn insert_internal<T: Send + Sync + 'static>(&self, value: T) {
        self.inner.values.insert(value);
    }

    #[cfg(all(feature = "proxy", feature = "http-client"))]
    pub(crate) fn local<T: Default + Send + Sync + 'static>(&self) -> Arc<T> {
        self.inner.values.local()
    }

    /// A clone of the value of type `T` stored with [`Context::insert`].
    /// An in-process call, such as [`Context::read_resource`], reads the
    /// values its caller stored, and what it stores does not replace them.
    pub fn get<T: Clone + 'static>(&self) -> Option<T> {
        self.inner.values.get()
    }

    /// A clone of the server's state value of type `T`, registered with
    /// [`FastMCP::state`](crate::FastMCP::state).
    pub fn state<T: Clone + 'static>(&self) -> Option<T> {
        let shared = self.inner.server.read().state.get::<T>()?;
        shared.downcast_ref::<T>().cloned()
    }

    /// Whether the client has cancelled this request, the server is
    /// shutting down, or a time limit has ended this call.
    ///
    /// A tool that does blocking work, which dropping its future cannot
    /// stop, checks this between steps to stop when its time limit passes
    /// ([`Tool::timeout`](crate::tools::Tool::timeout)).
    pub fn is_cancelled(&self) -> bool {
        self.request_token().is_cancelled()
            || self.inner.shutdown.is_cancelled()
            || self.expired.is_cancelled()
    }

    /// Waits until the client cancels this request, the connection closes,
    /// the server starts to shut down, or a time limit ends this call.  For
    /// a detached context, until the token it was made with is cancelled.
    pub async fn cancelled(&self) {
        tokio::select! {
            () = self.request_token().cancelled() => {}
            () = self.inner.shutdown.cancelled() => {}
            () = self.expired.cancelled() => {}
        }
    }

    fn request_token(&self) -> &CancellationToken {
        match &self.inner.source {
            Source::Live(request) => &request.ct,
            Source::Detached { cancel, .. } => cancel,
        }
    }

    /// The HTTP headers of the request, when it came over HTTP, and `None`
    /// over stdio and in memory.
    ///
    /// The map leaves out `authorization`, `cookie`, `proxy-authorization`,
    /// and the other headers that the Python library's `get_http_headers`
    /// strips, so that a handler that forwards headers to another service
    /// does not pass on the caller's credentials.  [`Context::all_http_headers`]
    /// returns every header.
    #[cfg(feature = "http-server")]
    pub fn http_headers(&self) -> Option<&http::HeaderMap> {
        let headers = self.inner.http_headers.get_or_init(|| {
            let all = self.all_http_headers();
            all.map(headers::forwardable)
        });
        headers.as_ref()
    }

    /// Every HTTP header of the request, credentials included, when it came
    /// over HTTP, and `None` over stdio and in memory.  Use it when the
    /// handler needs the caller's own credentials, such as to pass them to
    /// an upstream server that trusts the same identity provider.
    #[cfg(feature = "http-server")]
    pub fn all_http_headers(&self) -> Option<&http::HeaderMap> {
        let headers = self
            .inner
            .all_http_headers
            .get_or_init(|| match &self.inner.source {
                Source::Live(request) => {
                    let parts = request.extensions.get::<http::request::Parts>();
                    parts.map(|parts| headers::marked(parts.headers.clone()))
                }
                Source::Detached { snapshot, .. } => {
                    let pairs = snapshot.http_headers.as_deref();
                    pairs.map(|pairs| headers::marked(headers::from_pairs(pairs)))
                }
            });
        headers.as_ref()
    }

    #[cfg(feature = "http-server")]
    pub(crate) fn http_scope(&self) -> Option<crate::sessions::Scope> {
        let Source::Live(request) = &self.inner.source else {
            return None;
        };
        let parts = request.extensions.get::<http::request::Parts>()?;
        parts.extensions.get().cloned()
    }

    /// The HTTP version of a live request that came over HTTP.
    #[cfg(feature = "http-server")]
    pub(crate) fn http_version(&self) -> Option<http::Version> {
        let parts = match &self.inner.source {
            Source::Live(request) => request.extensions.get::<http::request::Parts>(),
            Source::Detached { .. } => None,
        };
        parts.map(|parts| parts.version)
    }

    /// The live peer, or the sink of a detached context.
    fn output(&self) -> Output<'_> {
        match &self.inner.source {
            Source::Live(request) => Output::Peer(&request.peer),
            Source::Detached { sink, .. } => Output::Sink(sink.as_ref()),
        }
    }

    pub(crate) fn progress_token(&self) -> Option<protocol::ProgressToken> {
        self.meta().get_progress_token()
    }

    /// The level the request's `_meta` asked for.
    #[expect(
        deprecated,
        reason = "2026-07-28 deprecates logging, which fastmcp still offers"
    )]
    pub(crate) fn log_level(&self) -> Option<protocol::LoggingLevel> {
        self.meta().log_level()
    }

    /// The tool name, resource URI, or prompt name the request calls.
    pub(crate) fn component(&self) -> &str {
        &self.inner.component
    }

    pub(crate) fn server_name(&self) -> &str {
        &self.inner.server_name
    }

    /// SHA-256, in hex, of the call's arguments serialized with sorted keys.
    pub(crate) fn arguments_digest(&self) -> &str {
        &self.inner.arguments_digest
    }

    pub(crate) fn codec(&self) -> &Codec {
        &self.inner.codec
    }

    pub(crate) fn request_state_ttl(&self) -> Duration {
        let sink = match &self.inner.source {
            Source::Detached { sink, .. } => sink.request_state_ttl(),
            Source::Live(_) => None,
        };
        sink.unwrap_or_else(|| self.inner.server.read().options.request_state_ttl)
    }

    /// Whether the server hides the text of unexpected errors from
    /// clients, as [`FastMCP::mask_error_details`](crate::FastMCP::mask_error_details)
    /// sets.  Code that writes errors somewhere a client can read, such as
    /// a logging middleware, hides details exactly when the server does.
    pub fn mask_error_details(&self) -> bool {
        self.inner.server.read().options.mask_error_details
    }

    pub(crate) fn raw_input_responses(&self) -> Option<&protocol::InputResponses> {
        self.inner.input_responses.as_ref()
    }

    pub(crate) fn raw_request_state(&self) -> Option<&str> {
        self.inner.request_state.as_deref()
    }

    /// A slot shared by all clones, for what the elicitation module tracks in
    /// a round.
    pub(crate) fn round(&self) -> &Mutex<Round> {
        &self.inner.round
    }
}

/// What a context is made from besides its request.
struct Parts {
    server: ServerHandle,
    shutdown: CancellationToken,
    codec: Arc<Codec>,
    values: Arc<Values>,
    transport: Option<TransportKind>,
    depth: usize,
}

/// Where a context's log messages and progress go.
enum Output<'a> {
    Peer(&'a rmcp::Peer<RoleServer>),
    Sink(&'a dyn DynSink),
}

impl std::fmt::Debug for Context {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Context")
            .field("request_id", &self.request_id())
            .field("method", &self.inner.method)
            .field("component", &self.inner.component)
            .finish_non_exhaustive()
    }
}

/// The digest of no arguments, which most requests have.
static EMPTY_DIGEST: LazyLock<String> =
    LazyLock::new(|| digest(&Value::Object(serde_json::Map::default())));

fn arguments_digest(arguments: Option<&protocol::JsonObject>) -> String {
    match arguments {
        Some(arguments) => digest(&Value::Object(arguments.clone())),
        None => EMPTY_DIGEST.clone(),
    }
}

fn digest(arguments: &Value) -> String {
    let digest = Sha256::digest(sorted(arguments.clone()).to_string());
    digest.iter().fold(String::new(), |mut hex, byte| {
        let _ = write!(hex, "{byte:02x}");
        hex
    })
}

/// The value with every object's keys in sorted order, so that equal
/// arguments serialize to the same bytes whatever order the client sent.
fn sorted(value: Value) -> Value {
    match value {
        Value::Object(object) => {
            let mut entries: Vec<_> = object.into_iter().collect();
            entries.sort_by(|a, b| a.0.cmp(&b.0));
            Value::Object(entries.into_iter().map(|(k, v)| (k, sorted(v))).collect())
        }
        Value::Array(items) => Value::Array(items.into_iter().map(sorted).collect()),
        other => other,
    }
}

#[cfg(test)]
mod tests;
