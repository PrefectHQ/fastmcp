//! Vendor defaults, scope checks and route bindings.
use crate::{ConfigError, RemoteProvider, RemoteProviderBuilder};
use axum::{
    body::{Body, to_bytes},
    http::Request,
};
use fastmcp::auth::AuthProvider;
use fastmcp_auth::{
    Algorithm, IntrospectionTokenVerifier, JwtVerifier, StaticToken, StaticTokenVerifier, source_id,
};
use fastmcp_oauth::OidcConfiguration;
use rstest::rstest;
use serde_json::{Value, json};
use tower::ServiceExt;

#[test]
fn keycloak_requires_openid_by_default() {
    let provider = RemoteProvider::keycloak("https://keycloak.example.com/realms/myrealm")
        .base_url("https://api.example.com")
        .build()
        .unwrap();
    assert_eq!(provider.required_scopes(), ["openid"]);
    assert_eq!(provider.routes("/mcp").len(), 1);
}

fn document(raw: &str) -> OidcConfiguration {
    serde_json::from_str(raw).unwrap()
}

const BASE: &str = "https://api.example.com";

/// Rebuild the verifier identity from the recorded issuer and endpoints
/// independently of the formulas in the vendor constructors.
fn recorded_source(raw: &str) -> String {
    let doc = document(raw);
    let issuer = doc.issuer.unwrap();
    let Some(keys) = doc.jwks_uri else {
        let verifier = IntrospectionTokenVerifier::builder(
            doc.introspection_endpoint.unwrap(),
            "id",
            "fixture",
        )
        .build()
        .unwrap();
        return source_id(&verifier);
    };
    let jwt = JwtVerifier::builder().jwks_uri(keys);
    let verifier = match issuer.as_str() {
        "https://api.descope.com/v1/apps/P2abc123" => jwt,
        "https://your-env.scalekit.com/resources/res_92015146095" => {
            jwt.issuer("https://your-env.scalekit.com").issuer(issuer)
        }
        _ => jwt.issuer(issuer),
    };
    source_id(&verifier.build().unwrap())
}

#[rstest]
#[case(
    RemoteProvider::keycloak("https://keycloak.example.com/realms/myrealm/").audience("notes"),
    include_str!("../tests/fixtures/keycloak.json"),
    1
)]
#[case(
    RemoteProvider::authkit("https://your-app.authkit.app/"),
    include_str!("../tests/fixtures/authkit.json"),
    2
)]
#[case(
    RemoteProvider::authplane("https://auth.example.com/").algorithm(Algorithm::RS256),
    include_str!("../tests/fixtures/authplane.json"),
    1
)]
#[case(
    RemoteProvider::supabase("https://abc123.supabase.co/"),
    include_str!("../tests/fixtures/supabase.json"),
    2
)]
#[case(
    RemoteProvider::scalekit("https://your-env.scalekit.com/", "res_92015146095").unwrap(),
    include_str!("../tests/fixtures/scalekit.json"),
    2
)]
#[case(
    RemoteProvider::auth0_mcp(&document(include_str!("../tests/fixtures/auth0.json"))).unwrap(),
    include_str!("../tests/fixtures/auth0.json"),
    2
)]
#[case(
    RemoteProvider::descope("api.descope.com", "P2abc123").unwrap(),
    include_str!("../tests/fixtures/descope.json"),
    2
)]
#[case(
    RemoteProvider::propelauth("https://auth.example.com/", "id", "fixture").unwrap(),
    include_str!("../tests/fixtures/propelauth.json"),
    2
)]
#[tokio::test]
async fn vendor_metadata(
    #[case] builder: RemoteProviderBuilder,
    #[case] raw: &str,
    #[case] count: usize,
) {
    let provider = builder
        .base_url(BASE)
        .resource_base_url("https://public.example.com")
        .required_scopes(["read"])
        .scopes_supported(["read", "write"])
        .resource_name("Notes")
        .resource_documentation("https://docs.example.com/notes")
        .http_client(reqwest::Client::new())
        .build()
        .unwrap();
    assert_eq!(provider.challenge_scopes(None), ["read"]);
    assert_eq!(provider.scopes_supported(), ["read", "write"]);
    assert_eq!(
        provider.resource_url("/notes").unwrap(),
        "https://public.example.com/notes"
    );
    assert_eq!(
        provider.source_descriptor()["token_verifier"],
        recorded_source(raw)
    );
    let routes = provider.routes("/notes");
    assert_eq!(routes.len(), count);
    let response = routes[0]
        .handler()
        .clone()
        .oneshot(Request::new(Body::empty()))
        .await
        .unwrap();
    let body: Value =
        serde_json::from_slice(&to_bytes(response.into_body(), 8192).await.unwrap()).unwrap();
    assert_eq!(
        body,
        json!({
            "resource":"https://public.example.com/notes",
            "authorization_servers":[document(raw).issuer.unwrap().trim_end_matches('/')],
            "scopes_supported":["read","write"],
            "bearer_methods_supported":["header"],
            "resource_name":"Notes",
            "resource_documentation":"https://docs.example.com/notes"
        })
    );
}

