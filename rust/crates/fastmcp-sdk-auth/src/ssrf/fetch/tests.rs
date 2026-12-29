use std::{
    collections::HashMap,
    io,
    net::{IpAddr, Ipv4Addr, Ipv6Addr},
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::Duration,
};

use http::{HeaderMap, HeaderValue, header};
use rstest::rstest;

use self::servers::{TlsServer, connect_proxy, response, silent_listener, tls_server};
use super::{Fetcher, Hooks};
use crate::ssrf::Error;

mod gate;
mod servers;

/// A lookup hook that answers every host with `addrs`.
fn lookup_to(addrs: &[&str]) -> super::Lookup {
    let addrs: Vec<IpAddr> = addrs.iter().map(|ip| ip.parse().unwrap()).collect();
    Arc::new(move |_, _| {
        let addrs = addrs.clone();
        Box::pin(async move { Ok(addrs) })
    })
}

/// An environment hook that reads `vars` and nothing else, so a variable
/// set where the tests run cannot change their outcome.
fn env(vars: &[(&str, &str)]) -> super::Env {
    let vars: HashMap<String, String> = vars
        .iter()
        .map(|(name, value)| ((*name).to_owned(), (*value).to_owned()))
        .collect();
    Arc::new(move |name| vars.get(name).cloned())
}

fn fetcher(hooks: Hooks) -> Fetcher {
    Fetcher {
        hooks,
        ..Fetcher::new()
    }
}

/// A chunked body of `count` chunks of `size` bytes each.
fn chunked(count: usize, size: usize) -> String {
    let chunk = format!("{size:x}\r\n{}\r\n", "x".repeat(size));
    chunk.repeat(count) + "0\r\n\r\n"
}

fn blocked(ips: &str) -> Error {
    Error::Unsafe(format!(
        "URL resolves to blocked IP address(es): [{ips}]. Private, loopback, link-local, and reserved IPs are not allowed."
    ))
}

const NO_PROXY_CONFIGURED: &str = "FASTMCP_SSRF_TRUST_PROXY is enabled but no HTTPS_PROXY/ALL_PROXY is configured, so the request to example.com would go direct with SSRF protection disabled. Set HTTPS_PROXY (or ALL_PROXY) to the trusted proxy, or unset FASTMCP_SSRF_TRUST_PROXY to restore DNS/IP validation.";

fn refused(message: &str) -> Error {
    Error::Unsafe(message.to_owned())
}

