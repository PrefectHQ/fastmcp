//! Task IDs, input keys, the caller's keyspace, and timestamps.

use std::{
    fmt::Write,
    time::{SystemTime, UNIX_EPOCH},
};

use base64::Engine;
use fastmcp::Context;

/// 32 random bytes in unpadded base64url, as Python's
/// `secrets.token_urlsafe(32)`, so a task ID cannot be guessed.
pub(crate) fn task_id() -> String {
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(rand::random::<[u8; 32]>())
}

/// A key for one input request of task `id`, unique over the task's life
/// as the extension requires: the task ID and 8 random bytes in hex, as
/// Python `FastMCP` mints them.
pub(crate) fn input_key(id: &str) -> String {
    let mut key = format!("{id}:");
    for byte in rand::random::<[u8; 8]>() {
        let _ = write!(key, "{byte:02x}");
    }
    key
}

/// The keyspace of the request's caller: `anon` for a request without a
/// token, as Python `FastMCP`'s `task_redis_prefix`, or `auth:` and the
/// token's client ID and subject.  A task is found only in the keyspace it
/// was made in, so another caller's task is not found.  Each part is
/// quoted on its own, so client `x|y` is not the user `y` of client `x`,
/// which Python's scope, quoted after the join, cannot tell apart.
pub(crate) fn keyspace(ctx: &Context) -> String {
    let Some(token) = ctx.access_token() else {
        return "anon".to_owned();
    };
    let mut scope = format!("auth:{}", quote(&token.client_id));
    if let Some(subject) = token.subject.as_deref().filter(|s| !s.is_empty()) {
        let _ = write!(scope, "|{}", quote(subject));
    }
    scope
}

/// Percent-encodes every byte but letters, digits, and `_.-~`, as
/// Python's `urllib.parse.quote(s, safe="")`, so a part of a key cannot
/// hold the `:` or `#` that separate the parts.
pub(crate) fn quote(text: &str) -> String {
    let mut quoted = String::with_capacity(text.len());
    for byte in text.bytes() {
        if byte.is_ascii_alphanumeric() || b"_.-~".contains(&byte) {
            quoted.push(char::from(byte));
        } else {
            let _ = write!(quoted, "%{byte:02X}");
        }
    }
    quoted
}

/// The time now, in microseconds since the Unix epoch.
pub(crate) fn now_micros() -> i64 {
    let elapsed = SystemTime::now().duration_since(UNIX_EPOCH);
    i64::try_from(elapsed.unwrap_or_default().as_micros()).unwrap_or(i64::MAX)
}

/// `micros` since the Unix epoch, written as Python's `isoformat()` writes
/// a UTC time: `2026-12-11T14:17:16.618123+00:00`.
pub(crate) fn iso(micros: i64) -> String {
    let seconds = micros.div_euclid(1_000_000);
    let fraction = micros.rem_euclid(1_000_000);
    let (days, second_of_day) = (seconds.div_euclid(86_400), seconds.rem_euclid(86_400));
    let (year, month, day) = civil(days);
    let (hour, minute, second) = (
        second_of_day / 3600,
        second_of_day % 3600 / 60,
        second_of_day % 60,
    );
    format!("{year:04}-{month:02}-{day:02}T{hour:02}:{minute:02}:{second:02}.{fraction:06}+00:00")
}

/// The year, month, and day of `days` since 1970-01-01, by Howard
/// Hinnant's `civil_from_days`.
fn civil(days: i64) -> (i64, i64, i64) {
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let day_of_era = z.rem_euclid(146_097);
    let year_of_era =
        (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let shifted_month = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * shifted_month + 2) / 5 + 1;
    let month = if shifted_month < 10 {
        shifted_month + 3
    } else {
        shifted_month - 9
    };
    let year = year_of_era + era * 400 + i64::from(month <= 2);
    (year, month, day)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{input_key, iso, quote, task_id};

    #[test]
    fn a_task_id_is_32_bytes_of_base64url() {
        let (id, other) = (task_id(), task_id());
        assert_eq!((id.len(), id != other), (43, true));
    }

    #[test]
    fn an_input_key_starts_with_the_task_id() {
        let key = input_key("abc");
        assert_eq!((key.len(), &key[..4]), (20, "abc:"));
    }

    #[rstest]
    #[case("plain-Id_1.~", "plain-Id_1.~")]
    #[case("x|y", "x%7Cy")]
    #[case("a:b#c", "a%3Ab%23c")]
    #[case("é", "%C3%A9")]
    fn quote_matches_python(#[case] text: &str, #[case] quoted: &str) {
        assert_eq!(quote(text), quoted);
    }

    #[rstest]
    #[case(0, "1970-01-01T00:00:00.000000+00:00")]
    #[case(1_765_462_636_618_123, "2025-12-11T14:17:16.618123+00:00")]
    #[case(951_782_400_000_001, "2000-02-29T00:00:00.000001+00:00")]
    #[case(-1, "1969-12-31T23:59:59.999999+00:00")]
    fn iso_writes_python_s_isoformat(#[case] micros: i64, #[case] text: &str) {
        assert_eq!(iso(micros), text);
    }
}
