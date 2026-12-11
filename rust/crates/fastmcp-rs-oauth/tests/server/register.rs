//! Dynamic client registration: what the server issues, and what it
//! refuses.

use std::time::Duration;

use axum::http::StatusCode;
use fastmcp_oauth::{AuthorizationServer, ClientRegistrationOptions};
use rstest::rstest;

use crate::support::{Behavior, FAILURE, Fixture, post_json, routes_of, send, server};

fn registration(extra: &str) -> String {
    format!(r#"{{"redirect_uris": ["http://localhost:3000/callback"]{extra}}}"#)
}

#[tokio::test]
async fn a_registration_gets_an_id_and_secret_from_the_server() {
    let router = routes_of(&server(Behavior::Normal));
    let body = registration(r#", "client_id": "chosen", "client_secret": "chosen""#);
    let answer = send(&router, post_json("/register", &body)).await;
    let client = answer.json();
    assert_eq!(answer.status, StatusCode::CREATED);
    assert_ne!(client["client_id"], "chosen");
    assert_eq!(client["client_secret"].as_str().unwrap().len(), 64);
    assert_eq!(client["client_secret_expires_at"], 0);
    assert_eq!(client["token_endpoint_auth_method"], "client_secret_post");
    assert_eq!(client["scope"], "read");
}

#[tokio::test]
async fn a_public_client_gets_no_secret() {
    let router = routes_of(&server(Behavior::Normal));
    let body = registration(r#", "token_endpoint_auth_method": "none", "scope": "read write""#);
    let client = send(&router, post_json("/register", &body)).await.json();
    assert_eq!(client.get("client_secret"), None);
    assert_eq!(client.get("client_secret_expires_at"), None);
    assert_eq!(client["scope"], "read write");
}

#[tokio::test]
async fn a_secret_expires_when_the_options_say() {
    let options = ClientRegistrationOptions::new().client_secret_expiry(Duration::from_secs(60));
    let server = AuthorizationServer::builder(Fixture::default(), "http://localhost:8000")
        .client_registration(options)
        .build()
        .unwrap();
    let client = send(
        &routes_of(&server),
        post_json("/register", &registration("")),
    )
    .await
    .json();
    let issued = client["client_id_issued_at"].as_i64().unwrap();
    assert_eq!(
        client["client_secret_expires_at"].as_i64().unwrap(),
        issued + 60
    );
    assert_eq!(client.get("scope"), None);
}

#[tokio::test]
async fn null_members_are_absent() {
    let router = routes_of(&server(Behavior::Normal));
    let body = registration(r#", "contacts": null, "token_endpoint_auth_method": null"#);
    let client = send(&router, post_json("/register", &body)).await.json();
    assert_eq!(client.get("contacts"), None);
    assert_eq!(client["token_endpoint_auth_method"], "client_secret_post");
}

#[tokio::test]
async fn empty_strings_are_absent() {
    let router = routes_of(&server(Behavior::Normal));
    let body = registration(
        r#", "scope": "", "client_name": "", "software_id": "", "software_version": "", "jwks": """#,
    );
    let client = send(&router, post_json("/register", &body)).await.json();
    for member in [
        "scope",
        "client_name",
        "software_id",
        "software_version",
        "jwks",
    ] {
        assert_eq!(client.get(member), None, "{member}");
    }
}

#[rstest]
#[case::private_key_jwt(
    r#", "token_endpoint_auth_method": "private_key_jwt""#,
    "token_endpoint_auth_method 'private_key_jwt' is not supported"
)]
#[case::invalid_scopes(
    r#", "scope": "write zeta admin""#,
    "Requested scopes are not valid: admin, zeta"
)]
#[case::no_code_grant(
    r#", "grant_types": ["refresh_token"]"#,
    "grant_types must include 'authorization_code'"
)]
#[case::identity_assertion_grant(
    r#", "grant_types": ["authorization_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"]"#,
    "grant_types must not include 'urn:ietf:params:oauth:grant-type:jwt-bearer'; the identity-assertion grant requires a pre-registered client"
)]
#[case::no_code_response(
    r#", "response_types": ["token"]"#,
    "response_types must include 'code' for authorization_code grant"
)]
#[case::wrong_types(
    r#", "scope": 1, "contacts": "x", "client_uri": 2, "logo_uri": "ftp://x/", "grant_types": [3], "application_type": "tv""#,
    "scope: Input should be a valid string\nclient_uri: URL input should be a string or URL\nlogo_uri: URL scheme should be 'http' or 'https'\ncontacts: Input should be a valid array\ngrant_types.0.literal['authorization_code','refresh_token','urn:ietf:params:oauth:grant-type:jwt-bearer']: Input should be 'authorization_code', 'refresh_token' or 'urn:ietf:params:oauth:grant-type:jwt-bearer'\ngrant_types.0.str: Input should be a valid string\napplication_type: Input should be 'web' or 'native'"
)]
#[tokio::test]
async fn an_invalid_registration_is_refused(#[case] extra: &str, #[case] description: &str) {
    let router = routes_of(&server(Behavior::Normal));
    let answer = send(&router, post_json("/register", &registration(extra))).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    let expected = ("invalid_client_metadata".to_owned(), description.to_owned());
    assert_eq!(answer.error(), expected);
}

