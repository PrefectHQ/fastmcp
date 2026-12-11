//! The `tracing` span of each request the server answers, and the hooks
//! that see it before the request runs in it.  A telemetry bridge adds its
//! attributes and parent context through [`FastMCP::on_request_span`].

use std::{fmt, sync::Arc};

use super::changes::Changed;
use crate::{Context, FastMCP};

type Hook = Arc<dyn Fn(&tracing::Span, &Context) + Send + Sync>;

/// The hooks registered with [`FastMCP::on_request_span`].
#[derive(Clone, Default)]
pub(crate) struct SpanHooks(Vec<Hook>);

impl fmt::Debug for SpanHooks {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("SpanHooks")
            .field("len", &self.0.len())
            .finish()
    }
}

/// The span a request runs in, named after its method, after each hook has
/// seen it.  The OpenTelemetry fields are there so that a bridge can record
/// the span's name and status once the request resolves.
pub(crate) fn request_span(ctx: &Context) -> tracing::Span {
    let span = tracing::info_span!(
        "request",
        otel.name = ctx.method(),
        otel.kind = "server",
        otel.status_code = tracing::field::Empty
    );
    let hooks = ctx.server().read().span_hooks.clone();
    for hook in &hooks.0 {
        hook(&span, ctx);
    }
    span
}

impl FastMCP {
    /// Calls `hook` with each request's `tracing` span and context before
    /// the request runs in the span.  A telemetry bridge uses it to set the
    /// span's parent from the trace context in the request's `_meta`.
    #[must_use]
    pub fn on_request_span(
        self,
        hook: impl Fn(&tracing::Span, &Context) + Send + Sync + 'static,
    ) -> Self {
        let hook: Hook = Arc::new(hook);
        self.handle().update(Changed::NONE, |components| {
            components.span_hooks.0.push(hook);
        });
        self
    }
}

#[cfg(test)]
mod tests {
    use serde_json::json;
    use tokio::sync::mpsc;

    use crate::{Context, FastMCP, client::Client, protocol::JsonObject, tools::Tool};

    #[tokio::test]
    async fn a_hook_sees_each_request_with_its_span() {
        let (tx, mut rx) = mpsc::unbounded_channel();
        let tool = Tool::new("t", |_: Context, _: JsonObject| async {});
        let mcp = FastMCP::new("s")
            .tool(tool)
            .on_request_span(move |span, ctx| {
                tx.send((
                    span.metadata().map(tracing::Metadata::name),
                    ctx.method().to_owned(),
                ))
                .unwrap();
            });
        let (_logs, _guard) = crate::server::logs::Logs::capture();
        let client = Client::connect(&mcp).await.unwrap();

        client.call_tool("t", json!({})).await.unwrap();
        client.close().await.unwrap();

        assert_eq!(
            [rx.recv().await, rx.recv().await],
            [
                Some((Some("request"), "server/discover".to_owned())),
                Some((Some("request"), "tools/call".to_owned()))
            ]
        );
    }
}
