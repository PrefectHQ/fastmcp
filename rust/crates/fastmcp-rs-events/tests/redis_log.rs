//! The Redis event log, against a real Redis server; see `support` for
//! which.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

mod support;

use std::time::{Duration, SystemTime, UNIX_EPOCH};

use fastmcp::{
    FastMCP,
    client::Client,
    protocol::{ClientRequest, CustomRequest, JsonObject, ServerResult},
};
use fastmcp_events::{EventLog, EventsExtension, LogRead, Record, RedisEventLog};
use redis::AsyncCommands;
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use support::{redis_url, unique};

/// A connection for commands the log does not send.
async fn connection(url: &str) -> redis::aio::MultiplexedConnection {
    let client = redis::Client::open(url).unwrap();
    client.get_multiplexed_async_connection().await.unwrap()
}

fn object(value: Value) -> JsonObject {
    let Value::Object(object) = value else {
        unreachable!("the tests build objects")
    };
    object
}

fn record(n: u64) -> Record {
    Record {
        id: format!("e{n}"),
        timestamp: UNIX_EPOCH + Duration::from_secs(1_765_000_000 + n),
        data: object(json!({ "n": n })),
        meta: (n == 0).then(|| object(json!({ "k": "v" }))),
    }
}

/// A log under a name no other test uses, with `count` records appended to
/// the type `t`, and the cursor before them.
async fn log_of(url: &str, count: u64, max: usize) -> (RedisEventLog, String) {
    let log = RedisEventLog::connect(url)
        .await
        .unwrap()
        .name(unique())
        .max_events(max);
    let start = log.head("t").await.unwrap();
    for n in 0..count {
        log.append("t", record(n)).await.unwrap();
    }
    (log, start)
}

fn ids(read: &LogRead) -> Vec<String> {
    read.entries.iter().map(|e| e.record.id.clone()).collect()
}

#[tokio::test]
async fn an_empty_log_starts_at_zero_and_reads_nothing() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 0, 10).await;

    let read = log.read("t", &start, 10).await.unwrap();

    assert_eq!(
        (start.as_str(), read),
        (
            "0-0",
            LogRead {
                start: "0-0".to_owned(),
                cursor: "0-0".to_owned(),
                ..LogRead::default()
            }
        )
    );
}

#[tokio::test]
async fn a_read_returns_the_records_after_the_cursor_as_they_were_written() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 3, 10).await;

    let read = log.read("t", &start, 10).await.unwrap();

    let records: Vec<Record> = read.entries.iter().map(|e| e.record.clone()).collect();
    assert_eq!(
        (records, read.truncated, read.more, read.cursor),
        (
            vec![record(0), record(1), record(2)],
            false,
            false,
            log.head("t").await.unwrap()
        )
    );
}

#[tokio::test]
async fn a_read_stops_at_its_count_and_resumes_from_the_last_entry() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 3, 10).await;

    let first = log.read("t", &start, 2).await.unwrap();
    let second = log.read("t", &first.cursor, 2).await.unwrap();

    assert_eq!(
        (
            ids(&first),
            first.more,
            ids(&second),
            second.more,
            second.start
        ),
        (
            vec!["e0".to_owned(), "e1".to_owned()],
            true,
            vec!["e2".to_owned()],
            false,
            first.cursor
        )
    );
}

#[tokio::test]
async fn a_stream_trimmed_past_the_cursor_reports_the_gap() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 5, 2).await;

    let read = log.read("t", &start, 10).await.unwrap();

    assert_eq!(
        (ids(&read), read.truncated),
        (vec!["e3".to_owned(), "e4".to_owned()], true)
    );
}

#[tokio::test]
async fn a_cursor_inside_a_trimmed_stream_reads_on_without_a_gap() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 5, 2).await;
    let at = log.read("t", "0-0", 1).await.unwrap().cursor;

    let read = log.read("t", &at, 10).await.unwrap();

    assert_eq!((ids(&read), read.truncated), (vec!["e4".to_owned()], false));
}

#[tokio::test]
async fn a_stream_trimmed_to_nothing_reads_nothing() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 2, 10).await;
    let key = format!("{}:events:t", log_name(&log));
    let _: i64 = redis::cmd("XTRIM")
        .arg(&key)
        .arg("MAXLEN")
        .arg(0)
        .query_async(&mut connection(&url).await)
        .await
        .unwrap();

    let read = log.read("t", &start, 10).await.unwrap();

    assert_eq!((read.entries.len(), read.truncated), (0, false));
}

