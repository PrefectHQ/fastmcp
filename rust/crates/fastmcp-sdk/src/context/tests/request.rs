//! What a handler reads from the request: the client's `_meta`, its
//! extensions, how it connected, and the structured log messages it sends.

#![expect(
    deprecated,
    reason = "the tests read log messages, which 2026-07-28 deprecates"
)]

use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::sync::mpsc;
use tokio_util::sync::CancellationToken;

use crate::{
    Context, ContextSink, FastMCP, LogLevel, TransportKind,
    client::{Client, ClientError, ClientExtension, ConnectOptions, ConnectTarget, Connection},
    protocol::JsonObject,
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

/// A client extension that declares `acme/ext` with a setting, and puts a
/// `client_id` in each request's `_meta`.
struct Identified(&'static str);

impl ClientExtension for Identified {
    fn identifier(&self) -> &'static str {
        "acme/ext"
    }

    fn settings(&self) -> JsonObject {
        json!({ "mode": "fast" }).as_object().cloned().unwrap()
    }

    fn request_meta(&self, _: &str) -> JsonObject {
        json!({ "client_id": self.0 }).as_object().cloned().unwrap()
    }
}

/// Runs a tool that returns `read(ctx)` as text, for a client that
/// `builder` makes, and returns the text.
async fn read(
    builder: crate::client::ClientBuilder,
    read: impl Fn(&Context) -> Value + Send + Sync + 'static,
) -> Value {
    let tool = Tool::new("read", move |ctx: Context, _: Empty| {
        std::future::ready(read(&ctx).to_string())
    });
    let client = builder
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    let result = client.call_tool("read", json!({})).await.unwrap();
    client.close().await.unwrap();
    serde_json::from_str(result.text().unwrap()).unwrap()
}

#[tokio::test]
async fn a_handler_reads_the_client_id_from_meta() {
    let builder = Client::builder().extension(Identified("laptop-3"));

    let seen = read(builder, |ctx| json!(ctx.client_id())).await;

    assert_eq!(seen, json!("laptop-3"));
}

#[tokio::test]
async fn a_request_with_no_client_id_has_none() {
    let seen = read(Client::builder(), |ctx| json!(ctx.client_id())).await;

    assert_eq!(seen, Value::Null);
}

#[tokio::test]
async fn a_handler_reads_the_extensions_the_client_declared() {
    let builder = Client::builder().extension(Identified("x"));

    let seen = read(builder, |ctx| {
        json!([
            ctx.client_extension("acme/ext"),
            ctx.client_extension("acme/other"),
            ctx.client_supports_extension("acme/ext"),
            ctx.client_supports_extension("acme/other"),
        ])
    })
    .await;

    assert_eq!(seen, json!([{ "mode": "fast" }, null, true, false]));
}

#[tokio::test]
async fn an_in_memory_client_reports_the_memory_transport() {
    let seen = read(Client::builder(), |ctx| json!(ctx.transport())).await;

    assert_eq!(seen, json!("memory"));
}

/// The client end of a byte stream to a server that serves it.
struct Duplex(tokio::io::DuplexStream);

impl ConnectTarget for Duplex {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        Connection::over(self.0, options).await
    }
}

#[tokio::test]
async fn the_server_reports_the_transport_it_serves_over() {
    let tool = Tool::new("read", |ctx: Context, _: Empty| {
        std::future::ready(json!(ctx.transport()).to_string())
    });
    let mcp = FastMCP::new("s").tool(tool);
    let mut seen = Vec::new();
    for transport in [None, Some(TransportKind::Stdio)] {
        let (server_io, client_io) = tokio::io::duplex(4096);
        let (reader, writer) = tokio::io::split(server_io);
        let served = mcp.clone();
        let serving = tokio::spawn(async move { served.serve_as(transport, reader, writer).await });
        let client = Client::connect(Duplex(client_io)).await.unwrap();
        let result = client.call_tool("read", json!({})).await.unwrap();
        seen.push(result.text().unwrap().to_owned());
        client.close().await.unwrap();
        serving.await.unwrap().unwrap();
    }

    assert_eq!(seen, ["null", "\"stdio\""]);
}

#[test]
fn transports_have_python_names() {
    let names = [
        TransportKind::Stdio,
        TransportKind::StreamableHttp,
        TransportKind::Memory,
    ]
    .map(TransportKind::as_str);

    assert_eq!(names, ["stdio", "streamable-http", "memory"]);
}

#[test]
fn a_detached_context_has_the_snapshots_transport() {
    let mut snapshot = super::snapshot();
    snapshot.transport = Some(TransportKind::StreamableHttp);
    let ctx = Context::detached(
        &FastMCP::new("s").handle(),
        snapshot,
        (),
        CancellationToken::new(),
    );

    assert_eq!(
        ctx.unwrap().transport(),
        Some(TransportKind::StreamableHttp)
    );
}

