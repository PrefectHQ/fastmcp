//! Refreshes: the client's, which rotate its refresh token, and the
//! proxy's own when an upstream access token expires under a request.

use std::time::Duration;

use axum::http::StatusCode;
use fastmcp::store::Store as _;

use crate::{
    support::{Env, Proxy, claims_of},
    upstream::{OnRefresh, SUBJECT},
};

#[tokio::test]
async fn a_refresh_rotates_the_clients_tokens() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");

    let refreshed = proxy.refresh(&client_id, &old).await;
    let again = proxy.refresh(&client_id, &old).await;

    assert_eq!(
        (
            refreshed.status,
            proxy.verify(&refreshed.text("access_token")).await,
            again.text("error"),
            env.upstream.token_requests("refresh_token").len(),
        ),
        (
            StatusCode::OK,
            SUBJECT.to_owned(),
            "invalid_grant".to_owned(),
            1
        )
    );
}

#[tokio::test]
async fn a_refresh_token_is_refused_to_another_client() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (_, tokens) = proxy.login().await;
    let other = proxy.register().await;

    let answer = proxy.refresh(&other, &tokens.text("refresh_token")).await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

/// Rotates the client's refresh token, and returns the old one and the
/// new tokens.
async fn rotate(proxy: &Proxy<'_>, client_id: &str, refresh: &str) -> String {
    let refreshed = proxy.refresh(client_id, refresh).await;
    assert_eq!(refreshed.status, StatusCode::OK, "{}", refreshed.body);
    refreshed.text("access_token")
}

#[tokio::test]
async fn a_rotated_refresh_token_presented_again_within_a_minute_is_only_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    let access = rotate(&proxy, &client_id, &old).await;
    env.clock.advance(Duration::from_secs(60));

    let again = proxy.refresh(&client_id, &old).await;

    assert_eq!(
        (again.text("error"), proxy.verify(&access).await),
        ("invalid_grant".to_owned(), SUBJECT.to_owned())
    );
}

#[tokio::test]
async fn a_rotated_refresh_token_presented_again_later_ends_the_grant() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    let access = rotate(&proxy, &client_id, &old).await;
    env.clock.advance(Duration::from_secs(61));

    proxy.refresh(&client_id, &old).await;
    let replayed = proxy.refresh(&client_id, &old).await;

    assert_eq!(
        (
            proxy.verify(&access).await,
            replayed.text("error"),
            env.upstream.revoked(),
        ),
        (
            "refused".to_owned(),
            "invalid_grant".to_owned(),
            vec!["upstream-refresh-3".to_owned()]
        )
    );
}

#[tokio::test]
async fn a_refresh_the_upstream_refuses_leaves_the_token_for_a_retry() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let refresh = tokens.text("refresh_token");
    env.upstream
        .script(|s| s.refresh_answer = Some((503, "down".into())));

    let failed = proxy.refresh(&client_id, &refresh).await;
    env.upstream.script(|s| s.refresh_answer = None);
    let retried = proxy.refresh(&client_id, &refresh).await;

    assert_eq!(
        (failed.status, retried.status),
        (StatusCode::INTERNAL_SERVER_ERROR, StatusCode::OK)
    );
}

