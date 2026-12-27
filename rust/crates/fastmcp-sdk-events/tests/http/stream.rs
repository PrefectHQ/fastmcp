//! `events/stream` over the HTTP service, under tokio's paused clock.

use std::time::Duration;

use fastmcp::{Context, FastMCP};
use fastmcp_events::{
    Batch, BoxError, Event, EventError, EventLog, EventsExtension, LogRead, MemoryLog, Poll, Record,
};
use http::StatusCode;
use rstest::rstest;
use serde_json::{Value, json};

use crate::{
    poll::{Commit, Fixture, commit, emit_all, fixture},
    support::{Call, Harness, Stream, token},
};

fn stream_call(cursor: Option<&str>, repo: &str) -> Call {
    let mut params = json!({ "name": "commit", "arguments": { "repo": repo } });
    if let Some(cursor) = cursor {
        params["cursor"] = json!(cursor);
    }
    Call::new("events/stream", params).header("mcp-param-repo", Some(repo))
}

async fn open(f: &Fixture, cursor: Option<&str>) -> Stream {
    f.harness.stream(stream_call(cursor, "api")).await
}

fn event_id(frame: &Value) -> &str {
    frame["eventId"].as_str().unwrap()
}

#[tokio::test(start_paused = true)]
async fn a_stream_sends_the_backlog_then_live_events() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api", "web", "api"]).await;
    let mut stream = open(&f, Some(&f.start)).await;

    let active = stream.frame().await;
    let first = stream.frame().await;
    let last = stream.frame().await;
    f.commits
        .emit_event(Event::new(commit("api", 4)).id("c4"))
        .await
        .unwrap();
    let live = stream.frame().await;

    assert_eq!(
        (
            &active.0[..],
            &active.1["cursor"],
            &active.1["heartbeatMs"],
            &active.1["_meta"]
        ),
        (
            "active",
            &json!(f.start),
            &json!(30_000),
            &json!({"io.modelcontextprotocol/subscriptionId": 7})
        )
    );
    assert_eq!(
        (
            (&first.0[..], event_id(&first.1), &first.1["cursor"]),
            (event_id(&last.1), last.1["cursor"] == json!(f.start)),
            (event_id(&live.1), &live.1["data"]),
        ),
        (
            ("event", "c1", &json!(f.start)),
            ("c3", false),
            ("c4", &json!({"repo": "api", "n": 4}))
        )
    );
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_stream_from_now_starts_at_the_head() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api"]).await;
    let mut stream = open(&f, None).await;

    let active = stream.frame().await;

    assert_eq!(active.1["cursor"], json!(f.commits.head().await.unwrap()));
    f.harness.stop().await;
}

#[rstest]
#[case::default(None, 30_000)]
#[case::raised(Some(1), 1_000)]
#[case::lowered(Some(1_000_000_000_000), 60_000)]
#[tokio::test(start_paused = true)]
async fn a_stream_grants_a_heartbeat_within_bounds(
    #[case] asked: Option<i64>,
    #[case] granted: u64,
) {
    let f = fixture(EventsExtension::new()).await;
    let mut call = stream_call(None, "api");
    call.params["heartbeatMs"] = json!(asked);
    let mut stream = f.harness.stream(call).await;

    let active = stream.frame().await;

    assert_eq!(active.1["heartbeatMs"], json!(granted));
    f.harness.stop().await;
}

