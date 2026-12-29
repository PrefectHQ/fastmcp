//! HTTP behavior shared by the endpoints: methods, CORS, multipart forms,
//! and odd input, which every endpoint answers with a 4xx, never a panic.

use std::fmt::Write as _;

use axum::{
    body::Body,
    http::{Request, StatusCode},
};
use rstest::rstest;

use crate::support::{
    Behavior, VERIFIER, code, exchange, get, post, public_client, register, routes_of, send, server,
};

async fn router() -> axum::Router {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    routes_of(&server)
}

#[rstest]
#[case::metadata_post(
    "POST",
    "/.well-known/oauth-authorization-server",
    "GET, HEAD, OPTIONS"
)]
#[case::authorize_put("PUT", "/authorize", "GET, HEAD, POST")]
#[case::token_get("GET", "/token", "OPTIONS, POST")]
#[case::register_delete("DELETE", "/register", "OPTIONS, POST")]
#[case::revoke_get("GET", "/revoke", "OPTIONS, POST")]
#[tokio::test]
async fn a_method_the_route_does_not_take_is_405(
    #[case] method: &str,
    #[case] path: &str,
    #[case] allow: &str,
) {
    let request = Request::builder()
        .method(method)
        .uri(path)
        .body(Body::empty())
        .unwrap();
    let answer = send(&router().await, request).await;
    assert_eq!(answer.status, StatusCode::METHOD_NOT_ALLOWED);
    assert_eq!(answer.header("allow"), allow);
    assert_eq!(answer.body, "Method Not Allowed");
}

fn preflight(path: &str, method: &str, headers: &[(&str, &str)]) -> Request<Body> {
    let mut request = Request::options(path)
        .header("origin", "https://app.example")
        .header("access-control-request-method", method);
    for (name, value) in headers {
        request = request.header(*name, *value);
    }
    request.body(Body::empty()).unwrap()
}

#[rstest]
#[case::token("/token", "POST", &[], 200, "OK")]
#[case::register_with_headers(
    "/register",
    "POST",
    &[("access-control-request-headers", "Content-Type, MCP-Protocol-Version")],
    200,
    "OK"
)]
#[case::metadata("/.well-known/oauth-authorization-server", "GET", &[], 200, "OK")]
#[case::wrong_method("/revoke", "DELETE", &[], 400, "Disallowed CORS method")]
#[case::wrong_header(
    "/token",
    "POST",
    &[("access-control-request-headers", "authorization")],
    400,
    "Disallowed CORS headers"
)]
#[case::private_network(
    "/token",
    "PUT",
    &[("access-control-request-private-network", "true")],
    400,
    "Disallowed CORS method, private-network"
)]
#[tokio::test]
async fn a_preflight_is_answered_by_the_policy(
    #[case] path: &str,
    #[case] method: &str,
    #[case] headers: &[(&str, &str)],
    #[case] status: u16,
    #[case] body: &str,
) {
    let answer = send(&router().await, preflight(path, method, headers)).await;
    assert_eq!(answer.status.as_u16(), status);
    assert_eq!(answer.body, body);
    assert_eq!(answer.header("access-control-allow-origin"), "*");
    assert_eq!(answer.header("access-control-max-age"), "600");
}

