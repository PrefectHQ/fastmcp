//! Map provider responses into the claims exposed to handlers.
use fastmcp::{AccessToken, protocol::JsonObject};
use serde_json::Value;

pub(super) fn text(v: &Value) -> Option<&str> {
    v.as_str().filter(|s| !s.is_empty())
}

pub(super) fn id(v: &Value) -> Option<String> {
    match v {
        Value::Number(n) => Some(n.to_string()),
        _ => text(v).map(str::to_owned),
    }
}

pub(super) fn seconds(v: &Value) -> Option<i64> {
    if v.is_f64() {
        // Python's int() truncates toward zero. The upper bound is
        // exclusive because the nearest float to i64::MAX is 2^63.
        const LIMIT: f64 = 9_223_372_036_854_775_808.0;
        let seconds = v.as_f64()?;
        if !(-LIMIT..LIMIT).contains(&seconds) {
            return None;
        }
        #[expect(
            clippy::cast_possible_truncation,
            reason = "the range check excludes nonfinite and out-of-range values"
        )]
        return Some(seconds as i64);
    }
    v.as_i64().or_else(|| v.as_str()?.trim().parse().ok())
}

pub(super) fn claims(user: &Value, fields: &[&str]) -> JsonObject {
    fields
        .iter()
        .map(|&key| (key.into(), user[key].clone()))
        .collect()
}

pub(super) fn identity(
    token: &str,
    sub: String,
    scopes: Vec<String>,
    mut fields: JsonObject,
) -> AccessToken {
    let mut verified = AccessToken::new(token, &sub, scopes);
    fields.insert("sub".into(), sub.clone().into());
    verified.subject = Some(sub);
    verified.claims = fields;
    verified
}
