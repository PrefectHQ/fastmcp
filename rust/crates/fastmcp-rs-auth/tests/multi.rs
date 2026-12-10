//! `MultiAuth`: its configuration, the order it tries its sources in, and
//! what it delegates to its server.

use axum::routing::get;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider, AuthRoute, VerifyError},
};
use fastmcp_auth::{
    Algorithm, JwtVerifier, MultiAuth, MultiAuthBuilder, StaticToken, StaticTokenVerifier,
    source_id,
};
use rstest::rstest;

fn tokens(token: &str) -> StaticTokenVerifier {
    StaticTokenVerifier::new([(
        token,
        StaticToken::new("client-1", ["read"]).subject("user-1"),
    )])
}

/// A source that cannot tell, such as an introspection endpoint that is
/// down, with optional scopes, a resource, and a route.
struct Down {
    scopes: Vec<String>,
}

impl AuthProvider for Down {
    fn verify_token(
        &self,
        _token: &str,
    ) -> impl Future<Output = Result<AccessToken, VerifyError>> + Send {
        std::future::ready(Err(VerifyError::unavailable("the endpoint is down")))
    }

    fn required_scopes(&self) -> Vec<String> {
        self.scopes.clone()
    }

    fn challenge_scopes(&self, required: Option<&[String]>) -> Vec<String> {
        let mut scopes = required.map_or_else(|| self.scopes.clone(), <[String]>::to_vec);
        scopes.push("offline".to_owned());
        scopes
    }

    fn resource_url(&self, mcp_path: &str) -> Option<String> {
        Some(format!("https://server.example.com{mcp_path}"))
    }

    fn routes(&self, _mcp_path: &str) -> Vec<AuthRoute> {
        vec![AuthRoute::new("/login", get(|| async { "login" }))]
    }
}

fn down() -> Down {
    Down {
        scopes: vec!["read".to_owned()],
    }
}

#[rstest]
#[case::nothing(
    MultiAuth::builder(),
    "MultiAuth requires at least a server or one verifier"
)]
#[case::blank_id(MultiAuth::builder().named_verifier(" ", tokens("a")), "MultiAuth source IDs must be nonempty strings without outer whitespace")]
#[case::padded_id(MultiAuth::builder().named_server(" a", down()), "MultiAuth source IDs must be nonempty strings without outer whitespace")]
#[case::repeated_id(
    MultiAuth::builder().named_verifier("a", tokens("a")).named_verifier("a", tokens("b")),
    "MultiAuth source IDs must be unique; name each distinct source explicitly"
)]
#[case::same_configuration(
    MultiAuth::builder().verifier(tokens("a")).verifier(tokens("b")),
    "MultiAuth source IDs must be unique; name each distinct source explicitly"
)]
#[case::base_url(MultiAuth::builder().verifier(tokens("a")).base_url("api"), "base_url \"api\" is not an http or https URL")]
fn configurations_that_cannot_work_are_refused(
    #[case] builder: MultiAuthBuilder,
    #[case] message: &str,
) {
    assert_eq!(builder.build().unwrap_err().to_string(), message);
}