#[rstest]
#[case::token("/token")]
#[case::revoke("/revoke")]
#[tokio::test]
async fn an_options_request_that_is_not_a_preflight_reaches_the_endpoint(#[case] path: &str) {
    let request = Request::options(path).body(Body::empty()).unwrap();
    let answer = send(&router().await, request).await;
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn a_cross_origin_answer_allows_any_origin() {
    let request = Request::post("/token")
        .header("origin", "https://app.example")
        .body(Body::empty())
        .unwrap();
    let answer = send(&router().await, request).await;
    assert_eq!(answer.header("access-control-allow-origin"), "*");
}

#[tokio::test]
async fn the_metadata_is_cached_for_an_hour() {
    let answer = send(
        &router().await,
        get("/.well-known/oauth-authorization-server"),
    )
    .await;
    assert_eq!(answer.status, StatusCode::OK);
    assert_eq!(answer.header("cache-control"), "public, max-age=3600");
    assert_eq!(answer.header("content-type"), "application/json");
}

/// A multipart body with `boundary` and `parts`, each a name, an optional
/// file name, and a value.
fn multipart(boundary: &str, parts: &[(&str, Option<&str>, &str)]) -> Request<Body> {
    let mut body = String::new();
    for (name, filename, value) in parts {
        let filename = filename.map_or_else(String::new, |f| format!("; filename=\"{f}\""));
        let _ = write!(
            body,
            "--{boundary}\r\nContent-Disposition: form-data; name=\"{name}\"{filename}\r\n\r\n{value}\r\n"
        );
    }
    let _ = write!(body, "--{boundary}--\r\n");
    Request::post("/token")
        .header(
            "content-type",
            format!("multipart/form-data; boundary=\"{boundary}\""),
        )
        .body(Body::from(body))
        .unwrap()
}

#[tokio::test]
async fn a_multipart_token_request_is_read() {
    let router = router().await;
    let code = code(&router, "c", "").await;
    let form = exchange("c", &code, VERIFIER);
    let pairs: Vec<(String, String)> = url::form_urlencoded::parse(form.as_bytes())
        .into_owned()
        .collect();
    let parts: Vec<(&str, Option<&str>, &str)> = pairs
        .iter()
        .map(|(k, v)| (k.as_str(), None, v.as_str()))
        .collect();
    let answer = send(&router, multipart("xyz", &parts)).await;
    assert_eq!(answer.status, StatusCode::OK);
}

#[tokio::test]
async fn a_file_is_not_a_text_field() {
    let parts = [
        ("grant_type", None, "authorization_code"),
        ("client_id", None, "c"),
        ("code", Some("a"), "x"),
        ("redirect_uri", Some("b"), "x"),
        ("client_secret", Some("c"), "x"),
        ("code_verifier", None, "x"),
    ];
    let answer = send(&router().await, multipart("xyz", &parts)).await;
    let expected = "authorization_code.code: Input should be a valid string\nauthorization_code.redirect_uri: URL input should be a string or URL\nauthorization_code.client_secret: Input should be a valid string";
    assert_eq!(
        answer.error(),
        ("invalid_request".to_owned(), expected.to_owned())
    );
}

#[tokio::test]
async fn a_file_is_not_a_grant_type() {
    let parts = [
        ("client_id", None, "c"),
        ("grant_type", Some("g.txt"), "refresh_token"),
    ];
    let answer = send(&router().await, multipart("xyz", &parts)).await;
    let expected = ": Unable to extract tag using discriminator 'grant_type'";
    assert_eq!(
        answer.error(),
        ("invalid_request".to_owned(), expected.to_owned())
    );
}

/// A request to `path` with `content_type` and `body`.
fn raw(path: &str, content_type: &str, body: &'static [u8]) -> Request<Body> {
    Request::post(path)
        .header("content-type", content_type)
        .body(Body::from(body))
        .unwrap()
}

const FORM: &str = "application/x-www-form-urlencoded";

#[rstest]
#[case::multipart_without_boundary(
    raw("/token", "multipart/form-data", b""),
    "Missing boundary in multipart."
)]
#[case::multipart_with_empty_boundary(
    raw("/revoke", "multipart/form-data; boundary=", b""),
    "Missing boundary in multipart."
)]
#[case::multipart_without_delimiter(
    raw("/token", "multipart/form-data; boundary=b", b"junk"),
    "Invalid multipart data."
)]
#[case::multipart_without_end(
    raw(
        "/token",
        "multipart/form-data; boundary=b",
        b"--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nx"
    ),
    "Invalid multipart data."
)]
#[case::multipart_without_blank_line(
    raw(
        "/token",
        "multipart/form-data; boundary=b",
        b"--b\r\nContent-Disposition: form-data; name=\"a\"\r\n--b--"
    ),
    "Invalid multipart data."
)]
#[case::multipart_without_disposition(
    raw(
        "/token",
        "multipart/form-data; boundary=b",
        b"--b\r\nX: y\r\n\r\nx\r\n--b--"
    ),
    "Invalid multipart data."
)]
#[case::multipart_without_name(
    raw(
        "/token",
        "multipart/form-data; boundary=b",
        b"--b\r\nContent-Disposition: form-data\r\n\r\nx\r\n--b--"
    ),
    "Invalid multipart data."
)]
#[case::multipart_after_delimiter(
    raw("/token", "multipart/form-data; boundary=b", b"--bjunk"),
    "Invalid multipart data."
)]
#[tokio::test]
async fn an_unreadable_multipart_body_is_400(#[case] request: Request<Body>, #[case] text: &str) {
    let answer = send(&router().await, request).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(answer.body, text);
}

