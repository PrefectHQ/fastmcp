//! Sending log messages to the client.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, which fastmcp still offers"
)]

use serde::Serialize;
use serde_json::Value;

use super::Output;
use crate::{Context, protocol::LoggingLevel, protocol::LoggingMessageNotificationParam};

/// How severe a log message is: the eight levels of RFC 5424 that MCP uses,
/// ordered from least to most severe.
///
/// fastmcp has its own type because rmcp marks its `LoggingLevel` as
/// deprecated, which would make every caller of [`Context::log`] silence a
/// warning.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum LogLevel {
    /// Detailed information for debugging.
    Debug,
    /// Normal operation.
    Info,
    /// Normal but significant events.
    Notice,
    /// Something unexpected that the handler recovered from.
    Warning,
    /// An operation failed.
    Error,
    /// A component of the system failed.
    Critical,
    /// Someone must act now.
    Alert,
    /// The system is unusable.
    Emergency,
}

impl LogLevel {
    fn protocol(self) -> LoggingLevel {
        match self {
            Self::Debug => LoggingLevel::Debug,
            Self::Info => LoggingLevel::Info,
            Self::Notice => LoggingLevel::Notice,
            Self::Warning => LoggingLevel::Warning,
            Self::Error => LoggingLevel::Error,
            Self::Critical => LoggingLevel::Critical,
            Self::Alert => LoggingLevel::Alert,
            Self::Emergency => LoggingLevel::Emergency,
        }
    }

    fn from_protocol(level: LoggingLevel) -> Self {
        match level {
            LoggingLevel::Debug => Self::Debug,
            LoggingLevel::Info => Self::Info,
            LoggingLevel::Notice => Self::Notice,
            LoggingLevel::Warning => Self::Warning,
            LoggingLevel::Error => Self::Error,
            LoggingLevel::Critical => Self::Critical,
            LoggingLevel::Alert => Self::Alert,
            LoggingLevel::Emergency => Self::Emergency,
        }
    }
}

impl Context {
    /// Sends a debug message to the client.  See [`Context::log`].
    pub async fn debug(&self, message: impl Into<String>) {
        self.log(LogLevel::Debug, message).await;
    }

    /// Sends an info message to the client.  See [`Context::log`].
    pub async fn info(&self, message: impl Into<String>) {
        self.log(LogLevel::Info, message).await;
    }

    /// Sends a warning to the client.  See [`Context::log`].
    pub async fn warning(&self, message: impl Into<String>) {
        self.log(LogLevel::Warning, message).await;
    }

    /// Sends an error message to the client.  See [`Context::log`].
    pub async fn error(&self, message: impl Into<String>) {
        self.log(LogLevel::Error, message).await;
    }

    /// Sends a log message to the client.
    ///
    /// The message goes out as Python `FastMCP`'s `LogData` does:
    /// `{"msg": <message>, "extra": null}`, so a client written against
    /// Python reads `data["msg"]`.  [`Context::log_extra`] fills `extra`,
    /// and [`Context::log_data`] sends any value as it is.
    ///
    /// The client names the least severe level it wants in each request's
    /// `_meta`, and a client that names none receives no log messages, so
    /// a message below that level is dropped.  A message that cannot be sent
    /// is logged with `tracing` and does not fail the handler.  A detached
    /// context sends the message to its sink.
    pub async fn log(&self, level: LogLevel, message: impl Into<String>) {
        self.send_log(level, None, log_record(message.into(), Value::Null))
            .await;
    }

    /// Sends a log message with extra structured data, as Python
    /// `FastMCP`'s `extra` argument does: `{"msg": <message>, "extra":
    /// <extra>}`.  See [`Context::log`].
    pub async fn log_extra(
        &self,
        level: LogLevel,
        message: impl Into<String>,
        extra: impl Serialize,
    ) {
        let extra = to_value(extra);
        self.send_log(level, None, log_record(message.into(), extra))
            .await;
    }

    /// Sends `data` as the log message's data exactly as it is, with no
    /// `msg` and `extra` around it.  A value that cannot be serialized to
    /// JSON is logged with `tracing` and sent as `null`.  Otherwise it
    /// behaves as [`Context::log`].
    pub async fn log_data(&self, level: LogLevel, data: impl Serialize) {
        self.send_log(level, None, to_value(data)).await;
    }

    /// A logger whose messages carry `name` as the `logger` field of each
    /// notification, as Python `FastMCP`'s `logger_name` does.
    pub fn logger(&self, name: impl Into<String>) -> Logger {
        Logger {
            context: self.clone(),
            name: name.into(),
        }
    }

    #[cfg(feature = "proxy")]
    pub(crate) async fn forward_log(&self, message: LoggingMessageNotificationParam) {
        self.send_log(
            LogLevel::from_protocol(message.level),
            message.logger.as_deref(),
            message.data,
        )
        .await;
    }

    async fn send_log(&self, level: LogLevel, logger: Option<&str>, data: Value) {
        if !wanted(level, self.log_level().map(LogLevel::from_protocol)) {
            return;
        }
        let peer = match self.output() {
            Output::Peer(peer) => peer,
            Output::Sink(sink) => return sink.log(level, logger, data).await,
        };
        let mut params = LoggingMessageNotificationParam::new(level.protocol(), data);
        params.logger = logger.map(str::to_owned);
        if let Err(error) = peer.notify_logging_message(params).await {
            tracing::warn!(%error, "a log message could not be sent to the client");
        }
    }
}

