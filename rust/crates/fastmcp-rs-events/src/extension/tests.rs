use std::{collections::BTreeMap, sync::Arc, time::Duration};

use fastmcp::{AccessToken, CancellationToken, Context, FastMCP, client::Client};
use rmcp::model::{ClientRequest, CustomRequest, ServerResult};
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::sync::mpsc;

use super::{EventsExtension, principal};
use crate::{BoxError, Error, EventFeed, EventLog, LogRead, MemoryLog, Record};

/// A push.
#[derive(Clone, Debug, Serialize, Deserialize, JsonSchema)]
struct Push {
    n: u32,
}

/// No doc comment on this one.
#[derive(Serialize, Deserialize, JsonSchema)]
#[schemars(description = "")]
struct Bare {
    n: u32,
}

#[derive(Serialize, Deserialize, JsonSchema)]
struct Args {
    repo: String,
}

#[derive(Serialize, Deserialize, JsonSchema)]
struct Open {
    #[serde(flatten)]
    rest: BTreeMap<String, String>,
}

#[derive(Serialize, Deserialize, JsonSchema)]
struct BadHeader {
    #[schemars(extend("x-mcp-header" = "a b"))]
    repo: String,
}

/// A payload whose schema is an object's but that cannot serialize.
#[derive(Serialize, Deserialize, JsonSchema)]
struct Unserializable {
    by_pair: BTreeMap<String, Vec<u8>>,
    #[serde(skip_deserializing, serialize_with = "fail")]
    broken: (),
}

#[expect(
    clippy::trivially_copy_pass_by_ref,
    reason = "serde's serialize_with signature"
)]
fn fail<S: serde::Serializer>(_: &(), _: S) -> Result<S::Ok, S::Error> {
    Err(serde::ser::Error::custom("no"))
}

#[expect(clippy::unnecessary_wraps, reason = "a filter's signature")]
fn keep<T>(_: &Context, event: T, _: &Args) -> Result<Option<T>, BoxError> {
    Ok(Some(event))
}

#[rstest]
#[case::empty_name("", "event \"\": the name is empty")]
#[case::not_an_object("scalar", "event \"scalar\": the payload must have an object schema")]
fn a_type_that_cannot_be_served_is_refused(#[case] name: &str, #[case] message: &str) {
    let events = EventsExtension::new();

    let refused = if name == "scalar" {
        events.event::<u32>(name).map(|_| ())
    } else {
        events.event::<Push>(name).map(|_| ())
    };

    assert_eq!(refused.unwrap_err().to_string(), message);
}

#[test]
fn a_taken_name_is_refused() {
    let events = EventsExtension::new();
    events.event::<Push>("p").unwrap();

    let again = events.filtered_event("p", keep::<Push>);

    assert!(matches!(again, Err(Error::DuplicateEvent(name)) if name == "p"));
}

#[test]
fn arguments_without_an_object_schema_are_refused() {
    let events = EventsExtension::new();

    let refused = events.filtered_event("p", |_: &Context, p: Push, _: &u32| Ok(Some(p)));

    assert_eq!(
        refused.unwrap_err().to_string(),
        "event \"p\": the arguments must have an object schema"
    );
}

#[test]
fn an_invalid_header_annotation_is_refused() {
    let events = EventsExtension::new();

    let refused = events.filtered_event("p", |_: &Context, p: Push, _: &BadHeader| Ok(Some(p)));

    assert!(
        refused
            .unwrap_err()
            .to_string()
            .contains("x-mcp-header annotation is invalid")
    );
}

#[test]
fn a_taken_source_name_is_refused() {
    let events = EventsExtension::new();
    let source = |_: EventFeed| async { Ok(()) };
    events.source("s", source).unwrap();

    let again = events.source("s", source);

    assert_eq!(
        again.unwrap_err().to_string(),
        "a source named \"s\" is already registered"
    );
}

