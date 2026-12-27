//! An OpenTelemetry bridge for fastmcp-sdk, the port of Python `FastMCP`'s
//! telemetry: one span per request with the same names and attributes,
//! client spans that send their trace context in `_meta`, and server spans
//! that continue it.
//!
//! fastmcp records its spans with `tracing` (see [`fastmcp::telemetry`]),
//! and `tracing-opentelemetry` exports them.  This crate adds what
//! `tracing` fields cannot carry: a [`Telemetry`] hook that takes a
//! request's parent from the `traceparent` in its `_meta`, renames a span
//! once its component resolves, adds the `exception` event of a failure,
//! and writes the client span's trace context into the requests a client
//! sends.  [`Telemetry::layer`] builds the `tracing-opentelemetry` layer
//! that the [`Mode`] allows.
//!
//! ```rust
//! use fastmcp::{FastMCP, client::Client};
//! use fastmcp_otel::Telemetry;
//! use opentelemetry::trace::TracerProvider as _;
//! use opentelemetry_sdk::trace::{InMemorySpanExporter, SdkTracerProvider};
//! use tracing_subscriber::layer::SubscriberExt as _;
//!
//! # #[tokio::main]
//! # async fn main() -> Result<(), Box<dyn std::error::Error>> {
//! let exporter = InMemorySpanExporter::default();
//! let provider = SdkTracerProvider::builder()
//!     .with_simple_exporter(exporter.clone())
//!     .build();
//! let telemetry = Telemetry::from_env()?;
//! let subscriber =
//!     tracing_subscriber::registry().with(telemetry.layer(provider.tracer(fastmcp_otel::SCOPE)));
//! let _default = tracing::subscriber::set_default(subscriber);
//!
//! let server = FastMCP::new("weather").telemetry(telemetry.clone());
//! let client = Client::builder().telemetry(telemetry).connect(&server).await?;
//! client.list_tools().await?;
//! client.close().await?;
//!
//! let names: Vec<_> = exporter.get_finished_spans()?.into_iter().map(|span| span.name).collect();
//! assert!(names.contains(&"tools/list".into()));
//! # Ok(())
//! # }
//! ```

mod mode;
mod propagate;
mod usage;

/// The examples in `docs/telemetry.md`, compiled and run as doctests.
#[cfg(doctest)]
#[doc = include_str!("../../../docs/telemetry.md")]
struct TelemetryPage;

use opentelemetry::{KeyValue, trace::TraceContextExt as _};
use tracing_opentelemetry::OpenTelemetrySpanExt as _;
use tracing_subscriber::{Layer, filter::FilterFn, registry::LookupSpan};

pub use self::{
    mode::{MODE_ENV, Mode, ModeError},
    usage::{DURATION_METRIC, UsageRecorder},
};
use fastmcp::{Context, protocol::JsonObject, telemetry::Failure};

/// The instrumentation scope of the tracer fastmcp's spans are recorded
/// with, Python `FastMCP`'s `INSTRUMENTATION_NAME`.  It has no version, as
/// Python's has none.
pub const SCOPE: &str = "fastmcp";

/// The OpenTelemetry side of fastmcp's spans.  Register it on a server
/// with [`FastMCP::telemetry`](fastmcp::FastMCP::telemetry), on a client
/// with [`ClientBuilder::telemetry`](fastmcp::client::ClientBuilder::telemetry),
/// and install [`layer`](Self::layer) in the `tracing` subscriber.
///
/// - A server span's parent is the span the `traceparent` and `tracestate`
///   in the request's `_meta` name.  A different span current when the
///   request arrived, such as an HTTP server span, becomes a link, with
///   `fastmcp.link.kind=http_ambient` when the request came over HTTP.
/// - A span renamed after its component is renamed in OpenTelemetry too.
/// - A failure adds an `exception` event with `exception.type`, the span's
///   `error.type`, and `exception.message`, the text the client receives.
/// - A client sends its span's trace context in the `_meta` of each call,
///   read, and get.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Telemetry {
    mode: Mode,
}

impl Telemetry {
    /// Telemetry in `mode`.
    pub fn new(mode: Mode) -> Self {
        Self { mode }
    }

    /// Telemetry in the mode [`MODE_ENV`] names, or [`Mode::Native`] when
    /// it is unset or empty.
    ///
    /// # Errors
    ///
    /// Returns [`ModeError`] when the variable names no mode, as an invalid
    /// value fails Python `FastMCP`'s settings.
    pub fn from_env() -> Result<Self, ModeError> {
        Ok(Self::new(Mode::from_env()?))
    }

    /// The mode.
    pub fn mode(&self) -> Mode {
        self.mode
    }

