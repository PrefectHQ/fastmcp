//! `events/list` and `events/poll` over the HTTP service.

use std::time::{Duration, SystemTime};

use crate::support::{Call, Harness, token};
use fastmcp::{Context, FastMCP};
use fastmcp_events::{Batch, BoxError, Event, EventError, EventType, EventsExtension, Poll};
use http::StatusCode;
use rstest::rstest;
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

/// A commit was pushed.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
pub(crate) struct Commit {
    pub(crate) repo: String,
    pub(crate) n: u32,
}

#[derive(Serialize, Deserialize, JsonSchema)]
pub(crate) struct ByRepo {
    #[schemars(extend("x-mcp-header" = "Repo"))]
    repo: String,
}

pub(crate) fn commit(repo: &str, n: u32) -> Commit {
    Commit {
        repo: repo.to_owned(),
        n,
    }
}

/// Keeps a subscription to its repo, and refuses the repo "secret" to a
/// caller without a token.
pub(crate) fn by_repo(
    ctx: &Context,
    commit: Commit,
    args: &ByRepo,
) -> Result<Option<Commit>, BoxError> {
    if args.repo == "secret" && ctx.access_token().is_none() {
        return Err(EventError::forbidden("no").into());
    }
    if args.repo == "broken" {
        return Err("postgres://admin:hunter2@db failed".into());
    }
    Ok((commit.repo == args.repo).then_some(commit))
}

pub(crate) struct Fixture {
    pub(crate) harness: Harness,
    pub(crate) commits: EventType<Commit>,
    pub(crate) start: String,
}

pub(crate) async fn fixture(events: EventsExtension) -> Fixture {
    let commits = events.filtered_event("commit", by_repo).unwrap();
    let start = commits.head().await.unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    Fixture {
        harness,
        commits,
        start,
    }
}

pub(crate) async fn emit_all(commits: &EventType<Commit>, repos: &[&str]) {
    for (n, repo) in (1..).zip(repos) {
        let event = Event::new(commit(repo, n)).id(format!("c{n}"));
        commits.emit_event(event).await.unwrap();
    }
}

fn poll(start: &str, repo: &str) -> Value {
    json!({ "name": "commit", "arguments": { "repo": repo }, "cursor": start })
}

fn repo_call(params: Value, repo: Option<&str>) -> Call {
    Call::new("events/poll", params).header("mcp-param-repo", repo)
}

fn ids(result: &Value) -> Vec<String> {
    let events = result["events"].as_array().unwrap();
    events
        .iter()
        .map(|e| e["eventId"].as_str().unwrap().to_owned())
        .collect()
}

#[tokio::test]
async fn list_describes_every_type_sorted_by_name() {
    let events = EventsExtension::new();
    let _zeta = events
        .event::<Commit>("zeta")
        .unwrap()
        .description("Last.")
        .meta(serde_json::from_value(json!({"k": 1})).unwrap());
    let f = fixture(events).await;

    let result = f.harness.result("events/list", json!({})).await;

    let types = result["events"].as_array().unwrap();
    assert_eq!(
        (
            &types[0]["name"],
            &types[0]["description"],
            &types[0]["delivery"],
            &types[0]["inputSchema"]["properties"]["repo"],
            &types[1]["name"],
            &types[1]["description"],
            &types[1]["_meta"],
            &types[1]["payloadSchema"]["properties"]["n"]["type"],
        ),
        (
            &json!("commit"),
            &json!("A commit was pushed."),
            &json!(["poll", "push"]),
            &json!({"type": "string", "x-mcp-header": "Repo"}),
            &json!("zeta"),
            &json!("Last."),
            &json!({"k": 1}),
            &json!("integer"),
        )
    );
    f.harness.stop().await;
}

#[tokio::test]
async fn a_poll_without_push_lists_poll_alone() {
    let f = fixture(EventsExtension::builder().without_push().build()).await;

    let result = f.harness.result("events/list", json!({})).await;

    assert_eq!(result["events"][0]["delivery"], json!(["poll"]));
    f.harness.stop().await;
}

