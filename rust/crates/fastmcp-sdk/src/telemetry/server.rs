//! A server's spans: one of kind `server` for each request, opened before
//! the middleware, and the route step at the end of the middleware chain,
//! which renames it after the component the request reaches, or records a
//! request inside another in a span of kind `internal`.

use std::{
    panic::{AssertUnwindSafe, catch_unwind},
    sync::{Arc, Weak},
};

use futures::FutureExt;
use tracing::{Instrument, field::Empty};

use super::{Failure, Hooks, TOOL_ERROR};
use crate::{
    Context, ProtocolError, ServerHandle,
    context::Incoming,
    middleware::{Hooked, RequestError, Subject},
    protocol::NumberOrString,
    server::dispatch::panicked,
};

/// The span of an incoming request, shared by every attempt through its middleware.
#[derive(Clone)]
pub(crate) struct RequestTrace(Arc<Trace>);

/// A continuation can outlive its request, so it must not keep the
/// completed request's span open.
#[derive(Clone)]
pub(crate) struct WeakRequestTrace(Weak<Trace>);

impl WeakRequestTrace {
    pub(crate) fn upgrade(&self) -> Option<RequestTrace> {
        self.0.upgrade().map(RequestTrace)
    }
}

struct Trace {
    span: tracing::Span,
    hooks: Hooks,
}

impl RequestTrace {
    pub(crate) fn downgrade(&self) -> WeakRequestTrace {
        WeakRequestTrace(Arc::downgrade(&self.0))
    }

    /// Opens the span of the request `ctx` serves, lets each hook see it,
    /// and lets nested requests reach its hooks through `ctx`.
    pub(crate) fn start(ctx: &Context) -> Result<Self, ProtocolError> {
        let span = request_span(ctx.method(), &ctx.server().name());
        request_attributes(&span, ctx);
        let hooks = ctx.server().read().telemetry.clone();
        let trace = Self(Arc::new(Trace { span, hooks }));
        ctx.insert_internal(Arc::downgrade(&trace.0));
        for hook in trace.0.hooks.iter() {
            if catch_unwind(AssertUnwindSafe(|| hook.request_span(&trace.0.span, ctx))).is_err() {
                let error = panicked();
                trace.failed_hook_panicked(&error);
                return Err(error);
            }
        }
        Ok(trace)
    }

    /// The incoming request still serving this context. Keeping a context
    /// after the response must allow the completed request span to close.
    fn current(ctx: &Context) -> Option<Arc<Trace>> {
        ctx.get::<Weak<Trace>>()?.upgrade()
    }

    pub(crate) fn span(&self) -> tracing::Span {
        self.0.span.clone()
    }

    /// Records how the request ended, as the client receives it: `error`,
    /// the JSON-RPC error it gets, or else `tool`, the text of a tool's
    /// failure that reaches it as a result.
    pub(crate) fn finish(&self, error: Option<&ProtocolError>, tool: Option<String>) {
        let failure = match (error, tool) {
            (Some(error), _) => Failure::protocol(error),
            (None, Some(text)) => Failure::new(TOOL_ERROR, text),
            (None, None) => return,
        };
        failure.record(&self.0.span, &self.0.hooks);
    }

    /// A failed hook changes the reply to an internal error. Updating the
    /// fields directly avoids calling the hook that just panicked again.
    pub(crate) fn failed_hook_panicked(&self, error: &ProtocolError) {
        Failure::protocol(error).record_fields(&self.0.span);
    }
}

/// A mount inherits the incoming request's hooks through every server it
/// reaches. Both paths copy the hooks before calling application code.
fn request_hooks(trace: Option<Arc<Trace>>, server: &ServerHandle) -> Hooks {
    trace.map_or_else(|| server.read().telemetry.clone(), |t| t.hooks.clone())
}

/// The text a tool's failure shows the client, which a server that masks
/// error details hides, or `None` when the error is a JSON-RPC error,
/// which the client receives as one.
pub(crate) fn tool_failure(error: Option<&RequestError>, mask: bool, name: &str) -> Option<String> {
    error?.shown(Subject::Tool, mask, name).ok()
}

