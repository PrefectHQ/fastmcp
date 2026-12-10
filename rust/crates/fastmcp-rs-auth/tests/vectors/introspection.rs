//! The introspection responses that Python `FastMCP`'s
//! `IntrospectionTokenVerifier` judged, with the request it sent.

use fastmcp::auth::{AuthProvider, VerifyError};
use fastmcp_auth::{ClientAuthMethod, IntrospectionTokenVerifier};
use serde::Deserialize;
use serde_json::Value;

use crate::support::{Endpoint, Sent, as_python, one_or_many};

#[derive(Deserialize)]
struct Vectors {
    cases: Vec<Case>,
}

#[derive(Deserialize)]
struct Case {
    name: String,
    verifier: Value,
    status: u16,
    body: Value,
    raw: Option<String>,
    request: Request,
    expect: Option<Value>,
}

#[derive(Deserialize)]
struct Request {
    method: String,
    authorization: Option<String>,
    content_type: String,
    accept: String,
    form: String,
}

fn vectors() -> Vectors {
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/tests/golden/introspection_vectors.json"
    );
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

/// Responses Python accepts that this port refuses on purpose.  Python
/// writes a list client ID or scope with its `repr`, which this port does
/// not reproduce, and counts any value it reads as true as active, where
/// RFC 7662 makes `active` a boolean.
const REFUSED_ON_PURPOSE: [&str; 3] = [
    "client id list",
    "scope list with a list",
    "active as a string",
];

/// The secret Python's vectors authenticate with, which needs encoding in a
/// form and none in a Basic header.
const SECRET: &str = "s3cret:with/odd chars";

fn verifier(url: &str, config: &Value) -> IntrospectionTokenVerifier {
    let mut builder = IntrospectionTokenVerifier::builder(url, "resource-server", SECRET);
    if config["client_auth_method"] == "client_secret_post" {
        builder = builder.client_auth_method(ClientAuthMethod::ClientSecretPost);
    }
    for audience in one_or_many(config.get("audience")) {
        builder = builder.audience(audience);
    }
    if let Some(scopes) = config.get("required_scopes").and_then(Value::as_array) {
        builder = builder.required_scopes(scopes.iter().map(|s| s.as_str().unwrap()));
    }
    builder.build().unwrap()
}

async fn mismatch(case: &Case) -> Option<String> {
    let body = case.raw.clone().unwrap_or_else(|| case.body.to_string());
    let endpoint = Endpoint::start(case.status, body).await;
    let verified = verifier(&endpoint.url, &case.verifier)
        .verify_token("opaque-token")
        .await;
    let expected_request = Sent {
        method: case.request.method.clone(),
        authorization: case.request.authorization.clone().unwrap_or_default(),
        content_type: case.request.content_type.clone(),
        accept: case.request.accept.clone(),
        body: case.request.form.clone(),
    };
    let sent = endpoint.last();
    let expected = case
        .expect
        .as_ref()
        .filter(|_| !REFUSED_ON_PURPOSE.contains(&case.name.as_str()));
    let verdict = match (expected, &verified) {
        (None, Err(VerifyError::Invalid(_))) => true,
        (Some(expected), Ok(token)) => as_python(token, expected) == *expected,
        _ => false,
    };
    (sent != expected_request || !verdict).then(|| {
        format!("{}: sent {sent:?}, expected {expected_request:?}; got {verified:?}, expected {expected:?}", case.name)
    })
}

#[tokio::test]
async fn every_response_gets_pythons_verdict() {
    let mut wrong = Vec::new();
    for case in &vectors().cases {
        wrong.extend(mismatch(case).await);
    }
    assert_eq!(wrong, Vec::<String>::new());
}
