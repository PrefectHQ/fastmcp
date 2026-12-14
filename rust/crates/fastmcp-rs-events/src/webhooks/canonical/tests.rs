use std::time::{Duration, UNIX_EPOCH};

use fastmcp::AccessToken;
use rstest::rstest;
use serde::Deserialize;
use serde_json::{Value, json};

use super::{digest, principal, python_float, python_iso, python_json};

/// The vectors Python `FastMCP` wrote, by `tests/testdata/webhook_vectors.py`.
#[derive(Deserialize)]
pub(in crate::webhooks) struct Vectors {
    pub(in crate::webhooks) signatures: Vec<SignatureVector>,
    ids: Vec<IdVector>,
    messages: Vec<MessageVector>,
    controls: Vec<ControlVector>,
    hosts: Vec<HostVector>,
}

#[derive(Deserialize)]
pub(in crate::webhooks) struct SignatureVector {
    pub(in crate::webhooks) secret: String,
    pub(in crate::webhooks) id: String,
    pub(in crate::webhooks) timestamp: i64,
    pub(in crate::webhooks) body: String,
    pub(in crate::webhooks) signature: String,
}

#[derive(Deserialize)]
struct IdVector {
    client_id: String,
    issuer: Option<String>,
    subject: Option<String>,
    url: String,
    name: String,
    arguments: String,
    principal: String,
    subscription: String,
    client_index: String,
    verified: String,
}

#[derive(Deserialize)]
struct MessageVector {
    subscription: String,
    previous: String,
    timestamp: Option<String>,
    data: String,
    identity: String,
    message: String,
}

#[derive(Deserialize)]
struct ControlVector {
    kind: String,
    subscription: String,
    at: Option<String>,
    id: String,
}

#[derive(Deserialize)]
struct HostVector {
    host: String,
    key: String,
}

pub(in crate::webhooks) fn vectors() -> Vectors {
    let text = include_str!("../../../tests/testdata/webhook_vectors.json");
    serde_json::from_str(text).unwrap()
}

/// Whether `arguments` holds an integer too large for 64 bits, which
/// `serde_json` reads as a float where Python keeps the integer.
fn has_big_integer(arguments: &str) -> bool {
    arguments.contains("123456789012345678901234567890")
}

#[test]
fn ids_match_python() {
    let vectors = vectors();
    let checked: Vec<_> = vectors
        .ids
        .iter()
        .filter(|v| !has_big_integer(&v.arguments))
        .collect();
    assert_eq!(checked.len(), 12);
    for v in checked {
        let mut token = AccessToken::new("t", v.client_id.clone(), []);
        token.subject.clone_from(&v.subject);
        if let Some(issuer) = &v.issuer {
            token.claims.insert("iss".to_owned(), json!(issuer));
        }
        let who = principal(&token);
        let arguments: Value = serde_json::from_str(&v.arguments).unwrap();
        let id = format!(
            "sub_{}",
            &digest(&[json!(who), json!(v.url), json!(v.name), arguments])[..24]
        );
        let got = [
            who.clone(),
            id,
            crate::webhooks::records::client_index(&who),
            format!("verified-{}", &digest(&[json!(who), json!(v.url)])[..32]),
        ];
        let want =
            [&v.principal, &v.subscription, &v.client_index, &v.verified].map(String::as_str);
        let got = got.each_ref().map(String::as_str);
        assert_eq!(got, want, "{} {}", v.principal, v.arguments);
    }
}

/// `serde_json` reads an integer past 64 bits as the nearest float, so the
/// digest of arguments holding one differs from Python's.
#[test]
fn ids_of_arguments_with_integers_past_64_bits_differ_from_python() {
    let vectors = vectors();
    let v = vectors
        .ids
        .iter()
        .find(|v| has_big_integer(&v.arguments))
        .unwrap();
    let arguments: Value = serde_json::from_str(&v.arguments).unwrap();
    let who = json!(v.principal);
    let id = format!(
        "sub_{}",
        &digest(&[who, json!(v.url), json!(v.name), arguments])[..24]
    );
    assert_ne!(id, v.subscription);
}

