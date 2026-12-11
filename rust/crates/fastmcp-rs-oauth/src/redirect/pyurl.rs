//! URLs split and joined the way Python's `urllib.parse.urlparse` and
//! `urlunparse` do.  Python `FastMCP` reads redirect URIs through them, and
//! they split differently from a WHATWG parser: the path stays
//! percent-encoded, `;params` come off the last path segment for some
//! schemes, the host is never decoded, and `//` with nothing after it is
//! dropped for schemes Python does not know.  The checks in this module read
//! URLs the same way so they reach the same verdicts.

use super::ipaddress::{IpAddress, ip_address};

/// The schemes whose last path segment `urlparse` splits at a `;`.
/// Python's `urllib.parse.uses_params`.
const USES_PARAMS: [&str; 16] = [
    "", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp", "rtsps", "rtspu",
    "sip", "sips", "mms", "sftp", "tel",
];

/// The schemes `urlunparse` writes an empty `//` authority for.  Python's
/// `urllib.parse.uses_netloc`.
const USES_NETLOC: [&str; 27] = [
    "",
    "ftp",
    "http",
    "gopher",
    "nntp",
    "telnet",
    "imap",
    "wais",
    "file",
    "mms",
    "https",
    "shttp",
    "snews",
    "prospero",
    "rtsp",
    "rtsps",
    "rtspu",
    "rsync",
    "svn",
    "svn+ssh",
    "sftp",
    "nfs",
    "git",
    "git+ssh",
    "ws",
    "wss",
    "itms-services",
];

/// The characters outside ASCII whose NFKC form holds one of `/?#@:`.
/// `urlsplit` refuses a netloc that holds one, since IDNA would turn it into
/// a delimiter (`℀` reads as `a/c`).  NFKC only ever expands a character
/// this way on its own, so checking each character finds every case
/// Python's whole-string check finds.  Computed from Python 3.15's
/// `unicodedata` (Unicode 17.0.0).
const NFKC_DELIMITERS: [char; 19] = [
    '\u{2047}', '\u{2048}', '\u{2049}', '\u{2100}', '\u{2101}', '\u{2105}', '\u{2106}', '\u{2A74}',
    '\u{FE13}', '\u{FE16}', '\u{FE55}', '\u{FE56}', '\u{FE5F}', '\u{FE6B}', '\u{FF03}', '\u{FF0F}',
    '\u{FF1A}', '\u{FF1F}', '\u{FF20}',
];

/// A URL split into the six parts `urlparse` returns, each `""` when absent.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct ParseResult {
    pub(crate) scheme: String,
    pub(crate) netloc: String,
    pub(crate) path: String,
    pub(crate) params: String,
    pub(crate) query: String,
    pub(crate) fragment: String,
}

/// Why `urlparse` raised `ValueError`.
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct InvalidUrl;

/// Splits `url` as `urlparse` does, and fails where `urlparse` raises
/// `ValueError`: unbalanced brackets in the netloc, a bracketed host that is
/// no IPv6 address, or a netloc character that NFKC turns into a delimiter.
pub(crate) fn urlparse(url: &str) -> Result<ParseResult, InvalidUrl> {
    let parts = split(url);
    let open = parts.netloc.contains('[');
    let close = parts.netloc.contains(']');
    let bracket_ok = open == close && (!open || check_bracketed_netloc(&parts.netloc));
    let nfkc_ok = !parts.netloc.contains(NFKC_DELIMITERS);
    if bracket_ok && nfkc_ok {
        Ok(parts)
    } else {
        Err(InvalidUrl)
    }
}