#[rstest]
#[case::push(true, json!(["poll", "push", "webhook"]))]
#[case::without_push(false, json!(["poll", "webhook"]))]
fn a_filtered_event_lists_its_delivery_modes_and_metadata(
    #[case] push: bool,
    #[case] delivery: Value,
) {
    let events = EventsExtension::new();
    let event = events
        .filtered_event("p", keep::<Push>)
        .unwrap()
        .description("repo push")
        .meta([("scope".into(), json!("repo"))].into_iter().collect());
    let descriptor = events
        .registration(event.name())
        .unwrap()
        .descriptor(push, true);
    assert_eq!(descriptor["delivery"], delivery);
    assert_eq!(descriptor["description"], "repo push");
    assert_eq!(descriptor["_meta"]["scope"], "repo");
    assert_eq!(descriptor["inputSchema"]["required"], json!(["repo"]));
}

#[tokio::test]
async fn attaching_a_reader_prevents_emitting_into_the_log() {
    let events = EventsExtension::new();
    let typed = events.event::<Push>("p").unwrap();
    typed
        .reader(|_, _| async { Ok(crate::Batch::default()) })
        .unwrap();
    assert!(matches!(typed.emit(Push { n: 1 }).await, Err(Error::HasReader(name)) if name == "p"));
}

#[test]
fn debug_output_names_the_types() {
    let events = EventsExtension::default();
    let push = events.event::<Push>("p").unwrap();

    assert_eq!(
        (
            format!("{events:?}"),
            format!("{:?}", push.clone()),
            format!("{:?}", EventsExtension::builder().without_sources()),
        ),
        (
            r#"EventsExtension { types: ["p"], .. }"#.to_owned(),
            r#"EventType { name: "p", .. }"#.to_owned(),
            "EventsBuilder { poll_interval: 30s, push: true, run_sources: false, .. }".to_owned(),
        )
    );
}

fn token(claims: Value) -> AccessToken {
    let mut token = AccessToken::new("t", "app", Vec::new());
    token.subject = Some("alice".to_owned());
    token.claims = serde_json::from_value(claims).unwrap();
    token
}

#[rstest]
#[case::no_issuer(json!({}), r#"["app",null,"alice"]"#)]
#[case::issuer(json!({"iss": "https://id"}), r#"["app","https://id","alice"]"#)]
#[case::odd_issuer(json!({"iss": 7}), r#"["app","7","alice"]"#)]
#[case::unicode_issuer(json!({"iss": "é"}), r#"["app","\u00e9","alice"]"#)]
fn a_principal_is_client_issuer_and_subject(#[case] claims: Value, #[case] expected: &str) {
    assert_eq!(principal(&token(claims)), expected);
}

async fn custom(client: &Client, method: &str, params: Value) -> Result<Value, String> {
    let request = ClientRequest::CustomRequest(CustomRequest::new(method, Some(params)));
    let peer = client.peer();
    match peer.send_request(request).await {
        Ok(ServerResult::CustomResult(result)) => Ok(result.0),
        other => Err(format!("{other:?}")),
    }
}

#[tokio::test]
async fn in_memory_requests_have_no_headers_to_check() {
    let events = EventsExtension::new();
    let typed = events.filtered_event("p", keep::<Push>).unwrap();
    typed.emit(Push { n: 1 }).await.unwrap();
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let result = custom(
        &client,
        "events/poll",
        json!({"name": "p", "arguments": {"repo": "a"}, "cursor": "x"}),
    )
    .await;
    client.close().await.unwrap();

    assert_eq!(result.unwrap()["events"][0]["data"], json!({"n": 1}));
}

#[tokio::test]
async fn a_type_without_a_description_lists_none() {
    let events = EventsExtension::new();
    events.event::<Bare>("bare").unwrap();
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let result = custom(&client, "events/list", json!({})).await.unwrap();
    client.close().await.unwrap();

    assert_eq!(result["events"][0].get("description"), None);
}

#[tokio::test]
async fn a_type_with_open_arguments_takes_any_name() {
    let events = EventsExtension::new();
    events
        .filtered_event("open", |_: &Context, p: Push, _: &Open| Ok(Some(p)))
        .unwrap();
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let result = custom(
        &client,
        "events/poll",
        json!({"name": "open", "arguments": {"any": "x"}}),
    )
    .await;
    client.close().await.unwrap();

    assert!(result.unwrap()["cursor"].is_string());
}

