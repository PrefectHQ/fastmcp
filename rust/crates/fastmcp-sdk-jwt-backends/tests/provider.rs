//! fastmcp-sdk-auth verifies with `aws-lc-rs` itself and leaves
//! `jsonwebtoken`'s process-wide provider to the application, which may
//! install the one it wants after building a verifier.

use fastmcp::auth::AuthProvider;
use fastmcp_auth::{Algorithm, JwtVerifier};
use jsonwebtoken::{EncodingKey, Header, crypto::rust_crypto};
use serde_json::json;

const SECRET: &str = "a shared secret of some length";

#[tokio::test]
async fn the_application_chooses_the_process_provider() {
    let verifier = JwtVerifier::builder()
        .public_key(SECRET)
        .algorithm(Algorithm::HS256)
        .audience("https://api.example.com/mcp")
        .build()
        .unwrap();

    let installed = rust_crypto::DEFAULT_PROVIDER.install_default();

    let key = EncodingKey::from_secret(SECRET.as_bytes()).unwrap();
    let claims = json!({"sub": "user-1", "aud": "https://api.example.com/mcp"});
    let token = jsonwebtoken::encode(&Header::default(), &claims, &key).unwrap();
    assert!(installed.is_ok());
    assert_eq!(
        verifier.verify_token(&token).await.unwrap().client_id,
        "user-1"
    );
}
