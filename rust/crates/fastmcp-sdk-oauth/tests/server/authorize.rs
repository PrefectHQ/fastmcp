//! The authorization endpoint: PKCE is required, errors go back to the
//! client only at a redirect URI it registered, and the RFC 9207 and
//! unknown-client options.

use axum::{
    body::Body,
    http::{Request, StatusCode},
};
use rstest::rstest;

use crate::support::{
    Behavior, FAILURE, Fixture, REDIRECT, authorize_query, builder, get, post, public_client,
    register, routes_of, send, server,
};

async fn setup(behavior: Behavior) -> axum::Router {
    let server = server(behavior);
    register(&server, vec![public_client("c")]).await;
    routes_of(&server)
}

#[tokio::test]
async fn a_valid_request_sends_a_code_to_the_client() {
    let router = setup(Behavior::Normal).await;
    let answer = send(&router, get(&authorize_query("c", "&scope=read"))).await;
    assert_eq!(answer.status, StatusCode::FOUND);
    assert_eq!(answer.header("cache-control"), "no-store");
    assert!(answer.header("location").starts_with(REDIRECT));
    assert!(
        answer
            .location_param("code")
            .unwrap()
            .starts_with("test_auth_code_")
    );
    assert_eq!(answer.location_param("state").as_deref(), Some("s"));
    assert_eq!(
        answer.location_param("iss").as_deref(),
        Some("http://localhost:8000/")
    );
}

#[rstest]
#[case::another_server("https%3A%2F%2Felsewhere.example.com%2Fmcp")]
#[case::another_path("http%3A%2F%2Flocalhost%3A8000%2Fother")]
#[tokio::test]
async fn a_request_for_another_resource_goes_back_with_invalid_target(#[case] resource: &str) {
    let router = setup(Behavior::Normal).await;
    let query = authorize_query("c", &format!("&resource={resource}"));
    let answer = send(&router, get(&query)).await;
    assert_eq!(answer.status, StatusCode::FOUND);
    assert_eq!(
        answer.location_param("error").as_deref(),
        Some("invalid_target")
    );
}

#[tokio::test]
async fn a_post_reads_its_parameters_from_the_body() {
    let router = setup(Behavior::Normal).await;
    let query = authorize_query("c", "");
    let body = query.trim_start_matches("/authorize?");
    let answer = send(&router, post("/authorize", body, &[])).await;
    assert_eq!(answer.status, StatusCode::FOUND);
    assert!(answer.location_param("code").is_some());
}

/// Replaces `from` with `to` in the query of a valid request.
fn altered(from: &str, to: &str) -> String {
    authorize_query("c", "").replace(from, to)
}

#[rstest]
#[case::plain_challenge(
    altered("code_challenge_method=S256", "code_challenge_method=plain"),
    "invalid_request",
    "code_challenge_method: Input should be 'S256'"
)]
#[case::missing_challenge(
    altered("&code_challenge=", "&ignored="),
    "invalid_request",
    "code_challenge: Field required"
)]
#[case::missing_challenge_and_redirect_uri(
    altered("&code_challenge=", "&ignored=").replace("&redirect_uri=", "&unused="),
    "invalid_request",
    "code_challenge: Field required"
)]
#[case::token_response_type(
    altered("response_type=code", "response_type=token"),
    "unsupported_response_type",
    "response_type: Input should be 'code'"
)]
#[case::missing_response_type(
    altered("response_type=code", "ignored=code"),
    "invalid_request",
    "response_type: Field required"
)]
#[case::unregistered_scope(
    format!("{}&scope=admin", authorize_query("c", "")),
    "invalid_scope",
    "Client was not registered with scope admin"
)]
#[tokio::test]
async fn an_invalid_request_from_a_known_client_goes_back_to_it(
    #[case] uri: String,
    #[case] error: &str,
    #[case] description: &str,
) {
    let router = setup(Behavior::Normal).await;
    let answer = send(&router, get(&uri)).await;
    assert_eq!(answer.status, StatusCode::FOUND);
    assert!(answer.header("location").starts_with(REDIRECT));
    assert_eq!(answer.location_param("error").as_deref(), Some(error));
    assert_eq!(
        answer.location_param("error_description").as_deref(),
        Some(description)
    );
    assert_eq!(answer.location_param("state").as_deref(), Some("s"));
    assert_eq!(answer.location_param("code"), None);
}

#[rstest]
#[case::unknown_client(
    authorize_query("nobody", ""),
    "invalid_request",
    "Client ID 'nobody' not found"
)]
#[case::unregistered_redirect(
    altered("localhost%3A3000%2Fcallback", "evil.example%2Fcallback"),
    "invalid_request",
    "Redirect URI 'http://evil.example/callback' not registered for client"
)]
#[case::unparsable_redirect_with_another_error(
    altered("&code_challenge=", "&ignored=").replace("http%3A%2F%2F", "%3A%3A"),
    "invalid_request",
    "redirect_uri: Input should be a valid URL, relative URL without a base\ncode_challenge: Field required"
)]
#[case::no_client_id(
    altered("client_id=c", "ignored=c"),
    "invalid_request",
    "client_id: Field required"
)]
#[tokio::test]
async fn an_error_without_a_registered_redirect_is_shown_to_the_person(
    #[case] uri: String,
    #[case] error: &str,
    #[case] description: &str,
) {
    let router = setup(Behavior::Normal).await;
    let answer = send(&router, get(&uri)).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(answer.header("cache-control"), "no-store");
    assert_eq!(answer.header("location"), "");
    assert_eq!(answer.error(), (error.to_owned(), description.to_owned()));
    assert_eq!(answer.json()["state"], "s");
}

