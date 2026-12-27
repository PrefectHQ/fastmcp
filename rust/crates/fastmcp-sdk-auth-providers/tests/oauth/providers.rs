use super::{AuthProvider, Idp, OAuthProfile, StatusCode, rstest};
use fastmcp::{auth::VerifyError, store::MemoryStore};
use serde_json::json;
use std::time::Duration;

#[tokio::test]
async fn github_uses_user_id_and_scope_header_and_caches_success() {
    let idp = Idp::start(
        r#"{"id":42,"login":"sam"}"#,
        ([("x-oauth-scopes", "repo, user , ")], "[]"),
    )
    .await;
    let verifier = idp.verifier(
        OAuthProfile::github()
            .required_scopes(["repo"])
            .cache(Duration::from_secs(60), 2),
    );
    let result = verifier.verify_token("fixture").await.unwrap();
    assert_eq!(result.client_id, "42");
    assert_eq!(result.subject.as_deref(), Some("42"));
    assert_eq!(result.scopes, ["repo", "user"]);
    assert_eq!(result.claims["github_user_data"]["login"], "sam");
    assert_eq!(verifier.verify_token("fixture").await.unwrap(), result);
    let calls = idp.calls.lock().unwrap();
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].path, "/first");
    assert_eq!(calls[1].path, "/second");
    assert_eq!(calls[0].headers["accept"], "application/vnd.github.v3+json");
    assert_eq!(calls[0].headers["authorization"], "Bearer fixture");
}

