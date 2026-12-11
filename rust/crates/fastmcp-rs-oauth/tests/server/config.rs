//! The server's configuration: what `build` refuses, the metadata each
//! option writes, the routes, and the `AuthProvider` answers.

use fastmcp::auth::{AuthProvider as _, VerifyError};
use fastmcp_oauth::{AuthorizationServer, AuthorizationServerBuilder, ClientRegistrationOptions};
use rstest::rstest;
use serde_json::{Value, json};

use crate::support::{
    Behavior, Fixture, get, public_client, register, router, routes_of, send, server, tokens,
};

fn at(base: &str) -> AuthorizationServerBuilder<Fixture> {
    AuthorizationServer::builder(Fixture::default(), base)
}

#[rstest]
#[case::base_not_a_url(at("nope"), "base_url \"nope\" is not an http or https URL")]
#[case::base_not_web(
    at("ftp://localhost/"),
    "base_url \"ftp://localhost/\" is not an http or https URL"
)]
#[case::issuer_not_a_url(at("https://a.example").issuer_url("x"), "issuer_url \"x\" is not an http or https URL")]
#[case::resource_not_a_url(
    at("https://a.example").resource_base_url("mailto:me@example.com"),
    "resource_base_url \"mailto:me@example.com\" is not an http or https URL"
)]
#[case::documentation_not_a_url(
    at("https://a.example").service_documentation_url(""),
    "service_documentation_url \"\" is not an http or https URL"
)]
#[case::base_not_https(at("http://a.example"), "Issuer URL must be HTTPS")]
#[case::issuer_not_https(at("https://a.example").issuer_url("http://a.example"), "Issuer URL must be HTTPS")]
#[case::fragment(at("https://a.example/#f"), "Issuer URL must not have a fragment")]
#[case::query(
    at("https://a.example/?q=1"),
    "Issuer URL must not have a query string"
)]
fn build_refuses_a_bad_configuration(
    #[case] builder: AuthorizationServerBuilder<Fixture>,
    #[case] message: &str,
) {
    assert_eq!(builder.build().unwrap_err().to_string(), message);
}

#[rstest]
#[case::localhost("http://localhost:8000")]
#[case::ipv4_loopback("http://127.0.0.1:8000")]
#[case::ipv6_loopback("http://[::1]:8000")]
#[case::empty_fragment_and_query("https://a.example/?#")]
#[case::padded(" https://a.example ")]
fn build_accepts_a_local_or_https_issuer(#[case] base: &str) {
    assert!(at(base).build().is_ok());
}

/// The metadata document of `builder`'s server, as JSON and as the
/// members in the order it writes them.
async fn metadata(builder: AuthorizationServerBuilder<Fixture>) -> (Value, Vec<String>) {
    let server = builder.build().unwrap();
    let routes = router(server.routes("/mcp"));
    let answer = send(&routes, get("/.well-known/oauth-authorization-server")).await;
    let document = answer.json();
    let mut members: Vec<String> = document.as_object().unwrap().keys().cloned().collect();
    members.sort_by_key(|member| answer.body.find(&format!("\"{member}\":")));
    (document, members)
}

#[tokio::test]
async fn the_least_metadata_has_only_the_required_members() {
    let (document, _) = metadata(at("https://a.example/")).await;
    let expected = json!({
        "issuer": "https://a.example/",
        "authorization_endpoint": "https://a.example/authorize",
        "token_endpoint": "https://a.example/token",
        "response_types_supported": ["code"],
        "grant_types_supported": ["authorization_code", "refresh_token"],
        "token_endpoint_auth_methods_supported": ["client_secret_post", "client_secret_basic"],
        "code_challenge_methods_supported": ["S256"],
        "authorization_response_iss_parameter_supported": true,
    });
    assert_eq!(document, expected);
}

#[tokio::test]
async fn every_option_writes_its_metadata_in_the_sdks_order() {
    let registration = ClientRegistrationOptions::new().valid_scopes(["read"]);
    let builder = at("https://a.example/mcp/")
        .issuer_url("https://issuer.example")
        .client_registration(registration)
        .service_documentation_url("https://docs.example")
        .revocation(true)
        .issuer_in_redirects(true)
        .identity_assertion(true)
        .token_endpoint_auth_methods(["none"]);
    let (document, members) = metadata(builder).await;
    let expected = json!({
        "issuer": "https://issuer.example/",
        "authorization_endpoint": "https://a.example/mcp/authorize",
        "token_endpoint": "https://a.example/mcp/token",
        "registration_endpoint": "https://a.example/mcp/register",
        "scopes_supported": ["read"],
        "response_types_supported": ["code"],
        "grant_types_supported": [
            "authorization_code",
            "refresh_token",
            "urn:ietf:params:oauth:grant-type:jwt-bearer"
        ],
        "token_endpoint_auth_methods_supported": ["none"],
        "service_documentation": "https://docs.example/",
        "revocation_endpoint": "https://a.example/mcp/revoke",
        "revocation_endpoint_auth_methods_supported": ["client_secret_post", "client_secret_basic"],
        "code_challenge_methods_supported": ["S256"],
        "authorization_response_iss_parameter_supported": true,
        "authorization_grant_profiles_supported": ["urn:ietf:params:oauth:grant-profile:id-jag"],
    });
    assert_eq!(document, expected);
    assert_eq!(
        members,
        [
            "issuer",
            "authorization_endpoint",
            "token_endpoint",
            "registration_endpoint",
            "scopes_supported",
            "response_types_supported",
            "grant_types_supported",
            "token_endpoint_auth_methods_supported",
            "service_documentation",
            "revocation_endpoint",
            "revocation_endpoint_auth_methods_supported",
            "code_challenge_methods_supported",
            "authorization_response_iss_parameter_supported",
            "authorization_grant_profiles_supported",
        ]
    );
}

