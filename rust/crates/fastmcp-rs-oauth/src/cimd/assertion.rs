//! RFC 7523 `private_key_jwt` assertions of clients resolved from a
//! document: Python `FastMCP`'s `CIMDAssertionValidator`.

mod key_sets;

use std::{
    collections::HashMap,
    sync::{Mutex, MutexGuard, PoisonError},
    time::Duration,
};

use base64::{Engine as _, engine::general_purpose::URL_SAFE_NO_PAD};
use fastmcp::{
    auth::AuthProvider as _,
    store::{AnyStore, Store as _, StoreError, Ttl},
};
use fastmcp_auth::{Algorithm, JwtVerifier};
use serde_json::{Map, Value};
use sha2::{Digest as _, Sha256};

use self::key_sets::Family;
pub(super) use self::key_sets::KeySets;
use super::{CimdDocument, clock::Clock, jwk::public_key_pem};

/// The signing algorithms an assertion may use: the RSA and EC families,
/// whose public keys a client can publish.  Python also accepts ES512,
/// which `fastmcp_auth` cannot verify, so an ES512 assertion is refused as
/// an unsupported algorithm.
const ASSERTION_ALGORITHMS: [&str; 8] = [
    "RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384",
];

/// The longest an assertion may live, from its `iat`, or from now when it
/// has none.
const MAX_ASSERTION_LIFETIME: f64 = 300.0;

/// How far this server's clock may be from the client's.
const CLOCK_SKEW: f64 = 30.0;

/// How often expired `jti`s are dropped, in seconds.
const CLEANUP_INTERVAL: f64 = 60.0;

/// The most unexpired `jti`s one client may have remembered at once.
/// Python caps all clients together at 10,000, so one client could refuse
/// every other client's assertions; here only the client over its share is
/// refused.
pub(super) const MAX_JTIS_PER_CLIENT: usize = 1000;

/// The store collection that replicas share their accepted `jti`s through.
const JTI_COLLECTION: &str = "fastmcp-cimd-assertion-jtis";

/// The refusal for an assertion that does not parse or verify.  The
/// verifier's own reason can quote a fetched key set, so it is only logged.
const INVALID: &str = "Invalid JWT assertion";

/// Checks assertions and remembers each one's `jti` until it has expired,
/// so that none is accepted twice.  A `jti` is claimed first in this
/// process, atomically, and then in the store, which replicas share: the
/// store has no insert-if-absent, so two replicas that check the same new
/// `jti` at the same moment can both accept it, while a replay that
/// arrives after the first request has written the store is refused.
/// Python keeps `jti`s in the process only.
#[derive(Debug)]
pub(super) struct AssertionValidator {
    clock: Clock,
    key_sets: KeySets,
    max_jtis_per_client: usize,
    store: AnyStore,
    state: Mutex<State>,
}

#[derive(Debug)]
struct State {
    /// For each client, when each of its remembered assertions may be
    /// forgotten, by a digest of the client and the `jti`, so that a long
    /// `jti` costs no more memory than a short one.
    jtis: HashMap<String, HashMap<[u8; 32], f64>>,
    last_cleanup: f64,
}

impl AssertionValidator {
    pub(super) fn new(
        clock: Clock,
        key_sets: KeySets,
        max_jtis_per_client: usize,
        store: AnyStore,
    ) -> Self {
        let last_cleanup = clock.now();
        Self {
            clock,
            key_sets,
            max_jtis_per_client,
            store,
            state: Mutex::new(State {
                jtis: HashMap::new(),
                last_cleanup,
            }),
        }
    }