#[rstest]
#[case::http_scheme("http://example.com/path", false, &[], &[], refused("URL must use HTTPS, got: http"))]
#[case::no_host("https:///path", false, &[], &[], refused("URL must have a host"))]
#[case::no_slashes("https:example.com/path", false, &[], &[], refused("URL must have a host"))]
#[case::not_a_url("not a url", false, &[], &[], refused("Invalid URL: relative URL without a base"))]
#[case::port_0("https://example.com:0/path", false, &[], &[], refused("Invalid URL: port 0 is not valid"))]
#[case::port_0_before_scheme("http://example.com:0/path", false, &[], &[], refused("Invalid URL: port 0 is not valid"))]
#[case::port_out_of_range("https://example.com:70000/path", false, &[], &[], refused("Invalid URL: invalid port number"))]
#[case::root_path("https://example.com/", true, &[], &[], refused("URL must have a non-root path"))]
#[case::empty_path("https://example.com", true, &[], &[], refused("URL must have a non-root path"))]
#[case::private_literal("https://10.0.0.1/path", false, &[], &[], blocked("'10.0.0.1'"))]
#[case::loopback_literal("https://127.0.0.1/path", false, &[], &[], blocked("'127.0.0.1'"))]
#[case::metadata_service_literal("https://169.254.169.254/latest", false, &[], &[], blocked("'169.254.169.254'"))]
#[case::shared_address_space_literal("https://100.64.0.1/path", false, &[], &[], blocked("'100.64.0.1'"))]
#[case::hex_loopback_literal("https://0x7f.1/path", false, &[], &[], blocked("'127.0.0.1'"))]
#[case::unique_local_literal("https://[fd00::1]/path", false, &[], &[], blocked("'fd00::1'"))]
#[case::mapped_loopback_literal("https://[::ffff:127.0.0.1]/path", false, &[], &[], blocked("'::ffff:127.0.0.1'"))]
#[case::host_resolves_private("https://example.com/path", false, &["10.1.2.3"], &[], blocked("'10.1.2.3'"))]
#[case::host_resolves_link_local_v6("https://example.com/path", false, &["fe80::1"], &[], blocked("'fe80::1'"))]
#[case::host_resolves_public_and_private("https://example.com/path", false, &["93.184.216.34", "192.168.1.1"], &[], blocked("'192.168.1.1'"))]
#[case::resolver_answers_mapped_ipv4(
    "https://example.com/path", false, &["::ffff:10.0.0.1", "10.0.0.1", "10.0.0.2"], &[],
    blocked("'10.0.0.1', '10.0.0.2'"),
)]
#[case::resolver_answers_nothing("https://example.com/path", false, &[], &[], refused("DNS resolution returned no addresses for example.com"))]
#[case::trust_proxy_without_proxy(
    "https://example.com/path", false, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "true"), ("HTTP_PROXY", "http://proxy.internal:3128"), ("HTTPS_PROXY", "")],
    refused(NO_PROXY_CONFIGURED),
)]
#[case::trust_proxy_keeps_scheme_check(
    "http://example.com/path", false, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "true"), ("HTTPS_PROXY", "http://proxy.internal:3128")],
    refused("URL must use HTTPS, got: http"),
)]
#[case::trust_proxy_keeps_path_check(
    "https://example.com/", true, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "true"), ("HTTPS_PROXY", "http://proxy.internal:3128")],
    refused("URL must have a non-root path"),
)]
#[case::trust_proxy_not_a_bool(
    "https://example.com/path", false, &[], &[("FASTMCP_SSRF_TRUST_PROXY", " true")],
    refused(r#"Invalid FASTMCP_SSRF_TRUST_PROXY value " true": use true or false"#),
)]
#[case::proxy_url_does_not_parse(
    "https://example.com/path", false, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "1"), ("HTTPS_PROXY", "http://user:secret@[::1")],
    refused("Invalid proxy URL in HTTPS_PROXY: it must be an http or https URL"),
)]
#[case::proxy_url_has_no_scheme(
    "https://example.com/path", false, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "1"), ("ALL_PROXY", "proxy.internal:3128")],
    refused("Invalid proxy URL in ALL_PROXY: it must be an http or https URL"),
)]
#[case::socks_proxy(
    "https://example.com/path", false, &[],
    &[("FASTMCP_SSRF_TRUST_PROXY", "1"), ("all_proxy", "socks5://proxy.internal:1080")],
    refused("Invalid proxy URL in all_proxy: it must be an http or https URL"),
)]
#[case::trust_proxy_false(
    "https://example.com/path", false, &["10.0.0.1"],
    &[("FASTMCP_SSRF_TRUST_PROXY", "false"), ("HTTPS_PROXY", "http://proxy.internal:3128")],
    blocked("'10.0.0.1'"),
)]
#[case::trust_proxy_off(
    "https://example.com/path", false, &["10.0.0.1"],
    &[("FASTMCP_SSRF_TRUST_PROXY", "Off"), ("HTTPS_PROXY", "http://proxy.internal:3128")],
    blocked("'10.0.0.1'"),
)]
#[tokio::test]
async fn unsafe_urls_are_refused(
    #[case] url: &str,
    #[case] require_path: bool,
    #[case] answers: &[&str],
    #[case] vars: &[(&str, &str)],
    #[case] expected: Error,
) {
    let hooks = Hooks {
        lookup: Some(lookup_to(answers)),
        env: Some(env(vars)),
        ..Hooks::default()
    };
    let result = fetcher(hooks).require_path(require_path).fetch(url).await;
    assert_eq!(result, Err(expected));
}

