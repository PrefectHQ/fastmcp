//! Compact JWS parsing with the header checks of joserfc, the library
//! Python `FastMCP`'s verifier uses, so that a token with a malformed
//! header gets the verdict it gets in Python before any key is looked up.

use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use serde_json::{Map, Value};

/// The limits joserfc puts on the segments of a compact JWS.  A 4096-bit
/// RSA signature takes 683 of the 1024 signature bytes.
const MAX_HEADER: usize = 512;
const MAX_PAYLOAD: usize = 128_000;
const MAX_SIGNATURE: usize = 1024;

/// A compact JWS whose header passed the checks.
#[derive(Debug)]
pub(crate) struct Jws<'a> {
    pub(crate) header: Map<String, Value>,
    /// The header and payload segments with the dot between them, which
    /// the signature covers.
    pub(crate) signing_input: &'a str,
    pub(crate) payload: Vec<u8>,
    /// The signature, decoded.
    pub(crate) signature: Vec<u8>,
}

impl<'a> Jws<'a> {
    /// Splits `token` and checks its header, or says why it cannot.
    pub(crate) fn parse(token: &'a str) -> Result<Self, String> {
        if token.len() > MAX_HEADER + MAX_PAYLOAD + MAX_SIGNATURE {
            return Err("the token is too long".to_owned());
        }
        let parts: Vec<&str> = token.split('.').collect();
        let [header, payload, signature] = parts[..] else {
            return Err("the token does not have three parts".to_owned());
        };
        if header.len() > MAX_HEADER
            || payload.len() > MAX_PAYLOAD
            || signature.len() > MAX_SIGNATURE
        {
            return Err("a part of the token is too long".to_owned());
        }
        let raw = decode(header).map_err(|e| format!("the header does not decode: {e}"))?;
        let header_object =
            object(&raw).map_err(|e| format!("the header is not a JSON object: {e}"))?;
        check_header(&header_object)?;
        // With b64 false, RFC 7797 signs the payload as it is, unencoded.
        let payload = if header_object.get("b64") == Some(&Value::Bool(false)) {
            payload.as_bytes().to_vec()
        } else {
            decode(payload).map_err(|e| format!("the payload does not decode: {e}"))?
        };
        let signature =
            decode(signature).map_err(|e| format!("the signature does not decode: {e}"))?;
        let signing_input = &token[..header.len() + 1 + parts[1].len()];
        Ok(Self {
            header: header_object,
            signing_input,
            payload,
            signature,
        })
    }
}

/// Decodes base64url as joserfc does: without padding, and with no bits set
/// past the end of the data, so a segment has one spelling.
pub(crate) fn decode(segment: &str) -> Result<Vec<u8>, base64::DecodeError> {
    URL_SAFE_NO_PAD.decode(segment)
}

/// Decodes `data` that must be one JSON object.
pub(crate) fn object(data: &[u8]) -> Result<Map<String, Value>, serde_json::Error> {
    serde_json::from_slice(data)
}

/// The JWS header parameters joserfc knows.  A `crit` header may name only
/// these.
const KNOWN: [&str; 12] = [
    "alg", "b64", "crit", "cty", "jku", "jwk", "kid", "typ", "x5c", "x5t", "x5t#S256", "x5u",
];

/// Whether `value` is a valid value of the known parameter `name`.
fn valid(name: &str, value: &Value) -> bool {
    match name {
        "b64" => value.is_boolean(),
        "crit" | "x5c" => is_string_list(value),
        "jku" | "x5u" => is_url(value),
        "jwk" => value.is_object(),
        _ => value.is_string(),
    }
}

/// Checks a JWS header: `alg` is present, each known parameter has a valid
/// value, `crit` names only parameters the header has and the verifier
/// knows, as RFC 7515 requires, and `b64` false is named in `crit`, as
/// RFC 7797 requires.
fn check_header(header: &Map<String, Value>) -> Result<(), String> {
    if !header.contains_key("alg") {
        return Err("the header has no alg".to_owned());
    }
    for (name, value) in header {
        if KNOWN.contains(&name.as_str()) && !valid(name, value) {
            return Err(format!("the header's {name} is not valid"));
        }
    }
    let crit = header.get("crit").and_then(Value::as_array);
    for item in crit.into_iter().flatten() {
        let name = item.as_str().unwrap_or_default();
        if !header.contains_key(name) || !KNOWN.contains(&name) {
            return Err(format!(
                "the header's crit names {item}, which is not supported"
            ));
        }
    }
    let b64_named = crit.is_some_and(|crit| crit.contains(&Value::from("b64")));
    let b64 = header.get("b64");
    if b64.is_some_and(|b64| b64 != &Value::Bool(true)) && !b64_named {
        return Err("the header's b64 is false, but crit does not name it".to_owned());
    }
    Ok(())
}

pub(crate) fn is_url(value: &Value) -> bool {
    value
        .as_str()
        .is_some_and(|s| s.starts_with("http://") || s.starts_with("https://"))
}

pub(crate) fn is_string_list(value: &Value) -> bool {
    value
        .as_array()
        .is_some_and(|items| items.iter().all(Value::is_string))
}