#[rstest]
#[case::empty(post("/token", "", &[]))]
#[case::bad_percent_encoding(post("/token", "client_id=%ZZ&grant_type=%", &[]))]
#[case::not_utf8(raw("/token", FORM, b"client_id=\xff\xfe&grant_type=\xc3"))]
#[case::json_to_token(raw("/token", "application/json", b"{\"client_id\":\"c\"}"))]
#[case::no_content_type(Request::post("/token").body(Body::from("client_id=c")).unwrap())]
#[case::repeated_keys(post("/token", &"client_id=c&".repeat(10_000), &[]))]
#[case::nul_bytes(post("/token", "client_id=c%00&grant_type=authorization_code%00", &[]))]
#[case::basic_empty(post("/token", "client_id=c", &[("authorization", "Basic ")]))]
#[case::authorization_not_ascii(raw_header("/token", b"Basic \xff\xfe"))]
#[case::bad_hint(post("/revoke", "client_id=c&client_secret=&token=t&token_type_hint=%FF", &[]))]
#[case::revoke_nothing(post("/revoke", "", &[]))]
#[case::authorize_nothing(get("/authorize"))]
#[case::authorize_nul(get("/authorize?client_id=%00&redirect_uri=%00&response_type=%00"))]
#[case::authorize_bad_percent(get(
    "/authorize?client_id=c&redirect_uri=%E0%A4%A&response_type=code&code_challenge=x"
))]
#[case::authorize_unicode_redirect(get(
    "/authorize?client_id=c&redirect_uri=http%3A%2F%2F%E2%98%83%2F&response_type=code&code_challenge=x"
))]
#[case::authorize_bracket_host(get(
    "/authorize?client_id=c&redirect_uri=http%3A%2F%2F%5B%3A%3A1&response_type=code&code_challenge=x"
))]
#[case::authorize_long_state(get(&format!("/authorize?client_id=nobody&state={}", "s".repeat(10_000))))]
#[case::register_empty(raw("/register", "application/json", b""))]
#[case::register_deep(raw("/register", "application/json", DEEP))]
#[case::register_huge_number(raw(
    "/register",
    "application/json",
    b"{\"redirect_uris\":[\"http://l/\"],\"scope\":1e999999}"
))]
#[case::register_bad_url(raw(
    "/register",
    "application/json",
    b"{\"redirect_uris\":[\"http://[::1\"]}"
))]
#[case::register_not_utf8(raw("/register", "application/json", b"{\"redirect_uris\":[\"\xff\"]}"))]
#[tokio::test]
async fn odd_input_is_a_4xx(#[case] request: Request<Body>) {
    let answer = send(&router().await, request).await;
    assert!(answer.status.is_client_error(), "{}", answer.status);
}

const DEEP: &[u8] = b"[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[[";

/// A token request whose `Authorization` header is `value`.
fn raw_header(path: &str, value: &'static [u8]) -> Request<Body> {
    Request::post(path)
        .header("content-type", FORM)
        .header(
            "authorization",
            http::HeaderValue::from_bytes(value).unwrap(),
        )
        .body(Body::from(
            "client_id=c&grant_type=refresh_token&refresh_token=x",
        ))
        .unwrap()
}