#[tokio::test]
async fn a_failed_lookup_is_refused() {
    let lookup: super::Lookup =
        Arc::new(|_, _| Box::pin(async { Err(io::Error::other("no such host")) }));
    let hooks = Hooks {
        lookup: Some(lookup),
        env: Some(env(&[])),
        ..Hooks::default()
    };
    let result = fetcher(hooks).fetch("https://example.com/path").await;
    let expected = refused("DNS resolution failed for example.com: no such host");
    assert_eq!(result, Err(expected));
}

/// The system resolver answers localhost with loopback addresses, or fails,
/// and the fetch is refused either way.
#[tokio::test]
async fn localhost_is_refused_with_the_system_resolver() {
    let result = Fetcher::new().fetch("https://localhost/path").await;
    assert!(matches!(result, Err(Error::Unsafe(_))), "{result:?}");
}

/// Hooks hold closures and test certificates, which say nothing useful in
/// a log line, so a fetcher's debug output names its limits only.
#[test]
fn debug_output_leaves_out_the_hooks() {
    let text = format!("{:?}", fetcher(Hooks::default()).max_size(7));
    assert!(
        text.contains("max_size: 7") && text.contains("hooks: Hooks { .. }"),
        "{text}"
    );
}

#[rstest]
#[case("", false)]
#[case("0", false)]
#[case("off", false)]
#[case("f", false)]
#[case("false", false)]
#[case("n", false)]
#[case("no", false)]
#[case("FALSE", false)]
#[case("1", true)]
#[case("on", true)]
#[case("t", true)]
#[case("true", true)]
#[case("y", true)]
#[case("yes", true)]
#[case("Yes", true)]
fn trust_proxy_reads_bools_as_pydantic_does(#[case] value: &str, #[case] expected: bool) {
    let hooks = Hooks {
        env: Some(env(&[("FASTMCP_SSRF_TRUST_PROXY", value)])),
        ..Hooks::default()
    };
    assert_eq!(fetcher(hooks).trust_proxy(), Ok(expected));
}

/// A fetcher that resolves every host to `server`, allows every address,
/// and trusts the server's certificate, and the base URL that reaches the
/// server through example.com.
fn relaxed(server: &TlsServer) -> (Fetcher, String) {
    let hooks = Hooks {
        lookup: Some(lookup_to(&["127.0.0.1"])),
        allow: Some(Arc::new(|_| true)),
        roots: vec![server.cert.clone()],
        env: Some(env(&[])),
    };
    (
        fetcher(hooks),
        format!("https://example.com:{}", server.addr.port()),
    )
}