#[rstest]
#[case::another_log("abc-0")]
#[case::not_numbers("1-x")]
#[case::too_large("99999999999999999999-0")]
#[tokio::test]
async fn a_cursor_that_is_not_a_stream_id_replays_the_log_as_a_gap(#[case] cursor: &str) {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 2, 10).await;

    let read = log.read("t", cursor, 10).await.unwrap();

    assert_eq!(
        (ids(&read), read.truncated, read.start),
        (
            vec!["e0".to_owned(), "e1".to_owned()],
            true,
            "0-0".to_owned()
        )
    );
}

#[rstest]
#[case::nothing_logged(0)]
#[case::something_logged(1)]
#[tokio::test]
async fn a_cursor_ahead_of_the_log_reads_nothing_as_a_gap(#[case] count: u64) {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, count, 10).await;

    let read = log.read("t", "99999999999999-0", 10).await.unwrap();

    assert_eq!(
        (read.entries.len(), read.truncated, read.cursor),
        (0, true, log.head("t").await.unwrap())
    );
}

#[tokio::test]
async fn a_log_reads_the_records_python_writes() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 0, 10).await;
    let key = format!("{}:events:t", log_name(&log));
    let mut redis = connection(&url).await;
    let written = [
        json!({"data": {"n": 1}, "event_id": "p1", "timestamp": "2026-12-11T03:59:34.123456+00:00", "meta": null}),
        json!({"data": {"n": 2}, "event_id": null, "timestamp": null, "meta": {"k": 1}}),
    ];
    for record in &written {
        let _: String = redis
            .xadd(&key, "*", &[("event", record.to_string())])
            .await
            .unwrap();
    }

    let read = log.read("t", &start, 10).await.unwrap();

    let first = &read.entries[0].record;
    let second = &read.entries[1].record;
    assert_eq!(
        (
            first.id.as_str(),
            first
                .timestamp
                .duration_since(UNIX_EPOCH)
                .unwrap()
                .as_micros(),
            first.meta.is_none(),
            second.id.len(),
            second.timestamp > SystemTime::now() - Duration::from_secs(60),
            second.meta.clone(),
        ),
        (
            "p1",
            1_796_961_574_123_456,
            true,
            32,
            true,
            Some(object(json!({"k": 1})))
        )
    );
}

#[rstest]
#[case::not_json(json!({"event": "{"}))]
#[case::data_not_an_object(json!({"event": r#"{"data": 1}"#}))]
#[case::no_event_field(json!({"other": "x"}))]
#[tokio::test]
async fn a_malformed_entry_fails_the_read(#[case] fields: Value) {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 0, 10).await;
    let key = format!("{}:events:t", log_name(&log));
    let pairs: Vec<(String, String)> = object(fields)
        .into_iter()
        .map(|(k, v)| (k, v.as_str().unwrap().to_owned()))
        .collect();
    let _: String = connection(&url)
        .await
        .xadd(&key, "*", &pairs)
        .await
        .unwrap();

    let read = log.read("t", &start, 10).await;

    assert!(read.is_err());
}

#[tokio::test]
async fn the_stream_key_is_python_s_and_records_are_python_s_json() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 1, 10).await;
    let key = format!("{}:events:t", log_name(&log));

    let rows: redis::streams::StreamRangeReply =
        connection(&url).await.xrange_all(&key).await.unwrap();

    let raw: String = rows.ids[0].get("event").unwrap();
    assert_eq!(
        serde_json::from_str::<Value>(&raw).unwrap(),
        json!({
            "data": {"n": 0},
            "event_id": "e0",
            "timestamp": "2025-12-06T05:46:40Z",
            "meta": {"k": "v"},
        })
    );
}

/// The `name` a log was built with, read back from its `Debug` output.
fn log_name(log: &RedisEventLog) -> String {
    let debug = format!("{log:?}");
    let start = debug.find("name: \"").unwrap() + 7;
    let end = start + debug[start..].find('"').unwrap();
    debug[start..end].to_owned()
}

