//! IP address literals read the way Python's `ipaddress.ip_address` reads
//! them.  Python `FastMCP` decides whether a host is loopback with it, and
//! `urlparse` checks a bracketed host with it, so this port accepts exactly
//! the spellings Python accepts: dotted-quad IPv4 without leading zeros, and
//! IPv6 with at most one `::`, an optional IPv4 tail, and an optional
//! `%zone`.

/// An address `ip_address` accepted.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum IpAddress {
    /// An IPv4 address.
    V4(u32),
    /// An IPv6 address, without its zone.
    V6(u128),
}

impl IpAddress {
    /// Python's `is_loopback`: `127.0.0.0/8`, `::1`, or an IPv4-mapped IPv6
    /// address (`::ffff:127.0.0.1`) whose IPv4 address is loopback.
    pub(crate) fn is_loopback(&self) -> bool {
        match *self {
            Self::V4(ip) => (ip >> 24) == 127,
            Self::V6(ip) if (ip >> 32) == 0xFFFF => ((ip >> 24) & 0xFF) == 127,
            Self::V6(ip) => ip == 1,
        }
    }
}

/// Python's `ipaddress.ip_address` on a string: IPv4 first, then IPv6, or
/// `None` where Python raises `ValueError`.
pub(crate) fn ip_address(text: &str) -> Option<IpAddress> {
    if text.contains('/') {
        return None;
    }
    ipv4(text)
        .map(IpAddress::V4)
        .or_else(|| ipv6_with_zone(text).map(IpAddress::V6))
}

/// `IPv4Address._ip_int_from_string`: four decimal octets.
fn ipv4(text: &str) -> Option<u32> {
    let octets: Vec<&str> = text.split('.').collect();
    if octets.len() != 4 {
        return None;
    }
    octets.into_iter().try_fold(0u32, |ip, octet| {
        Some((ip << 8) | u32::from(octet_value(octet)?))
    })
}

/// `_parse_octet`: one to three ASCII digits, no leading zero, at most 255.
fn octet_value(octet: &str) -> Option<u8> {
    let digits = !octet.is_empty() && octet.len() <= 3 && octet.bytes().all(|b| b.is_ascii_digit());
    let leading_zero = octet.len() > 1 && octet.starts_with('0');
    if digits && !leading_zero {
        octet.parse().ok()
    } else {
        None
    }
}

/// `IPv6Address.__init__`: an address with an optional `%zone`, which must
/// be non-empty and hold no second `%`.
fn ipv6_with_zone(text: &str) -> Option<u128> {
    match text.split_once('%') {
        Some((_, zone)) if zone.is_empty() || zone.contains('%') => None,
        Some((address, _)) => ipv6(address),
        None => ipv6(text),
    }
}

/// `IPv6Address._ip_int_from_string`: eight hextets, a `::` that stands for
/// at least one zero hextet, and an IPv4 address in place of the last two.
fn ipv6(text: &str) -> Option<u128> {
    if text.is_empty() || text.chars().count() > 45 {
        return None;
    }
    let mut parts: Vec<String> = text.split(':').map(String::from).collect();
    if parts.len() < 3 {
        return None;
    }
    if parts.last().is_some_and(|last| last.contains('.')) {
        let tail = ipv4(&parts.pop().unwrap_or_default())?;
        parts.push(format!("{:x}", tail >> 16));
        parts.push(format!("{:x}", tail & 0xFFFF));
    }
    if parts.len() > 9 {
        return None;
    }
    let (hi, lo) = hextet_counts(&parts)?;
    let zeros = vec![String::from("0"); 8 - hi - lo];
    let high = parts.get(..hi)?;
    let low = parts.get(parts.len() - lo..)?;
    high.iter()
        .chain(&zeros)
        .chain(low)
        .try_fold(0u128, |ip, hextet| push_hextet(ip, hextet))
}

/// How many hextets come before and after the `::`, checking the rules
/// Python checks: at most one `::`, a leading or trailing `:` only as part
/// of `::`, and eight hextets in all.
fn hextet_counts(parts: &[String]) -> Option<(usize, usize)> {
    let inner = parts.get(1..parts.len() - 1)?;
    let mut empty = inner.iter().enumerate().filter(|(_, p)| p.is_empty());
    let skip = empty.next().map(|(i, _)| i + 1);
    if empty.next().is_some() {
        return None;
    }
    let first_empty = parts.first().is_some_and(String::is_empty);
    let last_empty = parts.last().is_some_and(String::is_empty);
    let Some(skip) = skip else {
        let whole = parts.len() == 8 && !first_empty && !last_empty;
        return whole.then_some((8, 0));
    };
    let hi = skip - usize::from(first_empty);
    let lo = parts.len() - skip - 1 - usize::from(last_empty);
    let edges_ok = (!first_empty || skip == 1) && (!last_empty || skip == parts.len() - 2);
    (edges_ok && hi + lo < 8).then_some((hi, lo))
}

