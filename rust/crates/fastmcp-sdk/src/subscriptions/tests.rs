use rmcp::{
    ServiceExt,
    model::SubscriptionFilter,
    service::{SubscriptionEnd, SubscriptionSendError},
};
use rstest::rstest;
use schemars::JsonSchema;
use serde::Deserialize;
use tokio::sync::mpsc;

use super::{CAPACITY, Pending, Update, Updates, outcome, stream_failed};
use crate::{
    Context, FastMCP, ServerHandle,
    client::{Client, ClientBuilder, ConnectOptions, Connection},
    prompts::{Arguments, Message, Prompt},
    resources::{Params, Resource},
    tools::Tool,
};

#[derive(Deserialize, JsonSchema)]
struct Empty {}

fn tool(name: &str) -> Tool {
    Tool::new(name, |_: Context, _: Empty| async {})
}

fn resource(uri: &str) -> Resource {
    Resource::new(uri, |_: Context, _: Params| async { "text" }).unwrap()
}

fn prompt(name: &str) -> Prompt {
    Prompt::new(name, |_: Context, _: Arguments| async {
        vec![Message::user("hi")]
    })
}

/// A builder whose handlers report each notification on a channel, as
/// `kind` for a list change and `updated <uri>` for a resource update.
fn reporting() -> (ClientBuilder, mpsc::UnboundedReceiver<String>) {
    let (tx, rx) = mpsc::unbounded_channel();
    let tell = |kind: &'static str| {
        let tx = tx.clone();
        move || drop(tx.send(kind.to_owned()))
    };
    let updates = tx.clone();
    let builder = Client::builder()
        .on_tool_list_changed(tell("tools"))
        .on_prompt_list_changed(tell("prompts"))
        .on_resource_list_changed(tell("resources"))
        .on_resource_updated(move |update| drop(updates.send(format!("updated {}", update.uri))));
    (builder, rx)
}

async fn next(rx: &mut mpsc::UnboundedReceiver<String>, count: usize) -> Vec<String> {
    let mut all = Vec::new();
    while all.len() < count {
        all.push(rx.recv().await.unwrap());
    }
    all
}

/// The server, a client of it that reports its notifications, and what the
/// client heard.
async fn listening() -> (FastMCP, Client, mpsc::UnboundedReceiver<String>) {
    let mcp = FastMCP::new("s");
    let (builder, heard) = reporting();
    let client = builder.connect(&mcp).await.unwrap();
    (mcp, client, heard)
}

#[rstest]
#[case::add_tool(|h: &ServerHandle| h.add_tool(tool("t")).unwrap(), "tools")]
#[case::add_resource(|h: &ServerHandle| h.add_resource(resource("a://b")).unwrap(), "resources")]
#[case::add_prompt(|h: &ServerHandle| h.add_prompt(prompt("p")).unwrap(), "prompts")]
#[case::notify_tools(ServerHandle::notify_tools_changed, "tools")]
#[case::notify_resources(ServerHandle::notify_resources_changed, "resources")]
#[case::notify_prompts(ServerHandle::notify_prompts_changed, "prompts")]
#[tokio::test]
async fn a_change_reaches_the_client_that_listens(
    #[case] change: fn(&ServerHandle),
    #[case] heard: &str,
) {
    let (mcp, client, mut rx) = listening().await;

    change(&mcp.handle());

    assert_eq!(next(&mut rx, 1).await, [heard]);
    client.close().await.unwrap();
}