#[test]
fn message_ids_match_python() {
    for v in vectors().messages {
        let data: Value = serde_json::from_str(&v.data).unwrap();
        let at = v
            .timestamp
            .as_deref()
            .map(|at| python_iso(crate::wire::parse_time(at).unwrap()));
        let identity = digest(&[json!(v.previous), json!(at), data]);
        let message = format!(
            "msg_{}",
            &digest(&[json!(v.subscription), json!(identity)])[..32]
        );
        assert_eq!([identity, message], [v.identity, v.message], "{}", v.data);
    }
}

#[test]
fn control_ids_match_python() {
    for v in vectors().controls {
        let id = crate::webhooks::deliver::control_id(&v.kind, &v.subscription, v.at.as_deref());
        assert_eq!(id, v.id);
    }
}

#[test]
fn verification_keys_match_python() {
    for v in vectors().hosts {
        assert_eq!(
            format!("verifying-{}", &digest(&[json!(v.host)])[..32]),
            v.key
        );
    }
}

#[rstest]
#[case::one(1.0, "1.0")]
#[case::tenth(0.1, "0.1")]
#[case::negative_zero(-0.0, "-0.0")]
#[case::sixteen_digits(1e16, "1e+16")]
#[case::fifteen_digits(1e15, "1000000000000000.0")]
#[case::small(1e-4, "0.0001")]
#[case::smaller(1e-5, "1e-05")]
#[case::tiny(2.5e-300, "2.5e-300")]
#[case::huge(1.5e300, "1.5e+300")]
fn floats_are_written_as_python_repr(#[case] float: f64, #[case] want: &str) {
    assert_eq!(python_float(float), want);
}

#[rstest]
#[case::escapes(json!("a\"b\\c\n\r\t\u{8}\u{c}"), r#""a\"b\\c\n\r\t\b\f""#)]
#[case::control(json!("\u{1}"), r#""\u0001""#)]
#[case::non_ascii(json!("é😀"), r#""\u00e9\ud83d\ude00""#)]
#[case::sorted_keys(json!({"b": [true, false, null], "a": 1}), r#"{"a":1,"b":[true,false,null]}"#)]
#[case::negative(json!(-3), "-3")]
fn json_is_written_as_python_writes_it(#[case] value: Value, #[case] want: &str) {
    assert_eq!(python_json(&value), want);
}

#[rstest]
#[case::micros(
    Duration::from_nanos(1_765_432_800_123_456_789),
    "2025-12-11T06:00:00.123456Z"
)]
#[case::whole(Duration::from_hours(490_398), "2025-12-11T06:00:00Z")]
fn times_are_written_as_python_isoformat(#[case] since: Duration, #[case] want: &str) {
    assert_eq!(python_iso(UNIX_EPOCH + since), want);
}

#[rstest]
#[case::before_the_epoch(UNIX_EPOCH - Duration::from_hours(24), "1969-12-31T00:00:00Z")]
#[case::past_year_9999(UNIX_EPOCH + Duration::from_secs(400_000_000_000), "1970-01-01T00:00:00Z")]
fn times_before_the_epoch_are_kept_and_past_year_9999_are_the_epoch(
    #[case] at: std::time::SystemTime,
    #[case] want: &str,
) {
    assert_eq!(python_iso(at), want);
}

#[test]
fn a_time_before_the_epoch_is_zero_seconds() {
    assert!(super::timestamp(UNIX_EPOCH - Duration::from_secs(5)).abs() < f64::EPSILON);
}

#[test]
fn a_non_string_issuer_is_written_as_text() {
    let mut token = AccessToken::new("t", "c", []);
    token.claims.insert("iss".to_owned(), json!(7));
    assert_eq!(principal(&token), r#"["c","7",null]"#);
}

#[test]
fn a_null_issuer_is_left_out() {
    let mut token = AccessToken::new("t", "c", []);
    token.claims.insert("iss".to_owned(), Value::Null);
    assert_eq!(principal(&token), r#"["c",null,null]"#);
}
