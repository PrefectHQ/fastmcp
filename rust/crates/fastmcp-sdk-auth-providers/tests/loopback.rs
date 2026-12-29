//! Auth0's full verification path with a loopback key set.

use fastmcp::auth::AuthProvider;
use fastmcp_auth::testing::FakeIdp;
use fastmcp_auth_providers::RemoteProvider;
use fastmcp_oauth::OidcConfiguration;
use serde_json::json;

#[tokio::test]
async fn auth0_checks_the_signed_token_against_the_mounted_resource() {
    let idp = FakeIdp::start().await.unwrap();
    let mut config: OidcConfiguration =
        serde_json::from_str(include_str!("fixtures/auth0.json")).unwrap();
    config.issuer = Some(format!("{}/", idp.url()));
    config.jwks_uri = Some(idp.jwks_uri());
    let provider = RemoteProvider::auth0_mcp(&config)
        .unwrap()
        .base_url("https://api.example.com")
        .required_scopes(["read", "write"])
        .build()
        .unwrap();
    let original = idp.token(&json!({
        "iss": config.issuer,
        "aud": "https://api.example.com/mcp",
        "scope": "read",
        "permissions": "write"
    }));
    assert!(provider.verify_token(&original).await.is_ok());
    provider.routes("/notes");
    assert!(provider.verify_token(&original).await.is_err());
    let current = idp.token(&json!({
        "iss": config.issuer,
        "aud": ["https://api.example.com/notes"],
        "scp": "read",
        "permissions": ["write"]
    }));
    assert_eq!(
        provider.verify_token(&current).await.unwrap().scopes,
        ["read", "write"]
    );
    let missing = idp
        .token(&json!({"iss":config.issuer,"aud":"https://api.example.com/notes","scope":"read"}));
    assert!(provider.verify_token(&missing).await.is_err());
    let wrong_issuer = idp.token(
        &json!({"iss":idp.url(),"aud":"https://api.example.com/notes","permissions":"read write"}),
    );
    assert!(provider.verify_token(&wrong_issuer).await.is_err());
    assert_eq!(idp.requests(&idp.jwks_uri()), 1);
}
