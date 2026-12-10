//! The Host and Origin checks that protect a server from DNS rebinding,
//! with the rules of the Python `FastMCP`'s `HostOriginGuardMiddleware`.

use std::net::IpAddr;

use axum::http::{HeaderMap, StatusCode, header};

/// The `Host` values every check accepts, besides the allowlist.
const DEFAULT_HOSTS: [&str; 3] = ["127.0.0.1", "localhost", "::1"];

/// A status code and the text of the response body.
pub(crate) type Refusal = (StatusCode, &'static str);

const HOST_REFUSED: Refusal = (StatusCode::MISDIRECTED_REQUEST, "Misdirected Request");

const ORIGIN_REFUSED: Refusal = (StatusCode::FORBIDDEN, "Forbidden Origin");

/// How strictly the guard checks requests.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Mode {
    /// Check `Host` on a loopback connection or when hosts are listed, and
    /// `Origin` against the allowlist or the server's own origin on a
    /// loopback connection or host, or when a list is given.  Any other
    /// request with an `Origin` must have an origin that names its `Host`.
    Auto,
    /// Check `Host` and `Origin` on every request.
    Strict,
    /// Check only that an `Origin` names the request's `Host`, on every
    /// connection.  This is the default for a non-loopback bind with no
    /// settings, where Python `FastMCP` installs no guard at all.
    OriginOnly,
}

/// The checks for one server: its mode, the allowlists the configuration
/// gave, and the host the server binds.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct Guard {
    pub(crate) mode: Mode,
    pub(crate) hosts: Option<Vec<String>>,
    pub(crate) origins: Option<Vec<String>>,
    pub(crate) bind: String,
}

impl Guard {
    /// The status and body that refuse a request to `host` with these
    /// headers and URI scheme, or `None` when the request may pass: 421 for
    /// a `Host` that is not allowed, and 403 for an `Origin` that is not,
    /// with the Python `FastMCP`'s bodies.
    ///
    /// `local` is the address the connection arrived on.  A server bound to
    /// every interface sees loopback connections and others alike, so the
    /// checks that depend on loopback follow the connection, as Python's
    /// follow uvicorn's `scope["server"]`.  `None` means the connection is
    /// unknown, and the bind stands in for it.
    ///
    /// A request with an `Origin` that no other rule checks must still have
    /// an origin that names its `Host`, because the spec says a server MUST
    /// validate `Origin` on all incoming connections.
    pub(crate) fn refusal(
        &self,
        host: &str,
        headers: &HeaderMap,
        scheme: &str,
        local: Option<IpAddr>,
    ) -> Option<Refusal> {
        self.refusal_with(host, headers, scheme, local, true)
    }

    /// The refusal of Python `FastMCP`'s checks alone, without the spec's
    /// check that an `Origin` names the `Host` where Python checks no
    /// `Origin`.  The authorization routes use it, because Python's guard is
    /// middleware around the whole app, so a browser client on another
    /// origin reads the protected resource metadata wherever Python lets
    /// it, while the MCP endpoint keeps the spec's check.
    pub(crate) fn python_refusal(
        &self,
        host: &str,
        headers: &HeaderMap,
        scheme: &str,
        local: Option<IpAddr>,
    ) -> Option<Refusal> {
        self.refusal_with(host, headers, scheme, local, false)
    }

    fn refusal_with(
        &self,
        host: &str,
        headers: &HeaderMap,
        scheme: &str,
        local: Option<IpAddr>,
        spec_origin: bool,
    ) -> Option<Refusal> {
        let loopback = local.map_or_else(
            || is_loopback(&self.bind),
            |ip| ip.to_canonical().is_loopback(),
        );
        if self.checks_host(loopback) && !self.host_allowed(host) {
            return Some(HOST_REFUSED);
        }
        let origin = headers
            .get(header::ORIGIN)
            .map(|_| text(headers, header::ORIGIN));
        let refused = origin.is_some_and(|origin| {
            if self.checks_origin(host, loopback) {
                !self.origin_allowed(origin, host, scheme, loopback)
            } else {
                spec_origin && !names_host(origin, host)
            }
        });
        refused.then_some(ORIGIN_REFUSED)
    }

    fn strict_or_listed(&self) -> bool {
        self.mode == Mode::Strict || self.hosts.is_some()
    }

    fn checks_host(&self, loopback: bool) -> bool {
        self.mode != Mode::OriginOnly && (self.strict_or_listed() || loopback)
    }

