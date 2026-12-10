//! Times in the ISO 8601 form that Python's `datetime.isoformat` writes.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

const MICROS_PER_SECOND: i128 = 1_000_000;
const SECONDS_PER_DAY: i64 = 86_400;

/// The last instant Python's `datetime` can hold, 9999-12-31T23:59:59.999999.
pub(super) fn latest() -> SystemTime {
    let seconds = days_from_civil(10_000, 1, 1) * SECONDS_PER_DAY;
    let seconds = Duration::from_secs(u64::try_from(seconds).unwrap_or_default());
    UNIX_EPOCH + seconds - Duration::from_micros(1)
}

/// Writes `time` in UTC with microseconds, as Python writes an aware UTC
/// datetime: `2026-12-10T12:00:00.000000+00:00`.  Every Python version
/// that `FastMCP` supports parses it.
pub(super) fn format(time: SystemTime) -> String {
    let micros = to_micros(time);
    let seconds = micros.div_euclid(MICROS_PER_SECOND);
    let fraction = micros.rem_euclid(MICROS_PER_SECOND);
    // A SystemTime is within i64 seconds of the epoch on every platform.
    let seconds = i64::try_from(seconds).unwrap_or_default();
    let (year, month, day) = civil_from_days(seconds.div_euclid(SECONDS_PER_DAY));
    let of_day = seconds.rem_euclid(SECONDS_PER_DAY);
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{fraction:06}+00:00",
        of_day / 3600,
        of_day / 60 % 60,
        of_day % 60,
    )
}

/// Reads a time in the form `YYYY-MM-DDTHH:MM:SS`, with an optional
/// fraction of up to nine digits, and an offset of `Z` or `+HH:MM` or
/// `-HH:MM`.  Python writes this form with or without microseconds.  A time
/// the platform's `SystemTime` cannot hold, such as one before 1601 on
/// Windows, does not parse.
pub(super) fn parse(text: &str) -> Option<SystemTime> {
    let b = text.as_bytes();
    let year = number(b, 0, 4)?;
    let month = number(b, 5, 2)?;
    let day = number(b, 8, 2)?;
    let hour = number(b, 11, 2)?;
    let minute = number(b, 14, 2)?;
    let second = number(b, 17, 2)?;
    let separators = [(4, b'-'), (7, b'-'), (10, b'T'), (13, b':'), (16, b':')];
    if separators.iter().any(|&(i, c)| b.get(i) != Some(&c))
        || !(1..=12).contains(&month)
        || !(1..=days_in_month(year, month)).contains(&day)
        || hour > 23
        || minute > 59
        || second > 59
    {
        return None;
    }
    let (fraction, rest) = fraction(&b[19..])?;
    let offset = offset(rest)?;
    let seconds =
        days_from_civil(year, month, day) * SECONDS_PER_DAY + hour * 3600 + minute * 60 + second
            - offset;
    from_micros(i128::from(seconds) * MICROS_PER_SECOND + fraction)
}

/// The decimal number in `b[start..start + len]`, which must be all digits.
fn number(b: &[u8], start: usize, len: usize) -> Option<i64> {
    let digits = b.get(start..start + len)?;
    digits.iter().try_fold(0, |n, &d| {
        d.is_ascii_digit().then_some(n * 10 + i64::from(d - b'0'))
    })
}

/// Reads an optional fraction of a second, returning it in microseconds,
/// truncated as Python truncates, and what follows it.
fn fraction(b: &[u8]) -> Option<(i128, &[u8])> {
    let Some(rest) = b.strip_prefix(b".") else {
        return Some((0, b));
    };
    let len = rest.iter().take_while(|d| d.is_ascii_digit()).count();
    if !(1..=9).contains(&len) {
        return None;
    }
    let digits = format!("{:0<6}", String::from_utf8_lossy(&rest[..len.min(6)]));
    Some((digits.parse().ok()?, &rest[len..]))
}

/// Reads `Z` or `±HH:MM`, returning the offset east of UTC in seconds.
fn offset(b: &[u8]) -> Option<i64> {
    if b == b"Z" || b == b"z" {
        return Some(0);
    }
    let sign = match b.first()? {
        b'+' => 1,
        b'-' => -1,
        _ => return None,
    };
    let (hours, minutes) = (number(b, 1, 2)?, number(b, 4, 2)?);
    (b.len() == 6 && b[3] == b':' && hours < 24 && minutes < 60)
        .then_some(sign * (hours * 3600 + minutes * 60))
}

fn days_in_month(year: i64, month: i64) -> i64 {
    match month {
        2 if year % 4 == 0 && (year % 100 != 0 || year % 400 == 0) => 29,
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    }
}

/// Days since 1970-01-01 of a date in the proleptic Gregorian calendar,
/// by Howard Hinnant's `days_from_civil`.
fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    let year = if month <= 2 { year - 1 } else { year };
    let era = year.div_euclid(400);
    let year_of_era = year - era * 400;
    let day_of_year = (153 * ((month + 9) % 12) + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    era * 146_097 + day_of_era - 719_468
}

