//! The algorithms a [`JwtVerifier`](crate::JwtVerifier) accepts, and the
//! keys it reads: a configured PEM key or shared secret, or a JSON Web Key
//! checked as joserfc checks one when it imports it.

use std::{fmt, str::FromStr};

use jsonwebtoken::DecodingKey;
use serde_json::{Map, Value};

use crate::jws::{decode, is_string_list, is_url};

/// A JWS algorithm that a [`JwtVerifier`](crate::JwtVerifier) accepts.  A
/// token whose `alg` header names another algorithm than the configured one
/// is refused, which rules out algorithm confusion.
///
/// Python `FastMCP` also accepts ES512 and Ed448, which `jsonwebtoken`
/// cannot verify; parsing either name is an error.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Hash)]
#[non_exhaustive]
pub enum Algorithm {
    /// HMAC with SHA-256, with a shared secret.
    HS256,
    /// HMAC with SHA-384, with a shared secret.
    HS384,
    /// HMAC with SHA-512, with a shared secret.
    HS512,
    /// RSASSA-PKCS1-v1_5 with SHA-256.
    #[default]
    RS256,
    /// RSASSA-PKCS1-v1_5 with SHA-384.
    RS384,
    /// RSASSA-PKCS1-v1_5 with SHA-512.
    RS512,
    /// RSASSA-PSS with SHA-256, and a salt as long as the hash.
    PS256,
    /// RSASSA-PSS with SHA-384, and a salt as long as the hash.
    PS384,
    /// RSASSA-PSS with SHA-512, and a salt as long as the hash.
    PS512,
    /// ECDSA on P-256 with SHA-256.
    ES256,
    /// ECDSA on P-384 with SHA-384.
    ES384,
    /// `EdDSA` with an Ed25519 key, the name RFC 8037 gives it.
    EdDSA,
    /// `EdDSA` with an Ed25519 key, the name RFC 9864 gives it.  A token
    /// must name the same one as the verifier.
    Ed25519,
}

/// The key types of RFC 7518 and RFC 8037.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum KeyType {
    Oct,
    Rsa,
    Ec,
    Okp,
}

/// The key types a JSON Web Key Set may hold for a verifier: every type
/// but shared secrets.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum JwkType {
    Rsa,
    Ec,
    Okp,
}

impl JwkType {
    /// The `kty` of the type, and the members of its keys, which must be
    /// strings, with how many of them, from the first, a public key
    /// requires.
    fn spec(self) -> (&'static str, &'static [&'static str], usize) {
        match self {
            Self::Rsa => ("RSA", &["n", "e", "d", "p", "q", "dp", "dq", "qi"], 2),
            Self::Ec => ("EC", &["crv", "x", "y", "d"], 3),
            Self::Okp => ("OKP", &["crv", "x", "d"], 2),
        }
    }
}

/// The algorithms by name, in the order of the enum.
const NAMES: [(&str, Algorithm); 13] = [
    ("HS256", Algorithm::HS256),
    ("HS384", Algorithm::HS384),
    ("HS512", Algorithm::HS512),
    ("RS256", Algorithm::RS256),
    ("RS384", Algorithm::RS384),
    ("RS512", Algorithm::RS512),
    ("PS256", Algorithm::PS256),
    ("PS384", Algorithm::PS384),
    ("PS512", Algorithm::PS512),
    ("ES256", Algorithm::ES256),
    ("ES384", Algorithm::ES384),
    ("EdDSA", Algorithm::EdDSA),
    ("Ed25519", Algorithm::Ed25519),
];

impl Algorithm {
    /// The algorithm's name, as a token's `alg` header writes it.
    pub fn name(self) -> &'static str {
        NAMES
            .iter()
            .find(|(_, a)| *a == self)
            .map_or("", |(name, _)| name)
    }

    pub(crate) fn key_type(self) -> KeyType {
        match self {
            Self::HS256 | Self::HS384 | Self::HS512 => KeyType::Oct,
            Self::RS256 | Self::RS384 | Self::RS512 | Self::PS256 | Self::PS384 | Self::PS512 => {
                KeyType::Rsa
            }
            Self::ES256 | Self::ES384 => KeyType::Ec,
            Self::EdDSA | Self::Ed25519 => KeyType::Okp,
        }
    }