#[tokio::test]
async fn a_wait_returns_at_once_when_the_cursor_is_behind() {
    let Some(url) = redis_url() else { return };
    let (log, start) = log_of(&url, 1, 10).await;

    let arrived = log.wait("t", Some(&start), Duration::from_secs(10)).await;

    assert!(arrived.unwrap());
}

#[rstest]
#[case::at_the_head(true)]
#[case::for_the_next(false)]
#[tokio::test]
async fn a_wait_with_nothing_new_times_out(#[case] from_head: bool) {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 1, 10).await;
    let head = log.head("t").await.unwrap();

    let cursor = from_head.then_some(head.as_str());
    let arrived = log.wait("t", cursor, Duration::from_millis(20)).await;

    assert!(!arrived.unwrap());
}

#[tokio::test]
async fn a_wait_with_a_foreign_cursor_returns_once_the_log_has_records() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 1, 10).await;

    let arrived = log.wait("t", Some("abc-0"), Duration::from_secs(10)).await;

    assert!(arrived.unwrap());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_wait_wakes_on_the_next_append() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 0, 10).await;
    let head = log.head("t").await.unwrap();
    let waiter = log.clone();
    let wait =
        tokio::spawn(async move { waiter.wait("t", Some(&head), Duration::from_secs(30)).await });

    log.append("t", record(1)).await.unwrap();

    assert!(wait.await.unwrap().unwrap());
}

#[tokio::test]
async fn source_positions_are_kept_by_source() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 0, 10).await;

    let before = log.source_position("s").await.unwrap();
    log.save_source_position("s", "p1").await.unwrap();

    assert_eq!(
        (before, log.source_position("s").await.unwrap()),
        (None, Some("p1".to_owned()))
    );
}

#[tokio::test]
async fn a_lease_goes_to_one_holder_and_its_holder_renews_it() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 0, 10).await;
    let ttl = Duration::from_secs(30);

    let first = log.hold_source("s", "a", ttl).await.unwrap();
    let other = log.hold_source("s", "b", ttl).await.unwrap();
    let renewed = log.hold_source("s", "a", ttl).await.unwrap();
    let key = format!("{}:events-source-lease:s", log_name(&log));
    let left: i64 = connection(&url).await.pttl(&key).await.unwrap();

    assert_eq!(
        (first, other, renewed, left > 0 && left <= 30_000),
        (true, false, true, true)
    );
}

#[tokio::test]
async fn a_lazy_log_connects_on_its_first_command_with_python_s_defaults() {
    let Some(url) = redis_url() else { return };
    let log = RedisEventLog::new(redis::Client::open(url.as_str()).unwrap()).unwrap();

    let head = log.head(&unique()).await.unwrap();

    assert_eq!(
        (head.as_str(), format!("{:?}", log.max_events(0))),
        (
            "0-0",
            r#"RedisEventLog { name: "fastmcp-events", max_events: 1, .. }"#.to_owned()
        )
    );
}

#[tokio::test]
async fn a_url_that_does_not_parse_fails_to_connect() {
    let refused = RedisEventLog::connect("not a url").await;

    assert!(refused.is_err());
}

/// A commit was pushed.
#[derive(Serialize, Deserialize, JsonSchema)]
struct Commit {
    repo: String,
}

#[tokio::test]
async fn a_poll_reads_the_redis_log_through_the_extension() {
    let Some(url) = redis_url() else { return };
    let (log, _) = log_of(&url, 0, 10).await;
    let events = EventsExtension::builder().log(log).build();
    let commits = events.event::<Commit>("commit").unwrap();
    let start = commits.head().await.unwrap();
    commits.emit(Commit { repo: "api".into() }).await.unwrap();
    let client = Client::connect(&FastMCP::new("s").extension(events))
        .await
        .unwrap();

    let request = CustomRequest::new(
        "events/poll",
        Some(json!({ "name": "commit", "cursor": start })),
    );
    let result = client
        .peer()
        .send_request(ClientRequest::CustomRequest(request))
        .await;
    client.close().await.unwrap();

    let ServerResult::CustomResult(result) = result.unwrap() else {
        unreachable!("events/poll answers with a custom result")
    };
    assert_eq!(
        (
            &result.0["events"][0]["data"],
            result.0["truncated"].clone()
        ),
        (&json!({ "repo": "api" }), json!(false))
    );
}
