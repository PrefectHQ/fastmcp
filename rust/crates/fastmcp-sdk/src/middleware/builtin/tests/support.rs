//! What the built-in middleware's tests share: a log capture that keeps
//! levels, and a few servers.

use std::{
    fmt,
    sync::{Arc, Mutex},
};

use tracing::{
    Event, Level, Metadata, Subscriber,
    field::{Field, Visit},
    span,
};

use crate::{
    CancellationToken, Context, FastMCP, RequestSnapshot,
    middleware::Middleware,
    protocol::JsonObject,
    tools::{self, ToolError},
};

/// A `tracing` subscriber that records the level and message of each event
/// the built-in middleware writes.
#[derive(Clone, Default)]
pub(super) struct Captured(Arc<Mutex<Vec<(Level, String)>>>);

impl Captured {
    /// Records the events on this thread until the guard drops.
    pub(super) fn start() -> (Self, tracing::subscriber::DefaultGuard) {
        let captured = Self::default();
        let guard = tracing::subscriber::set_default(captured.clone());
        (captured, guard)
    }

    pub(super) fn events(&self) -> Vec<(Level, String)> {
        self.0.lock().unwrap().clone()
    }

    pub(super) fn messages(&self) -> Vec<String> {
        self.events().into_iter().map(|(_, text)| text).collect()
    }
}

struct Message<'a>(&'a mut String);

impl Visit for Message<'_> {
    fn record_debug(&mut self, field: &Field, value: &dyn fmt::Debug) {
        if field.name() == "message" {
            *self.0 = format!("{value:?}");
        }
    }
}

impl Subscriber for Captured {
    fn enabled(&self, _: &Metadata<'_>) -> bool {
        true
    }

    fn new_span(&self, _: &span::Attributes<'_>) -> span::Id {
        span::Id::from_u64(1)
    }

    fn record(&self, _: &span::Id, _: &span::Record<'_>) {}

    fn record_follows_from(&self, _: &span::Id, _: &span::Id) {}

    fn event(&self, event: &Event<'_>) {
        // rmcp and the server log too; these tests are about the middleware.
        if event.metadata().target() != "fastmcp::middleware" {
            return;
        }
        let mut message = String::new();
        event.record(&mut Message(&mut message));
        self.0
            .lock()
            .unwrap()
            .push((*event.metadata().level(), message));
    }

    fn enter(&self, _: &span::Id) {}

    fn exit(&self, _: &span::Id) {}
}

/// A tool that returns its arguments.
pub(super) fn echo() -> tools::Tool {
    tools::Tool::new("echo", |_: Context, arguments: JsonObject| async move {
        tools::Json(arguments)
    })
}

/// A tool that fails with `error()` each time it is called.
pub(super) fn failing<E>(name: &'static str, error: fn() -> E) -> tools::Tool
where
    E: std::error::Error + Send + Sync + 'static,
{
    tools::Tool::new(name, move |_: Context, _: JsonObject| async move {
        Err::<(), ToolError>(error().into())
    })
}

/// A server with the echo tool and `middleware`.
pub(super) fn server(middleware: impl Middleware) -> FastMCP {
    FastMCP::new("s").tool(echo()).middleware(middleware)
}

/// The messages with each duration, which varies, replaced by `N`.
pub(super) fn without_duration(messages: Vec<String>) -> Vec<String> {
    let duration = regex::Regex::new(r"[0-9]+\.[0-9]+ms|duration_ms=[0-9.]+").unwrap();
    messages
        .into_iter()
        .map(|message| {
            duration
                .replace_all(&message, |found: &regex::Captures<'_>| {
                    if found[0].starts_with("duration_ms") {
                        "duration_ms=N"
                    } else {
                        "Nms"
                    }
                })
                .into_owned()
        })
        .collect()
}

/// A context for a `tools/call` on `mcp` that `token` cancels.
pub(super) fn detached(mcp: &FastMCP, token: CancellationToken) -> Context {
    authenticated(mcp, token, None)
}

/// [`detached`], for a request that carried `access_token`.
pub(super) fn authenticated(
    mcp: &FastMCP,
    token: CancellationToken,
    access_token: Option<&crate::AccessToken>,
) -> Context {
    let snapshot: RequestSnapshot = serde_json::from_value(serde_json::json!({
        "requestId": 1,
        "method": "tools/call",
        "meta": {},
        "httpHeaders": null,
        "accessToken": access_token,
    }))
    .unwrap();
    Context::detached(&mcp.handle(), snapshot, (), token).unwrap()
}

/// Answers every `tools/call` with `response`, without calling the tool.
pub(super) struct Answers(pub(super) crate::protocol::CallToolResponse);

impl Middleware for Answers {
    fn on_call_tool(
        &self,
        _: crate::protocol::CallToolRequestParams,
        _: Context,
        _: crate::middleware::Next<
            crate::protocol::CallToolRequestParams,
            crate::protocol::CallToolResponse,
        >,
    ) -> impl Future<
        Output = Result<crate::protocol::CallToolResponse, crate::middleware::RequestError>,
    > + Send {
        std::future::ready(Ok(self.0.clone()))
    }
}
