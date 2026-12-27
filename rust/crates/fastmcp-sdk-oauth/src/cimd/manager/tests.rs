use std::{sync::Arc, time::Duration};

use fastmcp::store::{AnyStore, MemoryStore};
use fastmcp_auth::{ssrf, testing::RsaKeyPair};
use rstest::rstest;
use serde_json::{Value, json};

use super::CimdClientManager;
use crate::{
    ClientInfo,
    cimd::{
        CimdClient, CimdDocument,
        testing::{FakeTransport, Logs, ManualClock, Reply},
    },
};

const URL: &str = "https://client.example.com/oauth/metadata.json";
const ENDPOINT: &str = "https://auth.example.com/token";

fn manager_serving(
    document: &Value,
    configure: impl FnOnce(super::CimdClientManagerBuilder) -> super::CimdClientManagerBuilder,
) -> CimdClientManager {
    let transport = Arc::new(FakeTransport::default());
    transport.serve(URL, Reply::json(document, &[]));
    configure(CimdClientManager::builder().transport(transport)).build()
}

fn document(extra: &Value) -> Value {
    let mut document = json!({"client_id": URL, "client_name": "Example", "redirect_uris": ["http://localhost:*/callback"]});
    document
        .as_object_mut()
        .unwrap()
        .extend(extra.as_object().unwrap().clone());
    document
}

#[tokio::test]
async fn a_resolved_client_is_built_from_its_document() {
    let doc = document(&json!({
        "grant_types": ["authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:jwt-bearer"],
        "scope": "read admin",
        "token_endpoint_auth_method": "private_key_jwt",
        "jwks_uri": "https://client.example.com/jwks.json",
    }));
    let manager = manager_serving(&doc, |b| {
        b.valid_scopes(["read", "write"])
            .allowed_redirect_uri_patterns(["http://localhost:*"])
    });
    let client = manager.get_client(URL).await.unwrap();
    let mut expected = ClientInfo::new(URL);
    expected.client_name = Some("Example".to_owned());
    expected.grant_types = vec!["authorization_code".to_owned(), "refresh_token".to_owned()];
    expected.scope = Some("read".to_owned());
    expected.token_endpoint_auth_method = Some("private_key_jwt".to_owned());
    let parsed = CimdDocument::from_json(doc.to_string().as_bytes()).unwrap();
    expected.cimd = Some(CimdClient::new(
        parsed,
        Some(vec!["http://localhost:*".to_owned()]),
    ));
    assert_eq!(client, expected);
}

#[rstest]
#[case::no_scope(json!({}), Some(""))]
#[case::empty_scope(json!({"scope": ""}), Some(""))]
#[case::nothing_valid(json!({"scope": "admin"}), None)]
fn scope_falls_back_to_the_default_or_narrows_to_nothing(
    #[case] extra: Value,
    #[case] expected: Option<&str>,
) {
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .unwrap();
    let manager = manager_serving(&document(&extra), |b| b.valid_scopes(["read"]));
    let client = runtime.block_on(manager.get_client(URL)).unwrap();
    assert_eq!(client.scope.as_deref(), expected);
}

#[tokio::test]
async fn the_default_scope_is_configurable() {
    let manager = manager_serving(&document(&json!({})), |b| b.default_scope("read"));
    assert_eq!(
        manager.get_client(URL).await.unwrap().scope.as_deref(),
        Some("read")
    );
}

#[rstest]
#[case::unrestricted(None, Some("a  b"), Some("a  b"))]
#[case::no_scope(Some(&["a"][..]), None, None)]
#[case::narrowed(Some(&["a", "c"][..]), Some("a b  c"), Some("a c"))]
#[case::none_left(Some(&["a"][..]), Some("b"), None)]
fn restrict_scope_keeps_only_valid_scopes(
    #[case] valid: Option<&[&str]>,
    #[case] scope: Option<&str>,
    #[case] expected: Option<&str>,
) {
    let builder = CimdClientManager::builder();
    let manager = match valid {
        Some(valid) => builder.valid_scopes(valid.iter().copied()).build(),
        None => builder.build(),
    };
    assert_eq!(manager.restrict_scope(scope).as_deref(), expected);
}

