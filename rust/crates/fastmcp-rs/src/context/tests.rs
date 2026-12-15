use rmcp::{
    model::{CallToolRequest, CallToolRequestParams, ClientRequest},
    service::PeerRequestOptions,
};
use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::sync::mpsc;
use tokio_util::sync::CancellationToken;

use super::{
    Context, ContextSink, LogLevel, RequestKind, RequestSnapshot, arguments_digest, sorted,
};
use crate::{
    FastMCP,
    client::Client,
    protocol::{self, CallToolResponse, JsonObject},
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[tokio::test]
async fn cancelled_returns_when_the_client_cancels_the_request() {
    let (tx, mut rx) = mpsc::unbounded_channel();
    let tool = Tool::new("wait", move |ctx: Context, _: Empty| {
        let tx = tx.clone();
        async move {
            tx.send("started").unwrap();
            ctx.cancelled().await;
            tx.send("cancelled").unwrap();
        }
    });
    let client = Client::connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    let params = CallToolRequestParams::new("wait").with_arguments(JsonObject::new());
    let request = ClientRequest::CallToolRequest(CallToolRequest::new(params));
    let peer = client.connection().service().peer();
    let handle = peer
        .send_cancellable_request(request, PeerRequestOptions::no_options())
        .await
        .unwrap();

    let started = rx.recv().await;
    handle.cancel(None).await.unwrap();

    assert_eq!(
        (started, rx.recv().await),
        (Some("started"), Some("cancelled"))
    );
    client.close().await.unwrap();
}

#[test]
fn sorted_orders_keys_at_every_depth() {
    let value = sorted(json!({ "b": [{ "d": 1, "c": 2 }], "a": 3 }));

    assert_eq!(value.to_string(), r#"{"a":3,"b":[{"c":2,"d":1}]}"#);
}

#[rstest::rstest]
#[case::missing(None)]
#[case::empty(Some(JsonObject::new()))]
fn no_arguments_digest_as_an_empty_object(#[case] arguments: Option<JsonObject>) {
    assert_eq!(
        arguments_digest(arguments.as_ref()),
        "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
    );
}

/// A sink that sends what it receives on a channel.
struct Recording(mpsc::UnboundedSender<String>);

impl ContextSink for Recording {
    fn log(&self, level: LogLevel, data: Value) -> impl Future<Output = ()> + Send {
        self.0.send(format!("log {level:?} {data}")).unwrap();
        std::future::ready(())
    }

    fn progress(
        &self,
        progress: f64,
        total: Option<f64>,
        message: Option<String>,
    ) -> impl Future<Output = ()> + Send {
        let sent = format!("progress {progress} {total:?} {message:?}");
        self.0.send(sent).unwrap();
        std::future::ready(())
    }
}

/// A snapshot of a `tools/call` that asked for log messages at `info` and
/// came over HTTP with an access token.
fn snapshot() -> RequestSnapshot {
    serde_json::from_value(json!({
        "requestId": 7,
        "method": "tools/call",
        "meta": {
            "io.modelcontextprotocol/protocolVersion": "2026-07-28",
            "io.modelcontextprotocol/clientCapabilities": { "elicitation": {} },
            "io.modelcontextprotocol/logLevel": "info",
        },
        "httpHeaders": [["x-tenant", "acme"], ["authorization", "Bearer t"], ["bad name", "x"]],
        "accessToken": {
            "token": "t",
            "client_id": "c",
            "scopes": ["read"],
            "expires_at": null,
            "resource": null,
            "claims": {},
        },
    }))
    .unwrap()
}

fn detached(sink: impl ContextSink, cancel: CancellationToken) -> Context {
    Context::detached(&FastMCP::new("s").handle(), snapshot(), sink, cancel).unwrap()
}

#[test]
fn a_detached_sink_without_its_own_deadline_uses_the_servers_request_state_ttl() {
    let ttl = std::time::Duration::from_secs(37);
    let server = FastMCP::new("s").request_state_ttl(ttl);
    let ctx =
        Context::detached(&server.handle(), snapshot(), (), CancellationToken::new()).unwrap();

    assert_eq!(ctx.request_state_ttl(), ttl);
}

#[tokio::test]
async fn a_detached_context_logs_and_reports_progress_through_its_sink() {
    let (events, mut received) = mpsc::unbounded_channel();
    let ctx = detached(Recording(events), CancellationToken::new());

    ctx.log(LogLevel::Debug, "below the level").await;
    ctx.log(LogLevel::Info, "kept").await;
    ctx.report_progress(1.0, Some(2.0), Some("half")).await;
    drop(ctx);

    let mut calls = Vec::new();
    received.recv_many(&mut calls, 3).await;
    assert_eq!(
        calls,
        [
            r#"log Info {"extra":null,"msg":"kept"}"#,
            r#"progress 1 Some(2.0) Some("half")"#
        ]
    );
}

#[tokio::test]
async fn the_unit_sink_drops_everything() {
    let ctx = detached((), CancellationToken::new());

    ctx.log(LogLevel::Info, "dropped").await;
    ctx.report_progress(1.0, None, None).await;

    assert!(ctx.peer().is_none());
}

#[test]
#[expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, which fastmcp still offers"
)]
fn a_detached_context_reads_its_snapshot() {
    let cancel = CancellationToken::new();
    let ctx = detached((), cancel.clone());
    cancel.cancel();

    assert_eq!(
        (
            ctx.request_id(),
            ctx.method(),
            ctx.kind(),
            ctx.protocol_version(),
            ctx.client_capabilities().elicitation.is_some(),
            ctx.log_level(),
            ctx.server().name(),
        ),
        (
            protocol::RequestId::Number(7),
            "tools/call",
            RequestKind::CallTool,
            protocol::ProtocolVersion::V_2026_07_28,
            true,
            Some(protocol::LoggingLevel::Info),
            "s".to_owned(),
        )
    );
    assert_eq!(
        (ctx.access_token().map(|t| t.client_id), ctx.is_cancelled()),
        (Some("c".to_owned()), true)
    );
    assert_eq!(ctx.snapshot(), snapshot());
    assert_eq!(ctx.meta(), &snapshot().meta);
}

