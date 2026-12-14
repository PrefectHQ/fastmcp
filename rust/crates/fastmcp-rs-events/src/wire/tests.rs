use std::time::{Duration, SystemTime, UNIX_EPOCH};

use rstest::rstest;
use serde_json::json;

use super::{
    annotation_problem, at_least, decode, format_time, new_event_id, parse_time, primitive,
};
use crate::registration::RawEvent;

#[rstest]
#[case::absent(None, 0, Ok(None))]
#[case::zero(Some(0), 0, Ok(Some(0)))]
#[case::negative(Some(-1), 0, Err("x must not be negative".to_owned()))]
#[case::below_one(Some(0), 1, Err("x must be at least 1".to_owned()))]
fn at_least_refuses_values_below_its_minimum(
    #[case] value: Option<i64>,
    #[case] min: i64,
    #[case] expected: Result<Option<u64>, String>,
) {
    assert_eq!(
        at_least("x", value, min).map_err(|e| e.message().to_owned()),
        expected
    );
}

#[rstest]
#[case::epoch(UNIX_EPOCH, "1970-01-01T00:00:00Z")]
#[case::fraction(UNIX_EPOCH + Duration::from_millis(1_500), "1970-01-01T00:00:01.5Z")]
#[case::before_epoch(UNIX_EPOCH - Duration::from_secs(1), "1969-12-31T23:59:59Z")]
#[case::past_9999(UNIX_EPOCH + Duration::from_secs(400_000_000_000), "9999-12-31T00:00:00Z")]
fn times_are_rfc_3339_in_utc(#[case] at: SystemTime, #[case] expected: &str) {
    assert_eq!(format_time(at), expected);
}

#[rstest]
#[case::utc("1970-01-01T00:00:01Z", Some(UNIX_EPOCH + Duration::from_secs(1)))]
#[case::offset("1970-01-01T01:00:01+01:00", Some(UNIX_EPOCH + Duration::from_secs(1)))]
#[case::garbage("yesterday", None)]
fn times_parse_from_rfc_3339(#[case] text: &str, #[case] expected: Option<SystemTime>) {
    assert_eq!(parse_time(text), expected);
}

#[test]
fn event_ids_are_32_hex_digits_and_differ() {
    let (a, b) = (new_event_id(), new_event_id());

    assert_eq!(
        (a.len(), a.chars().all(|c| c.is_ascii_hexdigit()), a == b),
        (32, true, false)
    );
}

#[test]
fn an_occurrence_without_an_id_gets_one_and_keeps_its_meta() {
    let event = RawEvent {
        id: None,
        timestamp: Some(UNIX_EPOCH),
        data: serde_json::Map::new(),
        meta: Some(serde_json::from_value(json!({"k": 1})).unwrap()),
    };

    let occurrence = super::occurrence("e", &event);

    assert_eq!(
        (
            occurrence["eventId"].as_str().unwrap().len(),
            &occurrence["timestamp"],
            &occurrence["_meta"]
        ),
        (32, &json!("1970-01-01T00:00:00Z"), &json!({"k": 1}))
    );
}

#[rstest]
#[case::plain("abc", Some("abc"))]
#[case::wrapped("=?base64?w7w=?=", Some("ü"))]
#[case::bad_base64("=?base64?***?=", None)]
#[case::not_utf8("=?base64?/w==?=", None)]
fn header_values_decode(#[case] value: &str, #[case] expected: Option<&str>) {
    assert_eq!(decode(value).as_deref(), expected);
}

#[rstest]
#[case::string(json!("a"), Some("a"))]
#[case::number(json!(3), Some("3"))]
#[case::boolean(json!(true), Some("true"))]
#[case::object(json!({}), None)]
fn primitives_become_header_text(#[case] value: serde_json::Value, #[case] expected: Option<&str>) {
    assert_eq!(primitive(&value).as_deref(), expected);
}

#[rstest]
#[case::valid(json!({"a": {"type": "string", "x-mcp-header": "A"}}), None)]
#[case::optional(json!({"a": {"type": ["string", "null"], "x-mcp-header": "A"}}), None)]
#[case::nested(json!({"a": {"type": "object", "properties": {"b": {"type": "integer", "x-mcp-header": "B"}}}}), None)]
#[case::empty(json!({"a": {"type": "string", "x-mcp-header": ""}}), Some("must be a non-empty HTTP token"))]
#[case::not_a_token(json!({"a": {"type": "string", "x-mcp-header": "a b"}}), Some("must be a non-empty HTTP token"))]
#[case::not_text(json!({"a": {"type": "string", "x-mcp-header": 1}}), Some("must be a non-empty HTTP token"))]
#[case::repeated(json!({"a": {"type": "string", "x-mcp-header": "A"}, "b": {"type": "string", "x-mcp-header": "a"}}), Some("repeats"))]
#[case::number(json!({"a": {"type": "number", "x-mcp-header": "A"}}), Some("needs a string, integer, or boolean"))]
#[case::untyped(json!({"a": {"x-mcp-header": "A"}}), Some("needs a string, integer, or boolean"))]
fn annotations_must_be_unique_tokens_on_primitives(
    #[case] properties: serde_json::Value,
    #[case] problem: Option<&str>,
) {
    let schema =
        serde_json::from_value(json!({"type": "object", "properties": properties})).unwrap();

    let found = annotation_problem(&schema);

    assert_eq!(
        found
            .as_deref()
            .map(|p| problem.is_some_and(|expected| p.contains(expected))),
        problem.map(|_| true),
        "{found:?}"
    );
}
