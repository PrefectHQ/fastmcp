//! Auth0 scope and mounted audience behavior with a real signing key.
use fastmcp::auth::AuthProvider;
use fastmcp_auth::{JwtVerifier, testing::RsaKeyPair};
use serde_json::json;
use tokio::sync::watch;

#[tokio::test]
async fn auth0_permissions_and_mounted_resource() {
    let keys = RsaKeyPair::generate("tenant");
    let (binding, audience) = watch::channel("https://api.example.com/mcp".to_owned());
    let verifier = JwtVerifier::builder()
        .public_key(keys.public_key_pem())
        .resource_audience(audience)
        .permissions_claim("permissions")
        .required_scopes(["read", "write"])
        .build()
        .unwrap();
    let token = keys.token(
        &json!({"aud":["https://api.example.com/mcp"],"scp":"read","permissions":["write",true,5]}),
    );
    assert_eq!(
        verifier.verify_token(&token).await.unwrap().scopes,
        ["read", "write", "True", "5"]
    );
    binding.send_replace("other".into());
    assert!(verifier.verify_token(&token).await.is_err());
    let token = keys.token(&json!({"aud":"other","permissions":"read write"}));
    assert!(verifier.verify_token(&token).await.is_ok());
    let token = keys.token(&json!({"aud":"other","scope":"read"}));
    assert!(verifier.verify_token(&token).await.is_err());
}
