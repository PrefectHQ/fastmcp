//! Test support: [`RsaKeyPair`], which signs tokens, and [`FakeIdp`], a
//! fake identity provider that serves its key set, its metadata, and token
//! introspection over HTTP, rotates its keys, and fails on demand.
//!
//! ```
//! use fastmcp::auth::AuthProvider;
//! use fastmcp_auth::{JwtVerifier, testing::FakeIdp};
//! use serde_json::json;
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let idp = FakeIdp::start().await?;
//!     let verifier = JwtVerifier::builder()
//!         .jwks_uri(idp.jwks_uri())
//!         .issuer(idp.url())
//!         .build()?;
//!     let token = idp.token(&json!({"iss": idp.url(), "sub": "user-1", "scope": "read"}));
//!     let verified = verifier.verify_token(&token).await?;
//!     assert_eq!(verified.scopes, ["read"]);
//!     Ok(())
//! }
//! ```

use std::{
    collections::HashMap,
    sync::{Arc, Mutex, MutexGuard, PoisonError},
};

use aws_lc_rs::{
    encoding::AsDer,
    rand::SystemRandom,
    rsa::KeySize,
    signature::{KeyPair, RSA_PKCS1_SHA256, RsaKeyPair as AwsKeyPair},
};
use axum::{
    Router,
    body::{Body, Bytes},
    http::{HeaderMap, Request, StatusCode, header},
    response::{IntoResponse, Response},
};
use base64::{
    Engine,
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
};
use serde_json::{Value, json};
use tokio::{net::TcpListener, sync::watch, task::JoinHandle};

/// An RSA key pair that signs RS256 tokens, for tests and local
/// development.  It is Python `FastMCP`'s `RSAKeyPair`.
///
/// ```
/// use fastmcp::auth::AuthProvider;
/// use fastmcp_auth::{JwtVerifier, testing::RsaKeyPair};
/// use serde_json::json;
///
/// # #[tokio::main(flavor = "current_thread")]
/// # async fn main() -> Result<(), Box<dyn std::error::Error>> {
/// let key = RsaKeyPair::generate("key-1");
/// let verifier = JwtVerifier::builder().public_key(key.public_key_pem()).build()?;
/// let token = key.token(&json!({"sub": "user-1"}));
/// assert_eq!(verifier.verify_token(&token).await?.client_id, "user-1");
/// # Ok(())
/// # }
/// ```
pub struct RsaKeyPair {
    id: String,
    key: AwsKeyPair,
}

impl std::fmt::Debug for RsaKeyPair {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("RsaKeyPair")
            .field("id", &self.id)
            .finish_non_exhaustive()
    }
}