#[tokio::test]
async fn github_defaults_to_user_for_tokens_without_a_scope_header() {
    let idp = Idp::start(r#"{"id":"1"}"#, "[]").await;
    let verifier = idp.verifier(OAuthProfile::github());
    assert_eq!(
        verifier.verify_token("fixture").await.unwrap().scopes,
        ["user"]
    );
}

#[tokio::test]
async fn github_accepts_an_incomplete_result_only_without_scope_checks_and_never_caches_it() {
    let idp = Idp::start(r#"{"id":1}"#, StatusCode::BAD_GATEWAY).await;
    let verifier = idp.verifier(OAuthProfile::github().cache(Duration::from_secs(60), 2));
    assert_eq!(
        verifier.verify_token("fixture").await.unwrap().scopes,
        Vec::<String>::new()
    );
    assert!(verifier.verify_token("fixture").await.is_ok());
    assert_eq!(idp.calls.lock().unwrap().len(), 4);
    let scoped = idp.verifier(OAuthProfile::github().required_scopes(["user"]));
    assert!(matches!(
        scoped.verify_token("fixture").await,
        Err(VerifyError::Unavailable(_))
    ));
}

#[tokio::test]
async fn google_checks_the_audience_normalizes_scopes_and_merges_userinfo() {
    let idp=Idp::start(r#"{"aud":"app","sub":"42","scope":"openid https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile","expires_in":"120","email":"primary@example.com"}"#,r#"{"name":"Sam","verified_email":true}"#).await;
    let verifier = idp.verifier(
        OAuthProfile::google()
            .required_scopes(["openid", "email", "profile"])
            .cache(Duration::from_secs(60), 0),
    );
    let result = verifier.verify_token("fixture").await.unwrap();
    assert_eq!(result.client_id, "42");
    assert_eq!(result.claims["aud"], "app");
    assert_eq!(result.claims["name"], "Sam");
    assert_eq!(result.claims["email"], "primary@example.com");
    assert_eq!(result.claims["email_verified"], true);
    assert!(result.expires_at.is_some());
    assert_eq!(verifier.verify_token("fixture").await.unwrap(), result);
    let calls = idp.calls.lock().unwrap();
    assert_eq!(calls.len(), 2);
    assert_eq!(calls[0].path, "/first");
    assert_eq!(calls[0].headers["authorization"], "Bearer fixture");
}

#[tokio::test]
async fn google_userinfo_is_optional_and_an_audience_list_is_supported() {
    let idp = Idp::start(
        r#"{"aud":"mobile","sub":"42","scope":"read","expires_in":30}"#,
        StatusCode::FORBIDDEN,
    )
    .await;
    let verifier = idp.verifier(OAuthProfile::google().audiences(["mobile", "web"]));
    let result = verifier.verify_token("fixture").await.unwrap();
    assert!(result.claims["google_user_data"].is_null());
    assert!(result.expires_at.is_some());
}

#[test]
fn google_normalizes_advertised_scopes() {
    let proxy = OAuthProfile::google()
        .valid_scopes(["email", "openid"])
        .proxy("app", Some("fixture"), "https://mcp.example.com")
        .unwrap()
        .store(MemoryStore::new())
        .build()
        .unwrap();
    assert_eq!(
        proxy.scopes_supported(),
        ["https://www.googleapis.com/auth/userinfo.email", "openid"]
    );
}

#[tokio::test]
async fn discord_preserves_the_application_and_the_person() {
    let idp=Idp::start(r#"{"application":{"id":"app"},"scopes":["identify"],"user":{"id":"42","username":"Sam"},"expires":"2099-01-01T00:00:00.123Z"}"#,"").await;
    let verifier = idp.verifier(OAuthProfile::discord().required_scopes(["identify"]));
    let result = verifier.verify_token("fixture").await.unwrap();
    assert_eq!(result.client_id, "app");
    assert_eq!(result.subject.as_deref(), Some("42"));
    assert_eq!(
        result.claims["discord_token_info"]["application"]["id"],
        "app"
    );
    assert_eq!(result.claims["username"], "Sam");
    assert_eq!(result.expires_at, Some(4_070_908_800));
}

#[tokio::test]
async fn discord_can_return_no_user() {
    let idp = Idp::start(r#"{"application":{"id":"app"}}"#, "").await;
    let result = idp
        .verifier(OAuthProfile::discord())
        .verify_token("fixture")
        .await
        .unwrap();
    assert_eq!(result.claims["discord_user"], json!({}));
    assert_eq!(result.subject, None);
}

#[rstest]
#[case::google(OAuthProfile::google(), r#"{"sub":"user","aud":"other"}"#)]
#[case::google_sub(OAuthProfile::google(), r#"{"aud":"app"}"#)]
#[case::google_aud(OAuthProfile::google(), r#"{"sub":"user"}"#)]
#[case::google_scope(OAuthProfile::google().required_scopes(["read"]),r#"{"aud":"app","sub":"user"}"#)]
#[case::discord_app(OAuthProfile::discord(), r#"{"application":{"id":"other"}}"#)]
#[case::discord_time(
    OAuthProfile::discord(),
    r#"{"application":{"id":"app"},"expires":"yesterday"}"#
)]
#[case::discord_expired(
    OAuthProfile::discord(),
    r#"{"application":{"id":"app"},"expires":"2000-01-01T00:00:00Z"}"#
)]
#[case::discord_scope(OAuthProfile::discord().required_scopes(["email"]),r#"{"application":{"id":"app"}}"#)]
#[case::github_scope(OAuthProfile::github().required_scopes(["email"]),r#"{"id":1}"#)]
#[tokio::test]
async fn invalid_tokens(#[case] profile: OAuthProfile, #[case] body: &'static str) {
    let idp = Idp::start(body, "[]").await;
    assert!(matches!(
        idp.verifier(profile).verify_token("fixture").await,
        Err(VerifyError::Invalid(_))
    ));
}

#[tokio::test]
async fn standalone_google_without_an_app_still_requires_a_nonempty_audience() {
    let idp = Idp::start(r#"{"sub":"42","aud":"app"}"#, "{}").await;
    let verifier = idp
        .local(OAuthProfile::google())
        .token_verifier("", None)
        .unwrap();
    assert!(verifier.verify_token("fixture").await.is_ok());
}

#[rstest]
#[case("120.0")]
#[case("120.9")]
#[tokio::test]
async fn google_converts_floating_expiry_to_whole_seconds(#[case] seconds: &str) {
    let body = format!(r#"{{"aud":"app","sub":"42","expires_in":{seconds}}}"#);
    let idp = Idp::start(body, "{}").await;
    let before = time::OffsetDateTime::now_utc().unix_timestamp();
    let result = idp
        .verifier(OAuthProfile::google())
        .verify_token("fixture")
        .await
        .unwrap();
    let after = time::OffsetDateTime::now_utc().unix_timestamp();
    assert!((before + 120..=after + 120).contains(&result.expires_at.unwrap()));
}