    /// The `tracing` layer that records spans with `tracer`: a
    /// `tracing-opentelemetry` layer behind [`filter`](Self::filter), and
    /// the layer that continues a request's trace under
    /// [`Mode::PropagationOnly`].  The spans carry only their fields as
    /// attributes, as Python `FastMCP`'s do: no code location, thread,
    /// target, or busy and idle times.
    pub fn layer<S, T>(&self, tracer: T) -> impl Layer<S>
    where
        S: tracing::Subscriber + for<'span> LookupSpan<'span>,
        T: opentelemetry::trace::Tracer + Send + Sync + 'static,
        T::Span: Send + Sync,
    {
        let layer = tracing_opentelemetry::layer()
            .with_tracer(tracer)
            .with_location(false)
            .with_threads(false)
            .with_target(false)
            .with_tracked_inactivity(false);
        layer
            .with_filter(self.filter())
            .and_then(propagate::Continue)
    }

    /// The filter for an OpenTelemetry layer, which [`layer`](Self::layer)
    /// uses.  It leaves out rmcp's own spans, the ones whose target starts
    /// with `rmcp`, as Python `FastMCP` leaves out its SDK's, so a request
    /// span is not the child of a span that lasts the whole connection.
    /// It keeps fastmcp's own spans, the ones with the target
    /// [`fastmcp::telemetry::TARGET`], only in [`Mode::Native`].  It leaves
    /// out the log events of fastmcp and rmcp, which would become events
    /// of the current span: fastmcp logs the text of an unexpected error
    /// that a server which masks error details does not send, and Python's
    /// spans have no log events.
    pub fn filter(&self) -> FilterFn {
        let keep: fn(&tracing::Metadata<'_>) -> bool = if self.native() {
            |metadata| !is_rmcp_span(metadata) && !is_library_event(metadata)
        } else {
            |metadata| {
                let ours = metadata.target() == fastmcp::telemetry::TARGET;
                !is_rmcp_span(metadata) && !is_library_event(metadata) && !ours
            }
        };
        FilterFn::new(keep)
    }

    fn native(self) -> bool {
        self.mode == Mode::Native
    }
}

impl fastmcp::telemetry::Telemetry for Telemetry {
    fn request_span(&self, span: &tracing::Span, ctx: &Context) {
        if self.mode == Mode::Off {
            return;
        }
        let Some(parent) = propagate::extract(ctx.meta()) else {
            return;
        };
        if self.mode == Mode::PropagationOnly {
            propagate::continue_in(span, parent);
            return;
        }
        let ambient = opentelemetry::Context::current();
        let ambient = ambient.span().span_context().clone();
        let remote = parent.span().span_context().clone();
        let _ = span.set_parent(parent);
        let same = ambient.trace_id() == remote.trace_id() && ambient.span_id() == remote.span_id();
        if ambient.is_valid() && !same {
            span.add_link_with_attributes(ambient, link_attributes(ctx));
        }
    }

    fn renamed(&self, span: &tracing::Span, name: &str) {
        if self.native() {
            span.context().span().update_name(name.to_owned());
        }
    }

    fn failed(&self, span: &tracing::Span, failure: &Failure) {
        if self.native() {
            span.add_event(
                "exception",
                vec![
                    KeyValue::new("exception.type", failure.error_type.clone()),
                    KeyValue::new("exception.message", failure.message.clone()),
                ],
            );
        }
    }

    fn inject(&self, span: &tracing::Span, _method: &str, meta: &mut JsonObject) {
        match self.mode {
            Mode::Native => propagate::inject(&span.context(), meta),
            Mode::PropagationOnly => propagate::inject(&opentelemetry::Context::current(), meta),
            Mode::Off => {}
        }
    }
}

/// Whether `metadata` is a span rmcp records.
fn is_rmcp_span(metadata: &tracing::Metadata<'_>) -> bool {
    metadata.is_span() && metadata.target().starts_with("rmcp")
}

/// Whether `metadata` is an event that fastmcp or rmcp logs.
fn is_library_event(metadata: &tracing::Metadata<'_>) -> bool {
    let target = metadata.target();
    let library = ["fastmcp", "rmcp"].iter().any(|crate_name| {
        let rest = target.strip_prefix(crate_name);
        rest.is_some_and(|rest| rest.is_empty() || rest.starts_with("::"))
    });
    metadata.is_event() && library
}

/// The attributes of the link to the span that was current when a request
/// arrived, which `_meta` displaced as its parent.
fn link_attributes(ctx: &Context) -> Vec<KeyValue> {
    if is_http(ctx) {
        vec![KeyValue::new("fastmcp.link.kind", "http_ambient")]
    } else {
        Vec::new()
    }
}

#[cfg(feature = "http-server")]
fn is_http(ctx: &Context) -> bool {
    ctx.http_headers().is_some()
}

#[cfg(not(feature = "http-server"))]
fn is_http(_: &Context) -> bool {
    false
}
