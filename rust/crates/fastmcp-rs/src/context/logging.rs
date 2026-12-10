//! Sending log messages to the client.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, which fastmcp still offers"
)]

use serde_json::Value;

use crate::{Context, protocol::LoggingLevel, protocol::LoggingMessageNotificationParam};

/// The levels from least to most severe.
const SEVERITY: [LoggingLevel; 8] = [
    LoggingLevel::Debug,
    LoggingLevel::Info,
    LoggingLevel::Notice,
    LoggingLevel::Warning,
    LoggingLevel::Error,
    LoggingLevel::Critical,
    LoggingLevel::Alert,
    LoggingLevel::Emergency,
];

impl Context {
    /// Sends a debug message to the client.  See [`Context::log`].
    pub async fn debug(&self, message: impl Into<String>) {
        self.send_log(LoggingLevel::Debug, message.into()).await;
    }

    /// Sends an info message to the client.  See [`Context::log`].
    pub async fn info(&self, message: impl Into<String>) {
        self.send_log(LoggingLevel::Info, message.into()).await;
    }

    /// Sends a warning to the client.  See [`Context::log`].
    pub async fn warning(&self, message: impl Into<String>) {
        self.send_log(LoggingLevel::Warning, message.into()).await;
    }

    /// Sends an error message to the client.  See [`Context::log`].
    pub async fn error(&self, message: impl Into<String>) {
        self.send_log(LoggingLevel::Error, message.into()).await;
    }

    /// Sends a log message to the client.
    ///
    /// The client names the least severe level it wants in each request's
    /// `_meta`, and a client that names none receives no log messages, so
    /// a message below that level is dropped.  A message that cannot be sent
    /// is logged with `tracing` and does not fail the handler.
    pub async fn log(&self, level: LoggingLevel, message: impl Into<String>) {
        self.send_log(level, message.into()).await;
    }

    async fn send_log(&self, level: LoggingLevel, message: String) {
        if !wanted(level, self.log_level()) {
            return;
        }
        let params = LoggingMessageNotificationParam::new(level, Value::String(message));
        if let Err(error) = self.peer().notify_logging_message(params).await {
            tracing::warn!(%error, "a log message could not be sent to the client");
        }
    }
}

/// Whether a client that asked for `least` and more severe receives a
/// message at `level`.
fn wanted(level: LoggingLevel, least: Option<LoggingLevel>) -> bool {
    least.is_some_and(|least| severity(level) >= severity(least))
}

fn severity(level: LoggingLevel) -> usize {
    SEVERITY
        .iter()
        .position(|l| *l == level)
        .unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::sync::mpsc;

    use super::wanted;
    use crate::{
        Context, FastMCP,
        client::Client,
        elicitation::raw::{Raw, escaped},
        protocol::{LoggingLevel, LoggingMessageNotificationParam},
        server::logs::Logs,
        tools::Tool,
    };

    #[rstest]
    #[case::nothing_asked(LoggingLevel::Emergency, None, false)]
    #[case::below(LoggingLevel::Info, Some(LoggingLevel::Warning), false)]
    #[case::at(LoggingLevel::Warning, Some(LoggingLevel::Warning), true)]
    #[case::above(LoggingLevel::Emergency, Some(LoggingLevel::Debug), true)]
    fn messages_at_or_above_the_asked_level_are_wanted(
        #[case] level: LoggingLevel,
        #[case] least: Option<LoggingLevel>,
        #[case] expected: bool,
    ) {
        assert_eq!(wanted(level, least), expected);
    }

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    #[tokio::test]
    async fn a_client_with_a_log_handler_receives_every_message() {
        let chatty = Tool::new("chatty", |ctx: Context, _: Empty| async move {
            ctx.debug("debug").await;
            ctx.info("info").await;
            ctx.warning("warning").await;
            ctx.error("error").await;
            ctx.log(LoggingLevel::Critical, "critical").await;
        });
        let (tx, mut rx) = mpsc::unbounded_channel();
        let client = Client::builder()
            .on_log(move |m| tx.send((m.level, m.data)).unwrap())
            .connect(&FastMCP::new("s").tool(chatty))
            .await
            .unwrap();

        client.call_tool("chatty", json!({})).await.unwrap();
        let mut received = Vec::new();
        rx.recv_many(&mut received, 5).await;

        assert_eq!(
            received,
            [
                (LoggingLevel::Debug, json!("debug")),
                (LoggingLevel::Info, json!("info")),
                (LoggingLevel::Warning, json!("warning")),
                (LoggingLevel::Error, json!("error")),
                (LoggingLevel::Critical, json!("critical")),
            ]
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_request_that_asks_for_no_level_gets_no_messages() {
        let raw = Raw::new(|ctx| async move {
            ctx.error("dropped").await;
            let sent = LoggingMessageNotificationParam::new(LoggingLevel::Info, json!("sent"));
            ctx.peer().notify_logging_message(sent).await.unwrap();
            String::new()
        });
        let (tx, mut rx) = mpsc::unbounded_channel();
        let client = Client::builder()
            .on_log(move |m| tx.send(m.data).unwrap())
            .connect(raw)
            .await
            .unwrap();

        client.call_tool("t", json!({})).await.unwrap();

        assert_eq!(rx.recv().await, Some(json!("sent")));
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_message_that_cannot_be_sent_is_logged() {
        let ctx = escaped(Client::builder().on_log(drop)).await;
        let (logs, _guard) = Logs::capture();

        ctx.info("too late").await;

        assert!(
            logs.messages()
                .contains(&"a log message could not be sent to the client".to_owned())
        );
    }
}
