//! Replays what Python `FastMCP` 4.2.8 and the MCP SDK 2.3.0 decided about
//! URLs and redirect URIs, written by `interop/oauth_vectors.py` into
//! `tests/golden`, and expects this port to decide the same.  Each test
//! checks one list of records and names every record it disagrees with.

#![expect(
    clippy::unwrap_used,
    reason = "a vector file that does not load fails the test"
)]

use std::fmt::Debug;

use fastmcp_oauth::redirect::{
    DEFAULT_LOCALHOST_PATTERNS, InvalidParams, add_query_params, build_client_redirect,
    construct_redirect_uri, is_allowed_for_application_type, is_loopback_host,
    matches_allowed_pattern, matches_registered_redirect_uri, normalize_url,
    normalize_url_preserving_empty_path, validate_redirect_uri,
};
use rstest::rstest;
use serde::Deserialize;
use serde::de::DeserializeOwned;

fn golden<T: DeserializeOwned>(name: &str) -> T {
    let path = format!("{}/tests/golden/{name}", env!("CARGO_MANIFEST_DIR"));
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

/// The records whose answer differs from Python's, with this port's answer.
fn mismatches<C: Debug, A: PartialEq + Debug>(
    cases: &[C],
    expected: impl Fn(&C) -> A,
    actual: impl Fn(&C) -> A,
) -> Vec<String> {
    cases
        .iter()
        .map(|case| (case, expected(case), actual(case)))
        .filter(|(_, want, got)| want != got)
        .map(|(case, want, got)| format!("{case:?}: want {want:?}, got {got:?}"))
        .collect()
}

fn assert_none(list: &str, mismatches: &[String]) {
    assert!(
        mismatches.is_empty(),
        "{list}: {} mismatches\n{}",
        mismatches.len(),
        mismatches.join("\n")
    );
}

#[derive(Deserialize)]
struct Urls {
    cases: Vec<UrlCase>,
}

#[derive(Debug, Deserialize)]
struct UrlCase {
    input: String,
    url: Option<String>,
    url_preserving_empty_path: Option<String>,
    error: Option<String>,
}

#[test]
fn normalize_url_matches_anyurl() {
    let urls: Urls = golden("urls.json");
    let found = mismatches(
        &urls.cases,
        |c| c.url.clone().ok_or_else(|| c.error.clone()),
        |c| normalize_url(&c.input).map_err(Some),
    );
    assert_none("urls.json url", &found);
}

#[test]
fn normalize_url_preserving_empty_path_matches_anyurl() {
    let urls: Urls = golden("urls.json");
    let found = mismatches(
        &urls.cases,
        |c| {
            c.url_preserving_empty_path
                .clone()
                .ok_or_else(|| c.error.clone())
        },
        |c| normalize_url_preserving_empty_path(&c.input).map_err(Some),
    );
    assert_none("urls.json url_preserving_empty_path", &found);
}

#[derive(Deserialize)]
struct Redirects {
    matches_allowed_pattern: Vec<PatternCase>,
    validate_redirect_uri: Vec<ValidateCase>,
    application_type: Vec<ApplicationTypeCase>,
    is_loopback_host: Vec<LoopbackCase>,
    registered_loopback: Vec<RegisteredCase>,
    build_client_redirect: Vec<ClientRedirectCase>,
    construct_redirect_uri: Vec<ConstructCase>,
}

#[derive(Debug, Deserialize)]
struct PatternCase {
    uri: String,
    pattern: String,
    #[serde(rename = "match")]
    matches: bool,
}

#[derive(Debug, Deserialize)]
struct ValidateCase {
    uri: String,
    patterns: Option<Vec<String>>,
    valid: bool,
}

#[derive(Debug, Deserialize)]
struct ApplicationTypeCase {
    uri: String,
    application_type: Option<String>,
    allowed: bool,
}

#[derive(Debug, Deserialize)]
struct LoopbackCase {
    host: String,
    loopback: bool,
}

#[derive(Debug, Deserialize)]
struct RegisteredCase {
    requested: String,
    registered: String,
    #[serde(rename = "match")]
    matches: bool,
}

#[derive(Debug, Deserialize)]
struct ClientRedirectCase {
    url: String,
    params: Vec<(String, String)>,
    iss: String,
    result: String,
}

#[derive(Debug, Deserialize)]
struct ConstructCase {
    base: String,
    params: Vec<(String, String)>,
    result: String,
}

fn pairs(params: &[(String, String)]) -> Vec<(&str, &str)> {
    params
        .iter()
        .map(|(k, v)| (k.as_str(), v.as_str()))
        .collect()
}

#[test]
fn matches_allowed_pattern_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.matches_allowed_pattern,
        |c| c.matches,
        |c| matches_allowed_pattern(&c.uri, &c.pattern),
    );
    assert_none("matches_allowed_pattern", &found);
}

