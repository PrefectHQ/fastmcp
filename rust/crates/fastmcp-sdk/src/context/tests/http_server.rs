//! A handler of an HTTP server reads how the client connected and loses
//! in-process calls when the server shuts down.

use schemars::JsonSchema;
use serde::Deserialize;
use serde_json::{Value, json};
use tokio::{net::TcpListener, sync::oneshot};

use crate::{Context, FastMCP, client::Client, tools::Tool, transport::HttpConfig};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

#[tokio::test]
async fn an_http_handler_reports_its_transport_and_is_refused_in_process_calls_at_shutdown() {
    let (started, mut waiting) = tokio::sync::mpsc::unbounded_channel();
    let probe = Tool::new("probe", move |ctx: Context, _: Empty| {
        let started = started.clone();
        async move {
            started.send(()).unwrap();
            ctx.cancelled().await;
            let after = ctx.list_tools().await.err().map(|error| error.to_string());
            json!({ "transport": ctx.transport(), "after": after }).to_string()
        }
    });
    let mcp = FastMCP::new("s").tool(probe);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/mcp", listener.local_addr().unwrap());
    let (stop, stopped) = oneshot::channel::<()>();
    let serving = tokio::spawn(async move {
        let shutdown = async move { drop(stopped.await) };
        mcp.serve_http(listener, HttpConfig::default(), shutdown)
            .await
    });
    let client = Client::connect(url.as_str()).await.unwrap();
    let call = tokio::spawn(async move {
        let result = client.call_tool("probe", json!({})).await.unwrap();
        client.close().await.unwrap();
        result.text().unwrap().to_owned()
    });

    waiting.recv().await.unwrap();
    stop.send(()).unwrap();

    let seen: Value = serde_json::from_str(&call.await.unwrap()).unwrap();
    assert_eq!(
        seen,
        json!({ "transport": "streamable-http", "after": "the server has shut down" })
    );
    assert!(serving.await.unwrap().is_ok());
}