#[tokio::test]
async fn a_fetch_returns_the_body_and_pins_the_host() {
    let mut server = tls_server(|_| response("200 OK", &[], r#"{"keys":[]}"#)).await;
    let (fetcher, base) = relaxed(&server);
    let with_user = base.replace("https://", "https://user:secret@");
    let body = fetcher
        .fetch(&format!("{with_user}/jwks.json?kid=1#frag"))
        .await;
    assert_eq!(body, Ok(br#"{"keys":[]}"#.to_vec()));
    let seen = server.seen.recv().await.unwrap();
    assert_eq!(seen.sni.as_deref(), Some("example.com"));
    let host = base.trim_start_matches("https://");
    assert!(
        seen.head.starts_with("GET /jwks.json?kid=1 HTTP/1.1\r\n"),
        "{}",
        seen.head
    );
    assert!(
        seen.head.contains(&format!("host: {host}\r\n")),
        "{}",
        seen.head
    );
    assert!(
        !seen.head.to_ascii_lowercase().contains("authorization"),
        "{}",
        seen.head
    );
}

#[tokio::test]
async fn an_ip_literal_url_connects_to_its_address() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (fetcher, _) = relaxed(&server);
    let url = format!("https://127.0.0.1:{}/doc", server.addr.port());
    assert_eq!(fetcher.fetch(&url).await, Ok(b"ok".to_vec()));
}

#[tokio::test]
async fn a_body_at_the_cap_is_returned() {
    let server = tls_server(|_| response("200 OK", &[], &"x".repeat(100))).await;
    let (fetcher, base) = relaxed(&server);
    let body = fetcher.max_size(100).fetch(&format!("{base}/doc")).await;
    assert_eq!(body.map(|body| body.len()), Ok(100));
}

#[tokio::test]
async fn fetch_response_sends_headers_and_accepts_listed_statuses() {
    let mut server = tls_server(|head| {
        if head.contains("if-none-match: \"v1\"") {
            response("304 Not Modified", &["ETag: \"v1\""], "")
        } else {
            response("200 OK", &[], "doc")
        }
    })
    .await;
    let (fetcher, base) = relaxed(&server);
    let mut headers = HeaderMap::new();
    headers.insert(header::IF_NONE_MATCH, HeaderValue::from_static("\"v1\""));
    headers.insert(header::HOST, HeaderValue::from_static("evil.example"));
    let url = format!("{base}/doc");
    let response = fetcher
        .fetch_response(&url, &headers, &[200, 304])
        .await
        .unwrap();
    assert_eq!((response.status, response.body.len()), (304, 0));
    assert_eq!(response.headers.get(header::ETAG).unwrap(), "\"v1\"");
    let seen = server.seen.recv().await.unwrap();
    assert!(!seen.head.contains("evil.example"), "{}", seen.head);
}

#[rstest]
#[case::status_not_listed(
    response("304 Not Modified", &[], ""),
    "HTTP 304 fetching {url}",
)]
#[case::not_found(
    response("404 Not Found", &["Content-Length: 9"], "not found"),
    "HTTP 404 fetching {url}",
)]
#[case::redirect_not_followed(
    response("302 Found", &["Location: /target", "Content-Length: 0"], ""),
    "HTTP 302 fetching {url}",
)]
#[case::content_length_over_the_cap(
    response("200 OK", &["Content-Length: 9000"], &"x".repeat(9000)),
    "Response too large: 9000 bytes (max 5120)",
)]
#[case::chunked_body_over_the_cap(
    response("200 OK", &["Transfer-Encoding: chunked"], &chunked(6, 1024)),
    "Response too large: exceeded 5120 bytes",
)]
#[tokio::test]
async fn failed_fetches_are_reported(#[case] answer: Option<Vec<u8>>, #[case] expected: &str) {
    let mut server = tls_server(move |_| answer.clone()).await;
    let (fetcher, base) = relaxed(&server);
    let url = format!("{base}/start");
    let result = fetcher.fetch(&url).await;
    assert_eq!(result, Err(Error::Fetch(expected.replace("{url}", &url))));
    server.seen.recv().await.unwrap();
    assert!(
        server.seen.try_recv().is_err(),
        "the fetch sent a second request"
    );
}

#[rstest]
#[case::a_huge_header(vec![format!("X-Pad: {}", "a".repeat(1 << 20))])]
#[case::too_many_headers((0..200).map(|i| format!("X-Pad-{i}: a")).collect())]
#[tokio::test]
async fn an_oversized_response_head_is_an_error(#[case] headers: Vec<String>) {
    let server = tls_server(move |_| {
        let headers: Vec<&str> = headers.iter().map(String::as_str).collect();
        response("200 OK", &headers, "ok")
    })
    .await;
    let (fetcher, base) = relaxed(&server);
    let result = fetcher.fetch(&format!("{base}/doc")).await;
    assert!(matches!(result, Err(Error::Fetch(_))), "{result:?}");
}

/// The server promises 100 bytes, sends 10, and hangs up.
#[tokio::test]
async fn a_body_cut_short_is_an_error() {
    let server = tls_server(|_| response("200 OK", &["Content-Length: 100"], "0123456789")).await;
    let (fetcher, base) = relaxed(&server);
    let url = format!("{base}/doc");
    let Err(Error::Fetch(message)) = fetcher.fetch(&url).await else {
        panic!("the fetch did not fail");
    };
    assert!(
        message.starts_with(&format!("Error fetching {url}: ")),
        "{message}"
    );
}

/// A certificate that no root vouches for fails the fetch.
#[tokio::test]
async fn an_untrusted_certificate_is_an_error() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (mut fetcher, base) = relaxed(&server);
    fetcher.hooks.roots.clear();
    let url = format!("{base}/doc");
    let Err(Error::Fetch(message)) = fetcher.fetch(&url).await else {
        panic!("the fetch did not fail");
    };
    assert!(
        message.starts_with(&format!("Error fetching {url}: ")),
        "{message}"
    );
}

