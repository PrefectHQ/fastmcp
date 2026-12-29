//! In-process requests drain before the last holder stops extensions.

use std::{sync::Arc, time::Duration};

use tokio::time::timeout;
use tokio_util::sync::CancellationToken;

use super::{Empty, inprocess::detached};
use crate::{
    Context, FastMCP,
    protocol::CallToolRequestParams,
    resources::{Params, Resource},
    server::lifespan::tests::{drain, recorded},
    tools::Tool,
};

const DEADLINE: Duration = Duration::from_secs(5);

async fn assert_stop_waits<T, E: std::fmt::Debug>(
    mcp: &FastMCP,
    mut events: tokio::sync::mpsc::UnboundedReceiver<String>,
    release: CancellationToken,
    call: impl Future<Output = Result<T, E>>,
) {
    let running = mcp.start().await.unwrap();
    let mut call = std::pin::pin!(call);
    assert!(futures::poll!(&mut call).is_pending());
    let mut stop = std::pin::pin!(running.stop());
    let stopping = futures::poll!(&mut stop);
    assert_eq!(drain(&mut events), ["start test.example/recorder on s"]);
    assert!(stopping.is_pending());
    assert_eq!(
        detached(mcp).list_tools().await.unwrap_err().to_string(),
        "the server has shut down"
    );
    release.cancel();
    timeout(DEADLINE, call).await.unwrap().unwrap();
    timeout(DEADLINE, stop).await.unwrap();
    assert_eq!(drain(&mut events), ["stop test.example/recorder"]);
}

#[tokio::test]
async fn shutdown_waits_for_a_detached_read_before_stopping_extensions() {
    let (mcp, events) = recorded();
    let release = CancellationToken::new();
    let blocked = release.clone();
    let resource = Resource::new("file:///slow", move |_: Context, _: Params| {
        let ready = blocked.clone();
        async move {
            ready.cancelled().await;
            "done"
        }
    })
    .unwrap();
    let mcp = mcp.resource(resource);
    let ctx = detached(&mcp);
    assert_stop_waits(&mcp, events, release, ctx.read_resource("file:///slow")).await;
}

#[tokio::test]
async fn shutdown_waits_for_an_in_process_tool_call() {
    let (mcp, events) = recorded();
    let release = CancellationToken::new();
    let blocked = release.clone();
    let mcp = mcp.tool(Tool::new("slow", move |_: Context, _: Empty| {
        let ready = blocked.clone();
        async move {
            ready.cancelled().await;
            "done"
        }
    }));
    let handle = mcp.handle();
    let call = handle.call_tool(CallToolRequestParams::new("slow"), detached(&mcp));
    assert_stop_waits(&mcp, events, release, call).await;
}

fn through_another_server(stopper: Resource) -> Resource {
    let other = FastMCP::new("other").resource(stopper);
    Resource::new("file:///stop", move |_: Context, _: Params| {
        let ctx = detached(&other);
        async move {
            ctx.read_resource("file:///stop").await.unwrap();
            "done"
        }
    })
    .unwrap()
}

#[rstest::rstest]
#[case::direct(std::convert::identity)]
#[case::through_another_server(through_another_server)]
#[tokio::test]
async fn a_read_can_stop_its_own_server_without_stopping_extensions_mid_call(
    #[case] wrap: fn(Resource) -> Resource,
) {
    let (mcp, events) = recorded();
    let events = Arc::new(tokio::sync::Mutex::new(events));
    let running = Arc::new(tokio::sync::Mutex::new(None::<crate::server::Running>));
    let stop = running.clone();
    let seen = events.clone();
    let stopper = Resource::new("file:///stop", move |_: Context, _: Params| {
        let stop = stop.clone();
        let seen = seen.clone();
        async move {
            let running = stop.lock().await.take().unwrap();
            running.stop().await;
            assert!(seen.lock().await.try_recv().is_err());
            "done"
        }
    })
    .unwrap();
    let mcp = mcp.resource(wrap(stopper));
    *running.lock().await = Some(mcp.start().await.unwrap());
    let ctx = detached(&mcp);
    assert_eq!(
        events.lock().await.try_recv().unwrap(),
        "start test.example/recorder on s"
    );
    timeout(DEADLINE, ctx.read_resource("file:///stop"))
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        timeout(DEADLINE, events.lock().await.recv())
            .await
            .unwrap()
            .unwrap(),
        "stop test.example/recorder"
    );
}

#[tokio::test]
async fn a_transport_can_stop_nested_calls_while_the_lifespan_is_held() {
    let mcp = FastMCP::new("s");
    let running = mcp.start().await.unwrap();
    let ctx = detached(&mcp);
    ctx.inner.shutdown.cancel();

    let read = ctx.read_resource("file:///a").await.unwrap_err();
    running.stop().await;

    assert_eq!(read.to_string(), "the server has shut down");
}
