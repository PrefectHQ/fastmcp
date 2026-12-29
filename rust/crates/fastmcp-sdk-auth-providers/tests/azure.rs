//! Microsoft identity platform proxies and resource servers.

use fastmcp_auth_providers::AzureProvider;

#[test]
fn tenant_alias_needs_accepted_issuers() {
    let profile = AzureProvider::new("common", "client", ["read"]).unwrap();
    assert!(profile.verifier().is_err());
    assert!(profile.allowed_tenants(["one", "two"]).verifier().is_ok());
}

use axum::{
    Router,
    body::{Body, to_bytes},
    http::Request,
};
use fastmcp::{auth::AuthProvider, store::MemoryStore};
use fastmcp_auth::testing::FakeIdp;
use fastmcp_oauth::Consent;
use rstest::rstest;
use serde_json::{Value, json};
use tower::ServiceExt;
use url::Url;

#[rstest]
#[case("", "app", "read")]
#[case("tenant", "", "read")]
#[case("tenant", "app", " ")]
#[case("tenant/extra", "app", "read")]
fn requires_an_application_and_valid_scope_names(
    #[case] tenant: &str,
    #[case] app: &str,
    #[case] scope: &str,
) {
    assert!(AzureProvider::new(tenant, app, [scope]).is_err());
}

#[rstest]
#[case("tenant", "")]
#[case("", "policy")]
#[case("tenant.onmicrosoft.com", "policy")]
fn b2c_requires_a_short_name_and_policy(#[case] tenant: &str, #[case] policy: &str) {
    assert!(AzureProvider::b2c(tenant, policy, "issuer", "app", ["read"]).is_err());
}

#[test]
fn b2c_needs_an_issuer_and_cannot_delegate() {
    assert!(AzureProvider::b2c("tenant", "policy", "", "app", ["read"]).is_err());
    let profile = AzureProvider::b2c("tenant", "policy", "issuer", "app", ["read"]).unwrap();
    assert!(profile.on_behalf_of("fixture").is_err());
    assert_eq!(
        profile.verifier().unwrap().source_descriptor()["jwks_uri"],
        "https://tenant.b2clogin.com/tenant.onmicrosoft.com/policy/discovery/v2.0/keys"
    );
}

#[test]
fn verifier_advertises_resource_scopes_but_checks_short_names() {
    let verifier = AzureProvider::new("tenant", "app", ["openid", "read"])
        .unwrap()
        .authority("login.microsoftonline.us")
        .unwrap()
        .identifier_uri("https://custom.example.com")
        .verifier()
        .unwrap();
    assert_eq!(verifier.required_scopes(), ["openid", "read"]);
    assert_eq!(
        verifier.scopes_supported(),
        ["openid", "https://custom.example.com/read"]
    );
    assert_eq!(
        verifier.challenge_scopes(Some(&[
            "openid".into(),
            "api://other/write".into(),
            "edit".into()
        ])),
        [
            "openid",
            "api://other/write",
            "https://custom.example.com/edit"
        ]
    );
    assert_eq!(
        verifier.source_descriptor()["issuer"],
        "https://login.microsoftonline.us/tenant/v2.0"
    );
}

#[tokio::test]
async fn api_tokens_need_an_approved_tenant_audience_and_scope() {
    let idp = FakeIdp::start().await.unwrap();
    let verifier = AzureProvider::new("organizations", "app", ["read"])
        .unwrap()
        .allowed_tenants(["one", "two"])
        .jwks_uri(&idp.jwks_uri())
        .verifier()
        .unwrap();
    let token = |tenant: &str, aud: &str, scp: &str| {
        idp.token(&json!({"iss":format!("https://login.microsoftonline.com/{tenant}/v2.0"),"sub":"sam","aud":aud,"scp":scp}))
    };
    assert!(
        verifier
            .verify_token(&token("one", "app", "read"))
            .await
            .is_ok()
    );
    assert!(
        verifier
            .verify_token(&token("two", "api://app", "read write"))
            .await
            .is_ok()
    );
    assert!(
        verifier
            .verify_token(&token("other", "app", "read"))
            .await
            .is_err()
    );
    assert!(
        verifier
            .verify_token(&token("one", "other", "read"))
            .await
            .is_err()
    );
    assert!(
        verifier
            .verify_token(&token("one", "app", "write"))
            .await
            .is_err()
    );
}