#[tokio::test]
async fn a_poll_returns_the_filtered_events_after_the_cursor() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api", "web", "api"]).await;

    let (status, messages) = f
        .harness
        .call_with(repo_call(poll(&f.start, "api"), Some("api")))
        .await;
    let result = &messages.last().unwrap()["result"];

    assert_eq!(
        (
            status,
            ids(result),
            &result["data"],
            &result["truncated"],
            &result["hasMore"],
            &result["nextPollMs"]
        ),
        (
            StatusCode::OK,
            vec!["c1".to_owned(), "c3".to_owned()],
            &Value::Null,
            &json!(false),
            &json!(false),
            &json!(30_000)
        )
    );
    assert_eq!(
        (&result["events"][0]["data"], &result["events"][0]["name"]),
        (&json!({"repo": "api", "n": 1}), &json!("commit"))
    );
    f.harness.stop().await;
}

#[tokio::test]
async fn a_poll_without_a_cursor_returns_the_head_and_no_events() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api"]).await;

    let params = json!({ "name": "commit", "arguments": { "repo": "api" } });
    let (_, messages) = f.harness.call_with(repo_call(params, Some("api"))).await;
    let result = &messages.last().unwrap()["result"];

    assert_eq!(
        (ids(result), result["cursor"].as_str().unwrap().to_owned()),
        (Vec::<String>::new(), f.commits.head().await.unwrap())
    );
    f.harness.stop().await;
}

#[tokio::test]
async fn max_events_cuts_the_batch_and_the_next_poll_resumes() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api", "api", "api"]).await;

    let mut params = poll(&f.start, "api");
    params["maxEvents"] = json!(2);
    let (_, first) = f.harness.call_with(repo_call(params, Some("api"))).await;
    let first = &first.last().unwrap()["result"];
    let (_, second) = f
        .harness
        .call_with(repo_call(
            poll(first["cursor"].as_str().unwrap(), "api"),
            Some("api"),
        ))
        .await;
    let second = &second.last().unwrap()["result"];

    assert_eq!(
        (ids(first), &first["hasMore"], ids(second)),
        (
            vec!["c1".to_owned(), "c2".to_owned()],
            &json!(true),
            vec!["c3".to_owned()]
        )
    );
    f.harness.stop().await;
}

#[rstest]
#[case::recent(60_000, 1, true)]
#[case::zero(0, 1, true)]
#[case::past_any_clock(i64::MAX, 2, false)]
#[tokio::test]
async fn max_age_skips_older_events_as_a_gap(
    #[case] max_age: i64,
    #[case] kept: usize,
    #[case] truncated: bool,
) {
    let f = fixture(EventsExtension::new()).await;
    let old = Event::new(commit("api", 1))
        .id("old")
        .timestamp(SystemTime::now() - Duration::from_secs(3600));
    f.commits.emit_event(old).await.unwrap();
    let future =
        Event::new(commit("api", 2)).timestamp(SystemTime::now() + Duration::from_secs(3600));
    f.commits.emit_event(future).await.unwrap();

    let mut params = poll(&f.start, "api");
    params["maxAgeMs"] = json!(max_age);
    let (_, messages) = f.harness.call_with(repo_call(params, Some("api"))).await;
    let result = &messages.last().unwrap()["result"];

    assert_eq!(
        (ids(result).len(), &result["truncated"]),
        (kept, &json!(truncated))
    );
    f.harness.stop().await;
}

#[rstest]
#[case::negative_age(json!({"maxAgeMs": -1}), "maxAgeMs must not be negative")]
#[case::zero_events(json!({"maxEvents": 0}), "maxEvents must be at least 1")]
#[case::unknown_argument(json!({"arguments": {"repo": "api", "x": 1}}), "x: Unexpected keyword argument")]
#[case::wrong_type(json!({"arguments": {"repo": 1}}), "Invalid arguments for commit")]
#[tokio::test]
async fn bad_params_are_invalid_params(#[case] change: Value, #[case] message: &str) {
    let f = fixture(EventsExtension::new()).await;
    let mut params = poll(&f.start, "api");
    for (key, value) in change.as_object().unwrap() {
        params[key] = value.clone();
    }
    let repo = params["arguments"]["repo"]
        .to_string()
        .trim_matches('"')
        .to_owned();

    let (_, messages) = f.harness.call_with(repo_call(params, Some(&repo))).await;
    let error = &messages.last().unwrap()["error"];

    assert_eq!(error["code"], -32602, "{error}");
    assert!(
        error["message"].as_str().unwrap().contains(message),
        "{error}"
    );
    f.harness.stop().await;
}

