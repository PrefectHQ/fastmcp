//! What a client sees when its body is too large or the provider fails:
//! a 413, or a 500 that never repeats the provider's error.

use axum::{
    body::{Body, Bytes},
    http::{Request, StatusCode},
};
use rstest::rstest;

use crate::support::{
    Behavior, FAILURE, VERIFIER, direct_code, direct_tokens, exchange, post, public_client,
    register, routes_of, send, server,
};

/// One byte over the 4 MiB limit.
const TOO_LARGE: usize = 4 * 1024 * 1024 + 1;

/// A body of [`TOO_LARGE`] bytes with its length declared.
fn declared(path: &str) -> Request<Body> {
    Request::post(path)
        .header("content-type", "application/x-www-form-urlencoded")
        .header("content-length", TOO_LARGE.to_string())
        .body(Body::from(vec![b'a'; TOO_LARGE]))
        .unwrap()
}

/// A body of [`TOO_LARGE`] bytes in 1 KiB chunks, without a length.
fn streamed(path: &str) -> Request<Body> {
    let chunks =
        (0..=TOO_LARGE / 1024).map(|_| Ok::<_, std::io::Error>(Bytes::from(vec![b'a'; 1024])));
    Request::post(path)
        .header("content-type", "application/x-www-form-urlencoded")
        .body(Body::from_stream(futures::stream::iter(chunks)))
        .unwrap()
}

#[rstest]
#[tokio::test]
async fn a_body_over_four_mebibytes_is_too_large(
    #[values("/token", "/register", "/revoke", "/authorize")] path: &str,
    #[values(declared, streamed)] request: fn(&str) -> Request<Body>,
) {
    let router = routes_of(&server(Behavior::Normal));
    let answer = send(&router, request(path)).await;
    assert_eq!(answer.status, StatusCode::PAYLOAD_TOO_LARGE);
    assert_eq!(answer.body, "Request body too large");
}

#[tokio::test]
async fn a_body_at_the_limit_is_read() {
    let router = routes_of(&server(Behavior::Normal));
    let body = format!("client_id=nobody&pad={}", "a".repeat(4 * 1024 * 1024 - 21));
    let answer = send(&router, post("/token", &body, &[])).await;
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
}

/// The code and refresh token come from the provider directly, since the
/// fixture fails the calls that would issue them through the endpoints.
#[rstest]
#[case::client("get_client", false)]
#[case::code("load_authorization_code", false)]
#[case::exchange("exchange_authorization_code", false)]
#[case::refresh("load_refresh_token", true)]
#[case::rotation("exchange_refresh_token", true)]
#[tokio::test]
async fn a_provider_failure_at_the_token_endpoint_is_a_500_without_its_text(
    #[case] method: &'static str,
    #[case] refresh: bool,
) {
    let server = server(Behavior::Fail(method));
    register(&server, vec![public_client("c")]).await;
    let code = direct_code(&server, "c").await;
    let token = direct_tokens(&server, "c").await.refresh_token.unwrap();
    let forms = [
        exchange("c", &code, VERIFIER),
        format!("grant_type=refresh_token&client_id=c&refresh_token={token}"),
    ];
    let answer = send(
        &routes_of(&server),
        post("/token", &forms[usize::from(refresh)], &[]),
    )
    .await;
    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(answer.header("content-type"), "text/plain; charset=utf-8");
    assert_eq!(answer.body, "Internal Server Error");
    assert!(!answer.body.contains(FAILURE));
}
