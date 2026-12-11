//! A client's flow through the proxy: registration, authorization at the
//! upstream provider, the proxy's tokens, and their verification.

use axum::http::StatusCode;
use rstest::rstest;

use crate::{
    support::{BASE, Env, RESOURCE, VERIFIER, challenge, claims_of},
    upstream::SUBJECT,
};

#[tokio::test]
async fn a_client_gets_tokens_that_verify_as_the_upstream_user() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let (_, tokens) = proxy.login().await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, SUBJECT);
}

#[tokio::test]
async fn the_proxy_tokens_name_the_client_and_the_resource() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let (client_id, tokens) = proxy.login().await;
    let claims = claims_of(&tokens.text("access_token"));

    assert_eq!(
        (&claims["client_id"], &claims["aud"], &claims["iss"]),
        (
            &client_id.into(),
            &RESOURCE.into(),
            &format!("{BASE}/").into()
        )
    );
}

#[tokio::test]
async fn the_upstream_authorization_uses_the_proxy_app_callback_and_pkce() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;

    let location = url::Url::parse(&proxy.upstream_location(&client_id).await).unwrap();
    let params: std::collections::HashMap<_, _> = location.query_pairs().into_owned().collect();

    assert_eq!(
        (
            params["client_id"].as_str(),
            params["redirect_uri"].as_str(),
            params["code_challenge_method"].as_str(),
            params["code_challenge"] == challenge(VERIFIER),
            params["state"].len(),
        ),
        (
            "upstream-client",
            "http://localhost:8000/auth/callback",
            "S256",
            false,
            43
        )
    );
}

#[rstest]
#[case::forwarded(true, Some("http://localhost:8000/mcp"))]
#[case::kept(false, None)]
#[tokio::test]
async fn the_resource_goes_upstream_when_forwarded(
    #[case] forward: bool,
    #[case] expected: Option<&str>,
) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().forward_resource(forward));
    let client_id = proxy.register().await;

    let answer = proxy
        .authorize_with(&client_id, &[("resource", RESOURCE)])
        .await;
    let location = url::Url::parse(answer.header("location")).unwrap();
    let resource = location.query_pairs().find(|(k, _)| k == "resource");

    assert_eq!(resource.map(|(_, v)| v.into_owned()).as_deref(), expected);
}

#[tokio::test]
async fn extra_parameters_replace_the_proxy_in_place() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .extra_authorize_param("audience", "api")
        .extra_authorize_param("response_type", "code id_token")
        .extra_authorize_param("audience", "https://api.example.com");
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;

    let location = url::Url::parse(&proxy.upstream_location(&client_id).await).unwrap();
    let names: Vec<_> = location
        .query_pairs()
        .map(|(k, v)| format!("{k}={v}"))
        .collect();

    assert_eq!(
        (
            names.first().map(String::as_str),
            names.last().map(String::as_str)
        ),
        (
            Some("response_type=code id_token"),
            Some("audience=https://api.example.com")
        )
    );
}

#[tokio::test]
async fn an_endpoint_with_a_query_gets_its_parameters_appended() {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let builder = fastmcp_oauth::OAuthProxy::builder(
        upstream.endpoint("/authorize?tenant=t"),
        upstream.endpoint("/token"),
        "upstream-client",
        upstream.verifier(),
        BASE,
    )
    .upstream_client_secret("s")
    .store(env.store.clone())
    .consent(fastmcp_oauth::Consent::External)
    .insecure_allow_any_client_redirect_uri(true);
    let proxy = env.serve(builder);
    let client_id = proxy.register().await;

    let location = proxy.upstream_location(&client_id).await;

    assert!(
        location.contains("/authorize?tenant=t&response_type=code&"),
        "{location}"
    );
}

#[tokio::test]
async fn without_pkce_forwarding_the_upstream_gets_no_challenge() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().forward_pkce(false));
    let client_id = proxy.register().await;

    let location = proxy.upstream_location(&client_id).await;
    let tokens = proxy
        .exchange(&client_id, &proxy.code(&client_id).await)
        .await;

    assert_eq!(
        (location.contains("code_challenge"), tokens.status),
        (false, StatusCode::OK)
    );
}

#[tokio::test]
async fn the_upstream_token_request_carries_the_code_verifier_and_secret() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().extra_token_param("audience", "api"));

    proxy.login().await;
    let request = &env.upstream.token_requests("authorization_code")[0];

    assert_eq!(
        (
            request.contains_key("code_verifier"),
            request["redirect_uri"].as_str(),
            request["audience"].as_str(),
            request["authorization"].starts_with("Basic "),
        ),
        (true, "http://localhost:8000/auth/callback", "api", true)
    );
}

#[tokio::test]
async fn a_code_is_redeemed_once() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;

    proxy.exchange(&client_id, &code).await;
    let again = proxy.exchange(&client_id, &code).await;

    assert_eq!(again.text("error"), "invalid_grant");
}

#[tokio::test]
async fn a_code_is_not_redeemed_by_another_client() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let other = proxy.register().await;
    let code = proxy.code(&client_id).await;

    let answer = proxy.exchange(&other, &code).await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[tokio::test]
async fn an_expired_code_is_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let client_id = proxy.register().await;
    let code = proxy.code(&client_id).await;
    // The proxy's expiry, in whole seconds, has passed; the store, which
    // keeps the code for 300 seconds from now, still has it.
    env.clock.advance(std::time::Duration::from_millis(299_750));

    let answer = proxy.exchange(&client_id, &code).await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[tokio::test]
async fn a_token_the_proxy_did_not_issue_is_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    assert_eq!(proxy.verify("not-a-jwt").await, "refused");
}

#[tokio::test]
async fn the_metadata_advertises_the_proxy_endpoints() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());

    let metadata = proxy
        .get("/.well-known/oauth-authorization-server")
        .await
        .json();

    assert_eq!(
        (
            &metadata["authorization_endpoint"],
            &metadata["revocation_endpoint"],
            &metadata["token_endpoint_auth_methods_supported"],
        ),
        (
            &"http://localhost:8000/authorize".into(),
            &"http://localhost:8000/revoke".into(),
            &serde_json::json!(["none", "private_key_jwt"]),
        )
    );
}

#[tokio::test]
async fn the_proxy_reports_its_issuer_and_callback() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().redirect_path("oauth/done"));

    assert_eq!(
        (proxy.oauth.issuer(), proxy.oauth.callback_url()),
        ("http://localhost:8000/", "http://localhost:8000/oauth/done")
    );
}