    fn checks_origin(&self, host: &str, loopback: bool) -> bool {
        self.mode != Mode::OriginOnly
            && (self.strict_or_listed() || self.origins.is_some() || is_loopback(host) || loopback)
    }

    /// Whether an origin that is not listed may pass because it is the
    /// server's own origin.  A list of origins alone, on a server that is
    /// not loopback, turns this off.
    fn same_origin_allowed(&self, host: &str, loopback: bool) -> bool {
        self.origins.is_none() || self.strict_or_listed() || is_loopback(host) || loopback
    }

    fn host_allowed(&self, host: &str) -> bool {
        let listed = self.hosts.iter().flatten().map(String::as_str);
        let bind = (!is_unspecified(&self.bind)).then_some(self.bind.as_str());
        let mut allowed = DEFAULT_HOSTS.into_iter().chain(listed).chain(bind);
        let host = normalize_host(host);
        allowed.any(|pattern| matches(&normalize_host(pattern), &host))
    }

    fn origin_allowed(&self, origin: &str, host: &str, scheme: &str, loopback: bool) -> bool {
        let normalized = normalize_origin(origin);
        let mut listed = self.origins.iter().flatten();
        if listed.any(|pattern| matches(&normalize_origin(pattern), &normalized)) {
            return true;
        }
        if !self.same_origin_allowed(host, loopback) {
            return false;
        }
        (is_loopback(&origin_host(origin)) && is_loopback(host))
            || normalized == normalize_origin(&format!("{scheme}://{host}"))
    }
}

/// Whether `origin` names `host`: the same host and the same port, where a
/// port that is missing from either side is the origin scheme's default.
/// The scheme itself is not compared, because a proxy that ends TLS shows
/// this server `http` for a page served over `https`.
fn names_host(origin: &str, host: &str) -> bool {
    let (scheme, authority) = origin.split_once("://").unwrap_or(("", origin));
    let default = default_port(&scheme.to_ascii_lowercase());
    let origin = split_port(authority.trim().trim_end_matches('/'));
    let host = split_port(host.trim());
    let port = |port: Option<&str>| port.map_or(default, |port| port.parse().ok());
    normalize_host(origin.0) == normalize_host(host.0) && port(origin.1) == port(host.1)
}

/// A header's value, or `""` when it is missing or not UTF-8.
fn text(headers: &HeaderMap, name: header::HeaderName) -> &str {
    headers
        .get(name)
        .and_then(|value| value.to_str().ok())
        .unwrap_or_default()
}

/// A `Host` value without its port or brackets, in lower case.
fn normalize_host(host: &str) -> String {
    let host = host.trim().to_ascii_lowercase();
    if let Some(bracketed) = host.strip_prefix('[') {
        return bracketed
            .split_once(']')
            .map_or(host.clone(), |(inside, _)| inside.to_owned());
    }
    match host.split_once(':') {
        Some((name, port)) if !port.contains(':') => name.to_owned(),
        _ => host,
    }
}

/// Whether `host` names the loopback interface: `localhost` or a loopback
/// IP address, with or without a port or brackets.
pub(crate) fn is_loopback(host: &str) -> bool {
    let host = normalize_host(host);
    host == "localhost" || host.parse().is_ok_and(|ip: IpAddr| ip.is_loopback())
}

/// Whether `host` is empty or an address such as `0.0.0.0` that binds every
/// interface.
fn is_unspecified(host: &str) -> bool {
    let host = normalize_host(host);
    host.is_empty() || host.parse().is_ok_and(|ip: IpAddr| ip.is_unspecified())
}

/// The host of an origin such as `https://app.example.com:8443`, without
/// brackets or port, in lower case.
fn origin_host(origin: &str) -> String {
    let authority = origin.split_once("://").map_or("", |(_, rest)| rest);
    let authority = authority.split(['/', '?', '#']).next().unwrap_or_default();
    let authority = authority
        .rsplit_once('@')
        .map_or(authority, |(_, host)| host);
    normalize_host(authority)
}

