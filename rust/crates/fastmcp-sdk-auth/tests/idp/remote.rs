//! `RemoteAuthProvider`, its protected resource metadata, and the
//! authorization server metadata it forwards.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use axum::{
    Router,
    body::Body,
    http::{Method, Request, StatusCode},
};
use fastmcp::auth::{AuthProvider, AuthRoute};
use fastmcp_auth::{
    ProtectedResourceMetadata, RemoteAuthProvider, RemoteAuthProviderBuilder, StaticToken,
    StaticTokenVerifier,
    testing::{FakeIdp, Fault},
};
use http_body_util::BodyExt;
use rstest::rstest;
use tower::ServiceExt;

fn verifier() -> StaticTokenVerifier {
    let token = StaticToken::new("client-1", ["read", "write"]);
    StaticTokenVerifier::new([("good", token)]).required_scopes(["read"])
}

fn builder() -> RemoteAuthProviderBuilder {
    RemoteAuthProvider::builder(verifier())
        .authorization_server("https://auth.example.com")
        .base_url("https://api.example.com")
}

/// The status and body `route` answers `method` with.
async fn call(route: &AuthRoute, method: Method) -> (StatusCode, String) {
    let router = Router::new().route(route.path(), route.handler().clone());
    let request = Request::builder()
        .method(method)
        .uri(route.path())
        .body(Body::empty())
        .unwrap();
    let response = router.oneshot(request).await.unwrap();
    let status = response.status();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    (status, String::from_utf8(body.to_vec()).unwrap())
}

#[rstest]
#[case::no_server(
    RemoteAuthProvider::builder(verifier()).base_url("https://api.example.com"),
    "a RemoteAuthProvider needs at least one authorization server"
)]
#[case::no_base_url(
    RemoteAuthProvider::builder(verifier()).authorization_server("https://auth.example.com"),
    "a RemoteAuthProvider needs a base URL"
)]
#[case::bad_base_url(
    RemoteAuthProvider::builder(verifier()).authorization_server("https://auth.example.com").base_url("nope"),
    "base_url \"nope\" is not an http or https URL"
)]
#[case::bad_server(
    RemoteAuthProvider::builder(verifier()).authorization_server("auth").base_url("https://api.example.com"),
    "the authorization server \"auth\" is not an http or https URL"
)]
#[case::bad_documentation(
    builder().resource_documentation("docs"),
    "the resource documentation \"docs\" is not an http or https URL"
)]
fn configurations_that_cannot_work_are_refused(
    #[case] builder: RemoteAuthProviderBuilder,
    #[case] message: &str,
) {
    assert_eq!(builder.build().unwrap_err().to_string(), message);
}

#[test]
fn metadata_without_an_authorization_server_is_refused() {
    let metadata =
        ProtectedResourceMetadata::new("https://api.example.com/mcp", Vec::<String>::new());
    let error = metadata.route().unwrap_err();
    assert_eq!(
        error.to_string(),
        "protected resource metadata needs at least one authorization server"
    );
}

#[test]
fn metadata_for_a_resource_that_is_not_a_url_is_refused() {
    let metadata = ProtectedResourceMetadata::new("mcp", ["https://auth.example.com"]);
    let error = metadata.to_json().unwrap_err();
    assert_eq!(
        error.to_string(),
        "the resource \"mcp\" is not an http or https URL"
    );
}

#[tokio::test]
async fn the_metadata_route_serves_the_document_at_its_well_known_path() {
    let provider = builder().resource_name("Notes").build().unwrap();
    let routes = provider.routes("/mcp");

    let (status, body) = call(&routes[0], Method::GET).await;

    assert_eq!(
        (routes.len(), routes[0].path(), routes[0].is_public()),
        (1, "/.well-known/oauth-protected-resource/mcp", true)
    );
    assert_eq!(
        (status, body.as_str()),
        (
            StatusCode::OK,
            r#"{"resource":"https://api.example.com/mcp","authorization_servers":["https://auth.example.com"],"scopes_supported":["read"],"bearer_methods_supported":["header"],"resource_name":"Notes"}"#
        )
    );
}

#[rstest]
#[case::the_required_scopes(None, &["api://read"])]
#[case::other_scopes(Some(&["write"][..]), &["write"])]
fn challenge_scopes_replace_only_the_required_scopes(
    #[case] required: Option<&[&str]>,
    #[case] expected: &[&str],
) {
    let provider = builder().challenge_scopes(["api://read"]).build().unwrap();
    let required: Option<Vec<String>> =
        required.map(|r| r.iter().map(|s| (*s).to_owned()).collect());

    assert_eq!(provider.challenge_scopes(required.as_deref()), expected);
}

#[test]
fn the_provider_falls_back_to_the_verifiers_scopes() {
    let provider = builder().build().unwrap();

    assert_eq!(
        (
            provider.required_scopes(),
            provider.scopes_supported(),
            provider.challenge_scopes(None)
        ),
        (
            vec!["read".to_owned()],
            vec!["read".to_owned()],
            vec!["read".to_owned()]
        )
    );
}

#[test]
fn a_resource_base_url_moves_the_advertised_resource() {
    let provider = builder()
        .resource_base_url("https://public.example.com/v1")
        .build()
        .unwrap();

    assert_eq!(
        provider.resource_url("/mcp").as_deref(),
        Some("https://public.example.com/v1/mcp")
    );
}

#[tokio::test]
async fn the_provider_verifies_with_its_verifier() {
    let provider = builder().build().unwrap();

    assert_eq!(
        provider.verify_token("good").await.unwrap().client_id,
        "client-1"
    );
}