    /// The type of the algorithm's keys in a key set, or `None` for HS*,
    /// whose shared secret a key set never holds.
    pub(crate) fn jwk_type(self) -> Option<JwkType> {
        match self.key_type() {
            KeyType::Oct => None,
            KeyType::Rsa => Some(JwkType::Rsa),
            KeyType::Ec => Some(JwkType::Ec),
            KeyType::Okp => Some(JwkType::Okp),
        }
    }

    pub(crate) fn jsonwebtoken(self) -> jsonwebtoken::Algorithm {
        use jsonwebtoken::Algorithm as A;
        match self {
            Self::HS256 => A::HS256,
            Self::HS384 => A::HS384,
            Self::HS512 => A::HS512,
            Self::RS256 => A::RS256,
            Self::RS384 => A::RS384,
            Self::RS512 => A::RS512,
            Self::PS256 => A::PS256,
            Self::PS384 => A::PS384,
            Self::PS512 => A::PS512,
            Self::ES256 => A::ES256,
            Self::ES384 => A::ES384,
            Self::EdDSA | Self::Ed25519 => A::EdDSA,
        }
    }
}

impl fmt::Display for Algorithm {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.name())
    }
}

/// An algorithm name that [`Algorithm`] does not support.
#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
#[error("unsupported algorithm: {0}")]
pub struct UnsupportedAlgorithm(String);

impl FromStr for Algorithm {
    type Err = UnsupportedAlgorithm;

    fn from_str(name: &str) -> Result<Self, Self::Err> {
        let found = NAMES.iter().find(|(n, _)| *n == name);
        found
            .map(|(_, algorithm)| *algorithm)
            .ok_or_else(|| UnsupportedAlgorithm(name.to_owned()))
    }
}

/// What makes a configured key look like a PEM public key, which an HS*
/// verifier refuses, so a public key is never used as a shared secret.
const PEM_MARKERS: [&str; 4] = [
    "-----BEGIN PUBLIC KEY-----",
    "-----BEGIN RSA PUBLIC KEY-----",
    "-----BEGIN EC PUBLIC KEY-----",
    "-----BEGIN CERTIFICATE-----",
];

pub(crate) fn looks_like_pem(key: &str) -> bool {
    PEM_MARKERS.iter().any(|marker| key.contains(marker))
}

/// Reads a configured key for `algorithm`: the shared secret's bytes for
/// HS*, and a PEM public key otherwise.
pub(crate) fn static_key(
    algorithm: Algorithm,
    key: &str,
) -> Result<DecodingKey, jsonwebtoken::errors::Error> {
    match algorithm.key_type() {
        KeyType::Oct => DecodingKey::from_secret(key.as_bytes()),
        KeyType::Rsa => DecodingKey::from_rsa_pem(key.as_bytes()),
        KeyType::Ec => DecodingKey::from_ec_pem(key.as_bytes()),
        KeyType::Okp => DecodingKey::from_ed_pem(key.as_bytes()),
    }
}

/// The `key_ops` each `use` allows.
const SIGNING_OPS: [&str; 2] = ["sign", "verify"];
const ENCRYPTION_OPS: [&str; 6] = [
    "encrypt",
    "decrypt",
    "wrapKey",
    "unwrapKey",
    "deriveKey",
    "deriveBits",
];

/// Whether `value` is one of `choices`, or a list of them.
fn one_of(value: &Value, choices: &[&str]) -> bool {
    let is = |item: &Value| item.as_str().is_some_and(|s| choices.contains(&s));
    match value {
        Value::Array(items) => items.iter().all(is),
        other => is(other),
    }
}

/// Whether a known JWK parameter has a valid value.
fn valid_parameter(name: &str, value: &Value) -> bool {
    match name {
        "use" => one_of(value, &["sig", "enc"]),
        "key_ops" => one_of(value, &[&SIGNING_OPS[..], &ENCRYPTION_OPS[..]].concat()),
        "x5u" => is_url(value),
        "x5c" => is_string_list(value),
        _ => value.is_string(),
    }
}

/// The JWK parameters joserfc checks on every key.
const PARAMETERS: [&str; 9] = [
    "kty", "use", "key_ops", "alg", "kid", "x5u", "x5c", "x5t", "x5t#S256",
];