#[tokio::test]
async fn the_server_reports_whether_it_masks_errors() {
    let seen = read(Client::builder(), |ctx| json!(ctx.mask_error_details())).await;

    assert_eq!(seen, json!(false));
}

/// Collects what a client's log handler receives.
async fn logged<Fut>(
    send: impl Fn(Context) -> Fut + Send + Sync + Clone + 'static,
) -> Vec<(Option<String>, Value)>
where
    Fut: Future<Output = ()> + Send + 'static,
{
    let tool = Tool::new("log", move |ctx: Context, _: Empty| {
        let send = send.clone();
        send(ctx)
    });
    let (tx, mut rx) = mpsc::unbounded_channel();
    let client = Client::builder()
        .on_log(move |m| tx.send((m.logger, m.data)).unwrap())
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    client.call_tool("log", json!({})).await.unwrap();
    client.close().await.unwrap();
    let mut received = Vec::new();
    while let Some(message) = rx.recv().await {
        received.push(message);
    }
    received
}

#[tokio::test]
async fn structured_data_is_sent_as_the_log_data() {
    let received = logged(|ctx: Context| async move {
        ctx.log_data(LogLevel::Info, json!({ "msg": "imported", "count": 3 }))
            .await;
    })
    .await;

    assert_eq!(received, [(None, json!({ "msg": "imported", "count": 3 }))]);
}

#[tokio::test]
async fn a_named_logger_sets_the_logger_field() {
    let received = logged(|ctx: Context| async move {
        let logger = ctx.logger("importer");
        logger.log(LogLevel::Warning, "slow").await;
        logger.log_data(LogLevel::Info, json!([1, 2])).await;
    })
    .await;

    let mut received = received;
    received.sort_by_key(|(_, data)| data.is_array());
    assert_eq!(
        received,
        [
            (
                Some("importer".to_owned()),
                json!({ "msg": "slow", "extra": null })
            ),
            (Some("importer".to_owned()), json!([1, 2])),
        ]
    );
}

/// A sink that records the logger name of each message.
struct Named(mpsc::UnboundedSender<String>);

impl ContextSink for Named {
    fn log_named(
        &self,
        logger: &str,
        level: LogLevel,
        data: Value,
    ) -> impl Future<Output = ()> + Send {
        self.0.send(format!("{logger} {level:?} {data}")).unwrap();
        std::future::ready(())
    }
}

#[tokio::test]
async fn a_sink_receives_the_name_of_a_named_logger() {
    let (events, mut received) = mpsc::unbounded_channel();
    let ctx = super::detached(Named(events), CancellationToken::new());

    ctx.logger("importer").log(LogLevel::Info, "slow").await;

    assert_eq!(
        received.recv().await.unwrap(),
        "importer Info {\"extra\":null,\"msg\":\"slow\"}"
    );
}

#[tokio::test]
async fn a_sink_without_names_receives_a_named_loggers_messages_unnamed() {
    let (events, mut received) = mpsc::unbounded_channel();
    let ctx = super::detached(super::Recording(events), CancellationToken::new());

    ctx.logger("importer").log(LogLevel::Info, "slow").await;

    assert_eq!(
        received.recv().await.unwrap(),
        "log Info {\"extra\":null,\"msg\":\"slow\"}"
    );
}

#[tokio::test]
async fn log_extra_sends_the_message_and_its_extra_data_as_python_does() {
    let received = logged(|ctx: Context| async move {
        ctx.log_extra(LogLevel::Info, "imported", json!({ "count": 3 }))
            .await;
        ctx.logger("importer")
            .log_extra(LogLevel::Info, "done", json!({ "ok": true }))
            .await;
    })
    .await;

    let mut received = received;
    received.sort_by_key(|(logger, _)| logger.clone());
    assert_eq!(
        received,
        [
            (None, json!({ "msg": "imported", "extra": { "count": 3 } })),
            (
                Some("importer".to_owned()),
                json!({ "msg": "done", "extra": { "ok": true } })
            ),
        ]
    );
}

#[tokio::test]
async fn a_value_that_cannot_be_serialized_is_logged_and_sent_as_null() {
    let (logs, _guard) = crate::server::logs::Logs::capture();
    let received = logged(|ctx: Context| async move {
        let unserializable = std::collections::HashMap::from([((1, 2), "x")]);
        ctx.log_data(LogLevel::Info, unserializable).await;
    })
    .await;

    assert_eq!(received, [(None, Value::Null)]);
    assert!(
        logs.messages()
            .contains(&"log data could not be serialized to JSON, so null was sent".to_owned())
    );
}
