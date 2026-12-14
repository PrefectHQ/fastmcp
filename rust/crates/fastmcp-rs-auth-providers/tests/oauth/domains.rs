use super::{AuthProvider, Idp, OAuthProfile, StatusCode, rstest};
use fastmcp::{auth::VerifyError, store::MemoryStore};

#[tokio::test]
async fn clerk_posts_a_form_and_uses_the_app_for_introspection() {
    let idp = Idp::start(
        r#"{"active":true,"scope":"openid email profile","client_id":"app","exp":"4070908800"}"#,
        r#"{"sub":"42","preferred_username":"Sam"}"#,
    )
    .await;
    let verifier = idp.verifier(
        OAuthProfile::clerk("example.com")
            .unwrap()
            .required_scopes(["email"]),
    );
    let result = verifier.verify_token("example +").await.unwrap();
    assert_eq!(result.client_id, "app");
    assert_eq!(result.subject.as_deref(), Some("42"));
    assert_eq!(result.claims["preferred_username"], "Sam");
    assert_eq!(result.expires_at, Some(4_070_908_800));
    let calls = idp.calls.lock().unwrap();
    assert_eq!(calls[0].body, "token=example+%2B");
    assert!(
        calls[0].headers["authorization"]
            .to_str()
            .unwrap()
            .starts_with("Basic ")
    );
    assert_eq!(calls[1].headers["authorization"], "Bearer example +");
}

#[rstest]
#[case(None)]
#[case(Some(""))]
#[tokio::test]
async fn clerk_can_introspect_for_a_public_client_without_userinfo(#[case] secret: Option<&str>) {
    let idp = Idp::start(
        r#"{"active":true,"aud":"app","sub":"42","exp":4070908800}"#,
        StatusCode::UNAUTHORIZED,
    )
    .await;
    let verifier = idp
        .local(OAuthProfile::clerk("example.com").unwrap())
        .token_verifier("app", secret)
        .unwrap();
    let result = verifier.verify_token("fixture").await.unwrap();
    assert_eq!(result.claims["sub"], "42");
    assert!(result.claims["clerk_user_data"].is_null());
    let calls = idp.calls.lock().unwrap();
    assert_eq!(calls[0].body, "token=fixture&client_id=app");
    assert!(!calls[0].headers.contains_key("authorization"));
}

#[tokio::test]
async fn hugging_face_adds_nested_scopes_when_userinfo_is_incomplete() {
    let idp = Idp::start(
        r#"{"sub":"42","nickname":"Sam","scope":"openid"}"#,
        r#"{"auth":{"accessToken":{"scopes":[{"name":"profile"},"openid",{"name":"read"}]}}}"#,
    )
    .await;
    let verifier = idp.verifier(OAuthProfile::hugging_face().required_scopes(["read"]));
    let result = verifier.verify_token("fixture").await.unwrap();
    assert_eq!(result.client_id, "42");
    assert_eq!(result.claims["preferred_username"], "Sam");
    assert_eq!(result.scopes, ["openid", "profile", "read"]);
    assert!(result.claims["huggingface_whoami"].is_object());
}