/// The server accepts the connection and never answers, so the fetch can
/// only end at its timeout.
#[tokio::test]
async fn a_silent_server_times_out() {
    let addr = silent_listener(false).await;
    let hooks = Hooks {
        lookup: Some(lookup_to(&["127.0.0.1"])),
        allow: Some(Arc::new(|_| true)),
        env: Some(env(&[])),
        ..Hooks::default()
    };
    let url = format!("https://example.com:{}/slow", addr.port());
    let fetcher = fetcher(hooks).timeout(Duration::from_millis(100));
    let result = fetcher.fetch(&url).await;
    assert_eq!(result, Err(Error::Fetch(format!("Timeout fetching {url}"))));
}

#[tokio::test(start_paused = true)]
async fn a_lookup_that_never_answers_stops_at_the_overall_timeout() {
    let lookup: super::Lookup = Arc::new(|_, _| Box::pin(std::future::pending()));
    let hooks = Hooks {
        lookup: Some(lookup),
        env: Some(env(&[])),
        ..Hooks::default()
    };
    let url = "https://slow-dns.example.com/path";
    let fetcher = fetcher(hooks).overall_timeout(Duration::from_secs(5));
    let result = fetcher.fetch(url).await;
    assert_eq!(
        result,
        Err(Error::Fetch(format!("Overall timeout exceeded: {url}")))
    );
}

/// The lookup answers `::1` first, where nothing listens at the server's
/// port, so the connection falls back to 127.0.0.1.
#[tokio::test]
async fn a_fetch_falls_back_to_the_next_address() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (mut fetcher, base) = relaxed(&server);
    fetcher.hooks.lookup = Some(lookup_to(&["::1", "127.0.0.1"]));
    assert_eq!(
        fetcher.fetch(&format!("{base}/doc")).await,
        Ok(b"ok".to_vec())
    );
}

#[tokio::test]
async fn the_last_connection_error_is_reported() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (mut fetcher, base) = relaxed(&server);
    fetcher.hooks.lookup = Some(lookup_to(&["::1"]));
    let url = format!("{base}/doc");
    let Err(Error::Fetch(message)) = fetcher.fetch(&url).await else {
        panic!("the fetch did not fail");
    };
    assert!(
        message.starts_with(&format!("Error fetching {url}: ")),
        "{message}"
    );
}

/// A host whose second DNS answer is private, as in DNS rebinding.  The
/// connection uses the first, checked answer, and the lookup runs once.
#[tokio::test]
async fn a_second_dns_answer_is_never_used() {
    let mut server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (mut fetcher, base) = relaxed(&server);
    let calls = Arc::new(AtomicUsize::new(0));
    let counted = calls.clone();
    fetcher.hooks.lookup = Some(Arc::new(move |_, _| {
        let first = counted.fetch_add(1, Ordering::SeqCst) == 0;
        let ip = if first {
            IpAddr::V4(Ipv4Addr::LOCALHOST)
        } else {
            IpAddr::V4(Ipv4Addr::new(10, 0, 0, 1))
        };
        Box::pin(async move { Ok(vec![ip]) })
    }));
    fetcher.hooks.allow = Some(Arc::new(|ip| ip == IpAddr::V4(Ipv4Addr::LOCALHOST)));
    assert_eq!(
        fetcher.fetch(&format!("{base}/doc")).await,
        Ok(b"ok".to_vec())
    );
    assert_eq!(calls.load(Ordering::SeqCst), 1);
    assert!(server.seen.recv().await.is_some());
}

/// The address check runs again as the client connects, so an address
/// refused by then is never dialed.
#[tokio::test]
async fn addresses_are_checked_again_at_connect_time() {
    let mut server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (mut fetcher, base) = relaxed(&server);
    let checks = Arc::new(AtomicUsize::new(0));
    let counted = checks.clone();
    fetcher.hooks.allow = Some(Arc::new(move |_| {
        counted.fetch_add(1, Ordering::SeqCst) == 0
    }));
    let result = fetcher.fetch(&format!("{base}/doc")).await;
    assert_eq!(
        result,
        Err(refused("Dialed address is not allowed: 127.0.0.1"))
    );
    assert!(server.seen.try_recv().is_err(), "the server was reached");
}

