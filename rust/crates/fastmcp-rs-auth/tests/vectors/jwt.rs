//! The tokens that Python `FastMCP`'s `JWTVerifier` and `MultiAuth`
//! judged.

use std::collections::HashMap;

use crate::support::{Endpoint, as_python, one_or_many};
use fastmcp::auth::{AuthProvider, DynAuthProvider, VerifyError};
use fastmcp_auth::{Algorithm, ConfigError, JwtVerifier, MultiAuth, RemoteAuthProvider, source_id};
use serde::Deserialize;
use serde_json::Value;

#[derive(Deserialize)]
struct Vectors {
    keys: HashMap<String, String>,
    jwks: HashMap<String, Value>,
    jwks_raw: HashMap<String, String>,
    cases: Vec<Case>,
    multi: Vec<MultiCase>,
}

#[derive(Deserialize)]
struct Case {
    name: String,
    verifier: Value,
    token: String,
    expect: Option<Value>,
}

fn vectors() -> Vectors {
    let path = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/golden/jwt_vectors.json");
    serde_json::from_str(&std::fs::read_to_string(path).unwrap()).unwrap()
}

/// Tokens Python accepts that this port refuses on purpose: Python writes
/// a list or an object client ID with its `repr`, which this port does not
/// reproduce, and no issuer sends one.
const REFUSED_ON_PURPOSE: [&str; 2] = ["client id list", "client id object"];

/// The algorithms Python verifies that `jsonwebtoken` cannot, which the
/// builder refuses rather than refusing every token.
const UNSUPPORTED: [&str; 2] = ["ES512", "Ed448"];

/// A verifier configured as the case's Python verifier was, with its key set
/// served by `endpoints`.
async fn verifier(vectors: &Vectors, config: &Value, endpoints: &mut Vec<Endpoint>) -> JwtVerifier {
    let algorithm: Algorithm = config["algorithm"].as_str().unwrap().parse().unwrap();
    let mut builder = JwtVerifier::builder().algorithm(algorithm);
    if let Some(name) = config["public_key"].as_str() {
        builder = builder.public_key(&vectors.keys[name]);
    }
    if let Some(name) = config["jwks"].as_str() {
        let body = vectors.jwks_raw.get(name).cloned();
        let endpoint =
            Endpoint::start(200, body.unwrap_or_else(|| vectors.jwks[name].to_string())).await;
        builder = builder.jwks_uri(&endpoint.url);
        endpoints.push(endpoint);
    }
    for issuer in one_or_many(config.get("issuer")) {
        builder = builder.issuer(issuer);
    }
    for audience in one_or_many(config.get("audience")) {
        builder = builder.audience(audience);
    }
    if let Some(scopes) = config.get("required_scopes").and_then(Value::as_array) {
        builder = builder.required_scopes(scopes.iter().map(|s| s.as_str().unwrap()));
    }
    builder.build().unwrap()
}

/// What this port answers where Python answered `expect`, as a string for
/// one list of mismatches.
async fn mismatch(vectors: &Vectors, case: &Case) -> Option<String> {
    let mut endpoints = Vec::new();
    let configured = verifier(vectors, &case.verifier, &mut endpoints).await;
    let answer = configured.verify_token(&case.token).await;
    let expected = case
        .expect
        .as_ref()
        .filter(|_| !REFUSED_ON_PURPOSE.contains(&case.name.as_str()));
    match (expected, answer) {
        (None, Err(VerifyError::Invalid(_))) => None,
        (Some(expected), Ok(token))
            if token.token == case.token && as_python(&token, expected) == *expected =>
        {
            None
        }
        (expected, answer) => Some(format!(
            "{}: expected {expected:?}, got {answer:?}",
            case.name
        )),
    }
}

#[tokio::test]
async fn every_token_gets_pythons_verdict() {
    let vectors = vectors();
    let supported = vectors.cases.iter().filter(|case| {
        let algorithm = case.verifier["algorithm"].as_str().unwrap();
        !UNSUPPORTED.contains(&algorithm)
    });
    let mut wrong = Vec::new();
    for case in supported {
        wrong.extend(mismatch(&vectors, case).await);
    }
    assert_eq!(wrong, Vec::<String>::new());
}

#[rstest::rstest]
#[case::es512("ES512")]
#[case::ed448("Ed448")]
fn algorithms_jsonwebtoken_cannot_verify_are_refused(#[case] name: &str) {
    assert!(name.parse::<Algorithm>().is_err());
}

#[derive(Deserialize)]
struct MultiCase {
    name: String,
    sources: Vec<Value>,
    token: Option<String>,
    expect: MultiExpect,
}

#[derive(Debug, Deserialize)]
struct MultiExpect {
    source_ids: Vec<String>,
    client_id: Option<String>,
    original_client_id: Option<String>,
}

fn jwt(vectors: &Vectors, config: &Value) -> Result<JwtVerifier, ConfigError> {
    let mut builder = JwtVerifier::builder();
    if let Some(name) = config["public_key"].as_str() {
        builder = builder.public_key(&vectors.keys[name]);
    }
    if let Some(uri) = config["jwks"].as_str() {
        builder = builder.jwks_uri(uri);
    }
    for issuer in one_or_many(config.get("issuer")) {
        builder = builder.issuer(issuer);
    }
    builder.build()
}

/// A source's ID, as the case's Python source has it.
fn source(vectors: &Vectors, spec: &Value) -> String {
    if let Some(config) = spec.get("jwt") {
        return source_id(&jwt(vectors, config).unwrap());
    }
    if let Some(url) = spec["introspection"].as_str() {
        let verifier = fastmcp_auth::IntrospectionTokenVerifier::builder(url, "c", "s");
        return source_id(&verifier.build().unwrap());
    }
    let remote = RemoteAuthProvider::builder(jwt(vectors, &spec["remote"]).unwrap())
        .authorization_server("https://auth.example.com")
        .base_url("https://api.example.com");
    source_id(&remote.build().unwrap())
}

/// A `MultiAuth` with the case's sources, which are JWT verifiers or
/// another `MultiAuth`.
fn multi(vectors: &Vectors, specs: &[Value]) -> MultiAuth {
    let mut builder = MultiAuth::builder();
    for spec in specs {
        let provider = match spec.get("multi") {
            Some(inner) => DynAuthProvider::new(multi(vectors, inner.as_array().unwrap())),
            None => DynAuthProvider::new(jwt(vectors, &spec["jwt"]).unwrap()),
        };
        builder = match spec["id"].as_str() {
            Some(id) => builder.named_verifier(id, provider),
            None => builder.verifier(provider),
        };
    }
    builder.build().unwrap()
}

#[tokio::test]
async fn multi_auth_names_sources_and_principals_as_python_does() {
    let vectors = vectors();
    let mut wrong = Vec::new();
    for case in &vectors.multi {
        let named = case.sources[0]["id"].as_str().map(str::to_owned);
        let ids = named.map_or_else(
            || case.sources.iter().map(|s| source(&vectors, s)).collect(),
            |id| vec![id],
        );
        let verified = match &case.token {
            Some(token) => {
                let multi = multi(&vectors, &case.sources);
                let token = multi.verify_token(token).await.unwrap();
                (Some(token.client_id), token.original_client_id)
            }
            None => (None, None),
        };
        let expected = (
            case.expect.client_id.clone(),
            case.expect.original_client_id.clone(),
        );
        if ids != case.expect.source_ids || verified != expected {
            wrong.push(format!(
                "{}: {ids:?} {verified:?}, expected {:?}",
                case.name, case.expect
            ));
        }
    }
    assert_eq!(wrong, Vec::<String>::new());
}