/// Checks a JWK's parameters as joserfc does when it imports one, so a key
/// that Python skips is skipped here too.
fn check_jwk(raw: &Map<String, Value>, jwk_type: JwkType) -> Result<(), String> {
    for name in PARAMETERS {
        if raw
            .get(name)
            .is_some_and(|value| !valid_parameter(name, value))
        {
            return Err(format!("the key's {name} is not valid"));
        }
    }
    let (_, names, required) = jwk_type.spec();
    for (i, name) in names.iter().enumerate() {
        let value = raw.get(*name);
        if value.is_none() && i < required || value.is_some_and(|v| !v.is_string()) {
            return Err(format!("the key's {name} is missing or not a string"));
        }
    }
    if raw.contains_key("oth") && jwk_type == JwkType::Rsa {
        return Err("the key has other primes, which are not supported".to_owned());
    }
    let (Some(usage), Some(ops)) = (raw.get("use"), raw.get("key_ops")) else {
        return Ok(());
    };
    // joserfc looks the use up and walks key_ops, so a list use, or a
    // key_ops that is one string, never matches.
    let allowed: &[&str] = match usage.as_str() {
        Some("sig") => &SIGNING_OPS,
        Some("enc") => &ENCRYPTION_OPS,
        _ => &[],
    };
    let listed = ops.as_array().map_or(&[][..], Vec::as_slice);
    let matches = !allowed.is_empty()
        && ops.is_array()
        && listed
            .iter()
            .all(|op| op.as_str().is_some_and(|op| allowed.contains(&op)));
    if matches {
        Ok(())
    } else {
        Err("the key's use and key_ops do not match".to_owned())
    }
}

/// The EC curves a key set's keys may use, with the size of a coordinate.
/// `jsonwebtoken` has no ES512, so P-521 keys are skipped.
const CURVES: [(&str, usize); 2] = [("P-256", 32), ("P-384", 48)];

/// A member of a JWK that `check_jwk` found to be a string, decoded.
fn member(raw: &Map<String, Value>, name: &str) -> Result<Vec<u8>, String> {
    let text = raw.get(name).and_then(Value::as_str).unwrap_or_default();
    decode(text).map_err(|error| format!("the key's {name} does not decode: {error}"))
}

/// `bytes` without leading zeros, as an integer is written.
fn trim_zeros(bytes: &[u8]) -> &[u8] {
    let start = bytes.iter().position(|b| *b != 0).unwrap_or(bytes.len());
    &bytes[start..]
}

/// Reads the public key of a JWK of `key_type`, or says why it is
/// unusable: another key type than the algorithm's, a parameter joserfc
/// refuses, or a member that does not decode or is out of range.
pub(crate) fn jwk_key(raw: &Map<String, Value>, jwk_type: JwkType) -> Result<DecodingKey, String> {
    let kty = raw.get("kty").and_then(Value::as_str);
    if kty != Some(jwk_type.spec().0) {
        return Err(format!("key type {kty:?} is incompatible"));
    }
    check_jwk(raw, jwk_type)?;
    match jwk_type {
        JwkType::Rsa => {
            let (n, e) = (member(raw, "n")?, member(raw, "e")?);
            let e = trim_zeros(&e);
            // Python reads the exponent as an integer, and the crypto
            // libraries take one that fits in 31 bits.
            if e.len() > 4 || e.len() == 4 && e[0] >= 0x80 {
                return Err("the RSA exponent is too large".to_owned());
            }
            Ok(DecodingKey::from_rsa_raw_components(trim_zeros(&n), e))
        }
        JwkType::Ec => {
            let crv = raw.get("crv").and_then(Value::as_str);
            let curve = CURVES.iter().find(|(name, _)| Some(*name) == crv);
            let Some((_, size)) = curve.copied() else {
                return Err(format!("the curve {crv:?} is not supported"));
            };
            let (x, y) = (member(raw, "x")?, member(raw, "y")?);
            // Python reads each coordinate as an integer, so leading zeros
            // may be missing or extra.
            let (x, y) = (trim_zeros(&x), trim_zeros(&y));
            if x.len() > size || y.len() > size {
                return Err("the EC key's coordinates are too long".to_owned());
            }
            let mut point = vec![0; 1 + 2 * size];
            point[0] = 4;
            point[1 + size - x.len()..=size].copy_from_slice(x);
            point[1 + 2 * size - y.len()..].copy_from_slice(y);
            Ok(DecodingKey::from_ec_der(&point))
        }
        JwkType::Okp => {
            if raw.get("crv").and_then(Value::as_str) != Some("Ed25519") {
                return Err(format!("the curve {:?} is not supported", raw.get("crv")));
            }
            let x = member(raw, "x")?;
            if x.len() != 32 {
                return Err("the Ed25519 key has the wrong length".to_owned());
            }
            Ok(DecodingKey::from_ed_der(&x))
        }
    }
}