/// An origin in the form `scheme://host:port`, with the scheme's default
/// port filled in.  A value that is not a bare origin, such as a pattern
/// with `*` for its port, is only put in lower case.
fn normalize_origin(origin: &str) -> String {
    let origin = origin.trim().trim_end_matches('/');
    let lower = origin.to_ascii_lowercase();
    let Some((scheme, authority)) = lower.split_once("://") else {
        return lower;
    };
    if authority.is_empty() || authority.contains(['/', '?', '#', '@']) {
        return lower;
    }
    let (host, port) = split_port(authority);
    let Ok(port) = port.map(str::parse::<u16>).transpose() else {
        return lower;
    };
    let host = normalize_host(host);
    let host = if host.contains(':') {
        format!("[{host}]")
    } else {
        host
    };
    match port.or(default_port(scheme)) {
        Some(port) => format!("{scheme}://{host}:{port}"),
        None => format!("{scheme}://{host}"),
    }
}

/// An authority split into its host and, when it has one, its port.
fn split_port(authority: &str) -> (&str, Option<&str>) {
    let colon = match authority.rfind(']') {
        Some(end) => authority[end..].find(':').map(|at| end + at),
        None => authority.rfind(':'),
    };
    match colon {
        Some(at) => (&authority[..at], Some(&authority[at + 1..])),
        None => (authority, None),
    }
}

fn default_port(scheme: &str) -> Option<u16> {
    match scheme {
        "http" => Some(80),
        "https" => Some(443),
        _ => None,
    }
}

/// Whether `value` matches `pattern`, where `*` matches any run of
/// characters and `?` any one character, as Python's `fnmatchcase` does
/// for those two.
fn matches(pattern: &str, value: &str) -> bool {
    let (pattern, value): (Vec<char>, Vec<char>) =
        (pattern.chars().collect(), value.chars().collect());
    let (mut p, mut v) = (0, 0);
    // Where the last `*` was, and the value position it is matched up to;
    // a mismatch after it retries with the `*` taking one more character.
    let mut star: Option<(usize, usize)> = None;
    while v < value.len() {
        match pattern.get(p) {
            Some('*') => {
                star = Some((p, v));
                p += 1;
            }
            Some(&c) if c == '?' || c == value[v] => {
                p += 1;
                v += 1;
            }
            _ => match star {
                Some((star_p, star_v)) => {
                    star = Some((star_p, star_v + 1));
                    p = star_p + 1;
                    v = star_v + 1;
                }
                None => return false,
            },
        }
    }
    pattern[p..].iter().all(|&c| c == '*')
}

#[cfg(test)]
mod tests {
    use std::net::IpAddr;

    use axum::http::{HeaderMap, HeaderValue};
    use rstest::rstest;

    use super::{
        Guard, HOST_REFUSED, Mode, ORIGIN_REFUSED, Refusal, is_loopback, matches, normalize_host,
        normalize_origin, origin_host,
    };

    fn owned(values: &[&str]) -> Vec<String> {
        values.iter().map(|value| (*value).to_owned()).collect()
    }

    fn guard(mode: Mode, hosts: Option<&[&str]>, origins: Option<&[&str]>, bind: &str) -> Guard {
        Guard {
            mode,
            hosts: hosts.map(owned),
            origins: origins.map(owned),
            bind: bind.to_owned(),
        }
    }

    fn headers(host: &str, origin: Option<&str>) -> HeaderMap {
        let mut headers = HeaderMap::new();
        headers.insert("host", HeaderValue::from_str(host).unwrap());
        if let Some(origin) = origin {
            headers.insert("origin", HeaderValue::from_str(origin).unwrap());
        }
        headers
    }

    const NONE: Option<Refusal> = None;
    const HOST: Option<Refusal> = Some(HOST_REFUSED);
    const ORIGIN: Option<Refusal> = Some(ORIGIN_REFUSED);

