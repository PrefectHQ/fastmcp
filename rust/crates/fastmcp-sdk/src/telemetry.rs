//! The `tracing` spans that fastmcp records, with the names and attributes
//! of Python `FastMCP`'s OpenTelemetry spans, and the [`Telemetry`] hooks
//! that let a bridge such as `fastmcp-sdk-otel` do what `tracing` fields
//! cannot.
//!
//! Every span has the target `fastmcp::telemetry` and the name `request`.
//! Its fields are the OpenTelemetry attributes, so `tracing-opentelemetry`
//! exports them as they are, and `otel.name`, `otel.kind`,
//! `otel.status_code`, and `otel.status_description` set the span's name,
//! kind, and status.
//!
//! - A server records one span of kind `server` for each request, named
//!   after its method.  When the request reaches the component that
//!   answers it, after the middleware, the span is renamed after it, such
//!   as `tools/call greet`, and gets the component's attributes.
//! - A request that runs inside another, such as a call a tool makes
//!   through the middleware, records a span of kind `internal` under it.
//! - A [`Client`](crate::client::Client) records a span of kind `client`
//!   for each list, call, read, and get.
//!
//! A failed request's span gets `error.type`, the status `error` with the
//! text the client receives, and a call to [`Telemetry::failed`], which a
//! bridge turns into an `exception` event.

#[cfg(feature = "client")]
mod client;
mod server;
#[cfg(test)]
#[cfg(all(feature = "client", feature = "http-server"))]
mod tests;

use std::{fmt, sync::Arc};

#[cfg(feature = "client")]
pub(crate) use client::{ClientSpan, client_span};
pub(crate) use server::{
    Delegation, RequestTrace, WeakRequestTrace, local_component, provided_template, route,
    tool_failure,
};

use crate::{Context, TransportKind, protocol::JsonObject};

/// The span target of every span fastmcp records, which a subscriber's
/// filter names to keep or drop them.
pub const TARGET: &str = "fastmcp::telemetry";

/// The `network.*` attributes of the request `ctx` serves, as Python
/// `FastMCP` gives them to its spans and its usage metric: the transport
/// `tcp`, the protocol `http`, and the HTTP version for a request over
/// HTTP; the transport `pipe` over stdio; and none for a client in the same
/// process.
pub fn network_attributes(ctx: &Context) -> Vec<(&'static str, &'static str)> {
    match ctx.transport() {
        Some(TransportKind::StreamableHttp) => {
            let version = server::http_version(ctx);
            let version = version.map(|version| ("network.protocol.version", version));
            let http = [
                ("network.transport", "tcp"),
                ("network.protocol.name", "http"),
            ];
            http.into_iter().chain(version).collect()
        }
        Some(TransportKind::Stdio) => vec![("network.transport", "pipe")],
        _ => Vec::new(),
    }
}

/// Hooks into the spans fastmcp records, for what a `tracing` field cannot
/// do: set a span's parent, rename a span that has started, add an event,
/// and write trace context into a request's `_meta`.  Register one on a
/// server with [`FastMCP::telemetry`](crate::FastMCP::telemetry) and on a
/// client with
/// [`ClientBuilder::telemetry`](crate::client::ClientBuilder::telemetry).
///
/// Every method has a default that does nothing, so a method added later
/// does not break an implementer.  The hooks run on the task that serves
/// the request and must not block.
pub trait Telemetry: Send + Sync + 'static {
    /// A server's span for a request, before the request runs in it, with
    /// the request's context: the place to set the span's parent from the
    /// trace context in the request's `_meta`.
    fn request_span(&self, span: &tracing::Span, ctx: &Context) {
        let _ = (span, ctx);
    }

    /// A span that has started was renamed after the component its request
    /// reached.  The span's `otel.name` field already holds `name`.
    fn renamed(&self, span: &tracing::Span, name: &str) {
        let _ = (span, name);
    }

    /// A span's request failed.  The span's fields already hold the error
    /// type and status.
    fn failed(&self, span: &tracing::Span, failure: &Failure) {
        let _ = (span, failure);
    }

    /// A client is about to send a request with this `method` from inside
    /// `span`, its client span; the hook adds the trace context to `meta`.
    /// The client calls it for `tools/call`, `resources/read`, and
    /// `prompts/get`, as Python `FastMCP`'s client propagates them.
    fn inject(&self, span: &tracing::Span, method: &str, meta: &mut JsonObject) {
        let _ = (span, method, meta);
    }
}

/// How a request failed, as the span records it.
#[derive(Clone, Debug, PartialEq, Eq)]
#[non_exhaustive]
pub struct Failure {
    /// The span's `error.type`: the JSON-RPC error code, such as `-32602`,
    /// or `tool_error` for a tool that failed.
    pub error_type: String,
    /// The text the client receives, which is the span's status
    /// description.
    pub message: String,
}

impl Failure {
    /// A failure of this type with this message.
    pub fn new(error_type: impl Into<String>, message: impl Into<String>) -> Self {
        Self {
            error_type: error_type.into(),
            message: message.into(),
        }
    }

    /// The failure a JSON-RPC error is.
    pub(crate) fn protocol(error: &crate::ProtocolError) -> Self {
        Self::new(error.code().to_string(), error.message())
    }

    /// Whether the error type is a JSON-RPC code, which the span also
    /// records as `rpc.response.status_code`.
    fn is_protocol(&self) -> bool {
        self.error_type.parse::<i32>().is_ok()
    }

    /// Records the failure on `span`'s fields and tells each hook.
    pub(crate) fn record(&self, span: &tracing::Span, hooks: &Hooks) {
        self.record_fields(span);
        for hook in hooks.iter() {
            hook.failed(span, self);
        }
    }
}

impl Failure {
    /// Records the failure on `span`'s fields.
    fn record_fields(&self, span: &tracing::Span) {
        span.record("error.type", self.error_type.as_str());
        if self.is_protocol() {
            span.record("rpc.response.status_code", self.error_type.as_str());
        }
        span.record("otel.status_code", "error");
        span.record("otel.status_description", self.message.as_str());
    }
}

/// The `error.type` of a tool that failed.
pub(crate) const TOOL_ERROR: &str = "tool_error";

/// The [`Telemetry`] hooks of a server or a client, in registration order.
#[derive(Clone, Default)]
pub(crate) struct Hooks(Vec<Arc<dyn Telemetry>>);

impl Hooks {
    pub(crate) fn push(&mut self, hook: Arc<dyn Telemetry>) {
        self.0.push(hook);
    }

    pub(crate) fn iter(&self) -> impl Iterator<Item = &Arc<dyn Telemetry>> {
        self.0.iter()
    }
}

impl fmt::Debug for Hooks {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Hooks").field("len", &self.0.len()).finish()
    }
}