/// The span of a request: its name is the method's until the request
/// reaches a component.
fn request_span(method: &str, server: &str) -> tracing::Span {
    tracing::info_span!(target: super::TARGET, "request", otel.name = method, otel.kind = "server", otel.status_code = Empty, otel.status_description = Empty, fastmcp.span.seam = true, mcp.method.name = method, fastmcp.server.name = server, mcp.protocol.version = Empty, jsonrpc.request.id = Empty, network.transport = Empty, network.protocol.name = Empty, network.protocol.version = Empty, enduser.id = Empty, enduser.scope = Empty, fastmcp.component.type = Empty, fastmcp.component.key = Empty, mcp.resource.uri = Empty, gen_ai.tool.name = Empty, gen_ai.operation.name = Empty, gen_ai.prompt.name = Empty, fastmcp.provider.type = Empty, fastmcp.delegate.original_name = Empty, fastmcp.delegate.original_uri = Empty, fastmcp.delegate.original_uri_template = Empty, error.type = Empty, rpc.response.status_code = Empty)
}

/// The span of a request inside another, or of a route that runs outside
/// its request's span, with the kind `kind`.
fn route_span(kind: &str, name: &str, method: &str, server: &str) -> tracing::Span {
    tracing::info_span!(target: super::TARGET, "request", otel.name = name, otel.kind = kind, otel.status_code = Empty, otel.status_description = Empty, mcp.method.name = method, fastmcp.server.name = server, mcp.protocol.version = Empty, jsonrpc.request.id = Empty, network.transport = Empty, network.protocol.name = Empty, network.protocol.version = Empty, enduser.id = Empty, enduser.scope = Empty, fastmcp.component.type = Empty, fastmcp.component.key = Empty, mcp.resource.uri = Empty, gen_ai.tool.name = Empty, gen_ai.operation.name = Empty, gen_ai.prompt.name = Empty, fastmcp.provider.type = Empty, fastmcp.delegate.original_name = Empty, fastmcp.delegate.original_uri = Empty, fastmcp.delegate.original_uri_template = Empty, error.type = Empty, rpc.response.status_code = Empty)
}

/// Records the attributes every server span of the request in `ctx` has:
/// its protocol version, its ID, its transport, and its user.
fn request_attributes(span: &tracing::Span, ctx: &Context) {
    span.record("mcp.protocol.version", ctx.protocol_version().as_str());
    match ctx.request_id() {
        NumberOrString::Number(id) => span.record("jsonrpc.request.id", id),
        NumberOrString::String(id) => span.record("jsonrpc.request.id", &*id),
    };
    network_attributes(span, ctx);
    if let Some(token) = ctx.access_token() {
        // Python takes the subject, or the client ID when the subject is
        // missing or empty.
        let subject = token
            .subject
            .as_deref()
            .filter(|subject| !subject.is_empty());
        let user = subject.unwrap_or(&token.client_id);
        if !user.is_empty() {
            span.record("enduser.id", user);
        }
        if !token.scopes.is_empty() {
            span.record("enduser.scope", token.scopes.join(" "));
        }
    }
}

/// Records the `network.*` attributes of the request in `ctx`.
fn network_attributes(span: &tracing::Span, ctx: &Context) {
    for (attribute, value) in super::network_attributes(ctx) {
        span.record(attribute, value);
    }
}

/// The `network.protocol.version` of a request `ctx` received over HTTP.
#[cfg(feature = "http-server")]
pub(super) fn http_version(ctx: &Context) -> Option<&'static str> {
    ctx.http_version().map(protocol_version)
}

#[cfg(not(feature = "http-server"))]
pub(super) fn http_version(_: &Context) -> Option<&'static str> {
    None
}

/// `version` as OpenTelemetry's `network.protocol.version` writes it.
#[cfg(feature = "http-server")]
pub(super) fn protocol_version(version: http::Version) -> &'static str {
    match version {
        http::Version::HTTP_09 => "0.9",
        http::Version::HTTP_10 => "1.0",
        http::Version::HTTP_2 => "2",
        http::Version::HTTP_3 => "3",
        _ => "1.1",
    }
}