impl RsaKeyPair {
    /// A new 2048-bit key named `id`, the `kid` of its tokens and its JWK.
    ///
    /// # Panics
    ///
    /// When the system cannot generate a key, which happens only when it is
    /// out of memory or randomness.
    #[expect(
        clippy::expect_used,
        reason = "a test helper; key generation does not fail"
    )]
    pub fn generate(id: impl Into<String>) -> Self {
        let key = AwsKeyPair::generate(KeySize::Rsa2048).expect("generate an RSA key");
        Self { id: id.into(), key }
    }

    /// The key's ID.
    pub fn id(&self) -> &str {
        &self.id
    }

    /// The public key as PEM, for a verifier configured with a static key.
    ///
    /// # Panics
    ///
    /// Never: a generated key always encodes.
    #[expect(clippy::expect_used, reason = "a generated key always encodes")]
    pub fn public_key_pem(&self) -> String {
        let der = self
            .key
            .public_key()
            .as_der()
            .expect("encode the public key");
        let encoded = STANDARD.encode(der.as_ref());
        let lines: Vec<&str> = encoded
            .as_bytes()
            .chunks(64)
            .map(|line| std::str::from_utf8(line).unwrap_or_default())
            .collect();
        format!(
            "-----BEGIN PUBLIC KEY-----\n{}\n-----END PUBLIC KEY-----\n",
            lines.join("\n")
        )
    }

    /// The public key as a JSON Web Key, as a key set publishes it.
    pub fn jwk(&self) -> Value {
        let public = self.key.public_key();
        let n = public.modulus().big_endian_without_leading_zero();
        let e = public.exponent().big_endian_without_leading_zero();
        json!({
            "kty": "RSA",
            "use": "sig",
            "alg": "RS256",
            "kid": self.id,
            "n": URL_SAFE_NO_PAD.encode(n),
            "e": URL_SAFE_NO_PAD.encode(e),
        })
    }

    /// A JWT with exactly `claims`, signed with RS256 and naming the key's
    /// ID.
    ///
    /// # Panics
    ///
    /// Never: signing with a generated key does not fail.
    pub fn token(&self, claims: &Value) -> String {
        self.token_of_type("JWT", claims)
    }

    /// A token signed with this key, whose header names `typ`, such as
    /// `oauth-id-jag+jwt`.
    ///
    /// # Panics
    ///
    /// Never: signing with a generated key does not fail.
    #[expect(
        clippy::expect_used,
        reason = "signing with a generated key does not fail"
    )]
    pub fn token_of_type(&self, typ: &str, claims: &Value) -> String {
        let header = json!({"alg": "RS256", "typ": typ, "kid": self.id});
        let encode = |value: &Value| URL_SAFE_NO_PAD.encode(value.to_string());
        let signing_input = format!("{}.{}", encode(&header), encode(claims));
        let mut signature = vec![0; self.key.public_modulus_len()];
        let rng = SystemRandom::new();
        self.key
            .sign(
                &RSA_PKCS1_SHA256,
                &rng,
                signing_input.as_bytes(),
                &mut signature,
            )
            .expect("sign the token");
        format!("{signing_input}.{}", URL_SAFE_NO_PAD.encode(signature))
    }
}

/// How a [`FakeIdp`] answers requests to its endpoints.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
#[non_exhaustive]
pub enum Fault {
    /// Answers every request.
    #[default]
    Healthy,
    /// Answers every request with 500.
    ServerError,
    /// Answers every request with 200 and a body that is not JSON.
    MalformedJson,
    /// Publishes the keys under key IDs that no token names.
    WrongKeyId,
    /// Holds every request until the fault changes, then answers it as
    /// the new fault says, or until the identity provider is dropped.  A
    /// client's timeout expires first, whatever its length, unless the test
    /// changes the fault, which lets a test act while a request is in
    /// flight.
    Slow,
}

/// The paths of a [`FakeIdp`]'s endpoints, below its URL.
const JWKS: &str = "/jwks";
const INTROSPECTION: &str = "/introspect";
const METADATA: &str = "/.well-known/oauth-authorization-server";

/// A fake identity provider that serves over HTTP on a loopback port until
/// it is dropped: it signs JWTs with any claims, serves its JSON Web Key
/// Set, its RFC 8414 metadata, and an RFC 7662 token introspection
/// endpoint, rotates its keys, and fails on demand.  Its methods may be
/// called from any task.
#[derive(Debug)]
pub struct FakeIdp {
    url: String,
    state: Arc<Mutex<State>>,
    /// The fault every request reads; dropping it releases held requests.
    fault: watch::Sender<Fault>,
    server: JoinHandle<std::io::Result<()>>,
}

#[derive(Debug, Default)]
struct State {
    url: String,
    /// The signing key first, then the older keys the set still publishes.
    keys: Vec<Arc<RsaKeyPair>>,
    generated: usize,
    client: Option<(String, String)>,
    active: HashMap<String, Value>,
    requests: HashMap<String, usize>,
}

