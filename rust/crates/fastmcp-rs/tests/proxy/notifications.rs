use fastmcp::{
    Context, FastMCP,
    client::Client,
    protocol::{CallToolRequestParams, JsonObject},
    providers::Provider,
    proxy::ProxyProvider,
    tools::Tool,
};
use serde_json::json;
use std::{sync::Arc, time::Duration};
use tokio::{
    sync::{Barrier, Notify, mpsc::unbounded_channel},
    time::timeout,
};
use tokio_util::sync::CancellationToken;

#[tokio::test]
async fn overlapping_requests_keep_progress_separate_and_drop_ambiguous_logs() {
    let barrier = Arc::new(Barrier::new(2));
    let backend = FastMCP::new("work").tool(Tool::new(
        "work",
        move |ctx: Context, params: JsonObject| {
            let barrier = barrier.clone();
            async move {
                barrier.wait().await;
                ctx.info("private").await;
                ctx.report_progress(1., None, params["name"].as_str()).await;
                barrier.wait().await;
                "done"
            }
        },
    ));
    let gateway = fastmcp::create_proxy(super::connect(&backend).await);
    let (a, mut alice) = unbounded_channel();
    let (b, mut bob) = unbounded_channel();
    let (logs, mut messages) = unbounded_channel();
    let another = logs.clone();
    let first = Client::builder()
        .on_log(move |_| logs.send(()).unwrap())
        .on_progress(move |p| a.send(p.message.unwrap()).unwrap())
        .connect(&gateway)
        .await
        .unwrap();
    let second = Client::builder()
        .on_log(move |_| another.send(()).unwrap())
        .on_progress(move |p| b.send(p.message.unwrap()).unwrap())
        .connect(&gateway)
        .await
        .unwrap();
    timeout(Duration::from_secs(2), async {
        tokio::try_join!(
            first.call_tool("work", json!({"name":"Alice"})),
            second.call_tool("work", json!({"name":"Bob"}))
        )
        .unwrap();
        assert_eq!(alice.recv().await.as_deref(), Some("Alice"));
        assert_eq!(bob.recv().await.as_deref(), Some("Bob"));
    })
    .await
    .unwrap();
    assert!(alice.try_recv().is_err());
    assert!(bob.try_recv().is_err());
    assert!(messages.try_recv().is_err());
    first.close().await.unwrap();
    second.close().await.unwrap();
}

#[tokio::test]
async fn cancellation_interrupts_an_outstanding_backend_request() {
    let started = Arc::new(Notify::new());
    let waiting = started.clone();
    let backend =
        FastMCP::new("work").tool(Tool::new("wait", move |ctx: Context, _: JsonObject| {
            waiting.notify_one();
            async move {
                ctx.cancelled().await;
                "done"
            }
        }));
    let proxy = ProxyProvider::new(super::connect(&backend).await);
    let snapshot = super::catalogs::context("tools/call", "one").snapshot();
    let token = CancellationToken::new();
    let ctx =
        Context::detached(&FastMCP::new("front").handle(), snapshot, (), token.clone()).unwrap();
    let call = proxy.call_tool(CallToolRequestParams::new("wait"), ctx);
    let cancel = async {
        started.notified().await;
        token.cancel();
    };
    let (result, ()) = timeout(Duration::from_secs(2), async { tokio::join!(call, cancel) })
        .await
        .unwrap();
    assert!(result.is_err());
}