/// What a route reaches: the attributes Python `FastMCP`'s `server_span`
/// gives a component request, before and after the component resolves.
struct Target {
    method: String,
    name: String,
    component_type: &'static str,
    key: String,
}

impl Target {
    /// The target of `request`, or `None` for a method that names no
    /// component and lists none, which keeps the span its request opened.
    fn of(request: &Incoming<'_>) -> Option<Self> {
        let (method, component) = (&*request.method, request.component);
        let (component_type, named) = match method {
            "tools/list" => ("tool", false),
            // A read keeps the method as its name, as Python's does.
            "resources/list" | "resources/read" => ("resource", false),
            "resources/templates/list" => ("resource_template", false),
            "prompts/list" => ("prompt", false),
            "tools/call" => ("tool", true),
            "prompts/get" => ("prompt", true),
            _ => return None,
        };
        let name = if named {
            format!("{method} {component}")
        } else {
            method.to_owned()
        };
        Some(Self {
            method: method.to_owned(),
            name,
            component_type,
            key: component.to_owned(),
        })
    }

    /// Records what the caller requested. Routing adds the provider's
    /// attributes once it selects a component the caller can use.
    fn record(&self, span: &tracing::Span) {
        let key = self.key.as_str();
        span.record("fastmcp.component.type", self.component_type);
        span.record("fastmcp.component.key", key);
        match self.method.as_str() {
            "tools/call" => {
                span.record("gen_ai.tool.name", key);
                span.record("gen_ai.operation.name", "execute_tool");
            }
            "prompts/get" => {
                span.record("gen_ai.prompt.name", key);
            }
            "resources/read" => {
                span.record("mcp.resource.uri", key);
            }
            _ => {}
        }
    }
}

/// How a route records its request.
enum Routed {
    /// The incoming request's span, renamed after the component.
    Request(RequestTrace),
    /// A span of the route's own, on which the route records how it ends,
    /// with the name of the component the request asked for, which a
    /// masked error names.
    Own(tracing::Span, Hooks, String),
    /// No span: the request names no component.
    Untraced,
}

impl Routed {
    /// Attempts through the incoming request's middleware share its span.
    /// A fresh chain started inside the request gets an internal span,
    /// including when a middleware starts it before calling `next`.
    fn enter(
        server: &ServerHandle,
        ctx: &Context,
        request: &Incoming<'_>,
        request_span: Option<RequestTrace>,
    ) -> Self {
        let Some(target) = Target::of(request) else {
            return Self::Untraced;
        };
        if let Some(trace) = request_span {
            let (span, hooks) = (&trace.0.span, &trace.0.hooks);
            span.record("otel.name", target.name.as_str());
            target.record(span);
            for hook in hooks.iter() {
                hook.renamed(span, &target.name);
            }
            return Self::Request(trace);
        }
        let trace = RequestTrace::current(ctx);
        let kind = if trace.is_some() {
            "internal"
        } else {
            "server"
        };
        let span = route_span(kind, &target.name, &target.method, &server.name());
        request_attributes(&span, ctx);
        target.record(&span);
        // The hooks of the request's server, which a mounted or called
        // server may not register, export the spans inside it too.
        let hooks = request_hooks(trace, server);
        Self::Own(span, hooks, target.key)
    }

    /// The route's span and the name or URI its request asked for, which a
    /// mount's delegation records the component it reached on.
    fn route(&self, request: &Incoming<'_>) -> Option<Route> {
        let span = match self {
            Self::Request(trace) => trace.span(),
            Self::Own(span, ..) => span.clone(),
            Self::Untraced => return None,
        };
        let key = request.component.to_owned();
        Some(Route { span, key })
    }

    /// The span the route's answer runs in.  The incoming request leaves the
    /// current span current, as Python's leaves a middleware's span
    /// active: `Span::none()` enters nothing.
    fn span(&self) -> tracing::Span {
        match self {
            Self::Own(span, ..) => span.clone(),
            Self::Request(_) | Self::Untraced => tracing::Span::none(),
        }
    }