#[rstest]
#[case::not_json("{", ": Invalid JSON: EOF while parsing an object at line 1 column 1")]
#[case::not_an_object("[]", ": Input should be an object")]
#[case::no_redirect_uris("{}", "redirect_uris: Field required")]
#[case::redirect_uris_not_a_list(
    r#"{"redirect_uris": "x"}"#,
    "redirect_uris: Input should be a valid array"
)]
#[case::empty_redirect_uris(
    r#"{"redirect_uris": []}"#,
    "redirect_uris: List should have at least 1 item after validation, not 0"
)]
#[case::redirect_uri_not_a_string(
    r#"{"redirect_uris": [1]}"#,
    "redirect_uris.0: URL input should be a string or URL"
)]
#[case::redirect_uri_not_a_url(
    r#"{"redirect_uris": ["nope"]}"#,
    "redirect_uris.0: Input should be a valid URL, relative URL without a base"
)]
#[case::response_types_not_strings(
    r#"{"redirect_uris": ["http://localhost/"], "response_types": [1], "grant_types": "x"}"#,
    "response_types.0: Input should be a valid string\ngrant_types: Input should be a valid array"
)]
#[tokio::test]
async fn an_unreadable_registration_is_refused(#[case] body: &str, #[case] description: &str) {
    let router = routes_of(&server(Behavior::Normal));
    let answer = send(&router, post_json("/register", body)).await;
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(answer.error().1, description);
}

/// The SDK's model declares `redirect_uris` required but nullable, so a
/// client may register without any; it cannot then complete an
/// authorization request.
#[tokio::test]
async fn null_redirect_uris_register_as_the_sdk_allows() {
    let router = routes_of(&server(Behavior::Normal));
    let answer = send(
        &router,
        post_json("/register", r#"{"redirect_uris": null}"#),
    )
    .await;
    assert_eq!(answer.status, StatusCode::CREATED);
    assert_eq!(answer.json()["redirect_uris"], serde_json::Value::Null);
}

#[tokio::test]
async fn a_provider_refusal_is_the_registration_error() {
    let router = routes_of(&server(Behavior::Refuse));
    let answer = send(&router, post_json("/register", &registration(""))).await;
    let expected = ("invalid_redirect_uri".to_owned(), "no".to_owned());
    assert_eq!(answer.status, StatusCode::BAD_REQUEST);
    assert_eq!(answer.error(), expected);
}

#[tokio::test]
async fn a_provider_failure_is_a_500_without_its_text() {
    let router = routes_of(&server(Behavior::Fail("register_client")));
    let answer = send(&router, post_json("/register", &registration(""))).await;
    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(answer.body, "Internal Server Error");
    assert!(!answer.body.contains(FAILURE));
}