#[expect(
    clippy::unwrap_used,
    reason = "the fixture must complete authorization"
)]
async fn authorize(profile: AzureProvider) -> Url {
    const CALLBACK: &str = "http://localhost:3000/callback";
    let proxy = profile
        .proxy("fixture", "https://mcp.example.com")
        .unwrap()
        .store(MemoryStore::new())
        .consent(Consent::Disabled)
        .allowed_client_redirect_uris([CALLBACK])
        .build()
        .unwrap();
    assert_eq!(proxy.required_scopes(), ["read"]);
    let mut routes = Router::new();
    for route in proxy.routes("/mcp") {
        routes = routes.route(route.path(), route.handler().clone());
    }
    let register = Request::post("/register")
        .header("content-type", "application/json")
        .body(Body::from(json!({"redirect_uris":[CALLBACK]}).to_string()))
        .unwrap();
    let response = routes.clone().oneshot(register).await.unwrap();
    let body = to_bytes(response.into_body(), 65536).await.unwrap();
    let registration: Value = serde_json::from_slice(&body).unwrap();
    let query = url::form_urlencoded::Serializer::new(String::new())
        .extend_pairs([
            ("response_type", "code"),
            ("client_id", registration["client_id"].as_str().unwrap()),
            ("redirect_uri", CALLBACK),
            ("code_challenge_method", "S256"),
            (
                "code_challenge",
                "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
            ),
            ("resource", "https://mcp.example.com/mcp"),
            ("scope", "read"),
        ])
        .finish();
    let request = Request::get(format!("/authorize?{query}"))
        .body(Body::empty())
        .unwrap();
    let response = routes.oneshot(request).await.unwrap();
    Url::parse(response.headers()["location"].to_str().unwrap()).unwrap()
}

#[tokio::test]
async fn entra_authorization_prefixes_only_api_scopes() {
    let url = authorize(
        AzureProvider::new("tenant", "app", ["read"])
            .unwrap()
            .additional_authorize_scopes(["User.Read", "profile"]),
    )
    .await;
    assert_eq!(url.path(), "/tenant/oauth2/v2.0/authorize");
    let query: std::collections::HashMap<_, _> = url.query_pairs().collect();
    assert_eq!(
        query["scope"],
        "api://app/read User.Read profile offline_access"
    );
    assert_eq!(query["prompt"], "select_account");
    assert!(!query.contains_key("resource"));
}

#[tokio::test]
async fn b2c_does_not_request_an_account_picker() {
    let url = authorize(
        AzureProvider::b2c("tenant", "sign_in", "issuer", "app", ["read"])
            .unwrap()
            .authority("https://auth.example.org/")
            .unwrap(),
    )
    .await;
    assert_eq!(url.host_str(), Some("auth.example.org"));
    assert_eq!(
        url.path(),
        "/tenant.onmicrosoft.com/sign_in/oauth2/v2.0/authorize"
    );
    assert!(!url.query_pairs().any(|(k, _)| k == "prompt"));
    assert!(url.query_pairs().any(
        |(k, v)| k == "scope" && v == "https://tenant.onmicrosoft.com/app/read offline_access"
    ));
}

#[test]
fn invalid_configuration_is_rejected_before_sending_requests() {
    let app = || AzureProvider::new("common", "app", ["read"]).unwrap();
    assert!(app().authority("example.org/path").is_err());
    assert!(app().token_issuer("").verifier().is_err());
    assert!(app().allowed_tenants([""]).verifier().is_err());
    assert!(app().on_behalf_of("").is_err());
    assert!(app().on_behalf_of("fixture").is_ok());
}

#[test]
fn fixed_issuer_overrides_the_tenant_default() {
    let verifier = AzureProvider::new("common", "app", ["read"])
        .unwrap()
        .token_issuer("https://issuer.example.com")
        .select_account(false)
        .verifier()
        .unwrap();
    assert_eq!(
        verifier.source_descriptor()["issuer"],
        "https://issuer.example.com"
    );
}

#[tokio::test]
async fn an_explicit_offline_grant_is_not_repeated() {
    let url = authorize(
        AzureProvider::new("tenant", "app", ["read"])
            .unwrap()
            .additional_authorize_scopes(["offline_access", "email"])
            .select_account(false),
    )
    .await;
    assert!(!url.query_pairs().any(|(k, _)| k == "prompt"));
    assert!(
        url.query_pairs()
            .any(|(k, v)| k == "scope" && v == "api://app/read offline_access email")
    );
}

#[tokio::test]
async fn direct_verification_can_require_only_an_audience_and_issuer() {
    let idp = FakeIdp::start().await.unwrap();
    let app = AzureProvider::new("tenant", "app", Vec::<String>::new())
        .unwrap()
        .jwks_uri(&idp.jwks_uri());
    let verifier = app.verifier().unwrap();
    assert_eq!(verifier.scopes_supported(), Vec::<String>::new());
    assert_eq!(verifier.challenge_scopes(None), Vec::<String>::new());
    let token = idp.token(
        &json!({"iss":"https://login.microsoftonline.com/tenant/v2.0","aud":"app","sub":"user"}),
    );
    assert!(verifier.verify_token(&token).await.is_ok());
    assert!(app.proxy("fixture", "https://example.org").is_err());
}

#[test]
fn proxy_filters_oidc_scopes_and_requires_an_api_scope() {
    let app = AzureProvider::new("tenant", "app", ["openid"]).unwrap();
    assert!(app.proxy("fixture", "https://example.org").is_err());
    let mixed = AzureProvider::new("tenant", "app", ["openid", "read"]).unwrap();
    let proxy = mixed
        .proxy("fixture", "https://example.org")
        .unwrap()
        .store(MemoryStore::new())
        .build()
        .unwrap();
    assert_eq!(proxy.required_scopes(), ["read"]);
    assert_eq!(
        mixed.verifier().unwrap().challenge_scopes(None),
        ["openid", "api://app/read"]
    );
}
