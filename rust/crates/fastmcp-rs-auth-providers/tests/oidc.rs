//! Named proxies against the recorded provider documents and a local key set.

use axum::{Router, routing::get};
use fastmcp::{
    auth::{AuthProvider, DynAuthProvider},
    store::MemoryStore,
};
use fastmcp_auth::testing::FakeIdp;
use fastmcp_auth_providers::OidcProvider;
use fastmcp_oauth::{DiscoveryOptions, OAuthProxyBuilder};
use rstest::rstest;
use serde_json::{Value, json};

const AUTH0: &str = include_str!("fixtures/auth0.json");
const AWS: &str = include_str!("fixtures/aws.json");
const OCI: &str = include_str!("fixtures/oci.json");

struct Discovery {
    url: String,
    issuer: String,
    keys: FakeIdp,
    server: tokio::task::JoinHandle<()>,
}

#[expect(clippy::unwrap_used, reason = "invalid fixtures must fail the test")]
impl Discovery {
    async fn start(fixture: &str) -> Self {
        let keys = FakeIdp::start().await.unwrap();
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let issuer = format!("http://{}", listener.local_addr().unwrap());
        let path = "/.well-known/openid-configuration";
        let mut document: Value = serde_json::from_str(fixture).unwrap();
        document["issuer"] = json!(issuer);
        document["jwks_uri"] = json!(keys.jwks_uri());
        let body = document.to_string();
        let app = Router::new().route(path, get(move || async move { body }));
        let server = tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
        Self {
            url: format!("{issuer}{path}"),
            issuer,
            keys,
            server,
        }
    }

    fn token(&self, mut claims: Value) -> String {
        let mut fields = json!({"iss": self.issuer,"sub":"user","scope":"openid"});
        fields
            .as_object_mut()
            .unwrap()
            .append(claims.as_object_mut().unwrap());
        self.keys.token(&fields)
    }
}

impl Drop for Discovery {
    fn drop(&mut self) {
        self.server.abort();
    }
}

#[expect(clippy::unwrap_used, reason = "an invalid proxy must fail the test")]
fn finish(builder: OAuthProxyBuilder) -> (fastmcp_oauth::OAuthProxy, DynAuthProvider) {
    let mut verifier = None;
    let proxy = builder
        .map_verifier(|v| {
            verifier = Some(v.clone());
            v
        })
        .upstream_client_secret("fixture")
        .store(MemoryStore::new())
        .build()
        .unwrap();
    (proxy, verifier.unwrap())
}

#[tokio::test]
async fn cognito_requires_the_app_client_even_when_the_audience_matches() {
    let idp = Discovery::start(AWS).await;
    let builder = OidcProvider::aws_cognito_at(&idp.url)
        .discover("app", "https://mcp.example.com")
        .await
        .unwrap();
    let (proxy, verifier) = finish(builder);
    assert_eq!(proxy.required_scopes(), ["openid"]);
    let good = idp.token(json!({"client_id":"app","username":"sam","email":"private"}));
    let token = verifier.verify_token(&good).await.unwrap();
    assert_eq!(
        json!(token.claims),
        json!({"sub":"user","username":"sam","cognito:groups":[]})
    );
    assert_eq!(token.scopes, ["openid"]);
    let other = idp.token(json!({"aud":"app","client_id":"other"}));
    assert!(verifier.verify_token(&other).await.is_err());
    let missing = idp.token(json!({"aud":"app"}));
    assert!(verifier.verify_token(&missing).await.is_err());
    let no_scope = idp.token(json!({"client_id":"app","scope":"read"}));
    assert!(verifier.verify_token(&no_scope).await.is_err());
}