impl FakeIdp {
    /// Starts an identity provider with one signing key on a loopback port.
    ///
    /// # Errors
    ///
    /// When no loopback port can be bound.
    pub async fn start() -> std::io::Result<Self> {
        let listener = TcpListener::bind("127.0.0.1:0").await?;
        let url = format!("http://{}", listener.local_addr()?);
        let state = Arc::new(Mutex::new(State {
            url: url.clone(),
            ..State::default()
        }));
        let (fault, watching) = watch::channel(Fault::Healthy);
        let app = {
            let state = state.clone();
            Router::new().fallback(move |request: Request<Body>| {
                serve(state.clone(), watching.clone(), request)
            })
        };
        let server = tokio::spawn(axum::serve(listener, app).into_future());
        let idp = Self {
            url,
            state,
            fault,
            server,
        };
        idp.rotate();
        Ok(idp)
    }

    fn lock(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// The base URL, which is also the issuer its metadata names.
    pub fn url(&self) -> &str {
        &self.url
    }

    /// The URL of the JSON Web Key Set.
    pub fn jwks_uri(&self) -> String {
        format!("{}{JWKS}", self.url)
    }

    /// The URL of the RFC 7662 introspection endpoint.
    pub fn introspection_url(&self) -> String {
        format!("{}{INTROSPECTION}", self.url)
    }

    /// The URL of the RFC 8414 authorization server metadata.
    pub fn metadata_url(&self) -> String {
        format!("{}{METADATA}", self.url)
    }

    /// Adds a new signing key, `key-1`, `key-2`, and so on, which signs the
    /// tokens from now on.  The key set keeps publishing the older keys
    /// until [`retire`](Self::retire).
    pub fn rotate(&self) {
        let mut state = self.lock();
        state.generated += 1;
        let key = RsaKeyPair::generate(format!("key-{}", state.generated));
        state.keys.insert(0, Arc::new(key));
    }

    /// Stops publishing every key but the one that signs tokens now.
    pub fn retire(&self) {
        self.lock().keys.truncate(1);
    }

    /// The key that signs tokens now.
    pub fn key(&self) -> Arc<RsaKeyPair> {
        self.lock().keys[0].clone()
    }

    /// A JWT with exactly `claims`, signed with RS256 by the key that signs
    /// tokens now and naming its key ID.
    pub fn token(&self, claims: &Value) -> String {
        self.key().token(claims)
    }

    /// Makes the introspection endpoint answer `response` for `token`.  Any
    /// other token is inactive, and the endpoint answers
    /// `{"active": false}`.
    pub fn activate(&self, token: impl Into<String>, response: Value) {
        self.lock().active.insert(token.into(), response);
    }

    /// Makes the introspection endpoint answer 401 unless the request
    /// authenticates as `client_id` with `secret`, in an HTTP Basic
    /// `Authorization` header or in the form body.
    pub fn require_client(&self, client_id: impl Into<String>, secret: impl Into<String>) {
        self.lock().client = Some((client_id.into(), secret.into()));
    }

    /// Makes every later request get the answer `fault` describes.
    pub fn set_fault(&self, fault: Fault) {
        self.fault.send_replace(fault);
    }

    /// How many requests the endpoint at `url` has received, failed ones
    /// included.
    pub fn requests(&self, url: &str) -> usize {
        let path = url.strip_prefix(&self.url).unwrap_or(url);
        self.lock().requests.get(path).copied().unwrap_or_default()
    }
}

impl Drop for FakeIdp {
    fn drop(&mut self) {
        self.server.abort();
    }
}

/// Answers a request to any endpoint.
async fn serve(
    state: Arc<Mutex<State>>,
    mut faults: watch::Receiver<Fault>,
    request: Request<Body>,
) -> Response {
    let lock = || state.lock().unwrap_or_else(PoisonError::into_inner);
    let path = request.uri().path().to_owned();
    *lock().requests.entry(path.clone()).or_default() += 1;
    let mut fault = *faults.borrow_and_update();
    while fault == Fault::Slow {
        // The sender drops with the identity provider.
        if faults.changed().await.is_err() {
            return StatusCode::SERVICE_UNAVAILABLE.into_response();
        }
        fault = *faults.borrow_and_update();
    }
    match fault {
        Fault::ServerError => {
            return (StatusCode::INTERNAL_SERVER_ERROR, "Internal Server Error").into_response();
        }
        Fault::MalformedJson => return "<html>not json</html>".into_response(),
        Fault::Healthy | Fault::WrongKeyId | Fault::Slow => {}
    }
    let (parts, body) = request.into_parts();
    let body = axum::body::to_bytes(body, 1 << 20)
        .await
        .unwrap_or_default();
    let state = lock();
    let (status, document) = match path.as_str() {
        JWKS => (StatusCode::OK, jwks(&state, fault == Fault::WrongKeyId)),
        METADATA => (StatusCode::OK, metadata(&state.url)),
        INTROSPECTION => introspect(&state, &parts.headers, &body),
        _ => return StatusCode::NOT_FOUND.into_response(),
    };
    (
        status,
        [(header::CONTENT_TYPE, "application/json")],
        document.to_string(),
    )
        .into_response()
}

/// The published keys as a JSON Web Key Set, under key IDs no token names
/// when `wrong_key_id` is set.
fn jwks(state: &State, wrong_key_id: bool) -> Value {
    let keys = state.keys.iter().map(|key| {
        let mut jwk = key.jwk();
        if wrong_key_id {
            jwk["kid"] = format!("not-{}", key.id()).into();
        }
        jwk
    });
    json!({"keys": keys.collect::<Vec<_>>()})
}

fn metadata(url: &str) -> Value {
    json!({
        "issuer": url,
        "authorization_endpoint": format!("{url}/authorize"),
        "token_endpoint": format!("{url}/token"),
        "jwks_uri": format!("{url}{JWKS}"),
        "introspection_endpoint": format!("{url}{INTROSPECTION}"),
    })
}

/// The status and body that answer an introspection request.
fn introspect(state: &State, headers: &HeaderMap, body: &Bytes) -> (StatusCode, Value) {
    let form = form(body);
    let field = |name: &str| form.get(name).cloned().unwrap_or_default();
    let credentials =
        basic(headers).unwrap_or_else(|| (field("client_id"), field("client_secret")));
    if state
        .client
        .as_ref()
        .is_some_and(|client| *client != credentials)
    {
        return (StatusCode::UNAUTHORIZED, json!({"error": "invalid_client"}));
    }
    let response = state.active.get(&field("token")).cloned();
    (
        StatusCode::OK,
        response.unwrap_or_else(|| json!({"active": false})),
    )
}

/// The credentials of an HTTP Basic `Authorization` header.
fn basic(headers: &HeaderMap) -> Option<(String, String)> {
    let value = headers.get(header::AUTHORIZATION)?.to_str().ok()?;
    let decoded = STANDARD.decode(value.strip_prefix("Basic ")?).ok()?;
    let decoded = String::from_utf8(decoded).ok()?;
    let (id, secret) = decoded.split_once(':')?;
    Some((id.to_owned(), secret.to_owned()))
}

/// A form body's fields, with `+` as a space and `%XX` decoded.
fn form(body: &[u8]) -> HashMap<String, String> {
    let decode = |text: &str| {
        let bytes = text.as_bytes();
        let mut out = Vec::with_capacity(bytes.len());
        let mut i = 0;
        while i < bytes.len() {
            let hex = bytes
                .get(i + 1..i + 3)
                .and_then(|hex| std::str::from_utf8(hex).ok());
            match (
                bytes[i],
                hex.and_then(|hex| u8::from_str_radix(hex, 16).ok()),
            ) {
                (b'%', Some(byte)) => {
                    out.push(byte);
                    i += 3;
                    continue;
                }
                (b'+', _) => out.push(b' '),
                (byte, _) => out.push(byte),
            }
            i += 1;
        }
        String::from_utf8_lossy(&out).into_owned()
    };
    let text = String::from_utf8_lossy(body);
    let pairs = text.split('&').filter_map(|pair| pair.split_once('='));
    pairs
        .map(|(name, value)| (decode(name), decode(value)))
        .collect()
}
