//! Client authentication at the token endpoint, by each registered method.

use axum::http::StatusCode;
use rstest::rstest;

use crate::support::{
    Behavior, basic, confidential_client, post, public_client, register, routes_of, send, server,
};

/// A refresh request that passes authentication only to fail on its
/// unknown token, so a 401 `invalid_grant` means the client authenticated.
const REFRESH: &str = "grant_type=refresh_token&refresh_token=unknown";

/// The secret of every confidential client.
const SECRET: &str = "s3cret";

async fn router() -> axum::Router {
    let server = server(Behavior::Normal);
    let mut unset = public_client("unset");
    unset.token_endpoint_auth_method = None;
    let mut odd = public_client("odd");
    odd.token_endpoint_auth_method = Some("tls_client_auth".to_owned());
    let mut secretless = confidential_client("secretless", "client_secret_post", "");
    secretless.client_secret = None;
    let mut expired = confidential_client("expired", "client_secret_post", SECRET);
    expired.client_secret_expires_at = Some(1);
    let mut lasting = confidential_client("lasting", "client_secret_post", SECRET);
    lasting.client_secret_expires_at = Some(0);
    register(
        &server,
        vec![
            public_client("public"),
            confidential_client("post", "client_secret_post", SECRET),
            confidential_client("basic", "client_secret_basic", SECRET),
            confidential_client("odd id:x", "client_secret_basic", "p@ss:wörd"),
            unset,
            odd,
            secretless,
            expired,
            lasting,
        ],
    )
    .await;
    routes_of(&server)
}

#[rstest]
#[case::missing_client_id("", "", "Missing client_id")]
#[case::empty_client_id("&client_id=", "", "Missing client_id")]
#[case::unknown_client("&client_id=nobody", "", "Invalid client_id")]
#[case::no_method("&client_id=unset", "", "Unsupported auth method: None")]
#[case::other_method("&client_id=odd", "", "Unsupported auth method: tls_client_auth")]
#[case::no_stored_secret(
    "&client_id=secretless&client_secret=anything",
    "",
    "Client is registered for secret-based authentication but has no stored secret"
)]
#[case::no_secret("&client_id=post", "", "Client secret is required")]
#[case::empty_secret("&client_id=post&client_secret=", "", "Client secret is required")]
#[case::wrong_secret("&client_id=post&client_secret=s3creT", "", "Invalid client_secret")]
#[case::longer_secret("&client_id=post&client_secret=s3cret!", "", "Invalid client_secret")]
#[case::expired_secret(
    "&client_id=expired&client_secret=s3cret",
    "",
    "Client secret has expired"
)]
#[case::basic_without_header(
    "&client_id=basic",
    "",
    "Missing or invalid Basic authentication in Authorization header"
)]
#[case::basic_with_bearer(
    "&client_id=basic",
    "Bearer s3cret",
    "Missing or invalid Basic authentication in Authorization header"
)]
#[case::basic_not_base64("&client_id=basic", "Basic a", "Invalid Basic authentication header")]
#[case::basic_not_utf8(
    "&client_id=basic",
    "Basic //79",
    "Invalid Basic authentication header"
)]
#[case::basic_without_colon(
    "&client_id=basic",
    "Basic YmFzaWM=",
    "Invalid Basic authentication header"
)]
#[case::basic_other_user(
    "&client_id=basic",
    "Basic b3RoZXI6czNjcmV0",
    "Client ID mismatch in Basic auth"
)]
#[case::basic_wrong_secret("&client_id=basic", "Basic YmFzaWM6d3Jvbmc=", "Invalid client_secret")]
#[tokio::test]
async fn a_client_that_does_not_authenticate_is_refused(
    #[case] form: &str,
    #[case] authorization: &str,
    #[case] description: &str,
) {
    let router = router().await;
    let headers = [("authorization", authorization)];
    let headers = &headers[..usize::from(!authorization.is_empty())];
    let answer = send(
        &router,
        post("/token", &format!("{REFRESH}{form}"), headers),
    )
    .await;
    assert_eq!(answer.status, StatusCode::UNAUTHORIZED);
    let expected = ("invalid_client".to_owned(), description.to_owned());
    assert_eq!(answer.error(), expected);
    assert_eq!(answer.header("cache-control"), "no-store");
}

#[rstest]
#[case::public("&client_id=public", "")]
#[case::public_ignores_a_secret("&client_id=public&client_secret=whatever", "")]
#[case::post("&client_id=post&client_secret=s3cret", "")]
#[case::secret_that_never_expires("&client_id=lasting&client_secret=s3cret", "")]
#[case::basic("&client_id=basic", "Basic YmFzaWM6czNjcmV0")]
#[case::basic_with_junk_in_the_base64("&client_id=basic", "Basic YmFza*WM6czNj!cmV0")]
#[tokio::test]
async fn a_client_that_authenticates_reaches_its_grant(
    #[case] form: &str,
    #[case] authorization: &str,
) {
    let router = router().await;
    let headers = [("authorization", authorization)];
    let headers = &headers[..usize::from(!authorization.is_empty())];
    let answer = send(
        &router,
        post("/token", &format!("{REFRESH}{form}"), headers),
    )
    .await;
    let expected = (
        "invalid_grant".to_owned(),
        "refresh token does not exist".to_owned(),
    );
    assert_eq!(answer.error(), expected);
}

#[tokio::test]
async fn basic_credentials_are_percent_decoded() {
    let router = router().await;
    let authorization = basic("odd%20id%3Ax", "p%40ss%3Aw%C3%B6rd");
    let form = format!("{REFRESH}&client_id=odd+id%3Ax");
    let answer = send(
        &router,
        post("/token", &form, &[("authorization", &authorization)]),
    )
    .await;
    let expected = (
        "invalid_grant".to_owned(),
        "refresh token does not exist".to_owned(),
    );
    assert_eq!(answer.error(), expected);
}
