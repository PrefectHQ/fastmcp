//! Revocation at the proxy's `/revoke`.

use axum::http::StatusCode;
use serde_json::json;

use crate::support::{Env, forge};

#[tokio::test]
async fn a_revoked_access_token_is_refused_and_revoked_upstream() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let access = tokens.text("access_token");

    let answer = proxy
        .post(
            "/revoke",
            &[
                ("token", access.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(
        (
            answer.status,
            proxy.verify(&access).await,
            env.upstream.revoked()
        ),
        (
            StatusCode::OK,
            "refused".to_owned(),
            vec!["upstream-access-2".to_owned()]
        )
    );
}

#[tokio::test]
async fn a_revoked_refresh_token_ends_its_grant() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let refresh = tokens.text("refresh_token");

    proxy
        .post(
            "/revoke",
            &[
                ("token", refresh.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(
        (
            proxy.verify(&tokens.text("access_token")).await,
            proxy.refresh(&client_id, &refresh).await.text("error"),
            env.upstream.revoked(),
        ),
        (
            "refused".to_owned(),
            "invalid_grant".to_owned(),
            vec!["upstream-refresh-2".to_owned()]
        )
    );
}

#[tokio::test]
async fn a_refresh_token_is_revoked_only_by_its_client() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (_, tokens) = proxy.login().await;
    let other = proxy.register().await;
    let refresh = tokens.text("refresh_token");

    proxy
        .post(
            "/revoke",
            &[("token", refresh.as_str()), ("client_id", other.as_str())],
        )
        .await;

    assert_eq!(env.upstream.revoked(), Vec::<String>::new());
}

#[tokio::test]
async fn a_refresh_token_without_a_grant_claim_ends_the_grant_its_jti_names() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let mut claims = crate::support::claims_of(&tokens.text("refresh_token"));
    claims.remove("grant");
    let refresh = forge(&json!(claims));

    proxy
        .post(
            "/revoke",
            &[
                ("token", refresh.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(proxy.verify(&tokens.text("access_token")).await, "refused");
}

#[tokio::test]
async fn a_forged_refresh_token_without_a_grant_or_mapping_changes_nothing() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let mut claims = crate::support::claims_of(&tokens.text("refresh_token"));
    claims.remove("grant");
    claims.insert("jti".into(), json!("unknown"));
    let refresh = forge(&json!(claims));

    let answer = proxy
        .post(
            "/revoke",
            &[
                ("token", refresh.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(
        (
            answer.status,
            proxy.verify(&tokens.text("access_token")).await
        ),
        (StatusCode::OK, crate::upstream::SUBJECT.to_owned())
    );
}

#[tokio::test]
async fn a_token_without_a_client_is_not_revoked() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let mut claims = crate::support::claims_of(&tokens.text("access_token"));
    claims.insert("client_id".into(), json!(""));
    let access = forge(&json!(claims));

    proxy
        .post(
            "/revoke",
            &[
                ("token", access.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;

    assert_eq!(env.upstream.revoked(), Vec::<String>::new());
}

#[tokio::test]
async fn without_an_upstream_revocation_endpoint_the_proxy_serves_no_revoke() {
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
    .consent(fastmcp_oauth::Consent::Disabled)
    .insecure_allow_any_client_redirect_uri(true);
    let proxy = env.serve(builder);

    let answer = proxy.post("/revoke", &[("token", "t")]).await;

    assert_eq!(answer.status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn an_access_token_is_retired_when_the_upstream_verifier_cannot_tell() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let access = tokens.text("access_token");
    env.upstream.fail_verifier();

    proxy
        .post(
            "/revoke",
            &[
                ("token", access.as_str()),
                ("client_id", client_id.as_str()),
            ],
        )
        .await;
    let jti = crate::support::claims_of(&access)["jti"]
        .as_str()
        .unwrap()
        .to_owned();
    let mapping = fastmcp::store::Store::get(&env.store, "mcp-jti-mappings", &jti).await;

    assert_eq!((mapping.unwrap(), env.upstream.revoked().len()), (None, 0));
}

#[tokio::test]
async fn a_refresh_token_revoked_twice_ends_its_grant_once() {
    let env = Env::start().await;
    let proxy = env.serve(env.builder());
    let (client_id, tokens) = proxy.login().await;
    let refresh = tokens.text("refresh_token");
    let form = [
        ("token", refresh.as_str()),
        ("client_id", client_id.as_str()),
    ];

    proxy.post("/revoke", &form).await;
    let again = proxy.post("/revoke", &form).await;

    assert_eq!(
        (again.status, env.upstream.revoked().len()),
        (StatusCode::OK, 1)
    );
}