#[tokio::test]
async fn a_head_request_has_no_parameters() {
    let router = setup(Behavior::Normal).await;
    let request = Request::head(authorize_query("c", ""))
        .body(Body::empty())
        .unwrap();
    let answer = send(&router, request).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
}

#[tokio::test]
async fn an_unreadable_body_is_a_server_error() {
    let router = setup(Behavior::Normal).await;
    let request = Request::post("/authorize")
        .header("content-type", "multipart/form-data")
        .body(Body::from("x"))
        .unwrap();
    let answer = send(&router, request).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    let expected = (
        "server_error".to_owned(),
        "An unexpected error occurred".to_owned(),
    );
    assert_eq!(answer.error(), expected);
}

#[tokio::test]
async fn a_provider_refusal_goes_back_to_the_client() {
    let router = setup(Behavior::Refuse).await;
    let answer = send(&router, get(&authorize_query("c", ""))).await;
    assert_eq!(
        answer.location_param("error").as_deref(),
        Some("access_denied")
    );
    let description = answer.location_param("error_description");
    assert_eq!(description.as_deref(), Some("the owner said no"));
}

#[tokio::test]
async fn a_provider_failure_to_authorize_is_a_server_error_without_its_text() {
    let router = setup(Behavior::Fail("authorize")).await;
    let answer = send(&router, get(&authorize_query("c", ""))).await;
    assert_eq!(
        answer.location_param("error").as_deref(),
        Some("server_error")
    );
    let description = answer.location_param("error_description");
    assert_eq!(description.as_deref(), Some("An unexpected error occurred"));
    assert!(!answer.header("location").contains("5432"));
}

#[rstest]
#[case::valid_request(authorize_query("c", ""))]
#[case::invalid_request(altered("response_type=code", "response_type=token"))]
#[tokio::test]
async fn a_provider_failure_to_find_the_client_is_a_500(#[case] uri: String) {
    let router = setup(Behavior::Fail("get_client")).await;
    let answer = send(&router, get(&uri)).await;
    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(answer.body, "Internal Server Error");
    assert!(!answer.body.contains(FAILURE));
}

#[tokio::test]
async fn a_location_that_is_not_a_header_value_is_a_500() {
    let router = setup(Behavior::Location("http://localhost/\nx")).await;
    let answer = send(&router, get(&authorize_query("c", ""))).await;
    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
}

/// A router whose server adds `iss` to the redirects that answer the
/// client when `enabled`, over a fixture with `behavior`.
async fn with_iss(enabled: bool, behavior: Behavior) -> axum::Router {
    let server = builder(Fixture::new(behavior))
        .issuer_in_redirects(enabled)
        .build()
        .unwrap();
    register(&server, vec![public_client("c")]).await;
    routes_of(&server)
}

#[rstest]
#[case::code(
    true,
    Behavior::Normal,
    authorize_query("c", ""),
    Some("http://localhost:8000/")
)]
#[case::disabled(false, Behavior::Normal, authorize_query("c", ""), None)]
#[case::error(
    true,
    Behavior::Normal,
    altered("response_type=code", "response_type=token"),
    Some("http://localhost:8000/")
)]
#[case::login_page(
    true,
    Behavior::Location("https://login.example/?next=1#code=x"),
    authorize_query("c", ""),
    None
)]
#[case::blank_code(
    true,
    Behavior::Location("http://localhost:3000/callback?code="),
    authorize_query("c", ""),
    None
)]
#[tokio::test]
async fn iss_is_added_to_an_authorization_response(
    #[case] enabled: bool,
    #[case] behavior: Behavior,
    #[case] uri: String,
    #[case] iss: Option<&str>,
) {
    let router = with_iss(enabled, behavior).await;
    let answer = send(&router, get(&uri)).await;
    assert_eq!(answer.status, StatusCode::FOUND);
    assert_eq!(answer.location_param("iss").as_deref(), iss);
}

fn with_help() -> axum::Router {
    let server = builder(Fixture::default())
        .unknown_client_help(true)
        .build()
        .unwrap();
    routes_of(&server)
}

#[tokio::test]
async fn an_unknown_client_gets_a_page_that_says_to_register() {
    let router = with_help();
    let request = Request::get(authorize_query("%3Cb%3E%26%22%27", ""))
        .header("accept", "text/html")
        .body(Body::empty())
        .unwrap();
    let answer = send(&router, request).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(answer.header("content-type"), "text/html; charset=utf-8");
    assert_eq!(answer.header("x-frame-options"), "DENY");
    assert!(answer.body.contains("&lt;b&gt;&amp;&quot;&#x27;"));
    assert!(!answer.body.contains("<b>"));
    let link = "<http://localhost:8000/register>; rel=\"http://oauth.net/core/2.1/#registration\"";
    assert_eq!(answer.header("link"), link);
}

#[tokio::test]
async fn an_unknown_client_gets_json_that_says_to_register() {
    let router = with_help();
    let answer = send(&router, get(&authorize_query("nobody", ""))).await;
    let body = answer.json();
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(body["error"], "invalid_request");
    assert_eq!(body["state"], "s");
    assert_eq!(
        body["registration_endpoint"],
        "http://localhost:8000/register"
    );
    let metadata = "http://localhost:8000/.well-known/oauth-authorization-server";
    assert_eq!(body["authorization_server_metadata"], metadata);
}

#[tokio::test]
async fn help_needs_a_client_id() {
    let router = with_help();
    let answer = send(&router, get(&authorize_query("", ""))).await;
    let expected = (
        "invalid_request".to_owned(),
        "Client ID '' not found".to_owned(),
    );
    assert_eq!(answer.error(), expected);
}