#[cfg(feature = "http-server")]
#[test]
fn a_detached_context_restores_the_headers_it_can() {
    let ctx = detached((), CancellationToken::new());

    let all = ctx.all_http_headers().map(http::HeaderMap::len);
    let forwarded = ctx.http_headers().map(|h| h.contains_key("authorization"));

    assert_eq!((all, forwarded), (Some(2), Some(false)));
}

#[tokio::test]
async fn a_live_context_snapshots_its_request() {
    let tool = Tool::new("snap", |ctx: Context, _: Empty| async move {
        serde_json::to_string(&ctx.snapshot()).unwrap()
    });
    let client = Client::connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();

    let result = client.call_tool("snap", json!({})).await.unwrap();
    client.close().await.unwrap();

    let snapshot: RequestSnapshot = serde_json::from_str(result.text().unwrap()).unwrap();
    assert_eq!(
        (
            snapshot.method.as_str(),
            snapshot.http_headers,
            snapshot.access_token
        ),
        ("tools/call", None, None)
    );
}

#[tokio::test]
async fn a_detached_context_runs_a_tool_through_the_server() {
    let (events, mut received) = mpsc::unbounded_channel();
    let tool = Tool::new("work", |ctx: Context, _: Empty| async move {
        ctx.log(LogLevel::Info, "working").await;
        ctx.method().to_owned()
    });
    let mcp = FastMCP::new("s").tool(tool);
    let ctx = Context::detached(
        &mcp.handle(),
        snapshot(),
        Recording(events),
        CancellationToken::new(),
    )
    .unwrap();
    let params = CallToolRequestParams::new("work").with_arguments(JsonObject::new());

    let result = mcp.handle().call_tool(params, ctx).await.unwrap();

    let CallToolResponse::Complete(result) = result else {
        panic!("the tool asked for input");
    };
    assert_eq!(
        (
            serde_json::to_value(&result.content).unwrap()[0]["text"].clone(),
            received.recv().await
        ),
        (
            json!("tools/call"),
            Some(r#"log Info {"extra":null,"msg":"working"}"#.to_owned())
        )
    );
}

/// The client id of the request's access token and the value of its
/// `x-tenant` header, as its snapshot records them.
#[cfg(feature = "http-server")]
async fn who(ctx: Context, _: Empty) -> String {
    let snapshot = ctx.snapshot();
    let client = snapshot.access_token.map(|token| token.client_id);
    let headers = snapshot.http_headers.unwrap_or_default();
    let tenant = headers.into_iter().find(|(name, _)| name == "x-tenant");
    format!(
        "{}-{}",
        client.unwrap_or_default(),
        tenant.unwrap_or_default().1
    )
}

#[cfg(feature = "http-server")]
#[tokio::test]
async fn a_snapshot_over_http_keeps_the_headers_and_the_access_token() {
    use tower::ServiceExt;

    let service = FastMCP::new("s")
        .tool(Tool::new("who", who))
        .http_service()
        .unwrap();
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {
            "name": "who",
            "arguments": {},
            "_meta": {
                "io.modelcontextprotocol/protocolVersion": "2026-07-28",
                "io.modelcontextprotocol/clientInfo": { "name": "test", "version": "1" },
                "io.modelcontextprotocol/clientCapabilities": {},
            },
        },
    });
    let mut request = http::Request::post("/mcp")
        .header("host", "localhost")
        .header("accept", "application/json, text/event-stream")
        .header("content-type", "application/json")
        .header("mcp-protocol-version", "2026-07-28")
        .header("mcp-method", "tools/call")
        .header("mcp-name", "who")
        .header("x-tenant", "acme")
        .body(axum::body::Body::from(body.to_string()))
        .unwrap();
    let token = super::AccessToken::new("t", "c", ["read".to_owned()]);
    request.extensions_mut().insert(token);

    let response = service.oneshot(request).await.unwrap();
    let body = axum::body::to_bytes(axum::body::Body::new(response.into_body()), usize::MAX)
        .await
        .unwrap();

    let body = String::from_utf8(body.to_vec()).unwrap();
    assert!(body.contains(r#""text":"c-acme""#), "{body}");
}

#[tokio::test]
async fn a_live_context_reads_its_request() {
    let tool = Tool::new("about", |ctx: Context, _: Empty| async move {
        format!("{:?} {}", ctx.request_id(), ctx.protocol_version())
    });
    let client = Client::connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();

    let result = client.call_tool("about", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result.text(), Some("Number(1) 2026-07-28"));
}

#[tokio::test]
async fn live_and_detached_contexts_seal_with_the_key_set_while_serving() {
    let seal = Tool::new("seal", |ctx: Context, _: Empty| async move {
        let envelope = json!({ "expires": u64::MAX, "answers": {} });
        ctx.codec().seal(&envelope, b"call")
    });
    let mcp = FastMCP::new("s")
        .request_state_key("a-first-request-state-key-of-32-bytes")
        .tool(seal);
    let client = Client::connect(&mcp).await.unwrap();

    let mcp = mcp.request_state_key("a-second-request-state-key-of-32-bytes");
    let called = client.call_tool("seal", json!({})).await.unwrap();
    client.close().await.unwrap();
    let detached = Context::detached(&mcp.handle(), snapshot(), (), CancellationToken::new());

    let sealed = called.text().unwrap().to_owned();
    let opened = detached.unwrap().codec().open(&sealed, b"call", 0);
    assert!(opened.is_some(), "{sealed}");
}

#[test]
fn debug_output_leaves_out_the_credentials() {
    let mut snapshot = snapshot();
    snapshot.http_headers = Some(vec![
        ("Authorization".to_owned(), "Bearer secret-1".to_owned()),
        ("cookie".to_owned(), "secret-2".to_owned()),
        ("x-trace".to_owned(), "kept".to_owned()),
    ]);
    snapshot.access_token = Some(super::AccessToken::new("secret-3", "the-client", []));

    let printed = format!("{snapshot:?}");

    assert!(!printed.contains("secret"), "{printed}");
    assert!(
        printed.contains("kept") && printed.contains("the-client"),
        "{printed}"
    );
}

mod extract;
#[cfg(all(feature = "http-server", feature = "http-client"))]
mod http_server;
mod inprocess;
mod redaction;
mod request;
mod shutdown;
