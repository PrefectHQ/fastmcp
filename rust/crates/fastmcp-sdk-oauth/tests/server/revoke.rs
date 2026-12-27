//! The revocation endpoint: a client revokes only its own tokens, and the
//! answer never says whether a token existed.

use axum::http::StatusCode;
use fastmcp::auth::AuthProvider as _;
use rstest::rstest;

use crate::support::{
    Behavior, FAILURE, direct_tokens, post, public_client, register, routes_of, send, server,
    tokens,
};

/// The form of a revocation of `token` by `client_id`.
fn revocation(client_id: &str, token: &str, hint: &str) -> String {
    format!("client_id={client_id}&client_secret=&token={token}{hint}")
}

#[rstest]
#[case::access_without_hint("access_token", "")]
#[case::access_with_its_hint("access_token", "&token_type_hint=access_token")]
#[case::access_with_the_other_hint("access_token", "&token_type_hint=refresh_token")]
#[case::refresh_without_hint("refresh_token", "")]
#[case::refresh_with_its_hint("refresh_token", "&token_type_hint=refresh_token")]
#[case::refresh_with_the_other_hint("refresh_token", "&token_type_hint=access_token")]
#[tokio::test]
async fn a_client_revokes_its_token_and_the_pair(#[case] kind: &str, #[case] hint: &str) {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    let router = routes_of(&server);
    let issued = tokens(&router, "c").await;
    let token = issued[kind].as_str().unwrap();
    let answer = send(&router, post("/revoke", &revocation("c", token, hint), &[])).await;
    assert_eq!(answer.status, StatusCode::OK);
    assert_eq!(answer.body, "");
    assert_eq!(answer.header("cache-control"), "no-store");
    assert_eq!(answer.header("pragma"), "no-cache");
    let access = issued["access_token"].as_str().unwrap();
    assert!(server.verify_token(access).await.is_err());
}

#[rstest]
#[case::access("access_token")]
#[case::refresh("refresh_token")]
#[tokio::test]
async fn a_client_cannot_revoke_another_clients_token(#[case] kind: &str) {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c"), public_client("other")]).await;
    let router = routes_of(&server);
    let issued = tokens(&router, "c").await;
    let token = issued[kind].as_str().unwrap();
    let answer = send(
        &router,
        post("/revoke", &revocation("other", token, ""), &[]),
    )
    .await;
    assert_eq!(answer.status, StatusCode::OK);
    let access = issued["access_token"].as_str().unwrap();
    assert!(server.verify_token(access).await.is_ok());
}

#[tokio::test]
async fn an_unknown_token_gets_the_same_answer() {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    let answer = send(
        &routes_of(&server),
        post("/revoke", &revocation("c", "nope", ""), &[]),
    )
    .await;
    assert_eq!(answer.status, StatusCode::OK);
    assert_eq!(answer.body, "");
}

#[rstest]
#[case::unknown_client(
    "client_id=nobody&client_secret=&token=t",
    401,
    "unauthorized_client",
    "Invalid client_id"
)]
#[case::no_token(
    "client_id=c&client_secret=",
    400,
    "invalid_request",
    "token: Field required"
)]
#[case::unknown_hint(
    "client_id=c&client_secret=&token=t&token_type_hint=id_token",
    400,
    "invalid_request",
    "token_type_hint: Input should be 'access_token' or 'refresh_token'"
)]
#[tokio::test]
async fn an_invalid_revocation_is_refused(
    #[case] form: &str,
    #[case] status: u16,
    #[case] error: &str,
    #[case] description: &str,
) {
    let server = server(Behavior::Normal);
    register(&server, vec![public_client("c")]).await;
    let answer = send(&routes_of(&server), post("/revoke", form, &[])).await;
    assert_eq!(answer.status.as_u16(), status);
    assert_eq!(answer.error(), (error.to_owned(), description.to_owned()));
    assert_eq!(answer.header("cache-control"), "");
}

#[rstest]
#[case::client("get_client", "")]
#[case::access_token("load_access_token", "")]
#[case::refresh_token("load_refresh_token", "&token_type_hint=refresh_token")]
#[case::revoke("revoke_token", "")]
#[tokio::test]
async fn a_provider_failure_is_a_500_without_its_text(
    #[case] method: &'static str,
    #[case] hint: &str,
) {
    let server = server(Behavior::Fail(method));
    register(&server, vec![public_client("c")]).await;
    let token = direct_tokens(&server, "c").await.access_token;
    let form = revocation("c", &token, hint);
    let answer = send(&routes_of(&server), post("/revoke", &form, &[])).await;
    assert_eq!(answer.status, StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(answer.body, "Internal Server Error");
    assert!(!answer.body.contains(FAILURE));
}