#[tokio::test]
async fn a_type_without_arguments_refuses_them() {
    let events = EventsExtension::new();
    let plain = events.event::<Commit>("plain").unwrap();
    let start = plain.head().await.unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;

    let error = harness
        .error(
            "events/poll",
            json!({"name": "plain", "cursor": start, "arguments": {"b": 1, "a": 2}}),
        )
        .await;

    assert_eq!(
        (&error["code"], &error["message"]),
        (&json!(-32602), &json!("plain takes no arguments, got a, b"))
    );
    harness.stop().await;
}

#[tokio::test]
async fn an_unknown_event_is_not_found() {
    let f = fixture(EventsExtension::new()).await;

    let error = f
        .harness
        .error("events/poll", json!({"name": "nope"}))
        .await;

    assert_eq!(
        error,
        json!({"code": -32023, "message": "Unknown event: nope", "data": {"kind": "event"}})
    );
    f.harness.stop().await;
}

#[rstest]
#[case::missing_name(Some(("mcp-name", None)), Some("api"))]
#[case::wrong_name(Some(("mcp-name", Some("other"))), Some("api"))]
#[case::doubled_name(Some(("mcp-name", Some("commit, commit"))), Some("api"))]
#[case::missing_param(None, None)]
#[case::wrong_param(None, Some("web"))]
#[case::undecodable_param(None, Some("=?base64?***?="))]
#[tokio::test]
async fn a_header_mismatch_is_http_400_with_minus_32020(
    #[case] name: Option<(&str, Option<&str>)>,
    #[case] repo: Option<&str>,
) {
    let f = fixture(EventsExtension::new()).await;
    let mut call = repo_call(poll(&f.start, "api"), repo);
    if let Some((header, value)) = name {
        call = call.header(header, value);
    }

    let (status, messages) = f.harness.call_with(call).await;

    assert_eq!(
        (status, &messages[0]["error"]["code"]),
        (StatusCode::BAD_REQUEST, &json!(-32020))
    );
    f.harness.stop().await;
}

#[tokio::test]
async fn a_param_header_for_an_absent_argument_is_a_mismatch() {
    let events = EventsExtension::new();
    events
        .filtered_event("maybe", |_: &Context, c: Commit, _: &Maybe| Ok(Some(c)))
        .unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;
    let call =
        Call::new("events/poll", json!({"name": "maybe"})).header("mcp-param-repo", Some("api"));

    let (status, _) = harness.call_with(call).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
    harness.stop().await;
}

#[tokio::test]
async fn an_absent_argument_needs_no_param_header() {
    let events = EventsExtension::new();
    events
        .filtered_event("maybe", |_: &Context, c: Commit, _: &Maybe| Ok(Some(c)))
        .unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;

    let (status, _) = harness.call("events/poll", json!({"name": "maybe"})).await;

    assert_eq!(status, StatusCode::OK);
    harness.stop().await;
}

#[rstest]
#[case::doubled(&[b"api".as_slice(), b"api"])]
#[case::not_ascii(&["\u{e9}".as_bytes()])]
#[tokio::test]
async fn a_param_header_that_cannot_be_read_is_a_mismatch(#[case] values: &[&[u8]]) {
    let f = fixture(EventsExtension::new()).await;
    let call = values
        .iter()
        .fold(repo_call(poll(&f.start, "api"), None), |call, value| {
            call.also("mcp-param-repo", value)
        });

    let (status, _) = f.harness.call_with(call).await;

    assert_eq!(status, StatusCode::BAD_REQUEST);
    f.harness.stop().await;
}

#[derive(Serialize, Deserialize, JsonSchema)]
struct Maybe {
    #[schemars(extend("x-mcp-header" = "Repo"))]
    repo: Option<String>,
}

#[tokio::test]
async fn a_base64_name_header_matches_its_decoded_name() {
    let events = EventsExtension::new();
    events.event::<Commit>("ünïcode").unwrap();
    let harness = Harness::new(FastMCP::new("events").extension(events)).await;

    let (status, _) = harness
        .call("events/poll", json!({"name": "ünïcode"}))
        .await;

    assert_eq!(status, StatusCode::OK);
    harness.stop().await;
}

#[rstest]
#[case::refusal("secret", json!({"code": -32024, "message": "no"}))]
#[case::other_error("broken", json!({"code": -32603, "message": "Internal server error"}))]
#[tokio::test]
async fn a_filter_error_is_masked_unless_it_is_an_event_error(
    #[case] repo: &str,
    #[case] expected: Value,
) {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["api"]).await;

    let (_, messages) = f
        .harness
        .call_with(repo_call(poll(&f.start, repo), Some(repo)))
        .await;

    assert_eq!(messages.last().unwrap()["error"], expected);
    f.harness.stop().await;
}