/// The date of a count of days since 1970-01-01, the inverse of
/// [`days_from_civil`].
fn civil_from_days(days: i64) -> (i64, i64, i64) {
    let days = days + 719_468;
    let era = days.div_euclid(146_097);
    let day_of_era = days - era * 146_097;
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

fn to_micros(time: SystemTime) -> i128 {
    match time.duration_since(UNIX_EPOCH) {
        Ok(after) => i128::try_from(after.as_micros()).unwrap_or(i128::MAX),
        Err(before) => -i128::try_from(before.duration().as_micros()).unwrap_or(i128::MAX),
    }
}

/// The time `micros` microseconds from the epoch, if `SystemTime` can hold
/// it.  Windows cannot hold a time before 1601, where `-` would panic.
fn from_micros(micros: i128) -> Option<SystemTime> {
    let magnitude = Duration::from_micros(u64::try_from(micros.unsigned_abs()).ok()?);
    if micros < 0 {
        UNIX_EPOCH.checked_sub(magnitude)
    } else {
        UNIX_EPOCH.checked_add(magnitude)
    }
}

#[cfg(test)]
mod tests {
    use std::time::{Duration, UNIX_EPOCH};

    use rstest::rstest;

    use super::{format, latest, parse};

    #[rstest]
    #[case::epoch(0, "1970-01-01T00:00:00.000000+00:00")]
    #[case::golden(1_796_904_000_000_000, "2026-12-10T12:00:00.000000+00:00")]
    #[case::leap_day(951_782_400_123_456, "2000-02-29T00:00:00.123456+00:00")]
    #[case::before_epoch(-1, "1969-12-31T23:59:59.999999+00:00")]
    #[case::latest(253_402_300_799_999_999, "9999-12-31T23:59:59.999999+00:00")]
    fn formats_as_python(#[case] micros: i64, #[case] text: &str) {
        let time = super::from_micros(i128::from(micros)).unwrap();
        assert_eq!(format(time), text);
        assert_eq!(parse(text), Some(time));
    }

    #[test]
    fn a_time_before_1601_parses_only_where_the_platform_holds_it() {
        let parsed = parse("1600-01-01T00:00:00+00:00");
        assert_eq!(parsed.is_some(), cfg!(not(windows)));
    }

    #[test]
    fn latest_is_pythons_datetime_max() {
        assert_eq!(format(latest()), "9999-12-31T23:59:59.999999+00:00");
    }

    #[rstest]
    #[case::python_without_fraction("2026-12-10T12:00:00+00:00", 0)]
    #[case::z("2026-12-10T12:00:00Z", 0)]
    #[case::lower_z("2026-12-10T12:00:00z", 0)]
    #[case::offset_east("2026-12-10T14:30:00+02:30", 0)]
    #[case::offset_west("2026-12-10T11:00:00-01:00", 0)]
    #[case::millis("2026-12-10T12:00:00.5+00:00", 500_000)]
    #[case::nanos_truncate("2026-12-10T12:00:00.123456789+00:00", 123_456)]
    fn parses_other_forms(#[case] text: &str, #[case] micros: u64) {
        let noon = UNIX_EPOCH + Duration::from_hours(499_140);
        assert_eq!(parse(text), Some(noon + Duration::from_micros(micros)));
    }

    #[rstest]
    #[case::empty("")]
    #[case::date_only("2026-12-10")]
    #[case::space_separator("2026-12-10 12:00:00+00:00")]
    #[case::letters("2026-1x-10T12:00:00+00:00")]
    #[case::month_13("2026-13-10T12:00:00+00:00")]
    #[case::month_0("2026-00-10T12:00:00+00:00")]
    #[case::feb_29_non_leap("2026-02-29T12:00:00+00:00")]
    #[case::feb_29_century("1900-02-29T12:00:00+00:00")]
    #[case::april_31("2026-04-31T12:00:00+00:00")]
    #[case::hour_24("2026-12-10T24:00:00+00:00")]
    #[case::minute_60("2026-12-10T12:60:00+00:00")]
    #[case::second_60("2026-12-10T12:00:60+00:00")]
    #[case::no_offset("2026-12-10T12:00:00")]
    #[case::bad_offset_sign("2026-12-10T12:00:00*00:00")]
    #[case::short_offset("2026-12-10T12:00:00+00")]
    #[case::offset_without_colon("2026-12-10T12:00:00+0000")]
    #[case::offset_hour_24("2026-12-10T12:00:00+24:00")]
    #[case::offset_minute_60("2026-12-10T12:00:00+00:60")]
    #[case::long_offset("2026-12-10T12:00:00+00:00:00")]
    #[case::empty_fraction("2026-12-10T12:00:00.+00:00")]
    #[case::long_fraction("2026-12-10T12:00:00.1234567890+00:00")]
    fn rejects(#[case] text: &str) {
        assert_eq!(parse(text), None);
    }

    #[test]
    fn leap_days_parse() {
        assert!(parse("2000-02-29T00:00:00+00:00").is_some());
        assert!(parse("2024-02-29T00:00:00+00:00").is_some());
    }
}