#[test]
fn validate_redirect_uri_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.validate_redirect_uri,
        |c| c.valid,
        |c| validate_redirect_uri(Some(&c.uri), c.patterns.as_deref()),
    );
    assert_none("validate_redirect_uri", &found);
}

#[test]
fn application_type_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.application_type,
        |c| c.allowed,
        |c| is_allowed_for_application_type(&c.uri, c.application_type.as_deref()),
    );
    assert_none("application_type", &found);
}

#[test]
fn is_loopback_host_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.is_loopback_host,
        |c| c.loopback,
        |c| is_loopback_host(&c.host),
    );
    assert_none("is_loopback_host", &found);
}

#[test]
fn registered_loopback_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.registered_loopback,
        |c| c.matches,
        |c| matches_registered_redirect_uri(&c.requested, std::slice::from_ref(&c.registered)),
    );
    assert_none("registered_loopback", &found);
}

#[test]
fn build_client_redirect_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.build_client_redirect,
        |c| Ok(c.result.clone()),
        |c| build_client_redirect(&c.url, &pairs(&c.params), &c.iss),
    );
    assert_none("build_client_redirect", &found);
}

#[test]
fn construct_redirect_uri_matches_python() {
    let vectors: Redirects = golden("redirect.json");
    let found = mismatches(
        &vectors.construct_redirect_uri,
        |c| c.result.clone(),
        |c| {
            let params: Vec<(&str, Option<&str>)> = c
                .params
                .iter()
                .map(|(k, v)| (k.as_str(), Some(v.as_str())))
                .collect();
            construct_redirect_uri(&c.base, &params)
        },
    );
    assert_none("construct_redirect_uri", &found);
}

// The cases below are outside the vector files: inputs the vectors do not
// reach, with the answer Python gives for each.

#[test]
fn validate_redirect_uri_allows_a_missing_uri() {
    assert!(validate_redirect_uri(None, Some(&[])));
}

#[rstest]
#[case::localhost_any_port("http://localhost:51353/callback", true)]
#[case::loopback_ip_any_port("http://127.0.0.1:8080/", true)]
#[case::other_host("http://example.com/callback", false)]
#[case::ipv6_loopback_not_listed("http://[::1]:8080/", false)]
fn default_localhost_patterns(#[case] uri: &str, #[case] allowed: bool) {
    let patterns = DEFAULT_LOCALHOST_PATTERNS.map(String::from);
    assert_eq!(validate_redirect_uri(Some(uri), Some(&patterns)), allowed);
}

#[rstest]
#[case::unsplittable_uri("http://[::1/cb", "http://*", false)]
#[case::unsplittable_pattern("http://localhost/cb", "http://[::1", false)]
#[case::unsafe_scheme("javascript://localhost/cb", "javascript://*", false)]
#[case::backslash_in_authority("http://localhost\\@evil.example/cb", "http://*", false)]
#[case::encoded_dot_segment("http://localhost/a/%2e%2e/b", "http://localhost/*", false)]
#[case::raw_dot_segment("myapp://h/a/../b", "myapp://h/*", false)]
#[case::scheme_differs("https://localhost/cb", "http://localhost:*", false)]
#[case::port_differs("https://app.example.com:8443/cb", "https://app.example.com/*", false)]
#[case::wildcard_port("https://app.example.com:8443/cb", "https://app.example.com:*/*", true)]
#[case::default_https_port("https://app.example.com:443/cb", "https://app.example.com/cb", true)]
#[case::bare_bracket_host("myapp://[x/cb", "myapp://[x/*", false)]
#[case::ipv6_host_without_port("http://[::1]/cb", "http://[::1]/*", true)]
#[case::ipv6_host_suffix("myapp://[::1]x/cb", "myapp://[::1]/*", false)]
#[case::empty_host_matches_empty("myapp:/cb", "myapp:/cb", true)]
#[case::empty_host_against_host("myapp:/cb", "myapp://h/cb", false)]
#[case::subdomain_wildcard_base("https://example.com/cb", "https://*.example.com/*", false)]
#[case::query_must_match("http://localhost/cb?a=1", "http://localhost/cb?a=2", false)]
#[case::fragment("http://localhost:3000/cb#x", "http://localhost:*", false)]
#[case::exact_root("https://client.example/", "https://client.example/", true)]
#[case::exact_root_other_path("https://client.example/x", "https://client.example/", false)]
#[case::path_class("https://client.example/cb1", "https://client.example/cb[0-9]", true)]
fn matches_allowed_pattern_edges(#[case] uri: &str, #[case] pattern: &str, #[case] want: bool) {
    assert_eq!(matches_allowed_pattern(uri, pattern), want);
}