    /// Records how a route with a span of its own ended: as `server` shows
    /// `error` to whoever sent the request, or as the internal error a
    /// panic becomes.  The request records how its own route ended.
    fn finish(&self, outcome: Outcome<'_>, subject: Subject, server: &ServerHandle) {
        let Self::Own(span, hooks, name) = self else {
            return;
        };
        let mask = server.read().options.mask_error_details;
        let failure = match outcome {
            Outcome::Panicked => Some(Failure::protocol(&panicked())),
            Outcome::Failed(error) => Some(shown_failure(error, subject, mask, name)),
            Outcome::Answered => None,
        };
        if let Some(failure) = failure {
            failure.record(span, hooks);
        }
    }
}

/// How a route's answer ended.
#[derive(Clone, Copy)]
enum Outcome<'a> {
    Answered,
    Failed(&'a RequestError),
    Panicked,
}

impl<'a> Outcome<'a> {
    fn of(error: Option<&'a RequestError>) -> Self {
        error.map_or(Self::Answered, Self::Failed)
    }
}

/// The failure `error` shows the client of a request about `subject`, from
/// a server whose masking setting is `mask`, for the component `name`.
fn shown_failure(error: &RequestError, subject: Subject, mask: bool, name: &str) -> Failure {
    match error.shown(subject, mask, name) {
        Ok(text) => Failure::new(TOOL_ERROR, text),
        Err(error) => Failure::protocol(&error),
    }
}

/// The last step of `server`'s middleware chain: answers `operation` in
/// the span its route records, as Python `FastMCP`'s `server_span` does
/// around the code that finds and runs a component.
pub(crate) async fn route<O: Hooked>(
    server: ServerHandle,
    operation: O,
    ctx: Context,
    request_span: Option<RequestTrace>,
) -> Result<O::Output, RequestError> {
    let request = operation.incoming();
    let routed = Routed::enter(&server, &ctx, &request, request_span);
    let route = routed.route(&request);
    drop(request);
    // Handlers may nest a request through several layers of transforms.
    // Keep the answer off the stack as each tracing layer wraps it.
    let answer = Box::pin(operation.answer(ctx)).instrument(routed.span());
    let answer = ROUTE.scope(route, answer);
    let outcome = match AssertUnwindSafe(answer).catch_unwind().await {
        Ok(outcome) => outcome,
        Err(payload) => {
            routed.finish(Outcome::Panicked, O::SUBJECT, &server);
            std::panic::resume_unwind(payload)
        }
    };
    routed.finish(Outcome::of(outcome.as_ref().err()), O::SUBJECT, &server);
    outcome
}

tokio::task_local! {
    /// The route whose answer runs on this task, if it records a span.
    static ROUTE: Option<Route>;
}

/// A route that records a span, as a mount's delegation inside it sees it.
#[derive(Clone)]
struct Route {
    span: tracing::Span,
    /// The name or URI the route's request asked for.
    key: String,
}

impl Route {
    /// The route that runs on this task, when its span is recorded.
    fn current() -> Option<Self> {
        let route = ROUTE.try_with(Option::clone).ok().flatten();
        route.filter(|route| !route.span.is_disabled())
    }

    /// The component selected by the router, with Python's key prefix.
    fn component(&self, kind: &str, key: &str) {
        let prefix = if kind == "resource_template" {
            "template"
        } else {
            kind
        };
        self.span.record("fastmcp.component.type", kind);
        self.span
            .record("fastmcp.component.key", format!("{prefix}:{key}@"));
    }

    /// Records on the route's span the mounted component that `delegation`
    /// reached, as Python's root span has a mounted component's attributes:
    /// its key as the mounting server names it, the provider
    /// `FastMCPProvider`, and its name, URI, or URI template in the mounted
    /// server. Provider dispatch records the template key before a namespace
    /// translates it into the child's template.
    fn delegated(&self, delegation: &Delegation<'_>, template: Option<&str>) {
        let span = &self.span;
        span.record("fastmcp.provider.type", "FastMCPProvider");
        let original = delegation.component;
        match (delegation.method, template) {
            ("tools/call", _) => {
                span.record("fastmcp.component.key", format!("tool:{}@", self.key));
                span.record("fastmcp.delegate.original_name", original);
            }
            ("prompts/get", _) => {
                span.record("fastmcp.component.key", format!("prompt:{}@", self.key));
                span.record("fastmcp.delegate.original_name", original);
            }
            (_, Some(template)) => {
                span.record("fastmcp.delegate.original_uri_template", template);
            }
            (_, None) => {
                span.record("fastmcp.component.key", format!("resource:{}@", self.key));
                span.record("fastmcp.delegate.original_uri", original);
            }
        }
    }
}

