//! The provider records: scope and redirect URI checks, and `Debug`
//! output that never prints a secret.

use fastmcp_oauth::{
    ClientInfo, ProviderError, RefreshToken, TokenError, TokenErrorCode, TokenResponse,
};
use rstest::rstest;

fn client(scope: Option<&str>, redirects: &[&str]) -> ClientInfo {
    let mut client = ClientInfo::new("c");
    client.scope = scope.map(str::to_owned);
    client.redirect_uris = Some(redirects.iter().map(|r| (*r).to_owned()).collect());
    client
}

#[rstest]
#[case::no_parameter(Some("a b"), None, Ok(None))]
#[case::registered(Some("a b"), Some("b a"), Ok(Some(vec!["b".to_owned(), "a".to_owned()])))]
#[case::unregistered(Some("a"), Some("a c"), Err("Client was not registered with scope c".to_owned()))]
#[case::no_registered_scope(None, Some("a"), Err("Client was not registered with scope a".to_owned()))]
#[case::double_space(Some("a b"), Some("a  b"), Err("Client was not registered with scope ".to_owned()))]
fn validate_scope_needs_every_scope_registered(
    #[case] registered: Option<&str>,
    #[case] requested: Option<&str>,
    #[case] expected: Result<Option<Vec<String>>, String>,
) {
    assert_eq!(client(registered, &[]).validate_scope(requested), expected);
}

const ONLY_ONE: &str =
    "redirect_uri must be specified unless the client has exactly one registered URI";

#[rstest]
#[case::exact(&["http://a/cb", "http://b/cb"], Some("http://b/cb"), Ok("http://b/cb".to_owned()))]
#[case::prefix(&["http://a/cb"], Some("http://a/cb/x"), Err("Redirect URI 'http://a/cb/x' not registered for client".to_owned()))]
#[case::only_one(&["http://a/cb"], None, Ok("http://a/cb".to_owned()))]
#[case::two(&["http://a/cb", "http://b/cb"], None, Err(ONLY_ONE.to_owned()))]
#[case::none(&[], None, Err(ONLY_ONE.to_owned()))]
fn validate_redirect_uri_needs_an_exact_registered_uri(
    #[case] registered: &[&str],
    #[case] requested: Option<&str>,
    #[case] expected: Result<String, String>,
) {
    assert_eq!(
        client(None, registered).validate_redirect_uri(requested),
        expected
    );
}

#[test]
fn debug_output_redacts_secrets() {
    let refresh = RefreshToken::new("refresh-secret", "c", vec![]);
    let mut tokens = TokenResponse::bearer("access-secret");
    tokens.refresh_token = Some("refresh-secret".to_owned());
    let printed = format!("{refresh:?} {tokens:?}");
    assert!(!printed.contains("secret"), "{printed}");
    assert_eq!(printed.matches("<redacted>").count(), 3);
}

#[test]
fn a_provider_error_names_its_kind() {
    let refused = ProviderError::from(TokenError::new(TokenErrorCode::InvalidGrant, "x"));
    let failed = ProviderError::failed("disk full");
    assert_eq!(refused.to_string(), "token request refused: invalid_grant");
    assert_eq!(failed.to_string(), "the provider failed: disk full");
}