#[test]
fn valid_scopes_from_registration_apply_only_when_none_were_given() {
    let unset = CimdClientManager::new().with_valid_scopes_if_unset(["read"]);
    let set = CimdClientManager::builder()
        .valid_scopes(["write"])
        .build()
        .with_valid_scopes_if_unset(["read"]);
    assert_eq!(
        (unset.valid_scopes(), set.valid_scopes()),
        (
            Some(&["read".to_owned()][..]),
            Some(&["write".to_owned()][..])
        )
    );
}

#[tokio::test]
async fn a_disabled_manager_resolves_nothing() {
    let manager = manager_serving(&document(&json!({})), |b| b.enabled(false));
    assert_eq!(
        (
            manager.is_cimd_client_id(URL),
            manager.get_client(URL).await
        ),
        (false, None)
    );
}

#[tokio::test]
async fn a_client_id_that_is_not_a_document_url_resolves_nothing() {
    let manager = manager_serving(&document(&json!({})), |b| b);
    assert_eq!(
        manager.get_client("https://client.example.com/").await,
        None
    );
}

#[tokio::test(flavor = "current_thread")]
async fn a_document_that_cannot_be_fetched_resolves_nothing_and_is_logged() {
    let (logs, _guard) = Logs::capture();
    let transport = Arc::new(FakeTransport::default());
    transport.serve(
        URL,
        Reply::Fail(ssrf::Error::Fetch("HTTP 500 fetching it".to_owned())),
    );
    let manager = CimdClientManager::builder().transport(transport).build();
    let client = manager.get_client(URL).await;
    let logged = format!("CIMD fetch failed client_id={URL:?} error=HTTP 500 fetching it");
    assert_eq!((client, logs.messages()), (None, vec![logged]));
}

#[tokio::test]
async fn the_default_manager_fetches_through_the_ssrf_checks() {
    let manager = CimdClientManager::default()
        .clone()
        .with_valid_scopes_if_unset(Vec::<String>::new());
    let built = CimdClientManager::builder()
        .cache_size(10)
        .default_cache_ttl(Duration::from_secs(60))
        .timeout(Duration::from_secs(5))
        .overall_timeout(Duration::from_secs(10))
        .store(AnyStore::new(MemoryStore::new()))
        .clock(ManualClock::at(0.0).clock())
        .max_fetches(1)
        .max_staleness(Duration::from_secs(60))
        .build();
    let loopback = "https://127.0.0.1/client.json";
    let resolved = (
        manager.get_client(loopback).await,
        built.get_client(loopback).await,
    );
    assert_eq!(
        (
            resolved,
            format!("{manager:?}").starts_with("CimdClientManager")
        ),
        ((None, None), true)
    );
}

#[rstest]
#[case::no_document(None, "Client must have CIMD document for private_key_jwt")]
#[case::public_client(Some("none"), "CIMD document must specify private_key_jwt auth method")]
#[tokio::test]
async fn only_a_private_key_jwt_document_client_has_assertions(
    #[case] method: Option<&str>,
    #[case] expected: &str,
) {
    let mut client = ClientInfo::new(URL);
    client.cimd = method.map(|method| {
        let doc = document(&json!({"token_endpoint_auth_method": method}));
        CimdClient::new(
            CimdDocument::from_json(doc.to_string().as_bytes()).unwrap(),
            None,
        )
    });
    let result = CimdClientManager::new()
        .validate_private_key_jwt("a.b.c", &client, ENDPOINT)
        .await;
    assert_eq!(result, Err(expected.to_owned()));
}

#[tokio::test]
async fn a_resolved_client_authenticates_with_its_inline_key() {
    let key = RsaKeyPair::generate("k");
    let doc = document(
        &json!({"token_endpoint_auth_method": "private_key_jwt", "jwks": {"keys": [key.jwk()]}}),
    );
    let manager = manager_serving(&doc, |b| b.max_jtis(10));
    let client = manager.get_client(URL).await.unwrap();
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    let assertion = key.token(
        &json!({"iss": URL, "sub": URL, "aud": ENDPOINT, "iat": now, "exp": now + 60, "jti": "j"}),
    );
    let first = manager
        .validate_private_key_jwt(&assertion, &client, ENDPOINT)
        .await;
    let wrong_endpoint = manager
        .validate_private_key_jwt(&assertion, &client, "https://other.example.com/token")
        .await;
    assert_eq!(
        (first, wrong_endpoint),
        (Ok(()), Err("Invalid JWT assertion".to_owned()))
    );
}