    fn lock(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Checks `assertion` for the client `client_id` at `token_endpoint`
    /// against `doc`'s keys, as Python's `validate_assertion` does: the
    /// signature, `iss` and `sub` naming the client, `aud` naming the
    /// endpoint, a lifetime of at most 300 seconds, and a `jti` not used
    /// before.
    ///
    /// # Errors
    ///
    /// What was wrong, in words that quote nothing fetched.
    pub(super) async fn validate(
        &self,
        assertion: &str,
        client_id: &str,
        token_endpoint: &str,
        doc: &CimdDocument,
    ) -> Result<(), String> {
        self.clean_up_now_and_then();
        let header = decode_header(assertion).ok_or(INVALID)?;
        let name = header
            .get("alg")
            .and_then(Value::as_str)
            .filter(|alg| ASSERTION_ALGORITHMS.contains(alg));
        let algorithm = name.and_then(|alg| Some((alg.parse::<Algorithm>().ok()?, alg)));
        let Some((algorithm, name)) = algorithm else {
            return Err(format!(
                "Unsupported assertion algorithm: {}",
                python_repr(header.get("alg"))
            ));
        };
        let key = self.key(doc, &header, Family::of(name), client_id).await?;
        let verifier = JwtVerifier::builder()
            .issuer(client_id)
            .audience(token_endpoint)
            .algorithm(algorithm)
            .public_key(key)
            .build();
        // Only a key of the wrong type for the algorithm fails here.
        let Ok(verifier) = verifier else {
            return Err(INVALID.to_owned());
        };
        let token = match verifier.verify_token(assertion).await {
            Ok(token) => token,
            Err(error) => {
                tracing::debug!(client_id, %error, "CIMD client assertion did not verify");
                return Err(INVALID.to_owned());
            }
        };
        let now = self.clock.now();
        let (jti, exp) = check_claims(&token.claims, client_id, now)?;
        self.remember_jti(client_id, jti, exp, now).await
    }

    /// The PEM public key an assertion with `header` is checked against:
    /// the key from the document's `jwks_uri`, which [`KeySets`] fetches
    /// and caches by URL, or from its inline `jwks`.
    async fn key(
        &self,
        doc: &CimdDocument,
        header: &Map<String, Value>,
        family: Family,
        client_id: &str,
    ) -> Result<String, String> {
        let Some(jwks_uri) = &doc.jwks_uri else {
            return match doc.jwks.as_ref().filter(|jwks| !jwks.is_empty()) {
                Some(jwks) => inline_key(jwks, header),
                None => {
                    Err("CIMD document must have jwks_uri or jwks for private_key_jwt".to_owned())
                }
            };
        };
        let kid = header
            .get("kid")
            .and_then(Value::as_str)
            .unwrap_or_default();
        let key = match self.key_sets.key(jwks_uri, kid, family).await {
            Ok(key) => key,
            Err(error) => {
                tracing::debug!(client_id, %error, "CIMD client assertion has no key");
                return Err(INVALID.to_owned());
            }
        };
        public_key_pem(&key).ok_or_else(|| INVALID.to_owned())
    }

    /// Records `jti` until its assertion has expired, allowing for clock
    /// skew, and refuses one already recorded here or in the store.  The
    /// check and the record in this process happen under one lock, so two
    /// requests here with the same assertion cannot both pass.  A `jti` is
    /// kept per client, so one client cannot make another's assertion look
    /// replayed or crowd out its `jti`s.
    async fn remember_jti(
        &self,
        client_id: &str,
        jti: &str,
        exp: f64,
        now: f64,
    ) -> Result<(), String> {
        let key = jti_key(client_id, jti);
        let until = exp + CLOCK_SKEW;
        self.claim_here(client_id, jti, key, until, now)?;
        match self.claim_in_store(&key, until, now).await {
            Ok(true) => Ok(()),
            Ok(false) => Err(format!("Assertion replay detected: jti {jti} already used")),
            Err(error) => {
                // The assertion was not accepted, so the client may send it
                // again once the store answers.
                self.lock()
                    .jtis
                    .entry(client_id.to_owned())
                    .or_default()
                    .remove(&key);
                tracing::warn!(client_id, %error, "the store of CIMD assertion jtis failed");
                Err("Server overloaded, please retry".to_owned())
            }
        }
    }

    fn claim_here(
        &self,
        client_id: &str,
        jti: &str,
        key: [u8; 32],
        until: f64,
        now: f64,
    ) -> Result<(), String> {
        let mut state = self.lock();
        let jtis = state.jtis.entry(client_id.to_owned()).or_default();
        if jtis.get(&key).is_some_and(|until| *until > now) {
            return Err(format!("Assertion replay detected: jti {jti} already used"));
        }
        jtis.remove(&key);
        if jtis.len() >= self.max_jtis_per_client {
            jtis.retain(|_, until| *until >= now);
            if jtis.len() >= self.max_jtis_per_client {
                tracing::warn!(
                    client_id,
                    max = self.max_jtis_per_client,
                    "a CIMD client has too many live assertions, possible attack"
                );
                return Err("Server overloaded, please retry".to_owned());
            }
        }
        jtis.insert(key, until);
        Ok(())
    }

    /// Records the `jti` in the store unless it is there already, and says
    /// whether it was recorded.
    async fn claim_in_store(
        &self,
        key: &[u8; 32],
        until: f64,
        now: f64,
    ) -> Result<bool, StoreError> {
        let name = URL_SAFE_NO_PAD.encode(key);
        if self.store.get(JTI_COLLECTION, &name).await?.is_some() {
            return Ok(false);
        }
        let ttl = Duration::try_from_secs_f64(until - now)
            .unwrap_or_default()
            .max(Duration::from_secs(1));
        let mut value = Map::new();
        value.insert("expires_at".to_owned(), Value::from(until));
        self.store
            .put(JTI_COLLECTION, &name, value, Ttl::After(ttl))
            .await?;
        Ok(true)
    }

    /// Drops expired `jti`s once a minute, so the cache does not fill with
    /// assertions that can no longer be replayed.
    fn clean_up_now_and_then(&self) {
        let now = self.clock.now();
        let mut state = self.lock();
        if now - state.last_cleanup > CLEANUP_INTERVAL {
            for jtis in state.jtis.values_mut() {
                jtis.retain(|_, until| *until >= now);
            }
            state.jtis.retain(|_, jtis| !jtis.is_empty());
            state.last_cleanup = now;
        }
    }

    #[cfg(test)]
    fn remembered(&self) -> usize {
        self.lock().jtis.values().map(HashMap::len).sum()
    }
}

/// A digest of a client and a `jti`, the client's length first so that no
/// two pairs share one.
fn jti_key(client_id: &str, jti: &str) -> [u8; 32] {
    let mut digest = Sha256::new();
    digest.update(client_id.len().to_be_bytes());
    digest.update(client_id);
    digest.update(jti);
    digest.finalize().into()
}

/// The header of a compact JWS, without checking anything else.
fn decode_header(token: &str) -> Option<Map<String, Value>> {
    let (header, _) = token.split_once('.')?;
    let bytes = URL_SAFE_NO_PAD.decode(header.trim_end_matches('=')).ok()?;
    serde_json::from_slice(&bytes).ok()
}

/// The key of an inline key set that the header's `kid` names, or the
/// only key when none does, as a PEM public key.
fn inline_key(jwks: &Map<String, Value>, header: &Map<String, Value>) -> Result<String, String> {
    let keys = jwks
        .get("keys")
        .and_then(Value::as_array)
        .map_or(&[][..], Vec::as_slice);
    if keys.is_empty() {
        return Err("JWKS document contains no keys".to_owned());
    }
    let kid = header
        .get("kid")
        .and_then(Value::as_str)
        .filter(|kid| !kid.is_empty());
    let named = keys
        .iter()
        .find(|key| kid.is_some() && key.get("kid").and_then(Value::as_str) == kid);
    let key = match (named, keys) {
        (Some(key), _) => key,
        (None, [only]) => {
            tracing::warn!("No matching kid in JWKS, using single available key");
            only
        }
        (None, _) => {
            return Err(format!(
                "No matching key found for kid={} in JWKS",
                kid.unwrap_or("None")
            ));
        }
    };
    key.as_object()
        .and_then(public_key_pem)
        .ok_or_else(|| "Failed to convert JWK to PEM".to_owned())
}

/// Python `FastMCP`'s claim rules for a verified assertion, in Python's
/// order.  Returns the `jti` and the `exp`.
fn check_claims<'a>(
    claims: &'a Map<String, Value>,
    client_id: &str,
    now: f64,
) -> Result<(&'a str, f64), String> {
    let exp_claim = claims.get("exp").filter(|exp| truthy(exp));
    let Some((exp_claim, exp)) = exp_claim.and_then(|claim| Some((claim, number(claim)?))) else {
        return Err("Assertion must include exp claim".to_owned());
    };
    if exp < now - CLOCK_SKEW {
        return Err("Assertion has expired".to_owned());
    }
    if let Some(iat) = claims.get("iat").filter(|iat| truthy(iat)) {
        let Some(issued) = number(iat) else {
            return Err("Assertion iat must be a number".to_owned());
        };
        if issued > now + CLOCK_SKEW {
            return Err("Assertion iat is in the future".to_owned());
        }
        if exp - issued > MAX_ASSERTION_LIFETIME {
            let lifetime = lifetime_text(exp_claim, iat, exp - issued);
            return Err(format!(
                "Assertion lifetime too long: {lifetime}s (max 300s)"
            ));
        }
    } else if exp > now + MAX_ASSERTION_LIFETIME {
        return Err("Assertion exp too far in future (max 300s)".to_owned());
    }
    if claims.get("sub").and_then(Value::as_str) != Some(client_id) {
        return Err(format!("Assertion sub claim must be {client_id}"));
    }
    match claims.get("jti").filter(|jti| truthy(jti)) {
        None => Err("Assertion must include jti claim".to_owned()),
        Some(Value::String(jti)) => Ok((jti, exp)),
        Some(_) => Err("Assertion jti claim must be a string".to_owned()),
    }
}

