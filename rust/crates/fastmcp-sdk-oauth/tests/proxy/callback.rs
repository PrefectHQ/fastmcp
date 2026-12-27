//! The callback the upstream provider sends the user back to.

use axum::http::StatusCode;
use fastmcp::store::Store as _;
use rstest::rstest;

use crate::support::{Env, REDIRECT};

#[tokio::test]
async fn the_callback_sends_the_user_back_with_a_code_and_the_clients_state() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(
        (
            answer.status,
            answer.header("location").starts_with(REDIRECT),
            answer.location_param("state"),
            answer.location_param("code").len(),
            answer.header("cache-control"),
        ),
        (
            StatusCode::FOUND,
            true,
            "client-state".to_owned(),
            43,
            "no-store"
        )
    );
}

#[rstest]
#[case::nothing("/auth/callback", "Missing authorization code")]
#[case::unknown_state("/auth/callback?code=c&state=unknown", "Invalid or expired")]
#[case::no_state("/auth/callback?code=c", "Invalid or expired")]
#[case::error_without_transaction(
    "/auth/callback?error=access_denied&error_description=%3Cb%3Eno%3C%2Fb%3E",
    "Authentication failed: &lt;b&gt;no&lt;/b&gt;"
)]
#[case::error_without_description(
    "/auth/callback?error=access_denied",
    "Authentication failed: Unknown error"
)]
#[tokio::test]
async fn a_callback_without_a_transaction_shows_an_escaped_error_page(
    #[case] target: &str,
    #[case] message: &str,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let answer = proxy.get(target).await;

    assert_eq!(
        (
            answer.status,
            answer.body.contains(message),
            answer.header("x-frame-options"),
            answer.header("content-type"),
        ),
        (
            StatusCode::BAD_REQUEST,
            true,
            "DENY",
            "text/html; charset=utf-8"
        ),
        "{}",
        answer.body
    );
}

/// The state of `client_id`'s transaction at the upstream provider.
async fn transaction(proxy: &crate::support::Proxy<'_>, client_id: &str) -> String {
    let location = url::Url::parse(&proxy.upstream_location(client_id).await).unwrap();
    let state = location.query_pairs().find(|(k, _)| k == "state").unwrap();
    state.1.into_owned()
}

#[tokio::test]
async fn an_upstream_error_goes_to_the_client_with_its_state() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let state = transaction(&proxy, &client_id).await;

    let answer = proxy
        .get(&format!(
            "/auth/callback?error=access_denied&error_description=no&state={state}"
        ))
        .await;

    assert_eq!(
        (
            answer.status,
            answer.location_param("error"),
            answer.location_param("error_description"),
            answer.location_param("state"),
            answer.location_param("iss"),
        ),
        (
            StatusCode::FOUND,
            "access_denied".to_owned(),
            "no".to_owned(),
            "client-state".to_owned(),
            "http://localhost:8000/".to_owned(),
        )
    );
}

#[tokio::test]
async fn an_upstream_error_ends_the_transaction() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let state = transaction(&proxy, &client_id).await;
    let target = format!("/auth/callback?error=access_denied&state={state}");

    proxy.get(&target).await;
    let again = proxy.get(&target).await;
    let code = proxy
        .get(&format!("/auth/callback?code=c&state={state}"))
        .await;

    assert_eq!(
        (again.status, code.status, again.header("location")),
        (StatusCode::BAD_REQUEST, StatusCode::BAD_REQUEST, "")
    );
}

#[rstest]
#[case::code("code=c")]
#[case::error("error=access_denied")]
#[tokio::test]
async fn a_callback_for_a_client_that_is_gone_is_refused(#[case] query: &str) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let state = transaction(&proxy, &client_id).await;
    env.store
        .delete("mcp-oauth-proxy-clients", &client_id)
        .await
        .unwrap();

    let answer = proxy
        .get(&format!("/auth/callback?{query}&state={state}"))
        .await;

    assert_eq!(
        (
            answer.status,
            answer.header("location"),
            answer.body.contains("Invalid redirect URI")
        ),
        (StatusCode::BAD_REQUEST, "", true)
    );
}

#[tokio::test]
async fn a_failed_upstream_exchange_shows_a_fixed_message() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    env.upstream
        .script(|s| s.code_answer = Some((500, "db.internal:5432 refused".into())));
    let client_id = proxy.register().await;

    let answer = proxy.callback(&client_id).await;

    assert_eq!(
        (
            answer.status,
            answer
                .body
                .contains("Token exchange with identity provider failed."),
            answer.body.contains("db.internal")
        ),
        (StatusCode::INTERNAL_SERVER_ERROR, true, false)
    );
}

#[tokio::test]
async fn a_redirect_uri_with_text_a_header_cannot_hold_is_percent_encoded() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let redirect = "http://localhost:3000/caf\u{e9}";
    let answer = proxy
        .register_with(&format!(r#"{{"redirect_uris": ["{redirect}"]}}"#))
        .await;
    let client_id = answer.text("client_id");
    let challenge = crate::support::challenge(crate::support::VERIFIER);
    let query = crate::support::encode(&[
        ("response_type", "code"),
        ("client_id", client_id.as_str()),
        ("redirect_uri", redirect),
        ("code_challenge", challenge.as_str()),
        ("code_challenge_method", "S256"),
    ]);
    let location = proxy.get(&format!("/authorize?{query}")).await;

    let callback = proxy
        .get(&env.upstream.approve(location.header("location")))
        .await;

    assert!(
        callback
            .header("location")
            .starts_with("http://localhost:3000/caf%C3%A9?code="),
        "{}",
        callback.body
    );
}
