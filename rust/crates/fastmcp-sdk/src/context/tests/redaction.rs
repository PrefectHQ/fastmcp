//! Printing a snapshot or a token never prints a credential.

use serde_json::json;
use tokio_util::sync::CancellationToken;

use crate::{AccessToken, Context, FastMCP, RequestSnapshot};

fn token() -> AccessToken {
    let mut token = AccessToken::new("secret-bearer", "the-client", ["read".to_owned()]);
    token.claims = json!({
        "token": "secret-bearer",
        "echo": { "header": "Bearer secret-bearer" },
        "sub": "alice",
    })
    .as_object()
    .cloned()
    .unwrap();
    token
}

#[test]
fn a_token_prints_without_the_bearer_token_in_its_claims() {
    let printed = format!("{:?} {:#?}", token(), token());

    assert!(!printed.contains("secret-bearer"), "{printed}");
    assert!(printed.contains("alice"), "{printed}");
}

#[test]
fn serializing_a_token_keeps_it() {
    let text = serde_json::to_string(&token()).unwrap();

    assert!(text.contains("secret-bearer"), "{text}");
}

#[test]
fn a_snapshot_prints_without_headers_that_name_a_credential() {
    let mut snapshot: RequestSnapshot = super::snapshot();
    snapshot.http_headers = Some(vec![
        ("X-Api-Key".to_owned(), "secret-key".to_owned()),
        ("x-session-id".to_owned(), "secret-session".to_owned()),
        ("x-tenant".to_owned(), "acme".to_owned()),
    ]);
    snapshot.access_token = Some(token());

    let printed = format!("{snapshot:?}");

    assert!(!printed.contains("secret"), "{printed}");
    assert!(
        printed.contains("acme") && printed.contains("alice"),
        "{printed}"
    );
}

#[cfg(feature = "http-server")]
#[test]
fn a_context_prints_its_credential_headers_as_sensitive() {
    let mut snapshot: RequestSnapshot = super::snapshot();
    snapshot.http_headers = Some(vec![
        ("x-api-key".to_owned(), "secret-key".to_owned()),
        ("x-tenant".to_owned(), "acme".to_owned()),
    ]);
    let ctx = Context::detached(
        &FastMCP::new("s").handle(),
        snapshot,
        (),
        CancellationToken::new(),
    );
    let ctx = ctx.unwrap();

    let headers = ctx.all_http_headers().unwrap();
    let printed = format!("{headers:?}");

    assert!(!printed.contains("secret-key"), "{printed}");
    assert!(printed.contains("acme"), "{printed}");
    assert_eq!(headers["x-api-key"], "secret-key");
}

#[cfg(feature = "http-server")]
#[test]
fn marking_credentials_keeps_a_flag_set_upstream() {
    let mut headers = http::HeaderMap::new();
    let mut signature = http::HeaderValue::from_static("sig-secret");
    signature.set_sensitive(true);
    headers.insert("x-signature", signature);
    headers.insert("x-api-key", http::HeaderValue::from_static("key"));
    headers.insert("x-tenant", http::HeaderValue::from_static("acme"));

    let marked = crate::context::headers::marked(headers);

    let flags = ["x-signature", "x-api-key", "x-tenant"].map(|name| marked[name].is_sensitive());
    assert_eq!(flags, [true, true, false]);
}

#[test]
fn a_snapshot_prints_without_common_key_headers() {
    let mut snapshot: RequestSnapshot = super::snapshot();
    snapshot.http_headers = Some(vec![
        (
            "Ocp-Apim-Subscription-Key".to_owned(),
            "LEAK-azure".to_owned(),
        ),
        ("x-functions-key".to_owned(), "LEAK-fn".to_owned()),
        ("dpop".to_owned(), "LEAK-dpop".to_owned()),
        ("x-api_key".to_owned(), "LEAK-underscore".to_owned()),
    ]);

    let printed = format!("{snapshot:?}");

    assert!(!printed.contains("LEAK"), "{printed}");
}