#[rstest]
#[case::tool(|h: &ServerHandle| h.remove_tool("x"), "tools")]
#[case::resource(|h: &ServerHandle| h.remove_resource("a://x"), "resources")]
#[case::prompt(|h: &ServerHandle| h.remove_prompt("x"), "prompts")]
#[tokio::test]
async fn a_removal_reaches_the_client_that_listens(
    #[case] remove: fn(&ServerHandle) -> bool,
    #[case] heard: &str,
) {
    let mcp = FastMCP::new("s")
        .tool(tool("x"))
        .resource(resource("a://x"))
        .prompt(prompt("x"));
    let (builder, mut rx) = reporting();
    let client = builder.connect(&mcp).await.unwrap();

    remove(&mcp.handle());

    assert_eq!(next(&mut rx, 1).await, [heard]);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_stream_sends_only_the_notifications_its_client_asked_for() {
    let mcp = FastMCP::new("s");
    let (tx, mut rx) = mpsc::unbounded_channel();
    let client = Client::builder()
        .on_prompt_list_changed(move || drop(tx.send("prompts".to_owned())))
        .connect(&mcp)
        .await
        .unwrap();

    mcp.handle().notify_tools_changed();
    mcp.handle().notify_resources_changed();
    mcp.handle().notify_prompts_changed();

    assert_eq!(rx.recv().await.as_deref(), Some("prompts"));
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_subscribed_client_hears_updates_of_its_resource_only() {
    let (mcp, client, mut rx) = listening().await;
    client.subscribe("a://watched").await.unwrap();

    mcp.handle().notify_resource_updated("a://other");
    mcp.handle().notify_resource_updated("a://watched");

    assert_eq!(next(&mut rx, 1).await, ["updated a://watched"]);
    client.close().await.unwrap();
}

#[tokio::test]
async fn an_unsubscribed_resource_is_not_announced() {
    let (mcp, client, mut rx) = listening().await;
    client.subscribe("a://one").await.unwrap();
    client.unsubscribe("a://one");

    mcp.handle().notify_resource_updated("a://one");
    mcp.handle().notify_tools_changed();

    assert_eq!(next(&mut rx, 1).await, ["tools"]);
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_stream_that_missed_updates_announces_every_resource_it_watches() {
    let (mcp, client, mut rx) = listening().await;
    client.subscribe("a://watched").await.unwrap();

    // The stream's task cannot run while this test does, so the updates
    // pile up past the bus's capacity.
    for _ in 0..=CAPACITY {
        mcp.handle().notify_resource_updated("a://elsewhere");
    }
    mcp.handle().notify_resource_updated("a://watched");

    assert_eq!(
        next(&mut rx, 2).await,
        ["updated a://watched", "updated a://watched"]
    );
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_receiver_that_missed_updates_says_so() {
    let updates = Updates::default();
    let mut receiver = updates.subscribe();

    for _ in 0..=CAPACITY {
        updates.publish("a://b");
    }

    assert!(matches!(receiver.recv().await, Some(Update::Missed)));
}

#[tokio::test]
async fn a_receiver_ends_when_the_bus_is_gone() {
    let updates = Updates::default();
    let mut receiver = updates.subscribe();
    drop(updates);

    assert!(receiver.recv().await.is_none());
}

fn tools_filter() -> SubscriptionFilter {
    SubscriptionFilter::builder().tools_list_changed().build()
}

#[tokio::test]
async fn a_stream_hears_a_change_made_before_it_starts_reading() {
    // The change lands between the acceptance of the filter and the start
    // of the stream, which is when a client could be acting on the
    // acknowledgment.
    let handle = FastMCP::new("s").handle();
    let pending = Pending::default();

    pending.accept(&handle, &tools_filter());
    handle.notify_tools_changed();
    let mut stream = pending.take(&handle, &tools_filter());

    assert!(stream.changes.recv().await.unwrap().tools);
}

#[test]
fn a_stream_that_was_never_accepted_gets_new_receivers() {
    let handle = FastMCP::new("s").handle();
    let pending = Pending::default();

    let _stream = pending.take(&handle, &tools_filter());

    assert_eq!(pending.queue().len(), 0);
}

#[tokio::test]
async fn two_handlers_with_one_filter_each_start_from_their_own_acceptance() {
    let handle = FastMCP::new("s").handle();
    let (first, second) = (Pending::default(), Pending::default());

    first.accept(&handle, &tools_filter());
    handle.notify_tools_changed();
    second.accept(&handle, &tools_filter());
    let _second = second.take(&handle, &tools_filter());
    let mut first = first.take(&handle, &tools_filter());

    assert!(first.changes.recv().await.unwrap().tools);
}

#[tokio::test]
async fn a_handler_whose_acknowledgment_failed_leaves_nothing_for_the_next() {
    let handle = FastMCP::new("s").handle();
    let (failed, next) = (Pending::default(), Pending::default());

    failed.accept(&handle, &tools_filter());
    handle.notify_tools_changed();
    let mut stream = next.take(&handle, &tools_filter());
    handle.notify_prompts_changed();

    assert!(stream.changes.recv().await.unwrap().prompts);
}

#[test]
fn a_stream_ends_gracefully_unless_a_send_failed() {
    let closed = Some(SubscriptionSendError::SubscriptionClosed);

    assert_eq!(
        (outcome(None), outcome(closed)),
        (
            Ok(()),
            Err(stream_failed(&SubscriptionSendError::SubscriptionClosed))
        )
    );
}

#[test]
fn a_failed_send_is_an_error_not_a_graceful_end() {
    let error = stream_failed(&SubscriptionSendError::SubscriptionClosed);

    assert_eq!(
        error.message,
        "the subscription stream failed: subscription is no longer active"
    );
}

#[tokio::test]
async fn shutting_the_server_down_ends_a_stream_with_the_graceful_result() {
    let frozen = FastMCP::new("s").freeze(false).unwrap();
    let (server_io, client_io) = tokio::io::duplex(4096);
    let handler = frozen.handler();
    tokio::spawn(async move { handler.serve(server_io).await.unwrap().waiting().await });
    let connection = Connection::over(client_io, ConnectOptions::default())
        .await
        .unwrap();
    let filter = SubscriptionFilter::builder().tools_list_changed().build();
    let mut subscription = connection.service().peer().listen(filter).await.unwrap();

    frozen.shutdown.cancel();
    let heard = subscription.next().await.unwrap();

    assert!(heard.is_none());
    assert!(matches!(
        subscription.end(),
        Some(SubscriptionEnd::Graceful(_))
    ));
}