#[tokio::test]
async fn an_upstream_invalid_grant_on_refresh_is_invalid_grant() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    env.upstream.script(|s| {
        s.refresh_answer = Some((400, r#"{"error": "invalid_grant"}"#.into()));
    });

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[tokio::test]
async fn a_refresh_without_an_upstream_refresh_token_is_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let grant = grant_of(&env, &tokens.text("access_token")).await;
    let mut set = env
        .store
        .get("mcp-upstream-tokens", &grant)
        .await
        .unwrap()
        .unwrap();
    set.insert("refresh_token".into(), serde_json::Value::Null);
    env.store
        .put(
            "mcp-upstream-tokens",
            &grant,
            set,
            fastmcp::store::Ttl::Never,
        )
        .await
        .unwrap();

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[tokio::test]
async fn a_client_without_an_upstream_refresh_token_gets_no_refresh_token() {
    let env = Env::start().await;
    env.upstream.script(|s| s.refresh = false);
    let proxy = env.serve(env.builder());

    let (_, tokens) = proxy.login().await;

    assert_eq!(tokens.json().get("refresh_token"), None);
}

/// The ID of the grant an access token names.
pub(crate) async fn grant_of(env: &Env, access: &str) -> String {
    let jti = claims_of(access)["jti"].as_str().unwrap().to_owned();
    let mapping = env
        .store
        .get("mcp-jti-mappings", &jti)
        .await
        .unwrap()
        .unwrap();
    mapping["upstream_token_id"].as_str().unwrap().to_owned()
}

/// A proxy whose access tokens outlive the upstream ones, so a request
/// can find the upstream token expired.
fn long_lived(env: &Env) -> Proxy<'_> {
    env.serve(env.builder().access_token_expiry(Duration::from_secs(7200)))
}

#[tokio::test]
async fn an_expired_upstream_token_is_refreshed_under_a_request() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));

    let subject = proxy.verify(&tokens.text("access_token")).await;

    assert_eq!(
        (subject, env.upstream.token_requests("refresh_token").len()),
        (SUBJECT.to_owned(), 1)
    );
}

#[tokio::test]
async fn concurrent_requests_refresh_a_grant_once() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (_, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    env.clock.advance(Duration::from_secs(3601));

    let (first, second) = tokio::join!(proxy.verify(&access), proxy.verify(&access));

    assert_eq!(
        (
            first,
            second,
            env.upstream.token_requests("refresh_token").len()
        ),
        (SUBJECT.to_owned(), SUBJECT.to_owned(), 1)
    );
}

#[tokio::test]
async fn a_token_about_to_expire_is_refreshed_within_the_threshold() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .token_expiry_threshold(Duration::from_secs(600));
    let proxy = env.serve(builder);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_mins(50));

    let subject = proxy.verify(&tokens.text("access_token")).await;

    assert_eq!(
        (subject, env.upstream.token_requests("refresh_token").len()),
        (SUBJECT.to_owned(), 1)
    );
}

#[tokio::test]
async fn a_failed_refresh_within_the_threshold_keeps_the_token_that_still_verifies() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .token_expiry_threshold(Duration::from_secs(600));
    let proxy = env.serve(builder);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_mins(50));
    env.upstream
        .script(|s| s.refresh_answer = Some((503, "down".into())));

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, SUBJECT);
}

#[tokio::test]
async fn a_failed_refresh_of_a_grant_that_is_gone_refuses_the_token() {
    let env = Env::start().await;
    let builder = env
        .builder()
        .token_expiry_threshold(Duration::from_secs(600));
    let proxy = env.serve(builder);
    let (_, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    let grant = grant_of(&env, &access).await;
    env.clock.advance(Duration::from_mins(50));
    let store = env.store.clone();
    env.upstream.script(|s| {
        s.refresh_answer = Some((503, "down".into()));
        s.on_refresh = Some((store, OnRefresh::Delete("mcp-upstream-tokens", grant)));
    });

    assert_eq!(proxy.verify(&access).await, "refused");
}

#[tokio::test]
async fn an_expired_upstream_token_that_cannot_refresh_is_refused() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (_, tokens) = proxy.login().await;
    env.clock.advance(Duration::from_secs(3601));
    env.upstream.script(|s| {
        s.refresh_answer = Some((400, r#"{"error": "invalid_grant"}"#.into()));
    });

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_refresh_with_a_non_positive_lifetime_is_refused() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (client_id, tokens) = proxy.login().await;
    env.upstream
        .script(|s| s.expires_in = Some(serde_json::json!(0)));
    env.clock.advance(Duration::from_secs(3601));

    let request = proxy.verify(&tokens.text("access_token")).await;
    let client = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        (request, client.text("error")),
        ("refused".to_owned(), "invalid_grant".to_owned())
    );
}

#[tokio::test]
async fn a_token_whose_grant_was_revoked_during_a_refresh_is_refused() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (client_id, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    let grant = grant_of(&env, &access).await;
    let marker = serde_json::json!({"ended_at": 0.0})
        .as_object()
        .unwrap()
        .clone();
    let ended = env.store.put(
        "mcp-ended-grants",
        &grant,
        marker,
        fastmcp::store::Ttl::Never,
    );
    ended.await.unwrap();

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;
    env.clock.advance(Duration::from_secs(3601));

    assert_eq!(
        (answer.text("error"), proxy.verify(&access).await),
        ("invalid_grant".to_owned(), "refused".to_owned())
    );
}

#[tokio::test]
async fn concurrent_refreshes_with_one_token_rotate_it_once() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let refresh = tokens.text("refresh_token");

    let (first, second) = tokio::join!(
        proxy.refresh(&client_id, &refresh),
        proxy.refresh(&client_id, &refresh)
    );

    assert_eq!(
        (
            first.status,
            second.text("error_description"),
            env.upstream.token_requests("refresh_token").len(),
        ),
        (StatusCode::OK, "Refresh token already used".to_owned(), 1)
    );
}