#[rstest]
#[case::auth0(AUTH0, |url: &str| OidcProvider::auth0(url, "notes").unwrap())]
#[case::oci(OCI, |url: &str| OidcProvider::oci(url, Some("notes")))]
#[tokio::test]
async fn an_api_audience_and_explicit_scopes_replace_the_defaults(
    #[case] fixture: &str,
    #[case] profile: fn(&str) -> OidcProvider,
) {
    let idp = Discovery::start(fixture).await;
    let builder = profile(&idp.url)
        .required_scopes(["read"])
        .discovery(DiscoveryOptions::new())
        .discover("app", "https://mcp.example.com")
        .await
        .unwrap();
    let (proxy, verifier) = finish(builder);
    assert_eq!(proxy.required_scopes(), ["read"]);
    let accepted = idp.token(json!({"aud":"notes","scope":"read"}));
    assert!(verifier.verify_token(&accepted).await.is_ok());
    let unrelated = idp.token(json!({"aud":"other","scope":"read"}));
    assert!(verifier.verify_token(&unrelated).await.is_err());
}

#[tokio::test]
async fn oracle_accepts_tokens_without_an_audience_by_default() {
    let idp = Discovery::start(OCI).await;
    let builder = OidcProvider::oci(&idp.url, None)
        .discover("app", "https://mcp.example.com")
        .await
        .unwrap();
    let (proxy, verifier) = finish(builder);
    assert_eq!(proxy.required_scopes(), ["openid"]);
    assert!(verifier.verify_token(&idp.token(json!({}))).await.is_ok());
}

#[test]
fn auth0_requires_an_api_audience() {
    assert!(OidcProvider::auth0("https://example.org", "").is_err());
}

#[rstest]
#[case::default(None, "eu-central-1")]
#[case::regional(Some("us-east-2"), "us-east-2")]
fn cognito_builds_the_pool_url(#[case] region: Option<&str>, #[case] expected: &str) {
    let profile = OidcProvider::aws_cognito("pool_1", region).unwrap();
    assert_eq!(
        profile.config_url(),
        format!(
            "https://cognito-idp.{expected}.amazonaws.com/pool_1/.well-known/openid-configuration"
        )
    );
}

#[rstest]
#[case("", None)]
#[case("pool/other", None)]
#[case("pool", Some("test.example.com"))]
fn cognito_needs_a_pool_and_region(#[case] pool: &str, #[case] region: Option<&str>) {
    assert!(OidcProvider::aws_cognito(pool, region).is_err());
}

#[tokio::test]
async fn custom_verifiers_replace_cognito_scope_and_app_checks() {
    let idp = Discovery::start(AWS).await;
    let jwt = fastmcp_auth::JwtVerifier::builder()
        .issuer(&idp.issuer)
        .jwks_uri(idp.keys.jwks_uri())
        .required_scopes(["custom"])
        .build()
        .unwrap();
    let builder = OidcProvider::aws_cognito_at(&idp.url)
        .verifier(jwt)
        .discover("app", "https://mcp.example.com")
        .await
        .unwrap();
    let (proxy, verifier) = finish(builder);
    assert_eq!(proxy.required_scopes(), ["custom"]);
    let other = idp.token(json!({"client_id":"other","scope":"custom"}));
    assert!(verifier.verify_token(&other).await.is_ok());
}

#[tokio::test]
async fn a_pool_can_serve_several_client_ids_and_keep_group_membership() {
    let keys = FakeIdp::start().await.unwrap();
    let jwt = fastmcp_auth::JwtVerifier::builder()
        .issuer(keys.url())
        .jwks_uri(keys.jwks_uri())
        .build()
        .unwrap();
    let verifier = fastmcp_auth_providers::AwsCognitoTokenVerifier::new(jwt, ["web", "mobile"]);
    assert_eq!(verifier.source_descriptor()["issuer"], keys.url());
    let raw = keys.token(
        &json!({"iss":keys.url(),"client_id":"mobile","sub":"sam","cognito:groups":["admin"]}),
    );
    let token = verifier.verify_token(&raw).await.unwrap();
    assert_eq!(
        json!(token.claims),
        json!({"sub":"sam","username":null,"cognito:groups":["admin"]})
    );
}

#[tokio::test]
async fn a_profile_surfaces_discovery_errors() {
    let result = OidcProvider::oci("", None)
        .discover("app", "https://mcp.example.com")
        .await;
    assert!(result.is_err());
}