#[tokio::test]
async fn hugging_face_falls_back_when_whoami_is_refused() {
    let idp = Idp::start(r#"{"sub":"42"}"#, StatusCode::UNAUTHORIZED).await;
    let result = idp
        .verifier(OAuthProfile::hugging_face())
        .verify_token("fixture")
        .await
        .unwrap();
    assert_eq!(result.scopes, ["openid", "profile"]);
    assert!(result.claims["huggingface_whoami"].is_null());
}

#[tokio::test]
async fn hugging_face_skips_whoami_when_userinfo_is_enough() {
    let idp = Idp::start(
        r#"{"sub":"42","scopes":["read"],"name":"Sam"}"#,
        StatusCode::TOO_MANY_REQUESTS,
    )
    .await;
    let result = idp
        .verifier(OAuthProfile::hugging_face())
        .verify_token("fixture")
        .await
        .unwrap();
    assert_eq!(result.scopes, ["read"]);
    assert_eq!(result.claims["preferred_username"], "Sam");
    assert_eq!(idp.calls.lock().unwrap().len(), 1);
}

#[rstest]
#[case(r#"{"sub":"42","scope":"openid,read"}"#)]
#[case(r#"{"sub":"42","scopes":["openid","read"]}"#)]
#[case(r#"{"sub":"42","scopes":"[\"openid\", \"read\"]"}"#)]
#[tokio::test]
async fn workos_accepts_scope_formats(#[case] body: &'static str) {
    let idp = Idp::start(body, "").await;
    let result = idp
        .verifier(
            OAuthProfile::workos("example.com")
                .unwrap()
                .required_scopes(["read"]),
        )
        .verify_token("fixture")
        .await
        .unwrap();
    assert_eq!(result.subject.as_deref(), Some("42"));
    assert_eq!(result.scopes, ["openid", "read"]);
}

#[rstest]
#[case(OAuthProfile::workos("example.com").unwrap(),"{}")]
#[case(OAuthProfile::hugging_face(), r#"{"sub":"42","scope":"openid"}"#)]
#[tokio::test]
async fn opaque_proxies_check_scopes_from_the_upstream_grant(
    #[case] profile: OAuthProfile,
    #[case] body: &'static str,
) {
    let idp = Idp::start(body, "").await;
    let builder = idp
        .local(profile.required_scopes(["read"]))
        .proxy("app", Some("fixture"), "https://mcp.example.com")
        .unwrap();
    let mut verifier = None;
    let proxy = builder
        .map_verifier(|v| {
            verifier = Some(v.clone());
            v
        })
        .store(MemoryStore::new())
        .build()
        .unwrap();
    assert_eq!(proxy.required_scopes(), ["read"]);
    let verifier = verifier.unwrap();
    assert_eq!(verifier.required_scopes(), Vec::<String>::new());
    assert!(verifier.verify_token("fixture").await.is_ok());
}

#[rstest]
#[case::inactive(r#"{"active":false}"#)]
#[case::other(r#"{"active":true,"client_id":"other","scope":"read","sub":"42"}"#)]
#[case::bad_scope(r#"{"active":true,"aud":"app","scope":["read"]}"#)]
#[case::missing_scope(r#"{"active":true,"aud":"app","sub":"42"}"#)]
#[case::missing_subject(r#"{"active":true,"aud":"app","scope":"read"}"#)]
#[tokio::test]
async fn clerk_rejects_invalid_grants(#[case] body: &'static str) {
    let idp = Idp::start(body, StatusCode::UNAUTHORIZED).await;
    let verifier = idp.verifier(
        OAuthProfile::clerk("example.com")
            .unwrap()
            .required_scopes(["read"]),
    );
    assert!(matches!(
        verifier.verify_token("fixture").await,
        Err(VerifyError::Invalid(_))
    ));
}

#[tokio::test]
async fn workos_does_not_interpret_objects_as_granted_scopes() {
    let idp = Idp::start(r#"{"sub":"42","scopes":[{"name":"read"}]}"#, "").await;
    let verifier = idp.verifier(
        OAuthProfile::workos("example.com")
            .unwrap()
            .required_scopes(["read"]),
    );
    assert!(matches!(
        verifier.verify_token("fixture").await,
        Err(VerifyError::Invalid(_))
    ));
}

#[rstest]
#[case("4070908800.9", Some(4_070_908_800))]
#[case("1e100", None)]
#[case("-1e100", None)]
#[case("9223372036854775808.0", None)]
#[tokio::test]
async fn clerk_accepts_numeric_expiry_in_range(
    #[case] seconds: &str,
    #[case] expected: Option<i64>,
) {
    let idp = Idp::start(
        format!(r#"{{"active":true,"aud":"app","sub":"42","exp":{seconds}}}"#),
        "{}",
    )
    .await;
    let result = idp
        .verifier(OAuthProfile::clerk("example.com").unwrap())
        .verify_token("fixture")
        .await
        .unwrap();
    assert_eq!(result.expires_at, expected);
}

#[test]
fn a_clerk_proxy_with_an_empty_secret_needs_a_signing_key() {
    let result = OAuthProfile::clerk("example.com")
        .unwrap()
        .proxy("app", Some(""), "https://mcp.example.com")
        .unwrap()
        .store(MemoryStore::new())
        .build();
    assert!(result.is_err());
}
