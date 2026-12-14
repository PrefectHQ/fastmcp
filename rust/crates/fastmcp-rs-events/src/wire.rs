//! What the events methods read and write on the wire: the parameters of
//! each request, an event occurrence, timestamps, and the checks of the
//! `Mcp-Name` and `Mcp-Param-*` headers.

use std::{
    fmt::Write as _,
    time::{SystemTime, UNIX_EPOCH},
};

use base64::{Engine as _, prelude::BASE64_STANDARD};
use fastmcp::{Context, http::HeaderMap, protocol::JsonObject};
use serde::Deserialize;
use serde_json::{Value, json};
use time::{OffsetDateTime, format_description::well_known::Rfc3339};

use crate::{EventError, registration::RawEvent};

/// The JSON-RPC code of a request whose headers disagree with its body,
/// which the HTTP transport answers with status 400.
pub(crate) const HEADER_MISMATCH: i32 = -32020;
const INVALID_PARAMS: i32 = -32602;

/// The parameters of `events/poll`.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct PollParams {
    pub(crate) name: String,
    #[serde(default)]
    pub(crate) arguments: Option<JsonObject>,
    #[serde(default)]
    pub(crate) cursor: Option<String>,
    #[serde(default)]
    pub(crate) max_age_ms: Option<i64>,
    #[serde(default)]
    pub(crate) max_events: Option<i64>,
}

/// The parameters of `events/stream`.
#[derive(Debug, Deserialize)]
#[serde(rename_all = "camelCase")]
pub(crate) struct StreamParams {
    pub(crate) name: String,
    #[serde(default)]
    pub(crate) arguments: Option<JsonObject>,
    #[serde(default)]
    pub(crate) cursor: Option<String>,
    #[serde(default)]
    pub(crate) max_age_ms: Option<i64>,
    #[serde(default)]
    pub(crate) heartbeat_ms: Option<i64>,
}

/// The parameters of `events/list`, whose cursor is ignored: the list is
/// one page.
#[derive(Debug, Deserialize)]
pub(crate) struct ListParams {}

/// A count of milliseconds from the wire, refused when below `min`, as
/// Python's models refuse it.
pub(crate) fn at_least(
    field: &str,
    value: Option<i64>,
    min: i64,
) -> Result<Option<u64>, EventError> {
    match value {
        None => Ok(None),
        Some(value) if value < min => Err(EventError::new(
            INVALID_PARAMS,
            if min == 0 {
                format!("{field} must not be negative")
            } else {
                format!("{field} must be at least {min}")
            },
        )),
        // Not negative here, so it converts.
        Some(value) => Ok(Some(value.unsigned_abs())),
    }
}

/// A random event ID, as Python's `uuid4().hex`.
pub(crate) fn new_event_id() -> String {
    hex(&rand::random::<[u8; 16]>())
}

/// `bytes` as lowercase hex digits.
pub(crate) fn hex(bytes: &[u8]) -> String {
    bytes.iter().fold(String::new(), |mut text, byte| {
        let _ = write!(text, "{byte:02x}");
        text
    })
}

/// `at` in RFC 3339, in UTC.  A time `time` cannot hold, beyond the year
/// 9999, is written as the latest it can.
pub(crate) fn format_time(at: SystemTime) -> String {
    let offset = match at.duration_since(UNIX_EPOCH) {
        Ok(after) => time::Duration::try_from(after).ok(),
        Err(before) => time::Duration::try_from(before.duration()).ok().map(|d| -d),
    };
    let at = offset
        .and_then(|offset| OffsetDateTime::UNIX_EPOCH.checked_add(offset))
        .filter(|at| at.year() <= 9999)
        .unwrap_or_else(latest);
    at.format(&Rfc3339).unwrap_or_default()
}

fn latest() -> OffsetDateTime {
    OffsetDateTime::new_utc(
        time::Date::from_calendar_date(9999, time::Month::December, 31).unwrap_or(time::Date::MAX),
        time::Time::MIDNIGHT,
    )
}

/// The time an RFC 3339 string names.
pub(crate) fn parse_time(text: &str) -> Option<SystemTime> {
    let at = OffsetDateTime::parse(text, &Rfc3339).ok()?;
    Some(SystemTime::from(at))
}

/// `event` as the wire carries it for the event type `name`.  An event
/// without an ID or a timestamp gets a fresh one, as Python gives it.
pub(crate) fn occurrence(name: &str, event: &RawEvent) -> Value {
    let mut occurrence = json!({
        "eventId": event.id.clone().unwrap_or_else(new_event_id),
        "name": name,
        "timestamp": format_time(event.timestamp.unwrap_or_else(SystemTime::now)),
        "data": event.data,
    });
    if let Some(meta) = &event.meta {
        occurrence["_meta"] = json!(meta);
    }
    occurrence
}

const NAME_HEADER: &str = "mcp-name";
const PARAM_HEADER_PREFIX: &str = "mcp-param-";
const ANNOTATION: &str = "x-mcp-header";

fn mismatch(reason: impl std::fmt::Display) -> EventError {
    EventError::new(HEADER_MISMATCH, format!("header mismatch: {reason}"))
}