/// A provider that forwards the identity provider's metadata, and its
/// forwarding route.
fn forwarding(idp: &FakeIdp) -> AuthRoute {
    let provider = builder()
        .authorization_server_metadata_url(idp.metadata_url())
        .authorization_server_name("Fake")
        .http_client(reqwest::Client::new())
        .build()
        .unwrap();
    provider.routes("/mcp").pop().unwrap()
}

#[tokio::test]
async fn forwarded_metadata_is_fetched_once_and_cached() {
    let idp = FakeIdp::start().await.unwrap();
    let route = forwarding(&idp);

    let first = call(&route, Method::GET).await;
    let second = call(&route, Method::HEAD).await;

    let document: serde_json::Value = serde_json::from_str(&first.1).unwrap();
    assert_eq!(
        (route.path(), first.0, second.0),
        (
            "/.well-known/oauth-authorization-server",
            StatusCode::OK,
            StatusCode::OK
        )
    );
    assert_eq!(document["issuer"], idp.url());
    assert_eq!(idp.requests(&idp.metadata_url()), 1);
}

#[tokio::test]
async fn forwarded_metadata_that_cannot_be_fetched_is_a_500_without_the_upstream_error() {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::ServerError);
    let route = forwarding(&idp);

    let failed = call(&route, Method::GET).await;
    let retried = call(&route, Method::GET).await;

    let body = r#"{"error":"server_error","error_description":"Failed to fetch Fake metadata"}"#;
    assert_eq!(failed, (StatusCode::INTERNAL_SERVER_ERROR, body.to_owned()));
    assert_eq!(retried, failed);
    assert_eq!(idp.requests(&idp.metadata_url()), 1);
}

#[tokio::test]
async fn the_first_metadata_url_that_answers_wins() {
    let idp = FakeIdp::start().await.unwrap();
    let provider = builder()
        .authorization_server_metadata_url(format!("{}/missing", idp.url()))
        .authorization_server_metadata_url(idp.metadata_url())
        .build()
        .unwrap();
    let route = provider.routes("/mcp").pop().unwrap();

    assert_eq!(call(&route, Method::GET).await.0, StatusCode::OK);
}

#[tokio::test]
async fn forwarded_metadata_answers_only_get_and_head() {
    let idp = FakeIdp::start().await.unwrap();
    let route = forwarding(&idp);

    assert_eq!(
        call(&route, Method::POST).await,
        (
            StatusCode::METHOD_NOT_ALLOWED,
            "Method Not Allowed".to_owned()
        )
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_client_that_hangs_up_during_a_forward_does_not_cancel_it() {
    let idp = FakeIdp::start().await.unwrap();
    let route = forwarding(&idp);
    idp.set_fault(Fault::Slow);
    let hung_up = tokio::spawn({
        let route = route.clone();
        async move { call(&route, Method::GET).await }
    });
    let metadata = idp.metadata_url();
    let waited = tokio::time::timeout(std::time::Duration::from_secs(10), async {
        while idp.requests(&metadata) < 1 {
            tokio::task::yield_now().await;
        }
    });
    waited.await.unwrap();
    hung_up.abort();
    idp.set_fault(Fault::Healthy);

    let answered = call(&route, Method::GET).await;

    assert_eq!((answered.0, idp.requests(&metadata)), (StatusCode::OK, 1));
}

#[tokio::test]
async fn forwarded_metadata_that_is_not_json_is_a_500() {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::MalformedJson);
    let route = forwarding(&idp);

    assert_eq!(
        call(&route, Method::GET).await.0,
        StatusCode::INTERNAL_SERVER_ERROR
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn requests_that_hang_up_during_a_forward_leave_no_task_behind() {
    let idp = FakeIdp::start().await.unwrap();
    let route = forwarding(&idp);
    idp.set_fault(Fault::Slow);
    let before = crate::tasks();

    for _ in 0..1000 {
        assert!(crate::hang_up(call(&route, Method::GET)));
    }
    let metadata = idp.metadata_url();
    let waited = tokio::time::timeout(std::time::Duration::from_secs(10), async {
        while idp.requests(&metadata) < 1 {
            tokio::task::yield_now().await;
        }
    });
    waited.await.unwrap();
    let during = crate::tasks();

    idp.set_fault(Fault::Healthy);
    assert!(
        during < before + 10,
        "{before} tasks before, {during} during"
    );
    assert_eq!(idp.requests(&metadata), 1);
}

#[rstest]
#[case::default(None, 5)]
#[case::configured(Some(2), 2)]
#[tokio::test(start_paused = true)]
async fn forwarded_metadata_that_never_answers_times_out_whatever_the_client(
    #[case] timeout: Option<u64>,
    #[case] seconds: u64,
) {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::Slow);
    let builder = builder()
        .authorization_server_metadata_url(idp.metadata_url())
        .http_client(reqwest::Client::new());
    let builder = timeout
        .map(std::time::Duration::from_secs)
        .into_iter()
        .fold(builder, RemoteAuthProviderBuilder::timeout);
    let route = builder.build().unwrap().routes("/mcp").pop().unwrap();
    let started = tokio::time::Instant::now();

    let status = call(&route, Method::GET).await.0;

    assert_eq!(
        (status, started.elapsed().as_secs()),
        (StatusCode::INTERNAL_SERVER_ERROR, seconds)
    );
}

#[test]
fn a_base_url_the_router_cannot_serve_is_refused() {
    let error = RemoteAuthProvider::builder(verifier())
        .authorization_server("https://auth.example.com")
        .base_url("https://api.example.com/:tenant")
        .build()
        .unwrap_err();

    assert!(
        error
            .to_string()
            .contains("has a path segment that starts with : or *"),
        "{error}"
    );
}