/// `{"msg": message, "extra": extra}`, Python's `LogData`.
fn log_record(message: String, extra: Value) -> Value {
    let mut record = serde_json::Map::new();
    record.insert("msg".to_owned(), Value::String(message));
    record.insert("extra".to_owned(), extra);
    Value::Object(record)
}

fn to_value(data: impl Serialize) -> Value {
    serde_json::to_value(data).unwrap_or_else(|error| {
        tracing::warn!(%error, "log data could not be serialized to JSON, so null was sent");
        Value::Null
    })
}

/// A named source of log messages, from [`Context::logger`].
#[derive(Clone, Debug)]
pub struct Logger {
    context: Context,
    name: String,
}

impl Logger {
    /// Sends a log message with this logger's name.  See [`Context::log`].
    pub async fn log(&self, level: LogLevel, message: impl Into<String>) {
        let data = log_record(message.into(), Value::Null);
        self.context.send_log(level, Some(&self.name), data).await;
    }

    /// Sends a message with extra data and this logger's name.  See
    /// [`Context::log_extra`].
    pub async fn log_extra(
        &self,
        level: LogLevel,
        message: impl Into<String>,
        extra: impl Serialize,
    ) {
        let data = log_record(message.into(), to_value(extra));
        self.context.send_log(level, Some(&self.name), data).await;
    }

    /// Sends `data` as it is with this logger's name.  See
    /// [`Context::log_data`].
    pub async fn log_data(&self, level: LogLevel, data: impl Serialize) {
        self.context
            .send_log(level, Some(&self.name), to_value(data))
            .await;
    }
}

/// Whether a client that asked for `least` and more severe receives a
/// message at `level`.
fn wanted(level: LogLevel, least: Option<LogLevel>) -> bool {
    least.is_some_and(|least| level >= least)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::sync::mpsc;

    use super::{LogLevel, wanted};
    use crate::{
        Context, FastMCP,
        client::Client,
        elicitation::raw::{Raw, escaped},
        protocol::{LoggingLevel, LoggingMessageNotificationParam},
        server::logs::Logs,
        tools::Tool,
    };

    #[rstest]
    #[case::nothing_asked(LogLevel::Emergency, None, false)]
    #[case::below(LogLevel::Info, Some(LogLevel::Warning), false)]
    #[case::at(LogLevel::Warning, Some(LogLevel::Warning), true)]
    #[case::above(LogLevel::Emergency, Some(LogLevel::Debug), true)]
    fn messages_at_or_above_the_asked_level_are_wanted(
        #[case] level: LogLevel,
        #[case] least: Option<LogLevel>,
        #[case] expected: bool,
    ) {
        assert_eq!(wanted(level, least), expected);
    }

    #[rstest]
    #[case(LogLevel::Debug, LoggingLevel::Debug)]
    #[case(LogLevel::Info, LoggingLevel::Info)]
    #[case(LogLevel::Notice, LoggingLevel::Notice)]
    #[case(LogLevel::Warning, LoggingLevel::Warning)]
    #[case(LogLevel::Error, LoggingLevel::Error)]
    #[case(LogLevel::Critical, LoggingLevel::Critical)]
    #[case(LogLevel::Alert, LoggingLevel::Alert)]
    #[case(LogLevel::Emergency, LoggingLevel::Emergency)]
    fn each_level_maps_to_the_protocol_level_and_back(
        #[case] level: LogLevel,
        #[case] protocol: LoggingLevel,
    ) {
        assert_eq!(
            (level.protocol(), LogLevel::from_protocol(protocol)),
            (protocol, level)
        );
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
            ctx.log(LogLevel::Critical, "critical").await;
        });
        let (tx, mut rx) = mpsc::unbounded_channel();
        let client = Client::builder()
            .on_log(move |m| tx.send((m.level, m.data)).unwrap())
            .connect(&FastMCP::new("s").tool(chatty))
            .await
            .unwrap();

        client.call_tool("chatty", json!({})).await.unwrap();
        // Each notification reaches the callback on its own task, so the
        // order they arrive in is not the order they were sent in.
        let mut received = Vec::new();
        while received.len() < 5 {
            received.extend(rx.recv().await);
        }
        received.sort_by_key(|(level, _)| LogLevel::from_protocol(*level));

        assert_eq!(
            received,
            [
                (
                    LoggingLevel::Debug,
                    json!({ "msg": "debug", "extra": null })
                ),
                (LoggingLevel::Info, json!({ "msg": "info", "extra": null })),
                (
                    LoggingLevel::Warning,
                    json!({ "msg": "warning", "extra": null })
                ),
                (
                    LoggingLevel::Error,
                    json!({ "msg": "error", "extra": null })
                ),
                (
                    LoggingLevel::Critical,
                    json!({ "msg": "critical", "extra": null })
                ),
            ]
        );
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_request_that_asks_for_no_level_gets_no_messages() {
        let raw = Raw::new(|ctx| async move {
            ctx.error("dropped").await;
            let sent = LoggingMessageNotificationParam::new(LoggingLevel::Info, json!("sent"));
            ctx.peer()
                .unwrap()
                .notify_logging_message(sent)
                .await
                .unwrap();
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