#[tokio::test]
async fn a_later_source_verifies_what_an_earlier_one_refuses() {
    let multi = MultiAuth::builder()
        .named_verifier("a", tokens("a"))
        .named_verifier("b", tokens("b"))
        .build()
        .unwrap();

    let verified = multi.verify_token("b").await.unwrap();

    assert_eq!(
        (
            verified.client_id.as_str(),
            verified.original_client_id.as_deref()
        ),
        (r#"["b","client-1",null,"user-1"]"#, Some("client-1"))
    );
}

#[tokio::test]
async fn a_source_that_cannot_tell_does_not_stop_the_others() {
    let multi = MultiAuth::builder()
        .server(down())
        .named_verifier("b", tokens("b"))
        .build()
        .unwrap();

    assert!(multi.verify_token("b").await.is_ok());
}

#[tokio::test]
async fn a_source_that_cannot_tell_makes_an_unverified_token_unavailable() {
    let multi = MultiAuth::builder()
        .server(down())
        .verifier(tokens("b"))
        .build()
        .unwrap();

    let result = multi.verify_token("nope").await;

    assert!(
        matches!(result, Err(VerifyError::Unavailable(_))),
        "{result:?}"
    );
}

#[tokio::test]
async fn a_token_no_source_verifies_is_invalid() {
    let multi = MultiAuth::builder().verifier(tokens("a")).build().unwrap();

    let result = multi.verify_token("nope").await;

    assert!(matches!(result, Err(VerifyError::Invalid(_))), "{result:?}");
}

#[tokio::test]
async fn a_token_with_an_issuer_list_is_skipped() {
    let key = "a shared secret of some length";
    let verifier = JwtVerifier::builder()
        .public_key(key)
        .algorithm(Algorithm::HS256)
        .build()
        .unwrap();
    let multi = MultiAuth::builder().verifier(verifier).build().unwrap();
    // The verifier leaves jsonwebtoken's process provider alone, and
    // encoding needs one when the workspace turns on both backends.
    let _ = jsonwebtoken::crypto::aws_lc::DEFAULT_PROVIDER.install_default();
    let token = jsonwebtoken::encode(
        &jsonwebtoken::Header::default(),
        &serde_json::json!({"iss": ["a"], "sub": "user-1"}),
        &jsonwebtoken::EncodingKey::from_secret(key.as_bytes()).unwrap(),
    )
    .unwrap();

    let result = multi.verify_token(&token).await;

    assert!(matches!(result, Err(VerifyError::Invalid(_))), "{result:?}");
}

#[test]
fn a_server_chooses_the_scopes_resource_and_routes() {
    let multi = MultiAuth::builder()
        .server(down())
        .verifier(tokens("a"))
        .build()
        .unwrap();

    assert_eq!(
        (
            multi.required_scopes(),
            multi.scopes_supported(),
            multi.challenge_scopes(None)
        ),
        (
            vec!["read".to_owned()],
            vec!["read".to_owned()],
            vec!["read".to_owned(), "offline".to_owned()]
        )
    );
    assert_eq!(
        multi.resource_url("/mcp").as_deref(),
        Some("https://server.example.com/mcp")
    );
    assert_eq!(multi.routes("/mcp")[0].path(), "/login");
}

#[test]
fn without_a_server_the_only_verifier_chooses_the_challenge_scopes() {
    let multi = MultiAuth::builder()
        .verifier(down())
        .required_scopes(["write"])
        .build()
        .unwrap();

    assert_eq!(multi.challenge_scopes(None), ["write", "offline"]);
}

#[rstest]
#[case::the_required_scopes(None, &["write"])]
#[case::other_scopes(Some(&["admin"][..]), &["admin"])]
fn without_a_server_several_verifiers_challenge_for_the_scopes_needed(
    #[case] required: Option<&[&str]>,
    #[case] expected: &[&str],
) {
    let multi = MultiAuth::builder()
        .verifier(down())
        .verifier(tokens("a"))
        .required_scopes(["write"])
        .build()
        .unwrap();
    let required: Option<Vec<String>> =
        required.map(|r| r.iter().map(|s| (*s).to_owned()).collect());

    assert_eq!(multi.challenge_scopes(required.as_deref()), expected);
    assert_eq!(multi.scopes_supported(), ["write"]);
}

#[test]
fn without_a_server_there_are_no_routes_and_the_base_url_names_the_resource() {
    let multi = MultiAuth::builder()
        .verifier(tokens("a"))
        .base_url("https://api.example.com")
        .build()
        .unwrap();

    assert!(multi.routes("/mcp").is_empty());
    assert_eq!(
        multi.resource_url("/mcp").as_deref(),
        Some("https://api.example.com/mcp")
    );
}

#[test]
fn a_base_url_takes_the_place_of_the_servers_resource() {
    let multi = MultiAuth::builder()
        .server(down())
        .resource_base_url("https://public.example.com")
        .build()
        .unwrap();

    assert_eq!(
        multi.resource_url("/mcp").as_deref(),
        Some("https://public.example.com/mcp")
    );
}

#[test]
fn a_verifier_without_issuer_or_key_set_is_named_by_its_type() {
    let verifier = JwtVerifier::builder()
        .public_key("secret")
        .algorithm(Algorithm::HS256)
        .build()
        .unwrap();
    let named = MultiAuth::builder().verifier(tokens("a")).build().unwrap();

    assert_ne!(source_id(&verifier), source_id(&tokens("a")));
    assert!(source_id(&named).starts_with("configured:"));
}

#[test]
fn without_a_server_or_required_scopes_several_verifiers_challenge_for_theirs() {
    let multi = MultiAuth::builder()
        .verifier(down())
        .verifier(tokens("a"))
        .build()
        .unwrap();

    assert_eq!(multi.challenge_scopes(None), multi.required_scopes());
}
