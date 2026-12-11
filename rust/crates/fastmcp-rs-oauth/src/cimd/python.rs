//! How Python reads the text the document checks look at: `str.strip`'s
//! white space, and the parts of `urllib.parse.urlparse` that the checks
//! read (the scheme, the netloc, and the path without its `;params`) with
//! the `ValueError` it raises for a netloc it cannot split.  Python reads a
//! client ID and a document's redirect URIs this way, not as a browser
//! does, so the checks here split them the same way to reach the same
//! verdicts.

use std::net::Ipv6Addr;

/// The schemes whose last path segment `urlparse` splits at a `;`.
/// Python's `urllib.parse.uses_params`.
const USES_PARAMS: [&str; 16] = [
    "", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp", "rtsps", "rtspu",
    "sip", "sips", "mms", "sftp", "tel",
];

/// The characters outside ASCII whose NFKC form holds one of `/?#@:`.
/// `urlsplit` refuses a netloc that holds one, since IDNA would turn it into
/// a delimiter.  Computed from Python 3.15's `unicodedata`.
const NFKC_DELIMITERS: [char; 19] = [
    '\u{2047}', '\u{2048}', '\u{2049}', '\u{2100}', '\u{2101}', '\u{2105}', '\u{2106}', '\u{2A74}',
    '\u{FE13}', '\u{FE16}', '\u{FE55}', '\u{FE56}', '\u{FE5F}', '\u{FE6B}', '\u{FF03}', '\u{FF0F}',
    '\u{FF1A}', '\u{FF1F}', '\u{FF20}',
];

/// What Python's `str.strip` removes: Unicode white space and the four
/// separators `\x1c` to `\x1f`.
pub(super) fn is_python_space(c: char) -> bool {
    c.is_whitespace() || ('\x1c'..='\x1f').contains(&c)
}

/// The parts of a URL that `urlparse` returns and the checks read, each
/// `""` when absent.
#[derive(Debug, PartialEq, Eq)]
pub(super) struct Parts {
    pub(super) scheme: String,
    pub(super) netloc: String,
    pub(super) path: String,
}

/// Why `urlparse` raised `ValueError`.
#[derive(Debug, PartialEq, Eq)]
pub(super) struct InvalidUrl;

/// Splits `url` as `urlparse` does, and fails where it raises `ValueError`:
/// unbalanced brackets in the netloc, a bracketed host that is neither an
/// IPv6 address nor an `IPvFuture` literal, or a netloc character that NFKC
/// turns into a delimiter.
pub(super) fn urlparse(url: &str) -> Result<Parts, InvalidUrl> {
    let url: String = url
        .trim_start_matches(|c: char| c <= ' ')
        .chars()
        .filter(|c| !matches!(c, '\t' | '\r' | '\n'))
        .collect();
    let (scheme, rest) = split_scheme(&url);
    let (netloc, rest) = match rest.strip_prefix("//") {
        Some(after) => after.split_at(after.find(['/', '?', '#']).unwrap_or(after.len())),
        None => ("", rest),
    };
    if !netloc_is_valid(netloc) {
        return Err(InvalidUrl);
    }
    let rest = rest.split_once('#').map_or(rest, |(rest, _)| rest);
    let rest = rest.split_once('?').map_or(rest, |(rest, _)| rest);
    let path = if USES_PARAMS.contains(&scheme.as_str()) {
        without_params(rest)
    } else {
        rest
    };
    Ok(Parts {
        scheme,
        netloc: netloc.to_owned(),
        path: path.to_owned(),
    })
}

/// The lower-cased scheme and the rest, or no scheme when the text before
/// the first `:` is not one: it must start with an ASCII letter and hold
/// only letters, digits, `+`, `-`, and `.`.
fn split_scheme(url: &str) -> (String, &str) {
    let scheme_like = |(scheme, _): &(&str, &str)| {
        scheme.starts_with(|c: char| c.is_ascii_alphabetic())
            && scheme
                .chars()
                .all(|c| c.is_ascii_alphanumeric() || matches!(c, '+' | '-' | '.'))
    };
    match url.split_once(':').filter(scheme_like) {
        Some((scheme, rest)) => (scheme.to_ascii_lowercase(), rest),
        None => (String::new(), url),
    }
}

/// Python's `_splitparams`, keeping the path: the `;` that starts params is
/// the first one in the last segment.
fn without_params(path: &str) -> &str {
    let last_segment = path.rfind('/').unwrap_or(0);
    match path[last_segment..].find(';') {
        Some(at) => &path[..last_segment + at],
        None => path,
    }
}