/// A proxy-trust fetcher with `vars` as its environment.  Its lookup counts
/// its calls, and its address check is the real one, which would refuse the
/// loopback proxy and backend if it ran.
fn proxied(server: &TlsServer, vars: &[(&str, &str)]) -> (Fetcher, String, Arc<AtomicUsize>) {
    let (mut fetcher, base) = relaxed(server);
    let lookups = Arc::new(AtomicUsize::new(0));
    let counted = lookups.clone();
    fetcher.hooks.lookup = Some(Arc::new(move |_, _| {
        counted.fetch_add(1, Ordering::SeqCst);
        Box::pin(async { Ok(vec![IpAddr::V6(Ipv6Addr::LOCALHOST)]) })
    }));
    fetcher.hooks.allow = None;
    fetcher.hooks.env = Some(env(vars));
    (fetcher, base, lookups)
}

#[rstest]
#[case::https_proxy("true", &["HTTPS_PROXY"])]
#[case::lower_case_https_proxy("1", &["https_proxy"])]
#[case::all_proxy("yes", &["ALL_PROXY"])]
#[case::lower_case_all_proxy("On", &["all_proxy"])]
#[case::https_proxy_before_all_proxy("Y", &["HTTPS_PROXY", "ALL_PROXY"])]
#[tokio::test]
async fn proxy_trust_goes_through_the_proxy(#[case] trust: &str, #[case] names: &[&str]) {
    let mut server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let (proxy, mut targets) = connect_proxy(server.addr).await;
    let proxy = format!("http://{proxy}");
    let mut vars = vec![("FASTMCP_SSRF_TRUST_PROXY", trust), ("NO_PROXY", "*")];
    vars.push((names[0], proxy.as_str()));
    vars.extend(names[1..].iter().map(|name| (*name, "not a proxy")));
    let (fetcher, base, lookups) = proxied(&server, &vars);
    assert_eq!(
        fetcher.fetch(&format!("{base}/doc")).await,
        Ok(b"ok".to_vec())
    );
    let host = base.trim_start_matches("https://");
    assert_eq!(targets.recv().await.unwrap(), host);
    assert_eq!(
        server.seen.recv().await.unwrap().sni.as_deref(),
        Some("example.com")
    );
    assert_eq!(lookups.load(Ordering::SeqCst), 0);
}

#[tokio::test]
async fn proxy_trust_keeps_the_response_checks() {
    let server = tls_server(|_| response("404 Not Found", &["Content-Length: 0"], "")).await;
    let (proxy, _targets) = connect_proxy(server.addr).await;
    let proxy = format!("http://{proxy}");
    let vars = [
        ("FASTMCP_SSRF_TRUST_PROXY", "true"),
        ("HTTPS_PROXY", proxy.as_str()),
    ];
    let (fetcher, base, _) = proxied(&server, &vars);
    let url = format!("{base}/doc");
    let result = fetcher.fetch(&url).await;
    assert_eq!(
        result,
        Err(Error::Fetch(format!("HTTP 404 fetching {url}")))
    );
}

#[tokio::test]
async fn a_proxy_that_hangs_up_is_an_error() {
    let server = tls_server(|_| response("200 OK", &[], "ok")).await;
    let proxy = format!("http://{}", silent_listener(true).await);
    let vars = [
        ("FASTMCP_SSRF_TRUST_PROXY", "true"),
        ("HTTPS_PROXY", proxy.as_str()),
    ];
    let (fetcher, base, _) = proxied(&server, &vars);
    let url = format!("{base}/doc");
    let Err(Error::Fetch(message)) = fetcher.fetch(&url).await else {
        panic!("the fetch did not fail");
    };
    assert!(
        message.starts_with(&format!("Error fetching {url}: ")),
        "{message}"
    );
}
