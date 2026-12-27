//! Stream metadata and the record format shared with Python.

use std::collections::HashMap;

use redis::{Client, Value};
use rstest::rstest;
use serde_json::json;

use super::{RedisEventLog, decode, encode, order};

fn log() -> RedisEventLog {
    let client = Client::open("redis://:private@localhost/0").unwrap();
    RedisEventLog::new(client).unwrap().name("ci").max_events(2)
}

#[tokio::test]
async fn a_named_log_keeps_streams_and_source_state_in_separate_keys() {
    let log = log();
    assert_eq!(log.stream_key("commit"), "ci:events:commit");
    assert_eq!(log.position_key("commit"), "ci:events-source:commit");
    assert_eq!(log.lease_key("commit"), "ci:events-source-lease:commit");
    assert!(!format!("{log:?}").contains("private"));
}

#[rstest]
#[case::same_millisecond("10-2", "10-2", true)]
#[case::oldest_retained("10-10", "10-10", false)]
#[case::after_reset("12-0", "11-0", true)]
#[case::at_head("11-0", "11-0", false)]
#[tokio::test]
async fn a_trimmed_or_reset_stream_reports_gaps_in_numeric_order(
    #[case] cursor: &str,
    #[case] expected: &str,
    #[case] gap: bool,
) {
    let first = Value::Array(vec![
        Value::BulkString(b"10-10".to_vec()),
        Value::Array(vec![]),
    ]);
    let info = HashMap::from([
        ("first-entry".to_owned(), first),
        (
            "last-generated-id".to_owned(),
            Value::BulkString(b"11-0".to_vec()),
        ),
        ("length".to_owned(), Value::Int(2)),
        ("entries-added".to_owned(), Value::Int(3)),
    ]);
    assert_eq!(
        log().gap(&info, cursor, order(cursor).unwrap()),
        (expected.to_owned(), gap)
    );
}

#[tokio::test]
async fn an_empty_stream_has_no_gap_before_its_first_event() {
    let info = HashMap::from([("first-entry".to_owned(), Value::Nil)]);
    assert_eq!(log().gap(&info, "0-0", (0, 0)), ("0-0".into(), false));
}

#[rstest]
#[case("other-log")]
#[case("+1-1")]
#[case("1-")]
#[case("0-18446744073709551616")]
fn malformed_ids_have_no_stream_position(#[case] cursor: &str) {
    assert_eq!(order(cursor), None);
}

fn fields(event: &serde_json::Value) -> HashMap<String, Value> {
    HashMap::from([(
        "event".to_owned(),
        Value::BulkString(event.to_string().into_bytes()),
    )])
}

#[test]
fn the_event_field_round_trips_the_time_id_payload_and_metadata() {
    let event = json!({"timestamp":"1970-01-01T00:00:00Z", "event_id":"abc", "data":{"revision":"v1"}, "meta":{"source":"git"}});
    let record = decode(&fields(&event)).unwrap();
    assert_eq!(record.timestamp, std::time::UNIX_EPOCH);
    assert_eq!(
        serde_json::from_str::<serde_json::Value>(&encode(&record)).unwrap(),
        event
    );
}

#[test]
fn missing_ids_and_unreadable_times_do_not_discard_an_event() {
    let before = std::time::SystemTime::now();
    let record = decode(&fields(&json!({"data":{}, "timestamp":"unknown"}))).unwrap();
    assert_ne!(record.id, "");
    assert!(record.timestamp >= before);
    assert!(record.meta.is_none());
}

#[test]
fn a_record_requires_an_object_payload() {
    assert!(decode(&fields(&json!({"data":[] }))).is_err());
}
