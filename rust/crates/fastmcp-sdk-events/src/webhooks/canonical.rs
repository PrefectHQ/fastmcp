//! Subscription IDs, webhook-ids, and store keys are SHA-256 digests of
//! JSON that Python writes with `json.dumps(parts, sort_keys=True,
//! separators=(",", ":"))`.  Replicas of either language share a store and
//! send to the same receivers, so this module writes that JSON byte for
//! byte: keys sorted, non-ASCII escaped as `\uXXXX`, and numbers as Python
//! prints the int or float `json.loads` made of them.

use std::{fmt::Write as _, time::SystemTime};

use fastmcp::AccessToken;
use serde_json::Value;
use sha2::{Digest as _, Sha256};
use time::OffsetDateTime;

/// The hex SHA-256 of `parts` as Python's `_digest` encodes them.
pub(crate) fn digest(parts: &[Value]) -> String {
    let mut text = String::new();
    write_value(&mut text, &Value::Array(parts.to_vec()));
    hex(&Sha256::digest(text.as_bytes()))
}

/// `bytes` in lowercase hex.
pub(crate) fn hex(bytes: &[u8]) -> String {
    bytes.iter().fold(String::new(), |mut hex, byte| {
        let _ = write!(hex, "{byte:02x}");
        hex
    })
}

/// `value` as Python's `json.dumps` writes it with `ensure_ascii` and
/// sorted keys.
pub(crate) fn python_json(value: &Value) -> String {
    let mut text = String::new();
    write_value(&mut text, value);
    text
}

fn write_value(out: &mut String, value: &Value) {
    match value {
        Value::Null => out.push_str("null"),
        Value::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
        Value::String(s) => write_string(out, s),
        Value::Number(n) => match n.as_f64().filter(|_| n.is_f64()) {
            Some(float) => out.push_str(&python_float(float)),
            None => out.push_str(&n.to_string()),
        },
        Value::Array(items) => {
            out.push('[');
            for (i, item) in items.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_value(out, item);
            }
            out.push(']');
        }
        Value::Object(map) => {
            let mut keys: Vec<&String> = map.keys().collect();
            keys.sort_unstable();
            out.push('{');
            for (i, key) in keys.into_iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_string(out, key);
                out.push(':');
                write_value(out, &map[key]);
            }
            out.push('}');
        }
    }
}

/// `s` as `json.dumps` writes it with `ensure_ascii`: the short escapes,
/// and every other character outside space to `~` as `\uXXXX`, in
/// surrogate pairs past U+FFFF.
fn write_string(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            ' '..='~' => out.push(c),
            _ => {
                let mut units = [0; 2];
                for unit in c.encode_utf16(&mut units) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
}

/// `repr(f)`: positional with at least one decimal for exponents from -4
/// to 15, scientific with a signed two-digit exponent otherwise.
pub(crate) fn python_float(f: f64) -> String {
    let scientific = format!("{f:e}");
    let (mantissa, exponent) = scientific.split_once('e').unwrap_or((&scientific, "0"));
    let exponent: i32 = exponent.parse().unwrap_or_default();
    if !(-4..16).contains(&exponent) {
        let sign = if exponent < 0 { '-' } else { '+' };
        return format!("{mantissa}e{sign}{:02}", exponent.unsigned_abs());
    }
    let positional = format!("{f}");
    if positional.contains('.') {
        positional
    } else {
        positional + ".0"
    }
}

/// `at` as Python `FastMCP`'s `_iso` writes it: `isoformat()` in UTC with
/// `+00:00` written `Z`, and microseconds only when there are any.
pub(crate) fn python_iso(at: SystemTime) -> String {
    let at = datetime(at);
    let micros = at.microsecond();
    let base = format!(
        "{:04}-{:02}-{:02}T{:02}:{:02}:{:02}",
        at.year(),
        u8::from(at.month()),
        at.day(),
        at.hour(),
        at.minute(),
        at.second()
    );
    if micros == 0 {
        base + "Z"
    } else {
        format!("{base}.{micros:06}Z")
    }
}

/// `at` as a date and time in UTC.  A time `time` cannot hold, beyond the
/// year 9999 either way, is written as the epoch: only a reader can make
/// one, and Python cannot hold it either.
fn datetime(at: SystemTime) -> OffsetDateTime {
    let offset = match at.duration_since(SystemTime::UNIX_EPOCH) {
        Ok(after) => time::Duration::try_from(after).ok(),
        Err(before) => time::Duration::try_from(before.duration()).ok().map(|d| -d),
    };
    offset
        .and_then(|offset| OffsetDateTime::UNIX_EPOCH.checked_add(offset))
        .unwrap_or(OffsetDateTime::UNIX_EPOCH)
}

/// Seconds since the epoch, as Python's `datetime.timestamp()` gives them.
pub(crate) fn timestamp(at: SystemTime) -> f64 {
    at.duration_since(SystemTime::UNIX_EPOCH)
        .map_or(0.0, |since| since.as_secs_f64())
}

/// Who a token represents, as Python's `current_principal` writes it: the
/// compact JSON, with `ensure_ascii`, of its client ID, its `iss` claim as
/// text, and its subject, with null for the parts it lacks.
pub(crate) fn principal(token: &AccessToken) -> String {
    let issuer = token
        .claims
        .get("iss")
        .filter(|iss| !iss.is_null())
        .map(|iss| match iss {
            Value::String(text) => Value::String(text.clone()),
            other => Value::String(other.to_string()),
        });
    let parts = Value::Array(vec![
        Value::String(token.client_id.clone()),
        issuer.unwrap_or(Value::Null),
        token.subject.clone().map_or(Value::Null, Value::String),
    ]);
    python_json(&parts)
}

#[cfg(test)]
pub(super) mod tests;