// rmcp's SSE keep-alive, every 15 seconds, waits on the wall clock, so the
// heartbeat this test waits for is shorter than that.
#[tokio::test(start_paused = true)]
async fn a_quiet_stream_heartbeats_at_the_granted_interval() {
    let f = fixture(
        EventsExtension::builder()
            .poll_interval(Duration::from_secs(3600))
            .build(),
    )
    .await;
    let mut call = stream_call(None, "api");
    call.params["heartbeatMs"] = json!(2_000);
    let mut stream = f.harness.stream(call).await;
    let active = stream.frame().await;
    let started = tokio::time::Instant::now();

    let heartbeat = stream.frame().await;

    assert_eq!(
        (&heartbeat.0[..], &heartbeat.1["cursor"], started.elapsed()),
        ("heartbeat", &active.1["cursor"], Duration::from_secs(2))
    );
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn an_event_keeps_its_meta_but_the_subscription_id_wins() {
    let f = fixture(EventsExtension::new()).await;
    let meta =
        serde_json::from_value(json!({"k": 1, "io.modelcontextprotocol/subscriptionId": "x"}))
            .unwrap();
    f.commits
        .emit_event(Event::new(commit("api", 1)).meta(meta))
        .await
        .unwrap();
    let mut stream = open(&f, Some(&f.start)).await;

    stream.frame().await;
    let event = stream.frame().await;

    assert_eq!(
        event.1["_meta"],
        json!({"k": 1, "io.modelcontextprotocol/subscriptionId": 7})
    );
    f.harness.stop().await;
}

#[rstest]
#[case::events_after_it(&["api", "api", "api"], Some("c2"))]
#[case::nothing_after_it(&["web", "web", "web"], None)]
#[tokio::test(start_paused = true)]
async fn a_gap_mid_stream_is_reported_before_the_events_after_it(
    #[case] repos: &[&str],
    #[case] next_id: Option<&str>,
) {
    let events = EventsExtension::builder().log(MemoryLog::new(2)).build();
    let f = fixture(events).await;
    let mut stream = open(&f, Some(&f.start)).await;
    let active = stream.frame().await;

    emit_all(&f.commits, repos).await;
    let gap = stream.frame().await;
    f.commits
        .emit_event(Event::new(commit("api", 9)).id("c9"))
        .await
        .unwrap();
    let next = stream.frame().await;

    // A gap with events to come keeps the position before them; one with
    // none moves to the head.
    let head_then = next_id.is_none();
    assert_eq!(
        (
            &gap.0[..],
            &gap.1["truncated"],
            gap.1["cursor"] == active.1["cursor"],
            event_id(&next.1)
        ),
        ("active", &json!(true), !head_then, next_id.unwrap_or("c9"))
    );
    f.harness.stop().await;
}

#[rstest]
#[case::push_off(EventsExtension::builder().without_push().build(), json!({}), -32026)]
#[case::zero_heartbeat(EventsExtension::new(), json!({"heartbeatMs": 0}), -32602)]
#[case::negative_age(EventsExtension::new(), json!({"maxAgeMs": -5}), -32602)]
#[case::refused(EventsExtension::new(), json!({"arguments": {"repo": "secret"}}), -32024)]
#[case::failed(EventsExtension::new(), json!({"arguments": {"repo": "broken"}}), -32603)]
#[tokio::test(start_paused = true)]
async fn a_stream_that_cannot_start_answers_with_an_error(
    #[case] events: EventsExtension,
    #[case] change: Value,
    #[case] code: i64,
) {
    let f = fixture(events).await;
    emit_all(&f.commits, &["secret", "broken"]).await;
    let mut call = stream_call(Some(&f.start), "api");
    for (key, value) in change.as_object().unwrap() {
        call.params[key] = value.clone();
    }
    let repo = call.params["arguments"]["repo"]
        .as_str()
        .unwrap()
        .to_owned();
    let mut stream = f
        .harness
        .stream(call.header("mcp-param-repo", Some(&repo)))
        .await;

    let answer = stream.next().await.unwrap();

    assert_eq!(answer["error"]["code"], code, "{answer}");
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_header_mismatch_on_a_stream_is_http_400() {
    let f = fixture(EventsExtension::new()).await;

    let stream = f
        .harness
        .stream(stream_call(None, "api").header("mcp-param-repo", Some("web")))
        .await;

    assert_eq!(stream.status, StatusCode::BAD_REQUEST);
    f.harness.stop().await;
}

/// A reader whose second read fails as the cursor it returned says.
async fn failing(_: Context, poll: Poll) -> Result<Batch<Commit>, BoxError> {
    match poll.cursor.as_deref() {
        Some("gone") => Err(EventError::not_found("gone").into()),
        Some("fail") => Err("redis at 10.1.2.3:6379: NOAUTH secret".into()),
        Some(_) => Ok(Batch {
            cursor: poll.cursor,
            next_poll: Some(Duration::from_secs(1)),
            ..Batch::default()
        }),
        None => Ok(Batch::default()),
    }
}

async fn reader_stream(cursor: &str) -> (Harness, Stream) {
    let events = EventsExtension::new();
    events
        .event::<Commit>("read")
        .unwrap()
        .reader(failing)
        .unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call = Call::new(
        "events/stream",
        json!({"name": "read", "cursor": cursor, "heartbeatMs": 60_000}),
    );
    let stream = harness.stream(call).await;
    (harness, stream)
}

#[tokio::test(start_paused = true)]
async fn a_terminal_reader_error_ends_the_stream_with_terminated() {
    let (harness, mut stream) = reader_stream("gone").await;

    let first = stream.next().await.unwrap();

    // The first read fails before any frame, so it is the answer.
    assert_eq!(first["error"], json!({"code": -32023, "message": "gone"}));
    harness.stop().await;
}

/// A reader that succeeds once, then fails with what the poll's arguments
/// name.
async fn then_failing(_: Context, poll: Poll) -> Result<Batch<Commit>, BoxError> {
    match poll.cursor.as_deref() {
        Some("start") => Ok(Batch {
            cursor: Some("next".into()),
            next_poll: Some(Duration::from_secs(1)),
            ..Batch::default()
        }),
        _ => Err(match poll.arguments["how"].as_str() {
            Some("gone") => EventError::not_found("gone").into(),
            _ => "redis at 10.1.2.3:6379: NOAUTH secret".into(),
        }),
    }
}

#[derive(serde::Serialize, serde::Deserialize, schemars::JsonSchema)]
struct How {
    how: String,
}

#[rstest]
#[case::terminal("gone", "terminated", json!({"code": -32023, "message": "gone"}))]
#[case::masked("fail", "error", json!({"code": -32603, "message": "Internal error"}))]
#[tokio::test(start_paused = true)]
async fn a_later_reader_error_is_a_frame(
    #[case] how: &str,
    #[case] kind: &str,
    #[case] error: Value,
) {
    let events = EventsExtension::new();
    let read = events
        .filtered_event("read", |_: &Context, c: Commit, _: &How| Ok(Some(c)))
        .unwrap();
    read.reader(then_failing).unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call = Call::new(
        "events/stream",
        json!({"name": "read", "cursor": "start", "arguments": {"how": how}}),
    );
    let mut stream = harness.stream(call).await;

    stream.frame().await;
    let failed = stream.frame().await;

    assert_eq!((&failed.0[..], &failed.1["error"]), (kind, &error));
    harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_terminated_stream_answers_with_its_subscription_id() {
    let events = EventsExtension::new();
    let read = events
        .filtered_event("read", |_: &Context, c: Commit, _: &How| Ok(Some(c)))
        .unwrap();
    read.reader(then_failing).unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call = Call::new(
        "events/stream",
        json!({"name": "read", "cursor": "start", "arguments": {"how": "gone"}}),
    );
    let mut stream = harness.stream(call).await;

    stream.frame().await;
    stream.frame().await;
    let answer = stream.next().await.unwrap();

    assert_eq!(
        answer["result"]["_meta"]["io.modelcontextprotocol/subscriptionId"],
        json!(7)
    );
    harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn shutting_down_ends_a_stream_with_minus_32000() {
    let f = fixture(EventsExtension::new()).await;
    let mut stream = open(&f, None).await;
    stream.frame().await;

    f.harness.service.shutdown();
    let answer = stream.next().await.unwrap();

    assert_eq!(
        answer["error"],
        json!({"code": -32000, "message": "The server is shutting down"})
    );
    f.harness.running.stop().await;
}

#[tokio::test(start_paused = true)]
async fn open_streams_are_capped_per_caller_and_in_total() {
    let f = fixture(EventsExtension::builder().stream_limits(1, 2).build()).await;
    let alice = || stream_call(None, "api").token(token("app", "alice"));

    let mut first = f.harness.stream(alice()).await;
    let mut second = f.harness.stream(alice()).await;
    let mut anonymous = f.harness.stream(stream_call(None, "api")).await;
    let mut over = f.harness.stream(stream_call(None, "api")).await;

    assert_eq!(
        (
            first.frame().await.0,
            second.next().await.unwrap()["error"]["message"].clone(),
            anonymous.frame().await.0,
            over.next().await.unwrap()["error"].clone(),
        ),
        (
            "active".to_owned(),
            json!("This client has as many event streams open as it allows"),
            "active".to_owned(),
            json!({"code": -32025, "message": "This server has as many event streams open as it allows"}),
        )
    );
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn zero_turns_the_stream_caps_off() {
    let f = fixture(EventsExtension::builder().stream_limits(0, 0).build()).await;
    let alice = || stream_call(None, "api").token(token("app", "alice"));

    let mut first = f.harness.stream(alice()).await;
    let mut second = f.harness.stream(alice()).await;

    assert_eq!(
        (first.frame().await.0, second.frame().await.0),
        ("active".to_owned(), "active".to_owned())
    );
    f.harness.stop().await;
}

/// A memory log whose waits fail, as a log whose connection dropped does.
struct WaitFails(MemoryLog);

#[expect(
    clippy::unused_async_trait_impl,
    reason = "the failed wait answers at once"
)]
impl EventLog for WaitFails {
    async fn head(&self, name: &str) -> Result<String, BoxError> {
        self.0.head(name).await
    }

    async fn append(&self, name: &str, record: Record) -> Result<(), BoxError> {
        self.0.append(name, record).await
    }

    async fn read(&self, name: &str, cursor: &str, count: usize) -> Result<LogRead, BoxError> {
        self.0.read(name, cursor, count).await
    }

    async fn wait(&self, _: &str, _: Option<&str>, _: Duration) -> Result<bool, BoxError> {
        Err("redis at 10.1.2.3:6379: connection reset".into())
    }

    async fn source_position(&self, source: &str) -> Result<Option<String>, BoxError> {
        self.0.source_position(source).await
    }

    async fn save_source_position(&self, source: &str, position: &str) -> Result<(), BoxError> {
        self.0.save_source_position(source, position).await
    }

    async fn hold_source(
        &self,
        source: &str,
        holder: &str,
        ttl: Duration,
    ) -> Result<bool, BoxError> {
        self.0.hold_source(source, holder, ttl).await
    }
}

#[tokio::test(start_paused = true)]
async fn a_failed_wait_ends_the_stream_with_a_masked_error() {
    let f = fixture(
        EventsExtension::builder()
            .log(WaitFails(MemoryLog::default()))
            .build(),
    )
    .await;
    let mut stream = open(&f, None).await;
    stream.frame().await;

    let answer = stream.next().await.unwrap();

    assert_eq!(
        answer["error"],
        json!({"code": -32603, "message": "Internal server error"})
    );
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_client_that_stops_reading_loses_its_stream_and_its_place() {
    let f = fixture(EventsExtension::builder().stream_limits(0, 1).build()).await;
    let stalled = open(&f, Some(&f.start)).await;
    let commits: Vec<&str> = std::iter::repeat_n("api", 400).collect();
    emit_all(&f.commits, &commits).await;

    // The stalled stream's frames fill the response, its next push waits
    // past the push timeout, and the stream ends, giving its place back.
    tokio::time::sleep(Duration::from_secs(11)).await;
    let mut next = open(&f, None).await;

    assert_eq!(next.frame().await.0, "active");
    drop(stalled);
    f.harness.stop().await;
}

#[tokio::test(start_paused = true)]
async fn a_stream_drains_the_next_page_without_waiting_to_poll() {
    let events = EventsExtension::new();
    events
        .event::<Commit>("read")
        .unwrap()
        .reader(|_, poll| async move {
            let first = poll.cursor.as_deref() == Some("start");
            let position = if first { "middle" } else { "end" };
            Ok(Batch {
                events: vec![Event::new(commit("api", 1)).id(position)],
                cursor: Some(position.to_owned()),
                has_more: first,
                ..Batch::default()
            })
        })
        .unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call = Call::new("events/stream", json!({"name":"read", "cursor":"start"}));
    let mut stream = harness.stream(call).await;
    stream.frame().await;
    let first = stream.frame().await;
    let second = tokio::time::timeout(Duration::from_secs(1), stream.frame())
        .await
        .unwrap();
    assert_eq!((event_id(&first.1), event_id(&second.1)), ("middle", "end"));
    harness.stop().await;
}

async fn read_events(stream: &mut Stream, count: usize) -> Vec<Value> {
    let mut events = Vec::with_capacity(count);
    for _ in 0..count {
        let (kind, event) = stream.frame().await;
        assert_eq!(kind, "event");
        events.push(event);
    }
    events
}

#[tokio::test(start_paused = true)]
async fn a_stream_replays_a_backlog_larger_than_a_batch_in_order() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api"; 501]).await;
    let mut stream = open(&f, Some(&f.start)).await;
    stream.frame().await;

    let events = tokio::time::timeout(Duration::from_secs(1), read_events(&mut stream, 501))
        .await
        .unwrap();

    assert_eq!(event_id(&events[499]), "c500");
    assert_eq!(event_id(&events[500]), "c501");
    assert_ne!(events[499]["cursor"], events[500]["cursor"]);
    assert_eq!(events[500]["cursor"], f.commits.head().await.unwrap());
    f.harness.stop().await;
}

#[rstest]
#[case::more_empty_pages(true, None)]
#[case::immediate_poll(false, Some(Duration::ZERO))]
#[tokio::test(start_paused = true)]
async fn empty_pages_leave_time_for_heartbeats_and_shutdown(
    #[case] has_more: bool,
    #[case] next_poll: Option<Duration>,
) {
    let events = EventsExtension::new();
    events
        .event::<Commit>("empty")
        .unwrap()
        .reader(move |_, poll| async move {
            let page = poll.cursor.as_deref().unwrap_or("0").parse::<u32>()?;
            // A finite feed lets the test fail even if a busy loop prevents
            // the paused clock from advancing.
            if page >= 2_000 {
                return Err(EventError::not_found("out of pages").into());
            }
            Ok(Batch {
                cursor: Some((page + 1).to_string()),
                has_more,
                next_poll,
                ..Batch::default()
            })
        })
        .unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call = Call::new(
        "events/stream",
        json!({"name":"empty", "heartbeatMs": 1_000}),
    );
    let mut stream = harness.stream(call).await;
    stream.frame().await;
    let next = tokio::time::timeout(Duration::from_secs(2), stream.frame())
        .await
        .unwrap();
    assert_eq!(next.0, "heartbeat");

    harness.service.shutdown();
    let answer = tokio::time::timeout(Duration::from_secs(1), stream.next())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(answer["error"]["code"], -32000);
    harness.running.stop().await;
}