#[tokio::test]
async fn custom_verifier_owns_its_audience_and_scopes() {
    let verifier = StaticTokenVerifier::new([("local", StaticToken::new("client", ["read"]))])
        .required_scopes(["read"]);
    let provider = RemoteProvider::authplane("https://auth.example.com")
        .base_url(BASE)
        .verifier(verifier)
        .build()
        .unwrap();
    assert_eq!(provider.required_scopes(), ["read"]);
    assert_eq!(
        provider.verify_token("local").await.unwrap().client_id,
        "client"
    );
    assert!(provider.verify_token("missing").await.is_err());
}

#[test]
fn invalid_settings() {
    assert!(
        RemoteProvider::keycloak("https://issuer.example")
            .build()
            .is_err()
    );
    assert!(
        RemoteProvider::authplane("https://issuer.example")
            .algorithm(Algorithm::HS256)
            .base_url(BASE)
            .build()
            .is_err()
    );
    assert!(
        RemoteProvider::keycloak("https://issuer.example")
            .algorithm(Algorithm::ES256)
            .base_url(BASE)
            .build()
            .is_err()
    );
    assert!(
        RemoteProvider::authkit("https://issuer.example")
            .audience("other")
            .base_url(BASE)
            .build()
            .is_err()
    );
    assert!(RemoteProvider::auth0_mcp(&OidcConfiguration::default()).is_err());
    assert!(RemoteProvider::scalekit("https://issuer.example", "").is_err());
    assert!(RemoteProvider::propelauth("https://issuer.example", "", "").is_err());
    assert!(matches!(
        RemoteProvider::descope_config("bad"),
        Err(ConfigError::Invalid(_))
    ));
}

fn custom_authplane() -> RemoteProviderBuilder {
    let verifier =
        StaticTokenVerifier::new([("local", StaticToken::new("client", ["read", "write"]))])
            .required_scopes(["read"]);
    RemoteProvider::authplane("https://auth.example.com")
        .base_url(BASE)
        .verifier(verifier)
        .required_scopes(["write"])
}

#[rstest]
#[case(custom_authplane(), vec!["write"])]
#[case(custom_authplane().scopes_supported(Vec::<String>::new()), vec![])]
#[case(custom_authplane().scopes_supported(["other"]), vec!["other"])]
#[tokio::test]
async fn authplane_advertises_required_scopes_unless_overridden(
    #[case] builder: RemoteProviderBuilder,
    #[case] expected: Vec<&str>,
) {
    let provider = builder.build().unwrap();
    let response = provider.routes("/mcp")[0]
        .handler()
        .clone()
        .oneshot(Request::new(Body::empty()))
        .await
        .unwrap();
    let body: Value =
        serde_json::from_slice(&to_bytes(response.into_body(), 8192).await.unwrap()).unwrap();
    assert_eq!(body["scopes_supported"], json!(expected));
    assert_eq!(provider.required_scopes(), ["write"]);
    assert_eq!(provider.scopes_supported(), expected);
}

#[tokio::test]
async fn signed_token_follows_the_mounted_audience_and_permission_claims() {
    let config = document(include_str!("../tests/fixtures/auth0.json"));
    let provider = RemoteProvider::auth0_mcp(&config)
        .unwrap()
        .base_url(BASE)
        .resource_base_url("https://public.example.com")
        .required_scopes(["read", "write"])
        .build()
        .unwrap();
    let keys = fastmcp_auth::testing::RsaKeyPair::generate("tenant");
    let verifier = JwtVerifier::builder()
        .public_key(keys.public_key_pem())
        .permissions_claim("permissions")
        .resource_audience(provider.binding.as_ref().unwrap().subscribe())
        .required_scopes(provider.required_scopes())
        .build()
        .unwrap();
    let old = keys.token(
        &json!({"aud":"https://public.example.com/mcp","scope":"read","permissions":"write"}),
    );
    let current = keys.token(
        &json!({"aud":["https://public.example.com/notes"],"scp":["read"],"permissions":["write"]}),
    );
    assert!(verifier.verify_token(&old).await.is_ok());
    assert!(verifier.verify_token(&current).await.is_err());
    provider.routes("/notes");
    assert!(verifier.verify_token(&old).await.is_err());
    assert_eq!(
        verifier.verify_token(&current).await.unwrap().scopes,
        ["read", "write"]
    );
    let missing = keys.token(
        &json!({"aud":"https://public.example.com/notes","scope":"read","permissions":false}),
    );
    assert!(verifier.verify_token(&missing).await.is_err());
}