#[rstest]
#[case::unsplittable("http://[::1/cb", None, false)]
#[case::backslash("http://localhost\\@evil.example/cb", None, false)]
#[case::unsafe_scheme("data:text/html,x", None, false)]
#[case::web_https("https://app.example.com/cb", Some("web"), true)]
#[case::web_loopback("https://127.0.0.2/cb", Some("web"), false)]
#[case::native_custom_scheme("com.example.app:/cb", Some("native"), true)]
#[case::native_http_remote("http://example.com/cb", None, false)]
#[case::native_http_no_host("http:/cb", None, false)]
fn application_type_edges(#[case] uri: &str, #[case] app: Option<&str>, #[case] want: bool) {
    assert_eq!(is_allowed_for_application_type(uri, app), want);
}

#[rstest]
#[case::bracketed_mapped("[::ffff:127.0.0.1]", true)]
#[case::scoped_ipv6("::1%eth0", true)]
#[case::bad_scope("::1%", false)]
#[case::bracket_only("[]", false)]
#[case::slash("127.0.0.1/8", false)]
#[case::mapped_remote("::ffff:8.8.8.8", false)]
#[case::other_ipv6("2001:db8::1", false)]
#[case::leading_zero("127.0.0.01", false)]
#[case::unicode_upper("APP.LOCALHOST", true)]
fn is_loopback_host_edges(#[case] host: &str, #[case] want: bool) {
    assert_eq!(is_loopback_host(host), want);
}

#[rstest]
#[case::no_registered("http://localhost/cb", &[], false)]
#[case::bad_requested("not a url", &["http://localhost/cb"], false)]
#[case::bad_registered("http://localhost/cb", &["not a url"], false)]
#[case::registered_userinfo("http://localhost:4000/cb", &["http://u@localhost:3000/cb"], false)]
#[case::normalized_equal("HTTP://LOCALHOST:80", &["http://localhost/"], true)]
#[case::second_registered("myapp://cb", &["myapp://other", "myapp://cb"], true)]
#[case::requested_password_only("http://:p@localhost:4000/cb", &["http://localhost:3000/cb"], false)]
#[case::loopback_empty_paths("myapp://localhost", &["myapp://localhost:3000"], true)]
fn matches_registered_edges(
    #[case] requested: &str,
    #[case] registered: &[&str],
    #[case] want: bool,
) {
    let registered: Vec<String> = registered.iter().map(ToString::to_string).collect();
    assert_eq!(
        matches_registered_redirect_uri(requested, &registered),
        want
    );
}

#[test]
fn build_client_redirect_refuses_iss_in_params() {
    let result = build_client_redirect("https://c.example/cb", &[("iss", "x")], "i");
    assert_eq!(result, Err(InvalidParams));
}

#[test]
fn invalid_params_explains_itself() {
    assert_eq!(
        InvalidParams.to_string(),
        "params must not include 'iss' -- pass it via the 'iss' keyword"
    );
}

#[rstest]
#[case::plain("https://c.example/cb", &[("a", "1 2")], "https://c.example/cb?a=1+2")]
#[case::keeps_query("https://c.example/cb?x", &[("a", "b")], "https://c.example/cb?x&a=b")]
#[case::empty_authority("myapp://", &[("a", "b")], "myapp://?a=b")]
#[case::path_like_authority("myapp:////x", &[("a", "b")], "myapp:////x?a=b")]
#[case::unsplittable_kept_lenient("http://[::1/cb", &[("a", "b")], "http://[::1/cb?a=b")]
fn add_query_params_appends(
    #[case] url: &str,
    #[case] params: &[(&str, &str)],
    #[case] want: &str,
) {
    assert_eq!(add_query_params(url, params), want);
}

#[test]
fn construct_redirect_uri_skips_missing_values() {
    let url = construct_redirect_uri("http://h/cb?x=1&y", &[("code", Some("c")), ("state", None)]);
    assert_eq!(url, "http://h/cb?x=1&code=c");
}

#[rstest]
fn no_function_panics(
    #[values(
        "",
        "[",
        "%",
        "%FF%FE%C3",
        "http://[",
        "http://[::1",
        "http://[fe80::1%eth0]:99999999999999999999/",
        "http://h:99999999999999999999999/",
        "myapp://[v1.x]/",
        "http://b\u{FC}cher.example/\u{E9}?\u{E9}#\u{E9}",
        "http://a\u{FF0F}b/",
        "\u{0}\t\n http://h/",
        "myapp://",
        "x:",
        ":",
        "//",
        "http://u:p@[::1]:*/[!-]*?",
        "[]-!*?"
    )]
    input: &str,
) {
    let patterns = vec![input.to_owned(), "http://localhost:*".to_owned()];
    let _ = normalize_url(input);
    let _ = normalize_url_preserving_empty_path(input);
    let _ = is_loopback_host(input);
    let _ = matches_allowed_pattern(input, input);
    let _ = validate_redirect_uri(Some(input), Some(&patterns));
    let _ = is_allowed_for_application_type(input, Some("web"));
    let _ = matches_registered_redirect_uri(input, &patterns);
    let _ = build_client_redirect(input, &[(input, input)], input);
    let _ = add_query_params(input, &[(input, input)]);
    let _ = construct_redirect_uri(input, &[(input, Some(input))]);
}