/// `_parse_hextet`, shifted onto the address read so far: one to four hex
/// digits.
fn push_hextet(ip: u128, hextet: &str) -> Option<u128> {
    let valid = (1..=4).contains(&hextet.len()) && hextet.bytes().all(|b| b.is_ascii_hexdigit());
    let value = u16::from_str_radix(hextet, 16).ok().filter(|_| valid)?;
    Some((ip << 16) | u128::from(value))
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{IpAddress, ip_address};

    #[rstest]
    #[case::ipv4("127.0.0.1", Some(IpAddress::V4(0x7F00_0001)))]
    #[case::ipv4_zero("0.0.0.0", Some(IpAddress::V4(0)))]
    #[case::ipv4_three_octets("1.2.3", None)]
    #[case::ipv4_empty_octet("1..2.3", None)]
    #[case::ipv4_leading_zero("01.2.3.4", None)]
    #[case::ipv4_too_long("1.2.3.0004", None)]
    #[case::ipv4_too_big("256.2.3.4", None)]
    #[case::ipv4_sign("+1.2.3.4", None)]
    #[case::ipv4_unicode_digit("\u{661}.2.3.4", None)]
    #[case::slash("1.2.3.4/32", None)]
    #[case::loopback("::1", Some(IpAddress::V6(1)))]
    #[case::unspecified("::", Some(IpAddress::V6(0)))]
    #[case::full(
        "1:2:3:4:5:6:7:8",
        Some(IpAddress::V6(0x0001_0002_0003_0004_0005_0006_0007_0008))
    )]
    #[case::trailing_double("1::", Some(IpAddress::V6(1 << 112)))]
    #[case::middle_double("1::2", Some(IpAddress::V6(1 << 112 | 2)))]
    #[case::seven_and_double(
        "1:2:3:4:5:6:7::",
        Some(IpAddress::V6(0x0001_0002_0003_0004_0005_0006_0007_0000))
    )]
    #[case::double_and_seven(
        "::2:3:4:5:6:7:8",
        Some(IpAddress::V6(0x0000_0002_0003_0004_0005_0006_0007_0008))
    )]
    #[case::ipv4_tail("::ffff:1.2.3.4", Some(IpAddress::V6(0xFFFF_0102_0304)))]
    #[case::zone("fe80::1%eth0", Some(IpAddress::V6(0xFE80 << 112 | 1)))]
    #[case::empty_zone("fe80::1%", None)]
    #[case::double_zone("fe80::1%a%b", None)]
    #[case::bad_ipv4_tail("::1.2.3", None)]
    #[case::too_few_parts("1:2", None)]
    #[case::too_many_parts("1:2:3:4:5:6:7:8:9:10", None)]
    #[case::two_doubles("1::2::3", None)]
    #[case::single_leading_colon(":1:2:3:4:5:6:7", None)]
    #[case::single_trailing_colon("1:2:3:4:5:6:7:", None)]
    #[case::leading_colon_before_hextets(":1::2", None)]
    #[case::trailing_colon_after_hextets("1::2:", None)]
    #[case::double_skips_nothing("1:2:3:4::5:6:7:8", None)]
    #[case::seven_hextets("1:2:3:4:5:6:7", None)]
    #[case::long_hextet("12345::", None)]
    #[case::non_hex("g::", None)]
    #[case::signed_hextet("+1::", None)]
    #[case::triple_colon(":::", None)]
    #[case::too_long("0000:0000:0000:0000:0000:0000:0000:0000:0000:0", None)]
    #[case::empty("", None)]
    fn parses_as_python(#[case] text: &str, #[case] want: Option<IpAddress>) {
        assert_eq!(ip_address(text), want);
    }

    #[rstest]
    #[case::ipv4_loopback("127.255.0.1", true)]
    #[case::ipv4_other("128.0.0.1", false)]
    #[case::ipv6_loopback("::1", true)]
    #[case::ipv6_other("::2", false)]
    #[case::mapped_loopback("::ffff:127.0.0.2", true)]
    #[case::mapped_other("::ffff:10.0.0.1", false)]
    fn loopback(#[case] text: &str, #[case] want: bool) {
        assert_eq!(ip_address(text).map(|ip| ip.is_loopback()), Some(want));
    }
}