/// Records the local component selected by routing after access checks.
pub(crate) fn local_component(kind: &str, key: &str) {
    if let Some(route) = Route::current() {
        route.component(kind, key);
        route.span.record("fastmcp.provider.type", "LocalProvider");
    }
}

/// The resource template as the mounting server lists it. Provider
/// dispatch has already checked its visibility for this request.
pub(crate) fn provided_template(uri: &str) {
    if let Some(route) = Route::current() {
        route.component("resource_template", uri);
    }
}

/// A mount's request into the server it mounts: its method, the
/// component it names as that server knows it, and what it is about.
pub(crate) struct Delegation<'a> {
    method: &'a str,
    component: &'a str,
    subject: Subject,
}

impl<'a> Delegation<'a> {
    pub(crate) fn new(method: &'a str, component: &'a str, subject: Subject) -> Self {
        Self {
            method,
            component,
            subject,
        }
    }

    /// Runs `delegation`, the request into the server `child`, in a span of
    /// kind `internal` named `delegate {component}`, as Python `FastMCP`'s
    /// `delegate_span` does, and turns its error into the one the mounting
    /// server sees with `masked` outside that span, so the span gets no
    /// event `masked` logs.  A failure records what the mounting server,
    /// whose context `ctx` is, shows its client: its masking setting
    /// decides, so the span holds no text that either server hides.  A
    /// template's read has the template as its key, as Python's does.
    pub(crate) async fn run<T>(
        self,
        ctx: &Context,
        delegation: impl Future<Output = Result<T, RequestError>>,
        masked: impl FnOnce(RequestError) -> RequestError,
    ) -> Result<T, RequestError> {
        let span = self.open(ctx);
        let delegation = AssertUnwindSafe(delegation.instrument(span.clone()));
        let outcome = delegation.catch_unwind().await.map(|o| o.map_err(masked));
        let ended = match &outcome {
            Ok(answer) => Outcome::of(answer.as_ref().err()),
            Err(_) => Outcome::Panicked,
        };
        self.finish(&span, ended, ctx);
        outcome.unwrap_or_else(|payload| std::panic::resume_unwind(payload))
    }

    /// Opens the delegation's span, and records on the span of the route
    /// it runs in the mounted component it reaches.  It is apart from
    /// [`run`](Self::run), which is generic, so that one build of it runs
    /// every line.
    fn open(&self, ctx: &Context) -> tracing::Span {
        let span = delegate_span(self.component, self.method);
        let template = ctx.provider_template.as_deref();
        if let Some(template) = template {
            span.record("fastmcp.component.key", template);
        }
        if let Some(route) = Route::current() {
            route.delegated(self, template);
        }
        span
    }

    /// Records how the delegation ended on its span, as the mounting
    /// server, whose context `ctx` is, shows it.
    fn finish(&self, span: &tracing::Span, ended: Outcome<'_>, ctx: &Context) {
        let mask = ctx.mask_error_details();
        let failure = match ended {
            Outcome::Answered => return,
            Outcome::Failed(error) => shown_failure(error, self.subject, mask, self.component),
            Outcome::Panicked => Failure::protocol(&panicked()),
        };
        let hooks = request_hooks(RequestTrace::current(ctx), ctx.server());
        failure.record(span, &hooks);
    }
}

/// The span of a mount's request into the server it mounts.
fn delegate_span(component: &str, method: &str) -> tracing::Span {
    tracing::info_span!(target: super::TARGET, "delegate", otel.name = format!("delegate {component}"), otel.kind = "internal", otel.status_code = Empty, otel.status_description = Empty, fastmcp.provider.type = "FastMCPProvider", fastmcp.component.key = component, mcp.method.name = method, error.type = Empty, rpc.response.status_code = Empty)
}