#[tokio::test]
async fn a_payload_that_does_not_serialize_is_not_emitted() {
    let events = EventsExtension::new();
    let typed = events.event::<Odd>("u").unwrap();

    let emitted = typed
        .emit(Odd::Broken(Unserializable {
            by_pair: BTreeMap::new(),
            broken: (),
        }))
        .await;

    assert!(matches!(emitted, Err(Error::Payload { .. })), "{emitted:?}");
}

/// A log whose appends fail.
struct Broken;

#[expect(
    clippy::unused_async_trait_impl,
    reason = "a test log that answers at once"
)]
impl EventLog for Broken {
    async fn head(&self, _: &str) -> Result<String, BoxError> {
        Ok(String::new())
    }
    async fn append(&self, _: &str, _: Record) -> Result<(), BoxError> {
        Err("the disk is full".into())
    }
    async fn read(&self, _: &str, _: &str, _: usize) -> Result<LogRead, BoxError> {
        Ok(LogRead::default())
    }
    async fn wait(&self, _: &str, _: Option<&str>, _: Duration) -> Result<bool, BoxError> {
        Ok(false)
    }
    async fn source_position(&self, _: &str) -> Result<Option<String>, BoxError> {
        Ok(None)
    }
    async fn save_source_position(&self, _: &str, _: &str) -> Result<(), BoxError> {
        Ok(())
    }
    async fn hold_source(&self, _: &str, _: &str, _: Duration) -> Result<bool, BoxError> {
        Ok(true)
    }
}

#[tokio::test]
async fn a_failed_append_is_a_log_error() {
    let events = EventsExtension::builder().log(Broken).build();
    let typed = events.event::<Push>("p").unwrap();
    let (head, read, wait, position, saved, granted) = (
        typed.head().await.unwrap(),
        Broken.read("p", "", 1).await.unwrap(),
        Broken.wait("p", None, Duration::ZERO).await.unwrap(),
        Broken.source_position("s").await.unwrap(),
        Broken.save_source_position("s", "p").await.unwrap(),
        Broken.hold_source("s", "h", Duration::ZERO).await.unwrap(),
    );

    let emitted = typed.emit(Push { n: 1 }).await;

    assert_eq!(
        emitted.unwrap_err().to_string(),
        "logging event \"p\" failed: the disk is full"
    );
    assert_eq!(
        (head, read, wait, position, saved, granted),
        (String::new(), LogRead::default(), false, None, (), true)
    );
}

/// Sends `"stopped"` when dropped, as a source's future is when it stops.
struct Stopped(mpsc::UnboundedSender<&'static str>);

impl Drop for Stopped {
    fn drop(&mut self) {
        let _sent = self.0.send("stopped");
    }
}

/// A source that reports its start and its stop on `tx`, and otherwise
/// runs until stopped.
fn reporting(
    tx: mpsc::UnboundedSender<&'static str>,
) -> impl Fn(EventFeed) -> futures::future::BoxFuture<'static, Result<(), BoxError>> {
    move |_| {
        let tx = tx.clone();
        Box::pin(async move {
            let _stopped = Stopped(tx.clone());
            tx.send("started").unwrap();
            std::future::pending().await
        })
    }
}

#[tokio::test(start_paused = true)]
async fn the_lifespan_runs_the_sources_and_stop_ends_them() {
    let (tx, mut reports) = mpsc::unbounded_channel();
    let events = EventsExtension::new();
    events.source("s", reporting(tx)).unwrap();
    let mcp = FastMCP::new("s").extension(events);

    let running = mcp.start().await.unwrap();
    let started = reports.recv().await.unwrap();
    running.stop().await;

    assert_eq!(
        (started, reports.try_recv().unwrap()),
        ("started", "stopped")
    );
}

#[tokio::test(start_paused = true)]
async fn without_sources_the_lifespan_runs_none_and_run_sources_does() {
    let (tx, mut started) = mpsc::unbounded_channel();
    let events = EventsExtension::builder()
        .without_sources()
        .log(MemoryLog::default())
        .build();
    events.source("s", reporting(tx)).unwrap();
    let running = FastMCP::new("s")
        .extension(events.clone())
        .start()
        .await
        .unwrap();
    tokio::time::sleep(Duration::from_secs(1)).await;
    let during_lifespan = started.try_recv().is_ok();

    let worker = tokio::spawn(async move { events.run_sources().await });
    let report = started.recv().await.unwrap();
    worker.abort();
    drop(worker.await);
    running.stop().await;

    assert_eq!(
        (during_lifespan, report, started.try_recv().unwrap()),
        (false, "started", "stopped")
    );
}