/// A JSON number as Python compares it, with `true` and `false` as 1 and 0.
fn number(value: &Value) -> Option<f64> {
    match value {
        Value::Number(number) => number.as_f64(),
        Value::Bool(flag) => Some(f64::from(u8::from(*flag))),
        _ => None,
    }
}

/// Whether Python counts a JSON value as true.
fn truthy(value: &Value) -> bool {
    match value {
        Value::Null => false,
        Value::Bool(flag) => *flag,
        Value::Number(number) => number.as_f64() != Some(0.0),
        Value::String(text) => !text.is_empty(),
        Value::Array(items) => !items.is_empty(),
        Value::Object(members) => !members.is_empty(),
    }
}

/// `exp - iat` as Python writes it: an integer when both are integers.
fn lifetime_text(exp: &Value, iat: &Value, lifetime: f64) -> String {
    match (exp.as_i64(), iat.as_i64()) {
        (Some(exp), Some(iat)) => (i128::from(exp) - i128::from(iat)).to_string(),
        _ => format!("{lifetime:?}"),
    }
}

/// A header value as Python's `repr` writes it in an error message.
fn python_repr(value: Option<&Value>) -> String {
    match value {
        None | Some(Value::Null) => "None".to_owned(),
        Some(Value::String(text)) => format!("'{text}'"),
        Some(Value::Bool(flag)) => if *flag { "True" } else { "False" }.to_owned(),
        Some(other) => other.to_string(),
    }
}

#[cfg(test)]
mod tests;
