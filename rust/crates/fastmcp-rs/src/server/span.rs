//! The hooks that see each request's `tracing` span.  A telemetry bridge
//! adds its parent context through [`FastMCP::on_request_span`] or
//! [`FastMCP::telemetry`]; [`crate::telemetry`] records the spans.

use std::sync::Arc;

use super::changes::Changed;
use crate::{Context, FastMCP, telemetry::Telemetry};

/// A closure from [`FastMCP::on_request_span`], as a [`Telemetry`] hook.
struct RequestSpanHook<F>(F);

impl<F: Fn(&tracing::Span, &Context) + Send + Sync + 'static> Telemetry for RequestSpanHook<F> {
    fn request_span(&self, span: &tracing::Span, ctx: &Context) {
        (self.0)(span, ctx);
    }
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
        self.telemetry(RequestSpanHook(hook))
    }

    /// Calls `telemetry`'s hooks with the spans of the server's requests,
    /// after the hooks registered before it.  A mounted server's requests
    /// and the requests inside a request are recorded with the hooks of
    /// the server whose span they run in.
    #[must_use]
    pub fn telemetry(self, telemetry: impl Telemetry) -> Self {
        let hook: Arc<dyn Telemetry> = Arc::new(telemetry);
        self.handle().update(Changed::NONE, |components| {
            components.telemetry.push(hook);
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