fn paths(routes: &[fastmcp::auth::AuthRoute]) -> Vec<(&str, bool)> {
    routes.iter().map(|r| (r.path(), r.is_public())).collect()
}

#[test]
fn the_routes_follow_the_options() {
    let least = at("https://a.example").build().unwrap();
    let most = server(Behavior::Normal);
    assert_eq!(
        paths(&least.routes("/mcp")),
        [
            ("/.well-known/oauth-authorization-server", true),
            ("/authorize", false),
            ("/token", false),
            ("/.well-known/oauth-protected-resource/mcp", true),
        ]
    );
    assert_eq!(
        paths(&most.routes("/mcp")),
        [
            ("/.well-known/oauth-authorization-server", true),
            ("/authorize", false),
            ("/token", false),
            ("/register", false),
            ("/revoke", false),
            ("/.well-known/oauth-protected-resource/mcp", true),
        ]
    );
}

#[rstest]
#[case::root_issuer(
    "https://a.example",
    &[
        "/.well-known/oauth-authorization-server",
        "/.well-known/openid-configuration",
        "/.well-known/oauth-protected-resource/mcp",
    ]
)]
#[case::path_issuer(
    "https://a.example/auth/",
    &[
        "/.well-known/oauth-authorization-server/auth",
        "/.well-known/openid-configuration/auth",
        "/.well-known/openid-configuration",
        "/.well-known/oauth-protected-resource/auth/mcp",
    ]
)]
fn the_well_known_routes_follow_the_issuer_path(#[case] base: &str, #[case] expected: &[&str]) {
    let server = at(base).build().unwrap();
    let routes = server.well_known_routes("/mcp");
    let found: Vec<&str> = routes.iter().map(fastmcp::auth::AuthRoute::path).collect();
    assert_eq!(found, expected);
    assert!(routes.iter().all(fastmcp::auth::AuthRoute::is_public));
}

#[tokio::test]
async fn the_protected_resource_metadata_names_the_issuer_and_scopes() {
    let server = server(Behavior::Normal);
    let routes = router(server.routes("/mcp"));
    let document = send(&routes, get("/.well-known/oauth-protected-resource/mcp"))
        .await
        .json();
    assert_eq!(document["resource"], "http://localhost:8000/mcp");
    assert_eq!(
        document["authorization_servers"],
        json!(["http://localhost:8000/"])
    );
    assert_eq!(document["scopes_supported"], json!(["read", "write"]));
}

#[rstest]
#[case::registration_scopes(
    at("https://a.example").client_registration(ClientRegistrationOptions::new().valid_scopes(["a"])).required_scopes(["r"]),
    &["a"]
)]
#[case::required_scopes(at("https://a.example").required_scopes(["r"]), &["r"])]
#[case::registration_without_scopes(
    at("https://a.example").client_registration(ClientRegistrationOptions::new()).required_scopes(["r"]),
    &["r"]
)]
fn scopes_supported_prefers_the_registration_scopes(
    #[case] builder: AuthorizationServerBuilder<Fixture>,
    #[case] expected: &[&str],
) {
    assert_eq!(builder.build().unwrap().scopes_supported(), expected);
}

#[test]
fn required_scopes_are_the_options() {
    let server = at("https://a.example")
        .required_scopes(["r", "s"])
        .build()
        .unwrap();
    assert_eq!(server.required_scopes(), ["r", "s"]);
}

#[rstest]
#[case::base("https://a.example/", None, "https://a.example/mcp")]
#[case::resource_base(
    "https://a.example/",
    Some("https://r.example/api"),
    "https://r.example/api/mcp"
)]
fn the_resource_url_is_under_the_resource_base(
    #[case] base: &str,
    #[case] resource_base: Option<&str>,
    #[case] expected: &str,
) {
    let builder = at(base);
    let builder = match resource_base {
        Some(url) => builder.resource_base_url(url),
        None => builder,
    };
    let server = builder.build().unwrap();
    assert_eq!(server.resource_url("/mcp").as_deref(), Some(expected));
}

#[tokio::test]
async fn a_clone_shares_the_provider() {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    let issued = tokens(&routes_of(&server), "c").await;
    let clone = server.clone();
    let access = issued["access_token"].as_str().unwrap();
    assert!(clone.verify_token(access).await.is_ok());
}

#[test]
fn the_issuer_is_the_base_url_unless_set() {
    let server = at("https://a.example").build().unwrap();
    let other = at("https://a.example")
        .issuer_url("https://i.example/x")
        .build()
        .unwrap();
    assert_eq!(server.issuer(), "https://a.example/");
    assert_eq!(other.issuer(), "https://i.example/x");
}

#[tokio::test]
async fn verify_token_accepts_a_token_the_provider_issued() {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    let issued = tokens(&routes_of(&server), "c").await;
    let access = issued["access_token"].as_str().unwrap();
    let token = server.verify_token(access).await.unwrap();
    assert_eq!(token.client_id, "c");
}

#[tokio::test]
async fn verify_token_refuses_an_unknown_token() {
    let error = server(Behavior::Normal)
        .verify_token("nope")
        .await
        .unwrap_err();
    assert!(
        matches!(error, VerifyError::Invalid(reason) if reason == "the provider does not know the token")
    );
}

#[tokio::test]
async fn verify_token_is_unavailable_when_the_provider_fails() {
    let error = server(Behavior::Fail("load_access_token"))
        .verify_token("t")
        .await
        .unwrap_err();
    assert!(matches!(error, VerifyError::Unavailable(_)));
}
