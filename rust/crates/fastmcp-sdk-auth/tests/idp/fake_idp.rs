//! The fake identity provider that the other tests use, and that
//! applications can use in their own tests.

use fastmcp_auth::testing::{FakeIdp, Fault, RsaKeyPair};
use rstest::rstest;
use serde_json::Value;

#[tokio::test]
async fn the_metadata_names_the_identity_providers_endpoints() {
    let idp = FakeIdp::start().await.unwrap();

    let metadata: Value = reqwest::get(idp.metadata_url())
        .await
        .unwrap()
        .json()
        .await
        .unwrap();

    assert_eq!(
        (
            metadata["issuer"].as_str(),
            metadata["jwks_uri"].as_str(),
            metadata["introspection_endpoint"].as_str()
        ),
        (
            Some(idp.url()),
            Some(idp.jwks_uri().as_str()),
            Some(idp.introspection_url().as_str())
        )
    );
}

#[rstest]
#[case::unknown_path("/nope", 404)]
#[case::key_set("/jwks", 200)]
#[tokio::test]
async fn paths_the_identity_provider_does_not_serve_are_not_found(
    #[case] path: &str,
    #[case] status: u16,
) {
    let idp = FakeIdp::start().await.unwrap();

    let response = reqwest::get(format!("{}{path}", idp.url())).await.unwrap();

    assert_eq!(response.status().as_u16(), status);
}

#[tokio::test]
async fn a_held_request_is_refused_when_the_identity_provider_stops() {
    let idp = FakeIdp::start().await.unwrap();
    idp.set_fault(Fault::Slow);
    let held = tokio::spawn(reqwest::get(idp.jwks_uri()));
    let jwks = idp.jwks_uri();
    let waited = tokio::time::timeout(std::time::Duration::from_secs(10), async {
        while idp.requests(&jwks) < 1 {
            tokio::task::yield_now().await;
        }
    });
    waited.await.unwrap();

    drop(idp);

    assert_eq!(held.await.unwrap().unwrap().status().as_u16(), 503);
}

#[test]
fn a_key_pair_shows_only_its_id() {
    assert_eq!(
        format!("{:?}", RsaKeyPair::generate("key-9")),
        r#"RsaKeyPair { id: "key-9", .. }"#
    );
}
