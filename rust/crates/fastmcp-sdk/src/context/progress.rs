//! Reporting progress to the client.

use super::Output;
use crate::{Context, protocol::ProgressNotificationParam};

impl Context {
    /// Tells the client how far the request has got: `progress` out of
    /// `total`, when the total is known, with an optional `message` that
    /// says what the handler is doing.
    ///
    /// This does nothing when the client sent no progress token with the
    /// request.  A notification that cannot be sent is logged with `tracing`
    /// and does not fail the handler, because progress is advisory.  A
    /// detached context sends all progress to its sink, token or not.
    pub async fn report_progress(&self, progress: f64, total: Option<f64>, message: Option<&str>) {
        let message = message.map(str::to_owned);
        let peer = match self.output() {
            Output::Peer(peer) => peer,
            Output::Sink(sink) => return sink.progress(progress, total, message).await,
        };
        let Some(token) = self.progress_token() else {
            return;
        };
        let mut params = ProgressNotificationParam::new(token, progress);
        params.total = total;
        params.message = message;
        if let Err(error) = peer.notify_progress(params).await {
            tracing::warn!(%error, "a progress notification could not be sent to the client");
        }
    }
}

#[cfg(test)]
mod tests {
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::sync::mpsc;

    use crate::{
        Context, FastMCP,
        client::Client,
        elicitation::raw::{Raw, escaped},
        protocol::{NumberOrString, ProgressNotificationParam, ProgressToken},
        server::logs::Logs,
        tools::Tool,
    };

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    #[tokio::test]
    async fn progress_reaches_a_client_that_sent_a_token() {
        let working = Tool::new("working", |ctx: Context, _: Empty| async move {
            ctx.report_progress(1.0, Some(2.0), Some("halfway")).await;
            ctx.report_progress(2.0, None, None).await;
        });
        let (tx, mut rx) = mpsc::unbounded_channel();
        let client = Client::builder()
            .on_progress(move |p| tx.send((p.progress, p.total, p.message)).unwrap())
            .connect(&FastMCP::new("s").tool(working))
            .await
            .unwrap();

        client.call_tool("working", json!({})).await.unwrap();
        // Each notification reaches the callback on its own task, so the
        // order they arrive in is not the order they were sent in.
        let mut received = Vec::new();
        while received.len() < 2 {
            received.extend(rx.recv().await);
        }
        received.sort_by(|a, b| a.0.total_cmp(&b.0));

        assert_eq!(
            received,
            [
                (1.0, Some(2.0), Some("halfway".to_owned())),
                (2.0, None, None)
            ]
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_request_without_a_progress_token_gets_no_progress() {
        let raw = Raw::new(|ctx| async move {
            ctx.report_progress(1.0, None, None).await;
            let token = ProgressToken(NumberOrString::Number(0));
            let sent = ProgressNotificationParam::new(token, 2.0);
            ctx.peer().unwrap().notify_progress(sent).await.unwrap();
            String::new()
        });
        let (tx, mut rx) = mpsc::unbounded_channel();
        let client = Client::builder()
            .on_progress(move |p| tx.send(p.progress).unwrap())
            .connect(raw)
            .await
            .unwrap();

        client.call_tool("t", json!({})).await.unwrap();

        assert_eq!(rx.recv().await, Some(2.0));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn progress_that_cannot_be_sent_is_logged() {
        let ctx = escaped(Client::builder()).await;
        let (logs, _guard) = Logs::capture();

        ctx.report_progress(1.0, None, None).await;

        assert!(
            logs.messages()
                .contains(&"a progress notification could not be sent to the client".to_owned())
        );
    }
}