/// Python's bracket and NFKC checks of a netloc.
fn netloc_is_valid(netloc: &str) -> bool {
    let open = netloc.split_once('[');
    let balanced = open.is_some() == netloc.contains(']');
    let bracketed = open.map(|(_, after)| after.split_once(']').map_or(after, |(host, _)| host));
    balanced && bracketed.is_none_or(bracketed_host_is_valid) && !netloc.contains(NFKC_DELIMITERS)
}

/// Python's `_check_bracketed_host`: an `IPvFuture` literal (`v1.x`), or an
/// IPv6 address with an optional zone.
fn bracketed_host_is_valid(host: &str) -> bool {
    if let Some(future) = host.strip_prefix('v') {
        let (version, rest) = future.split_once('.').unwrap_or((future, ""));
        return !version.is_empty()
            && version.chars().all(|c| c.is_ascii_hexdigit())
            && !rest.is_empty();
    }
    let (address, zone) = host.split_once('%').unwrap_or((host, "z"));
    !zone.is_empty() && !zone.contains('%') && address.parse::<Ipv6Addr>().is_ok()
}

#[cfg(test)]
mod tests {
    use rstest::rstest;

    use super::{InvalidUrl, Parts, is_python_space, urlparse};

    fn parts(scheme: &str, netloc: &str, path: &str) -> Parts {
        Parts {
            scheme: scheme.to_owned(),
            netloc: netloc.to_owned(),
            path: path.to_owned(),
        }
    }

    #[rstest]
    #[case::space(' ', true)]
    #[case::no_break_space('\u{a0}', true)]
    #[case::separator('\x1f', true)]
    #[case::letter('a', false)]
    #[case::zero_width_space('\u{200b}', false)]
    fn white_space_is_what_python_strips(#[case] c: char, #[case] expected: bool) {
        assert_eq!(is_python_space(c), expected);
    }

    #[rstest]
    #[case::full("https://h.example/a/b?q=1#f", Ok(parts("https", "h.example", "/a/b")))]
    #[case::upper_scheme("HTTPS://h/a", Ok(parts("https", "h", "/a")))]
    #[case::leading_space(" \x01https://h/a", Ok(parts("https", "h", "/a")))]
    #[case::tab_inside("ht\ttps://h/a", Ok(parts("https", "h", "/a")))]
    #[case::no_scheme("/cb", Ok(parts("", "", "/cb")))]
    #[case::digit_scheme("1http://h/a", Ok(parts("", "", "1http://h/a")))]
    #[case::bad_scheme_char("a b:/x", Ok(parts("", "", "a b:/x")))]
    #[case::host_like_scheme("localhost:3000/cb", Ok(parts("localhost", "", "3000/cb")))]
    #[case::private_use("com.example.app:/cb", Ok(parts("com.example.app", "", "/cb")))]
    #[case::empty_netloc("http:///cb", Ok(parts("http", "", "/cb")))]
    #[case::netloc_to_query("https://h?x", Ok(parts("https", "h", "")))]
    #[case::params("https://h/a;v=1/b;x", Ok(parts("https", "h", "/a;v=1/b")))]
    #[case::params_no_slash("https:a;x", Ok(parts("https", "", "a")))]
    #[case::params_unsplit("custom://h/a;x", Ok(parts("custom", "h", "/a;x")))]
    #[case::ipv6("http://[::1]:80/cb", Ok(parts("http", "[::1]:80", "/cb")))]
    #[case::ipv6_zone("http://[fe80::1%25en0]/", Ok(parts("http", "[fe80::1%25en0]", "/")))]
    #[case::ipv_future("http://[v1.x]/", Ok(parts("http", "[v1.x]", "/")))]
    #[case::unicode_host("http://münchen.de/", Ok(parts("http", "münchen.de", "/")))]
    #[case::unbalanced_open("http://[::1/cb", Err(InvalidUrl))]
    #[case::unbalanced_close("http://::1]/cb", Err(InvalidUrl))]
    #[case::ipv4_in_brackets("http://[127.0.0.1]/", Err(InvalidUrl))]
    #[case::not_an_address("http://[host]/", Err(InvalidUrl))]
    #[case::empty_zone("http://[fe80::1%]/", Err(InvalidUrl))]
    #[case::bad_future("http://[vz.x]/", Err(InvalidUrl))]
    #[case::future_without_dot("http://[v1]/", Err(InvalidUrl))]
    #[case::future_empty_rest("http://[v1.]/", Err(InvalidUrl))]
    #[case::nfkc_delimiter("http://a\u{FF0F}b/", Err(InvalidUrl))]
    fn urls_split_as_python_splits_them(
        #[case] url: &str,
        #[case] expected: Result<Parts, InvalidUrl>,
    ) {
        assert_eq!(urlparse(url), expected);
    }
}