#[tokio::test]
async fn a_subscriber_context_carries_the_identity_once_started() {
    let events = EventsExtension::new();
    let before = events
        .subscriber_context(None, CancellationToken::new())
        .is_none();
    let running = FastMCP::new("s")
        .extension(events.clone())
        .start()
        .await
        .unwrap();

    let ctx = events
        .subscriber_context(Some(&token(json!({}))), CancellationToken::new())
        .unwrap();
    running.stop().await;

    assert_eq!(
        (
            before,
            ctx.access_token().map(|t| t.client_id),
            ctx.method().to_owned()
        ),
        (true, Some("app".to_owned()), "events/deliver".to_owned())
    );
}

#[test]
fn the_shortest_poll_interval_is_a_millisecond() {
    let events = EventsExtension::builder()
        .poll_interval(Duration::ZERO)
        .build();

    assert_eq!(events.shared().poll_interval, Duration::from_millis(1));
}

#[test]
fn the_extension_is_cheap_to_share() {
    let events = EventsExtension::new();

    assert!(Arc::ptr_eq(events.shared(), events.clone().shared()));
}

/// A payload whose runtime values can violate its declared object schema.
#[derive(Serialize, Deserialize)]
#[serde(untagged)]
enum Odd {
    Object(Push),
    Number(u32),
    Broken(Unserializable),
}

impl JsonSchema for Odd {
    fn schema_name() -> std::borrow::Cow<'static, str> {
        "Odd".into()
    }

    fn json_schema(generator: &mut schemars::SchemaGenerator) -> schemars::Schema {
        Push::json_schema(generator)
    }
}

#[tokio::test]
async fn a_payload_that_is_not_an_object_is_refused_on_emit_and_read() {
    let events = EventsExtension::new();
    let typed = events.event::<Odd>("emitted").unwrap();
    let emitted = typed.emit(Odd::Number(1)).await;
    typed.emit(Odd::Object(Push { n: 2 })).await.unwrap();
    let read = events.event::<Odd>("read").unwrap();
    read.reader(|_, _| async {
        Ok(crate::Batch {
            events: vec![
                crate::Event::new(Odd::Object(Push { n: 1 })),
                crate::Event::new(Odd::Number(2)),
            ],
            ..crate::Batch::default()
        })
    })
    .unwrap();
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let polled = custom(
        &client,
        "events/poll",
        json!({"name": "read", "cursor": "0"}),
    )
    .await;
    client.close().await.unwrap();

    assert_eq!(
        emitted.unwrap_err().to_string(),
        "event \"emitted\": the payload must serialize to a JSON object: it serialized to 1"
    );
    assert!(polled.unwrap_err().contains("Internal server error"));
}

#[tokio::test(start_paused = true)]
async fn running_without_sources_returns_at_once() {
    tokio::time::timeout(Duration::ZERO, EventsExtension::new().run_sources())
        .await
        .unwrap();
}

#[tokio::test(start_paused = true)]
async fn stopping_before_start_returns_at_once() {
    use fastmcp::extension::ServerExtension as _;
    tokio::time::timeout(Duration::ZERO, EventsExtension::new().stop())
        .await
        .unwrap();
}

async fn populated_log() -> (EventsExtension, String) {
    let events = EventsExtension::new();
    let pushes = events.event::<Push>("push").unwrap();
    let cursor = pushes.head().await.unwrap();
    for n in 0..501 {
        pushes.emit(Push { n }).await.unwrap();
    }
    (events, cursor)
}

#[tokio::test]
async fn an_unlimited_poll_reads_past_the_first_five_hundred_entries() {
    let (events, cursor) = populated_log().await;
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let result = custom(
        &client,
        "events/poll",
        json!({"name":"push","cursor":cursor}),
    )
    .await
    .unwrap();
    client.close().await.unwrap();

    assert_eq!(result["events"][500]["data"], json!({"n":500}));
    assert_eq!(result["hasMore"], false);
}