    #[rstest]
    // A loopback bind checks Host against the loopback names and the bind.
    #[case::loopback_name(
        guard(Mode::Auto, None, None, "127.0.0.1"),
        "localhost:8000",
        None,
        NONE
    )]
    #[case::loopback_other_host(
        guard(Mode::Auto, None, None, "127.0.0.1"),
        "evil.example",
        None,
        HOST
    )]
    #[case::loopback_bind_name(
        guard(Mode::Auto, None, None, "127.0.0.2"),
        "127.0.0.2:80",
        None,
        NONE
    )]
    // An empty list adds nothing to the loopback names; it allows no other host.
    #[case::empty_hosts(guard(Mode::Auto, Some(&[]), None, "127.0.0.1"), "evil.example", None, HOST)]
    #[case::empty_hosts_any_bind(guard(Mode::Auto, Some(&[]), None, "0.0.0.0"), "evil.example", None, HOST)]
    #[case::empty_origins(guard(Mode::Strict, None, Some(&[]), "127.0.0.1"), "localhost", Some("https://evil.example"), ORIGIN)]
    // A list adds to the loopback names, and `*` matches any run of characters.
    #[case::listed_host(guard(Mode::Auto, Some(&["mcp.example.com"]), None, "0.0.0.0"), "mcp.example.com:443", None, NONE)]
    #[case::listed_and_loopback(guard(Mode::Auto, Some(&["mcp.example.com"]), None, "0.0.0.0"), "localhost", None, NONE)]
    #[case::wildcard_host(guard(Mode::Auto, Some(&["*"]), None, "0.0.0.0"), "anything.example", None, NONE)]
    #[case::wildcard_subdomain(guard(Mode::Auto, Some(&["*.example.com"]), None, "0.0.0.0"), "a.example.com", None, NONE)]
    #[case::wildcard_miss(guard(Mode::Auto, Some(&["*.example.com"]), None, "0.0.0.0"), "example.org", None, HOST)]
    // Only origins listed on a bind to every interface: Host is not checked.
    #[case::origins_only_any_host(guard(Mode::Auto, None, Some(&["https://app.example.com"]), "0.0.0.0"), "mcp.example.com", None, NONE)]
    #[case::origins_only_listed(guard(Mode::Auto, None, Some(&["https://app.example.com"]), "0.0.0.0"), "mcp.example.com", Some("https://app.example.com:443"), NONE)]
    #[case::origins_only_same_origin(guard(Mode::Auto, None, Some(&["https://app.example.com"]), "0.0.0.0"), "mcp.example.com", Some("http://mcp.example.com"), ORIGIN)]
    // Only hosts listed: a same-origin browser request passes.
    #[case::hosts_only_same_origin(guard(Mode::Auto, Some(&["mcp.example.com"]), None, "0.0.0.0"), "mcp.example.com", Some("http://mcp.example.com:80"), NONE)]
    #[case::hosts_only_other_origin(guard(Mode::Auto, Some(&["mcp.example.com"]), None, "0.0.0.0"), "mcp.example.com", Some("https://evil.example"), ORIGIN)]
    #[case::wildcard_origin(guard(Mode::Auto, None, Some(&["*"]), "0.0.0.0"), "mcp.example.com", Some("https://evil.example"), NONE)]
    #[case::origin_port_pattern(guard(Mode::Auto, None, Some(&["http://localhost:*"]), "127.0.0.1"), "localhost", Some("http://localhost:3000"), NONE)]
    // Loopback origins pass for a loopback Host.
    #[case::loopback_origin(
        guard(Mode::Auto, None, None, "127.0.0.1"),
        "localhost:8000",
        Some("http://127.0.0.1:3000"),
        NONE
    )]
    #[case::loopback_other_origin(
        guard(Mode::Auto, None, None, "127.0.0.1"),
        "localhost",
        Some("https://evil.example"),
        ORIGIN
    )]
    // Strict checks Host on every bind.
    #[case::strict_any_bind(guard(Mode::Strict, None, None, "0.0.0.0"), "evil.example", None, HOST)]
    #[case::strict_named_bind(
        guard(Mode::Strict, None, None, "mcp.example.com"),
        "mcp.example.com",
        None,
        NONE
    )]
    // Auto on a bind to every interface with no lists requires an Origin to
    // name the Host, and checks no Host.
    #[case::auto_any_bind_other_origin(
        guard(Mode::Auto, None, None, "0.0.0.0"),
        "mcp.example.com",
        Some("https://evil.example"),
        ORIGIN
    )]
    #[case::auto_any_bind_own_origin(
        guard(Mode::Auto, None, None, "0.0.0.0"),
        "mcp.example.com:8000",
        Some("https://MCP.example.com:8000"),
        NONE
    )]
    #[case::origin_only_host_not_checked(
        guard(Mode::OriginOnly, None, None, "0.0.0.0"),
        "evil.example",
        None,
        NONE
    )]
    #[case::origin_only_own_origin(
        guard(Mode::OriginOnly, None, None, "0.0.0.0"),
        "localhost:8000",
        Some("http://localhost:8000"),
        NONE
    )]
    #[case::origin_only_loopback_origin_for_another_port(
        guard(Mode::OriginOnly, None, None, "0.0.0.0"),
        "localhost:8000",
        Some("http://localhost:3000"),
        ORIGIN
    )]
    #[case::auto_any_bind_no_origin(
        guard(Mode::Auto, None, None, "0.0.0.0"),
        "evil.example",
        None,
        NONE
    )]
    fn the_guard_follows_python(
        #[case] guard: Guard,
        #[case] host: &str,
        #[case] origin: Option<&str>,
        #[case] expected: Option<Refusal>,
    ) {
        assert_eq!(
            guard.refusal(host, &headers(host, origin), "http", None),
            expected
        );
    }

    #[rstest]
    #[case::loopback_connection("127.0.0.1", "evil.example", HOST)]
    #[case::mapped_loopback_connection("::ffff:127.0.0.1", "evil.example", HOST)]
    #[case::other_connection("10.0.0.5", "evil.example", NONE)]
    #[case::loopback_connection_loopback_host("::1", "localhost", NONE)]
    fn a_bind_to_every_interface_is_checked_per_connection(
        #[case] local: IpAddr,
        #[case] host: &str,
        #[case] expected: Option<Refusal>,
    ) {
        let guard = guard(Mode::Auto, None, None, "0.0.0.0");

        assert_eq!(
            guard.refusal(host, &headers(host, None), "http", Some(local)),
            expected
        );
    }

    #[test]
    fn a_missing_host_is_refused_where_host_is_checked() {
        let guard = guard(Mode::Strict, None, None, "127.0.0.1");

        assert_eq!(guard.refusal("", &HeaderMap::new(), "http", None), HOST);
    }

    #[rstest]
    #[case::localhost("localhost", true)]
    #[case::localhost_uppercase("LOCALHOST", true)]
    #[case::with_port("localhost:8000", true)]
    #[case::ipv4("127.0.0.1", true)]
    #[case::ipv4_other_loopback("127.0.0.2", true)]
    #[case::ipv6("::1", true)]
    #[case::ipv6_bracketed("[::1]", true)]
    #[case::ipv6_bracketed_port("[::1]:8000", true)]
    #[case::any("0.0.0.0", false)]
    #[case::name("example.com", false)]
    fn loopback_hosts_are_recognized(#[case] host: &str, #[case] expected: bool) {
        assert_eq!(is_loopback(host), expected);
    }

    #[rstest]
    #[case::unclosed_bracket("[::1", "[::1")]
    #[case::bare_ipv6("::1", "::1")]
    #[case::spaces(" Example.COM:80 ", "example.com")]
    fn hosts_are_normalized(#[case] host: &str, #[case] expected: &str) {
        assert_eq!(normalize_host(host), expected);
    }

    #[rstest]
    #[case::default_https("https://App.example.com/", "https://app.example.com:443")]
    #[case::default_http("http://a.example", "http://a.example:80")]
    #[case::other_scheme("ws://a.example", "ws://a.example")]
    #[case::ipv6("http://[::1]:3000", "http://[::1]:3000")]
    #[case::ipv6_default("http://[::1]", "http://[::1]:80")]
    #[case::port_pattern("http://localhost:*", "http://localhost:*")]
    #[case::path("https://a.example/x", "https://a.example/x")]
    #[case::no_scheme("a.example", "a.example")]
    #[case::no_host("http://", "http:")]
    #[case::empty_authority("http://?", "http://?")]
    fn origins_are_normalized(#[case] origin: &str, #[case] expected: &str) {
        assert_eq!(normalize_origin(origin), expected);
    }

    #[rstest]
    #[case::plain("https://a.example:8443/x", "a.example")]
    #[case::userinfo("https://u@a.example", "a.example")]
    #[case::ipv6("http://[::1]:3000", "::1")]
    #[case::no_scheme("a.example", "")]
    fn origin_hosts_are_read(#[case] origin: &str, #[case] expected: &str) {
        assert_eq!(origin_host(origin), expected);
    }

    #[rstest]
    #[case::literal("a.example", "a.example", true)]
    #[case::star("*", "", true)]
    #[case::star_middle("a*c", "abbbc", true)]
    #[case::star_retries("*b*c", "abxbyc", true)]
    #[case::question("a?c", "abc", true)]
    #[case::question_needs_one("a?c", "ac", false)]
    #[case::longer_value("a", "ab", false)]
    #[case::longer_pattern("ab", "a", false)]
    fn patterns_match_like_fnmatchcase(
        #[case] pattern: &str,
        #[case] value: &str,
        #[case] expected: bool,
    ) {
        assert_eq!(matches(pattern, value), expected);
    }
}