/// Checks a request's `Mcp-Name` header against `name`, and each
/// `Mcp-Param-*` header against the argument `input` marks with
/// `x-mcp-header`, as rmcp checks a `tools/call`'s.  A request over stdio
/// or in memory has nothing to check.  A mismatch is -32020, which the HTTP transport
/// answers with status 400.
pub(crate) fn check_headers(
    ctx: &Context,
    name: &str,
    input: Option<&JsonObject>,
    arguments: &JsonObject,
) -> Result<(), EventError> {
    let Some(headers) = ctx.all_http_headers() else {
        return Ok(());
    };
    let value = single(headers, NAME_HEADER).map_err(mismatch)?;
    if value.as_deref().and_then(decode) != Some(name.to_owned()) {
        return Err(mismatch("Mcp-Name header does not match the event name"));
    }
    let arguments = Value::Object(arguments.clone());
    for (path, header) in input.map_or_else(Vec::new, annotations) {
        let full = format!("Mcp-Param-{header}");
        let sent = single(headers, &format!("{PARAM_HEADER_PREFIX}{header}")).map_err(mismatch)?;
        let argument = path
            .iter()
            .try_fold(&arguments, |value, key| value.get(key));
        let expected = argument.and_then(primitive);
        let property = path.join(".");
        match (sent, expected) {
            (None, None) => {}
            (Some(_), None) => {
                return Err(mismatch(format!(
                    "unexpected {full} header for absent or null {property:?}"
                )));
            }
            (None, Some(_)) => {
                return Err(mismatch(format!(
                    "missing {full} header for parameter {property:?}"
                )));
            }
            (Some(sent), Some(expected)) => {
                if decode(&sent) != Some(expected) {
                    return Err(mismatch(format!(
                        "{full} header does not match parameter {property:?}"
                    )));
                }
            }
        }
    }
    Ok(())
}

/// The one value of the header `name`, if it has one.
fn single(headers: &HeaderMap, name: &str) -> Result<Option<String>, String> {
    let mut values = headers.get_all(name).iter();
    let Some(value) = values.next() else {
        return Ok(None);
    };
    if values.next().is_some() {
        return Err(format!("{name} header must appear once"));
    }
    let value = value
        .to_str()
        .map_err(|_| format!("{name} header is not visible ASCII"))?;
    Ok(Some(value.to_owned()))
}

/// A header value with its `=?base64?...?=` wrapping undone, or `None`
/// when the wrapped text is not base64 of UTF-8.
fn decode(value: &str) -> Option<String> {
    let Some(inner) = value
        .strip_prefix("=?base64?")
        .and_then(|inner| inner.strip_suffix("?="))
    else {
        return Some(value.to_owned());
    };
    let bytes = BASE64_STANDARD.decode(inner).ok()?;
    String::from_utf8(bytes).ok()
}

/// A string, boolean, or number as a header carries it.
fn primitive(value: &Value) -> Option<String> {
    match value {
        Value::String(text) => Some(text.clone()),
        Value::Bool(_) | Value::Number(_) => Some(value.to_string()),
        _ => None,
    }
}

/// Each `x-mcp-header` annotation reached from the root through
/// `properties` alone, with the path to its property.
fn annotations(schema: &JsonObject) -> Vec<(Vec<String>, String)> {
    let mut found = Vec::new();
    collect(schema.get("properties"), &mut Vec::new(), &mut found);
    found
}

fn collect(
    properties: Option<&Value>,
    path: &mut Vec<String>,
    found: &mut Vec<(Vec<String>, String)>,
) {
    let Some(Value::Object(properties)) = properties else {
        return;
    };
    for (name, property) in properties {
        path.push(name.clone());
        if let Some(Value::String(header)) = property.get(ANNOTATION) {
            found.push((path.clone(), header.clone()));
        }
        collect(property.get("properties"), path, found);
        path.pop();
    }
}

/// Why the `x-mcp-header` annotations of an argument schema are invalid:
/// each must be a non-empty HTTP token that no other repeats, ignoring
/// case, on a string, integer, or boolean property.
pub(crate) fn annotation_problem(schema: &JsonObject) -> Option<String> {
    let mut seen = Vec::new();
    let mut problems = Vec::new();
    check_annotations(schema.get("properties"), &mut seen, &mut problems);
    problems.into_iter().next()
}

fn check_annotations(
    properties: Option<&Value>,
    seen: &mut Vec<String>,
    problems: &mut Vec<String>,
) {
    let Some(Value::Object(properties)) = properties else {
        return;
    };
    for (name, property) in properties {
        if let Some(header) = property.get(ANNOTATION) {
            let token = header
                .as_str()
                .filter(|h| !h.is_empty() && h.chars().all(is_token_char));
            let primitive = primitive_type(property.get("type"));
            let problem = match token {
                None => Some(format!(
                    "{name}: {ANNOTATION} must be a non-empty HTTP token, not {header}"
                )),
                Some(token) if seen.contains(&token.to_ascii_lowercase()) => Some(format!(
                    "{name}: {ANNOTATION} {token:?} repeats another property's"
                )),
                Some(_) if !primitive => Some(format!(
                    "{name}: {ANNOTATION} needs a string, integer, or boolean property"
                )),
                Some(token) => {
                    seen.push(token.to_ascii_lowercase());
                    None
                }
            };
            problems.extend(problem);
        }
        check_annotations(property.get("properties"), seen, problems);
    }
}

/// Whether a property's `type` is a string, integer, or boolean, alone or
/// with `null`, as an optional argument's is.
fn primitive_type(kind: Option<&Value>) -> bool {
    let kinds: Vec<&Value> = match kind {
        Some(Value::Array(kinds)) => kinds.iter().filter(|k| *k != "null").collect(),
        Some(kind) => vec![kind],
        None => Vec::new(),
    };
    matches!(kinds.as_slice(), [Value::String(k)] if ["string", "integer", "boolean"].contains(&k.as_str()))
}

fn is_token_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || "!#$%&'*+-.^_`|~".contains(c)
}

#[cfg(test)]
mod tests;
