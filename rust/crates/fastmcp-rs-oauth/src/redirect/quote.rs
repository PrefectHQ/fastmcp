//! Query strings encoded and decoded the way Python's `urllib.parse` does
//! it: `quote_plus`, `urlencode`, `unquote`, and `parse_qs`.

use std::fmt::Write as _;

use percent_encoding::percent_decode_str;

/// Python's `quote_plus`: every byte of the UTF-8 encoding outside letters,
/// digits, and `_.-~` written as `%XX`, and a space as `+`.
pub(crate) fn quote_plus(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    for byte in text.bytes() {
        match byte {
            b' ' => out.push('+'),
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'_' | b'.' | b'-' | b'~' => {
                out.push(char::from(byte));
            }
            _ => {
                let _ = write!(out, "%{byte:02X}");
            }
        }
    }
    out
}

/// Python's `urlencode` over a list of pairs: each name and value quoted
/// with [`quote_plus`] and joined as `name=value&...`.
pub(crate) fn urlencode<K: AsRef<str>, V: AsRef<str>>(pairs: &[(K, V)]) -> String {
    pairs
        .iter()
        .map(|(k, v)| format!("{}={}", quote_plus(k.as_ref()), quote_plus(v.as_ref())))
        .collect::<Vec<_>>()
        .join("&")
}

/// Python's `unquote`: each `%XX` decoded, and the bytes read as UTF-8 with
/// U+FFFD in place of each invalid sequence.  A `%` without two hex digits
/// after it stays as it is.
pub(crate) fn unquote(text: &str) -> String {
    percent_decode_str(text).decode_utf8_lossy().into_owned()
}

/// Python's `parse_qs` with its defaults, flattened back into pairs as the
/// MCP SDK's `construct_redirect_uri` does: a pair with no value is dropped,
/// `+` reads as a space, and the values of a repeated name are grouped
/// under its first appearance.
pub(crate) fn parse_qs(query: &str) -> Vec<(String, String)> {
    let mut grouped: Vec<(String, Vec<String>)> = Vec::new();
    let pairs = query
        .split('&')
        .filter_map(|pair| pair.split_once('='))
        .filter(|(_, value)| !value.is_empty());
    for (name, value) in pairs {
        let name = unquote(&name.replace('+', " "));
        let value = unquote(&value.replace('+', " "));
        match grouped.iter_mut().find(|(seen, _)| *seen == name) {
            Some((_, values)) => values.push(value),
            None => grouped.push((name, vec![value])),
        }
    }
    grouped
        .into_iter()
        .flat_map(|(name, values)| values.into_iter().map(move |value| (name.clone(), value)))
        .collect()
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{parse_qs, quote_plus, unquote, urlencode};

    #[rstest]
    #[case::safe("aZ09_.-~", "aZ09_.-~")]
    #[case::space_and_plus("a b+c", "a+b%2Bc")]
    #[case::reserved("/?#&=:@", "%2F%3F%23%26%3D%3A%40")]
    #[case::utf8("\u{E9}", "%C3%A9")]
    #[case::empty("", "")]
    fn quote_plus_as_python(#[case] text: &str, #[case] want: &str) {
        assert_eq!(quote_plus(text), want);
    }

    #[test]
    fn urlencode_joins_pairs() {
        assert_eq!(urlencode(&[("a", "1 2"), ("b&", "")]), "a=1+2&b%26=");
    }

    #[rstest]
    #[case::plain("abc", "abc")]
    #[case::escape("a%20b%2fc", "a b/c")]
    #[case::bad_escape("%zz%4", "%zz%4")]
    #[case::trailing_percent("a%", "a%")]
    #[case::plus_kept("a+b", "a+b")]
    #[case::invalid_utf8("%FF%FE", "\u{FFFD}\u{FFFD}")]
    #[case::truncated_utf8("%E2%82x", "\u{FFFD}x")]
    #[case::unicode_kept("\u{E9}%C3%A9", "\u{E9}\u{E9}")]
    fn unquote_as_python(#[case] text: &str, #[case] want: &str) {
        assert_eq!(unquote(text), want);
    }

    #[rstest]
    #[case::empty("", &[])]
    #[case::blank_values_dropped("a=&b&c=1", &[("c", "1")])]
    #[case::repeats_grouped("x=1&y=2&x=3", &[("x", "1"), ("x", "3"), ("y", "2")])]
    #[case::decoded("a+b=%20c+d", &[("a b", " c d")])]
    #[case::value_holds_equals("a=b=c", &[("a", "b=c")])]
    fn parse_qs_as_python(#[case] query: &str, #[case] want: &[(&str, &str)]) {
        let want: Vec<(String, String)> = want
            .iter()
            .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
            .collect();
        assert_eq!(parse_qs(query), want);
    }
}