#[tokio::test]
async fn the_newest_refresh_token_of_an_ended_grant_is_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    let newest = proxy.refresh(&client_id, &old).await.text("refresh_token");
    env.clock.advance(Duration::from_secs(61));
    proxy.refresh(&client_id, &old).await;

    let answer = proxy.refresh(&client_id, &newest).await;

    assert_eq!(answer.text("error_description"), "Upstream token not found");
}

#[tokio::test]
async fn a_client_refresh_with_a_non_positive_lifetime_is_refused() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    env.upstream
        .script(|s| s.expires_in = Some(serde_json::json!(-1)));

    let answer = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(answer.text("error"), "invalid_grant");
}

#[tokio::test]
async fn a_refresh_carries_the_extra_token_parameters() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder().extra_token_param("audience", "api"));
    let (client_id, tokens) = proxy.login().await;

    proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(
        env.upstream.token_requests("refresh_token")[0]["audience"],
        "api"
    );
}

#[tokio::test]
async fn a_reused_refresh_token_of_a_revoked_grant_revokes_nothing_upstream() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    let newest = proxy.refresh(&client_id, &old).await.text("refresh_token");
    proxy
        .post(
            "/revoke",
            &[
                ("token", newest.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;
    env.clock.advance(Duration::from_secs(61));

    proxy.refresh(&client_id, &old).await;

    assert_eq!(env.upstream.revoked().len(), 1);
}

#[tokio::test]
async fn a_reused_refresh_token_ends_the_grant_without_an_upstream_revocation_endpoint() {
    let env = Env::start().await;
    let upstream = &env.upstream;
    let builder = fastmcp_oauth::OAuthProxy::builder(
        upstream.endpoint("/authorize"),
        upstream.endpoint("/token"),
        "upstream-client",
        upstream.verifier(),
        crate::support::BASE,
    )
    .upstream_client_secret("s")
    .store(env.store.clone())
    .clock(env.clock.clone())
    .consent(fastmcp_oauth::Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);
    let proxy = env.serve(builder);
    let (client_id, tokens) = proxy.login().await;
    let old = tokens.text("refresh_token");
    let access = rotate(&proxy, &client_id, &old).await;
    env.clock.advance(Duration::from_secs(61));

    proxy.refresh(&client_id, &old).await;

    assert_eq!(proxy.verify(&access).await, "refused");
}

#[rstest::rstest]
#[case::empty_refresh_token(serde_json::json!({"refresh_token": ""}))]
#[case::expiry_given(serde_json::json!({"expires_at": 4_000_000_000_i64}))]
#[tokio::test]
async fn a_refresh_reads_what_the_upstream_sends(#[case] extra: serde_json::Value) {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    env.upstream
        .script(|s| s.extra = extra.as_object().unwrap().clone());

    let refreshed = proxy
        .refresh(&client_id, &tokens.text("refresh_token"))
        .await;

    assert_eq!(proxy.verify(&refreshed.text("access_token")).await, SUBJECT);
}

#[tokio::test]
async fn a_grant_ended_while_a_request_refreshes_it_refuses_the_token() {
    let env = Env::start().await;
    let proxy = long_lived(&env);
    let (_, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    let grant = grant_of(&env, &access).await;
    env.clock.advance(Duration::from_secs(3601));
    let store = env.store.clone();
    env.upstream
        .script(|s| s.on_refresh = Some((store, OnRefresh::EndGrant(grant))));

    assert_eq!(proxy.verify(&access).await, "refused");
}
