//! The string formats a form may name: `email`, `uri`, `date`, and
//! `date-time`.
//!
//! The checks are structural.  They refuse an answer that cannot be what the
//! format names, so a handler can parse it, and they do not try to decide
//! whether an address exists or a URI is safe to follow.  A `uri` answer
//! can have any scheme, `javascript:` included, so a handler that renders
//! one as a link checks the scheme itself.

/// Why `text` is not a value of `format`, or `None` when it is, or when the
/// form names a format that is not checked.
pub(super) fn problem(format: &str, text: &str) -> Option<String> {
    let valid = match format {
        "email" => is_email(text),
        "uri" => is_uri(text),
        "date" => is_date(text),
        "date-time" => is_date_time(text),
        _ => return None,
    };
    (!valid).then(|| format!("is not a valid {format}"))
}

/// One `@` with text on both sides and no whitespace or control character.
fn is_email(text: &str) -> bool {
    let Some((local, domain)) = text.split_once('@') else {
        return false;
    };
    !local.is_empty()
        && !domain.is_empty()
        && !domain.contains('@')
        && !text.chars().any(|c| c.is_whitespace() || c.is_control())
}

/// An RFC 3986 scheme, a colon, and something after it, with no whitespace
/// or control character.
fn is_uri(text: &str) -> bool {
    let Some((scheme, rest)) = text.split_once(':') else {
        return false;
    };
    let mut chars = scheme.chars();
    let starts_well = chars.next().is_some_and(|c| c.is_ascii_alphabetic());
    let well_formed = chars.all(|c| c.is_ascii_alphanumeric() || matches!(c, '+' | '-' | '.'));
    starts_well
        && well_formed
        && !rest.is_empty()
        && !text.chars().any(|c| c.is_whitespace() || c.is_control())
}

/// An RFC 3339 `full-date`, `YYYY-MM-DD`, naming a day that exists.
fn is_date(text: &str) -> bool {
    let bytes = text.as_bytes();
    let shaped = bytes.len() == 10
        && bytes.iter().enumerate().all(|(at, b)| {
            if matches!(at, 4 | 7) {
                *b == b'-'
            } else {
                b.is_ascii_digit()
            }
        });
    if !shaped {
        return false;
    }
    // The text is ASCII here, so these slices fall on character boundaries.
    let [year, month, day] =
        [&text[..4], &text[5..7], &text[8..]].map(|part| part.parse::<u32>().unwrap_or(0));
    (1..=12).contains(&month) && (1..=days_in(year, month)).contains(&day)
}

fn days_in(year: u32, month: u32) -> u32 {
    let leap = year.is_multiple_of(4) && (!year.is_multiple_of(100) || year.is_multiple_of(400));
    match month {
        2 if leap => 29,
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    }
}

/// An RFC 3339 `date-time`: a date, `T`, a time with optional fractional
/// seconds, and an offset.
fn is_date_time(text: &str) -> bool {
    let Some((date, time)) = text.split_once(['T', 't']) else {
        return false;
    };
    is_date(date) && is_time_with_offset(time)
}

fn is_time_with_offset(time: &str) -> bool {
    let (clock, offset) = match time.strip_suffix(['Z', 'z']) {
        Some(clock) => (clock, None),
        None => match time.rfind(['+', '-']) {
            Some(at) => (&time[..at], Some(&time[at + 1..])),
            None => return false,
        },
    };
    is_clock(clock) && offset.is_none_or(is_offset)
}

/// `HH:MM:SS` with optional `.fraction`; a leap second, `:60`, is allowed.
fn is_clock(clock: &str) -> bool {
    let (whole, fraction) = clock
        .split_once('.')
        .map_or((clock, None), |(w, f)| (w, Some(f)));
    let fraction_ok =
        fraction.is_none_or(|f| !f.is_empty() && f.bytes().all(|b| b.is_ascii_digit()));
    fraction_ok && numbers(whole, &[23, 59, 60])
}

/// `HH:MM`.
fn is_offset(offset: &str) -> bool {
    numbers(offset, &[23, 59])
}

/// Colon-separated two-digit numbers, each at most the matching `limits`.
fn numbers(text: &str, limits: &[u32]) -> bool {
    let parts: Vec<&str> = text.split(':').collect();
    parts.len() == limits.len()
        && parts.iter().zip(limits).all(|(part, limit)| {
            part.len() == 2
                && part.bytes().all(|b| b.is_ascii_digit())
                && part.parse::<u32>().is_ok_and(|n| n <= *limit)
        })
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::problem;

    #[rstest]
    #[case("email", "ada@example.com")]
    #[case("email", "a+b@sub.example.com")]
    #[case("uri", "https://example.com/a?b=c#d")]
    #[case("uri", "mailto:ada@example.com")]
    #[case("uri", "javascript:alert(1)")]
    #[case("date", "2026-07-28")]
    #[case("date", "2028-02-29")]
    #[case("date-time", "2026-07-28T12:30:00Z")]
    #[case("date-time", "2026-07-28t12:30:00.123+05:30")]
    #[case("date-time", "2026-12-31T23:59:60-08:00")]
    #[case("uuid", "anything")]
    fn a_value_of_the_format_is_accepted(#[case] format: &str, #[case] text: &str) {
        assert_eq!(problem(format, text), None);
    }

    #[rstest]
    #[case("email", "not an email")]
    #[case("email", "@example.com")]
    #[case("email", "ada@")]
    #[case("email", "a@b@c")]
    #[case("uri", "yesterday")]
    #[case("uri", "1http://x")]
    #[case("uri", "https:")]
    #[case("uri", "https://exa mple.com")]
    #[case("date", "yesterday")]
    #[case("date", "2026-13-01")]
    #[case("date", "2026-02-29")]
    #[case("date", "2026-7-28")]
    #[case("date", "2026-04-31")]
    #[case("date", "2026-07-2\u{e9}")]
    #[case("date-time", "soon")]
    #[case("date-time", "2026-07-28")]
    #[case("date-time", "2026-07-28T12:30:00")]
    #[case("date-time", "2026-07-28T24:00:00Z")]
    #[case("date-time", "2026-07-28T12:30:00.Z")]
    #[case("date-time", "2026-07-28T12:30:00+5:30")]
    fn a_value_that_is_not_of_the_format_is_refused(#[case] format: &str, #[case] text: &str) {
        assert_eq!(
            problem(format, text),
            Some(format!("is not a valid {format}"))
        );
    }
}