/// Splits `url` as `urlparse` does, without the checks that make it raise.
/// The functions that add a query to a redirect URI split with this, since
/// the URIs they get have already passed those checks.
pub(crate) fn split(url: &str) -> ParseResult {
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
    let (rest, fragment) = rest.split_once('#').unwrap_or((rest, ""));
    let (rest, query) = rest.split_once('?').unwrap_or((rest, ""));
    let (path, params) = if USES_PARAMS.contains(&scheme.as_str()) {
        split_params(rest)
    } else {
        (rest, "")
    };
    ParseResult {
        scheme,
        netloc: netloc.to_owned(),
        path: path.to_owned(),
        params: params.to_owned(),
        query: query.to_owned(),
        fragment: fragment.to_owned(),
    }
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

/// Python's `_splitparams`: the `;` that starts params is the first one in
/// the last path segment.
fn split_params(path: &str) -> (&str, &str) {
    let last_segment = path.rfind('/').unwrap_or(0);
    let semicolon = path
        .get(last_segment..)
        .and_then(|segment| segment.find(';'))
        .map(|i| i + last_segment);
    match semicolon {
        Some(i) => (
            path.get(..i).unwrap_or(path),
            path.get(i + 1..).unwrap_or(""),
        ),
        None => (path, ""),
    }
}

/// Python's `_check_bracketed_netloc`: the host after the last `@` must be
/// a bracketed IPv6 address or `IPvFuture`, with nothing between the `]`
/// and the `:` of a port.  When the only `[` is in the userinfo, Python
/// checks the host up to its first `:` instead, which cannot be an IPv6
/// address, so only an `IPvFuture` host such as `v1.x` passes.
fn check_bracketed_netloc(netloc: &str) -> bool {
    let host_and_port = netloc.rsplit_once('@').map_or(netloc, |(_, after)| after);
    let host = match host_and_port.split_once('[') {
        Some(("", bracketed)) => {
            let (host, port) = bracketed.split_once(']').unwrap_or((bracketed, ""));
            if !(port.is_empty() || port.starts_with(':')) {
                return false;
            }
            host
        }
        Some(_) => return false,
        None => host_and_port
            .split_once(':')
            .map_or(host_and_port, |(host, _)| host),
    };
    check_bracketed_host(host)
}

/// Python's `_check_bracketed_host`: `IPvFuture` (`v1.x`) or an IPv6
/// address.
fn check_bracketed_host(host: &str) -> bool {
    match host.strip_prefix(['v', 'V']) {
        Some(future) => {
            let hex_end = future
                .find(|c: char| !c.is_ascii_hexdigit())
                .unwrap_or(future.len());
            let rest = future.get(hex_end..).unwrap_or("");
            hex_end > 0 && rest.len() > 1 && rest.starts_with('.')
        }
        None => matches!(ip_address(host), Some(IpAddress::V6(_))),
    }
}

impl ParseResult {
    /// The host and port parts of the netloc as Python's `_hostinfo` reads
    /// them: after the last `@`, with IPv6 brackets removed.
    fn hostinfo(&self) -> (&str, &str) {
        let info = self
            .netloc
            .rsplit_once('@')
            .map_or(self.netloc.as_str(), |(_, after)| after);
        match info.split_once('[') {
            Some((_, bracketed)) => {
                let (host, rest) = bracketed.split_once(']').unwrap_or((bracketed, ""));
                (host, rest.split_once(':').map_or("", |(_, port)| port))
            }
            None => info.split_once(':').unwrap_or((info, "")),
        }
    }

    /// Python's `hostname`: the host in lower case, keeping an IPv6 zone's
    /// case, or `None` when the host is empty.
    pub(crate) fn hostname(&self) -> Option<String> {
        let (host, _) = self.hostinfo();
        let hostname = match host.split_once('%') {
            Some((name, zone)) => format!("{}%{zone}", name.to_lowercase()),
            None => host.to_lowercase(),
        };
        (!host.is_empty()).then_some(hostname)
    }

    /// Python's `username` and `password`, each `None` when absent.
    pub(crate) fn userinfo(&self) -> (Option<&str>, Option<&str>) {
        match self.netloc.rsplit_once('@') {
            Some((info, _)) => match info.split_once(':') {
                Some((user, password)) => (Some(user), Some(password)),
                None => (Some(info), None),
            },
            None => (None, None),
        }
    }

    /// The URL joined again as `urlunparse` does.  An empty netloc is
    /// written as `//` only for schemes in `uses_netloc` with an empty or
    /// absolute path, so `myapp://` comes back as `myapp:`.
    pub(crate) fn unparse(&self) -> String {
        let mut path = self.path.clone();
        if !self.params.is_empty() {
            path = format!("{path};{}", self.params);
        }
        let write_netloc = !self.netloc.is_empty()
            || (!self.scheme.is_empty()
                && USES_NETLOC.contains(&self.scheme.as_str())
                && (self.path.is_empty() || self.path.starts_with('/')));
        // urlunparse also puts a `/` before a relative path when it writes a
        // netloc, but a path that `split` gives next to a netloc, or next to
        // a scheme in `uses_netloc`, is already empty or absolute.
        if write_netloc {
            path = format!("//{}{path}", self.netloc);
        } else if path.starts_with("//") {
            path.insert_str(0, "//");
        }
        let mut out = String::new();
        if !self.scheme.is_empty() {
            out = format!("{}:", self.scheme);
        }
        out.push_str(&path);
        if !self.query.is_empty() {
            out = format!("{out}?{}", self.query);
        }
        if !self.fragment.is_empty() {
            out = format!("{out}#{}", self.fragment);
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde::Deserialize;

    use super::{ParseResult, urlparse};

    #[derive(Deserialize)]
    struct Urls {
        urlparse: Vec<Case>,
    }

    #[derive(Debug, Deserialize, PartialEq)]
    struct Case {
        input: String,
        #[serde(flatten)]
        parsed: Option<Parsed>,
    }

    #[derive(Debug, Deserialize, PartialEq)]
    struct Parsed {
        scheme: String,
        netloc: String,
        path: String,
        params: String,
        query: String,
        fragment: String,
        hostname: Option<String>,
        username: Option<String>,
        password: Option<String>,
        unparse: String,
        with_query: String,
    }

    fn parsed(input: &str) -> Option<Parsed> {
        let u = urlparse(input).ok()?;
        let (username, password) = u.userinfo();
        let with_query = ParseResult {
            query: "a=1".into(),
            ..u.clone()
        };
        Some(Parsed {
            hostname: u.hostname(),
            username: username.map(String::from),
            password: password.map(String::from),
            unparse: u.unparse(),
            with_query: with_query.unparse(),
            scheme: u.scheme,
            netloc: u.netloc,
            path: u.path,
            params: u.params,
            query: u.query,
            fragment: u.fragment,
        })
    }

    #[test]
    fn urlparse_matches_python() {
        let urls: Urls =
            serde_json::from_str(include_str!("../../tests/golden/urls.json")).unwrap();
        let mismatches: Vec<_> = urls
            .urlparse
            .into_iter()
            .filter(|case| parsed(&case.input) != case.parsed)
            .collect();
        assert!(mismatches.is_empty(), "{mismatches:#?}");
    }

    #[rstest]
    #[case::ipv4_in_brackets("http://[127.0.0.1]/", false)]
    #[case::text_before_bracket("http://a[::1]/", false)]
    #[case::text_after_bracket("http://[::1]x/", false)]
    #[case::bracket_in_userinfo_only("http://[u]@h/", false)]
    #[case::bracket_in_userinfo_ipvfuture_host("http://[u]@v1.x/", true)]
    #[case::ipv6_after_userinfo("http://u@[::1]:80/", true)]
    #[case::ipvfuture("http://[v1.x]/", true)]
    #[case::ipvfuture_upper("http://[VaB.x]/", true)]
    #[case::ipvfuture_no_hex("http://[v.x]/", false)]
    #[case::ipvfuture_nothing_after_dot("http://[v1.]/", false)]
    #[case::ipvfuture_no_dot("http://[v1x]/", false)]
    #[case::nfkc_solidus("http://a\u{FF0F}b/", false)]
    #[case::nfkc_account_of("http://a\u{2100}b/", false)]
    #[case::harmless_unicode("http://b\u{FC}cher/", true)]
    #[case::unicode_in_path("http://h/\u{FF0F}", true)]
    fn urlparse_raises_where_python_does(#[case] url: &str, #[case] ok: bool) {
        assert_eq!(urlparse(url).is_ok(), ok);
    }

    #[rstest]
    #[case::no_netloc("myapp:/p", None)]
    #[case::zone_keeps_case("http://[FE80::1%Eth0]/", Some("fe80::1%Eth0"))]
    #[case::unicode_lowered("myapp://\u{C9}x/", Some("\u{E9}x"))]
    fn hostname(#[case] url: &str, #[case] want: Option<&str>) {
        assert_eq!(urlparse(url).unwrap().hostname().as_deref(), want);
    }
}