#[tokio::test]
async fn a_filter_sees_the_callers_token() {
    let f = fixture(EventsExtension::new()).await;
    emit_all(&f.commits, &["secret"]).await;

    let call = repo_call(poll(&f.start, "secret"), Some("secret")).token(token("app", "alice"));
    let (_, messages) = f.harness.call_with(call).await;

    assert_eq!(
        ids(&messages.last().unwrap()["result"]),
        vec!["c1".to_owned()]
    );
    f.harness.stop().await;
}

/// Serves the numbers after the cursor, up to 5, in whatever count the
/// reader is told, and fails on the cursor "fail".
pub(crate) async fn numbers(_: Context, poll: Poll) -> Result<Batch<Commit>, BoxError> {
    match poll.cursor.as_deref() {
        Some("fail") => Err("upstream at 10.0.0.5 refused".into()),
        Some("gone") => Err(EventError::not_found("gone").into()),
        None => Ok(Batch {
            cursor: Some("0".into()),
            next_poll: Some(Duration::from_secs(5)),
            ..Batch::default()
        }),
        Some(cursor) => {
            let from: u32 = cursor.parse()?;
            let events = (from + 1..=5)
                .map(|n| Event::new(commit("api", n)).id(format!("r{n}")))
                .collect();
            Ok(Batch {
                events,
                cursor: Some("5".into()),
                ..Batch::default()
            })
        }
    }
}

async fn reader_fixture() -> Harness {
    let events = EventsExtension::new();
    let read = events.event::<Commit>("read").unwrap();
    read.reader(numbers).unwrap();
    Harness::new(FastMCP::new("events").extension(events)).await
}

#[rstest]
#[case::from_start(json!({"cursor": "0"}), 5, false, json!(30_000))]
#[case::capped(json!({"cursor": "0", "maxEvents": 2}), 2, true, json!(30_000))]
#[case::head(json!({}), 0, false, json!(5_000))]
#[tokio::test]
async fn a_reader_serves_its_type(
    #[case] params: Value,
    #[case] count: usize,
    #[case] truncated: bool,
    #[case] next: Value,
) {
    let harness = reader_fixture().await;
    let mut params = params;
    params["name"] = json!("read");

    let result = harness.result("events/poll", params).await;

    assert_eq!(
        (
            ids(&result).len(),
            &result["truncated"],
            &result["nextPollMs"]
        ),
        (count, &json!(truncated), &next)
    );
    harness.stop().await;
}

#[rstest]
#[case::masked("fail", json!({"code": -32603, "message": "Internal server error"}))]
#[case::refused("gone", json!({"code": -32023, "message": "gone"}))]
#[case::unparsable("x", json!({"code": -32603, "message": "Internal server error"}))]
#[tokio::test]
async fn a_reader_error_is_masked_unless_it_is_an_event_error(
    #[case] cursor: &str,
    #[case] expected: Value,
) {
    let harness = reader_fixture().await;

    let error = harness
        .error("events/poll", json!({"name": "read", "cursor": cursor}))
        .await;

    assert_eq!(error, expected);
    harness.stop().await;
}

#[tokio::test]
async fn an_event_with_a_reader_is_not_emitted_into() {
    let events = EventsExtension::new();
    let read = events.event::<Commit>("read").unwrap();
    read.reader(numbers).unwrap();

    let emitted = read.emit(commit("api", 1)).await;

    assert_eq!(
        emitted.unwrap_err().to_string(),
        "the event \"read\" is read from an upstream; emit is for event types without a reader"
    );
}

#[tokio::test]
async fn a_second_reader_is_refused() {
    let events = EventsExtension::new();
    let read = events.event::<Commit>("read").unwrap();
    read.reader(numbers).unwrap();

    let second = read.reader(numbers);

    assert_eq!(
        second.unwrap_err().to_string(),
        "event \"read\": it already has a reader"
    );
}

#[tokio::test]
async fn list_includes_webhook_delivery_when_enabled() {
    let f = fixture(
        EventsExtension::builder()
            .webhooks(fastmcp_events::Webhooks::new())
            .build(),
    )
    .await;
    let result = f.harness.result("events/list", json!({})).await;
    assert_eq!(
        result["events"][0]["delivery"],
        json!(["poll", "push", "webhook"])
    );
    f.harness.stop().await;
}
