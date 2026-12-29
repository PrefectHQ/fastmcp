//! fastmcp-sdk-auth verifies tokens when `jsonwebtoken` has both of its
//! crypto backends on and no process-wide provider is installed, which
//! would make `jsonwebtoken`'s own verification panic.

use fastmcp::auth::AuthProvider;
use fastmcp_auth::{Algorithm, JwtVerifier};

const SECRET: &str = "a shared secret of some length";

/// `{"sub":"user-1","aud":"https://api.example.com/mcp"}`, signed with
/// HS256 and [`SECRET`] outside `jsonwebtoken`, which cannot sign here
/// without a provider.
const TOKEN: &str = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJ1c2VyLTEiLCJhdWQiOiJodHRwczovL2FwaS5leGFtcGxlLmNvbS9tY3AifQ.MGcqBP7spePlxazqAuF-CjciLxwGTX_Tj2TdadayFlU";

#[tokio::test]
async fn a_token_verifies_with_both_backends_on_and_no_provider() {
    let verifier = JwtVerifier::builder()
        .public_key(SECRET)
        .algorithm(Algorithm::HS256)
        .audience("https://api.example.com/mcp")
        .build()
        .unwrap();

    let access = verifier.verify_token(TOKEN).await.unwrap();

    assert_eq!(access.client_id, "user-1");
    assert!(jsonwebtoken::crypto::CryptoProvider::try_get_default().is_none());
}
