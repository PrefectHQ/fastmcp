//! The W3C trace context that a request's `_meta` carries as
//! `traceparent` and `tracestate`, Python `FastMCP`'s `TRACE_PARENT_KEY`
//! and `TRACE_STATE_KEY`.  Python copies only those two keys in and out of
//! its propagator, so `_meta` carries no other format.

use std::{cell::RefCell, collections::HashMap};

use opentelemetry::{
    Context, ContextGuard, propagation::TextMapPropagator as _, trace::TraceContextExt as _,
};
use opentelemetry_sdk::propagation::TraceContextPropagator;
use serde_json::Value;
use tracing::{Subscriber, span};
use tracing_subscriber::{
    Layer, layer,
    registry::{LookupSpan, SpanData as _},
};

use fastmcp::protocol::JsonObject;

const TRACE_PARENT: &str = "traceparent";
const TRACE_STATE: &str = "tracestate";

/// The remote span the `traceparent` in `meta` names, with its
/// `tracestate`, or `None` when `meta` names no valid span.
pub(crate) fn extract(meta: &JsonObject) -> Option<Context> {
    let mut carrier = HashMap::new();
    for key in [TRACE_PARENT, TRACE_STATE] {
        if let Some(Value::String(value)) = meta.get(key) {
            carrier.insert(key.to_owned(), value.clone());
        }
    }
    let context = TraceContextPropagator::new().extract_with_context(&Context::current(), &carrier);
    let valid = context.span().span_context().is_remote();
    valid.then_some(context)
}

/// Writes the trace context of `context`'s span into `meta`, when it has a
/// valid one.
pub(crate) fn inject(context: &Context, meta: &mut JsonObject) {
    let mut carrier = HashMap::new();
    TraceContextPropagator::new().inject_context(context, &mut carrier);
    for (key, value) in carrier {
        meta.insert(key, Value::String(value));
    }
}

/// The trace context a request's `_meta` carries, which [`Continue`]
/// makes current while the request's span is entered.
struct Continued(Context);

/// Makes `parent` the current OpenTelemetry context whenever `span` is
/// entered, under [`Mode::PropagationOnly`](crate::Mode::PropagationOnly):
/// fastmcp records no span of its own then, so the spans a handler
/// records are children of the caller's span.  It needs the subscriber
/// to be built on `tracing_subscriber`'s `Registry`, which stores the
/// context with the span.
pub(crate) fn continue_in(span: &tracing::Span, parent: Context) {
    span.with_subscriber(|(id, dispatch)| {
        let registry = dispatch.downcast_ref::<tracing_subscriber::Registry>();
        let data = registry.and_then(|registry| registry.span_data(id));
        let _: Option<()> = data.map(|data| data.extensions_mut().insert(Continued(parent)));
    });
}

thread_local! {
    /// The contexts [`Continue`] attached on this thread, innermost last,
    /// with the span each belongs to.
    static ATTACHED: RefCell<Vec<(span::Id, ContextGuard)>> = const { RefCell::new(Vec::new()) };
}

/// The layer that attaches the context [`continue_in`] stored while its
/// span is entered.
pub(crate) struct Continue;

impl<S: Subscriber + for<'a> LookupSpan<'a>> Layer<S> for Continue {
    fn on_enter(&self, id: &span::Id, ctx: layer::Context<'_, S>) {
        let Some(span) = ctx.span(id) else { return };
        let Some(parent) = span.extensions().get::<Continued>().map(|c| c.0.clone()) else {
            return;
        };
        ATTACHED.with(|attached| attached.borrow_mut().push((id.clone(), parent.attach())));
    }

    fn on_exit(&self, id: &span::Id, _: layer::Context<'_, S>) {
        ATTACHED.with(|attached| {
            let mut attached = attached.borrow_mut();
            if attached.last().is_some_and(|(entered, _)| entered == id) {
                attached.pop();
            }
        });
    }
}
