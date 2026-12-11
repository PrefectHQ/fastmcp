//! A public JSON Web Key written as a PEM public key, which is what a
//! [`JwtVerifier`](fastmcp_auth::JwtVerifier) with a static key reads:
//! Python `FastMCP`'s `_jwk_to_pem`.  The DER is written by hand, since the
//! key's numbers only need to be framed, not computed with.

use base64::{
    Engine as _,
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
};
use serde_json::{Map, Value};

/// The `AlgorithmIdentifier` of an RSA key: `rsaEncryption` with a `NULL`
/// parameter.
const RSA_ALGORITHM: &[u8] = &[
    0x30, 0x0d, 0x06, 0x09, 0x2a, 0x86, 0x48, 0x86, 0xf7, 0x0d, 0x01, 0x01, 0x01, 0x05, 0x00,
];

/// The `AlgorithmIdentifier`s of the EC curves `fastmcp_auth` verifies
/// (`id-ecPublicKey` with the curve's OID), with each coordinate's length.
const CURVES: [(&str, &[u8], usize); 2] = [
    (
        "P-256",
        &[
            0x30, 0x13, 0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01, 0x06, 0x08, 0x2a,
            0x86, 0x48, 0xce, 0x3d, 0x03, 0x01, 0x07,
        ],
        32,
    ),
    (
        "P-384",
        &[
            0x30, 0x10, 0x06, 0x07, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x02, 0x01, 0x06, 0x05, 0x2b,
            0x81, 0x04, 0x00, 0x22,
        ],
        48,
    ),
];

/// The PEM `SubjectPublicKeyInfo` of an RSA or EC public JWK, or `None`
/// when a member is missing or does not decode, the curve is not P-256 or
/// P-384, or the key type is another.  Whether the numbers make a usable
/// key is left to the signature check.
pub(super) fn public_key_pem(jwk: &Map<String, Value>) -> Option<String> {
    let member = |name: &str| {
        URL_SAFE_NO_PAD
            .decode(jwk.get(name)?.as_str()?.trim_end_matches('='))
            .ok()
    };
    let (algorithm, key) = match jwk.get("kty").and_then(Value::as_str) {
        Some("RSA") => {
            let integers = [integer(&member("n")?), integer(&member("e")?)].concat();
            (RSA_ALGORITHM, tlv(0x30, &integers))
        }
        Some("EC") => {
            let crv = jwk.get("crv").and_then(Value::as_str);
            let (_, algorithm, size) = CURVES.iter().find(|(name, _, _)| Some(*name) == crv)?;
            let mut point = vec![0x04];
            point.extend(padded(&member("x")?, *size)?);
            point.extend(padded(&member("y")?, *size)?);
            (*algorithm, point)
        }
        _ => return None,
    };
    let bits = [&[0x00], key.as_slice()].concat();
    let info = tlv(0x30, &[algorithm, &tlv(0x03, &bits)].concat());
    let encoded = STANDARD.encode(info);
    let lines: Vec<&str> = encoded
        .as_bytes()
        .chunks(64)
        .filter_map(|line| std::str::from_utf8(line).ok())
        .collect();
    Some(format!(
        "-----BEGIN PUBLIC KEY-----\n{}\n-----END PUBLIC KEY-----\n",
        lines.join("\n")
    ))
}

/// A DER element: its tag, its length, and its content.
fn tlv(tag: u8, content: &[u8]) -> Vec<u8> {
    let length = content.len().to_be_bytes();
    let significant = length
        .iter()
        .position(|byte| *byte != 0)
        .map_or(&[][..], |at| &length[at..]);
    let mut element = vec![tag];
    match significant {
        [short] if *short < 0x80 => element.push(*short),
        [] => element.push(0),
        long => {
            element.push(0x80 | u8::try_from(long.len()).unwrap_or(0));
            element.extend_from_slice(long);
        }
    }
    element.extend_from_slice(content);
    element
}

/// A DER `INTEGER` of the unsigned big-endian `bytes`.
fn integer(bytes: &[u8]) -> Vec<u8> {
    let start = bytes
        .iter()
        .position(|byte| *byte != 0)
        .unwrap_or(bytes.len());
    let mut value = bytes[start..].to_vec();
    if value.first().is_none_or(|first| *first >= 0x80) {
        value.insert(0, 0);
    }
    tlv(0x02, &value)
}

/// A coordinate as exactly `size` bytes, as Python reads it as an integer
/// whose leading zeros may be missing or extra, or `None` when it is too
/// long.
fn padded(bytes: &[u8], size: usize) -> Option<Vec<u8>> {
    let start = bytes
        .iter()
        .position(|byte| *byte != 0)
        .unwrap_or(bytes.len());
    let value = &bytes[start..];
    let mut out = vec![0; size.checked_sub(value.len())?];
    out.extend_from_slice(value);
    Some(out)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::{Value, json};

    use super::{public_key_pem, tlv};

    fn pem(jwk: &Value) -> Option<String> {
        public_key_pem(jwk.as_object().unwrap())
    }

    /// The P-256 key of RFC 7515 appendix A.3, and its PEM as Python's
    /// `cryptography` writes it.
    const EC_PEM: &str = "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEf83OJ3D2xF1Bg8vub9tLe1gHMzV7\n6e8Tus9uPHvRVEXH8UTNG72bfocs3+257rn0s2ldbqkLJK2KRiMohYjlrQ==\n-----END PUBLIC KEY-----\n";

    #[test]
    fn an_ec_key_is_written_as_its_subject_public_key_info() {
        let jwk = json!({"kty": "EC", "crv": "P-256", "x": "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU", "y": "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"});
        assert_eq!(pem(&jwk).as_deref(), Some(EC_PEM));
    }

    #[test]
    fn an_rsa_key_is_written_as_its_subject_public_key_info() {
        let jwk = json!({"kty": "RSA", "n": "AMEb", "e": "AQAB"});
        let expected = "-----BEGIN PUBLIC KEY-----\nMB4wDQYJKoZIhvcNAQEBBQADDQAwCgIDAMEbAgMBAAE=\n-----END PUBLIC KEY-----\n";
        assert_eq!(pem(&jwk).as_deref(), Some(expected));
    }

    #[rstest]
    #[case::oct(json!({"kty": "oct", "k": "AQAB"}))]
    #[case::no_kty(json!({"n": "AQAB", "e": "AQAB"}))]
    #[case::rsa_without_e(json!({"kty": "RSA", "n": "AQAB"}))]
    #[case::rsa_n_not_base64(json!({"kty": "RSA", "n": "!!", "e": "AQAB"}))]
    #[case::rsa_n_not_a_string(json!({"kty": "RSA", "n": 5, "e": "AQAB"}))]
    #[case::unknown_curve(json!({"kty": "EC", "crv": "P-521", "x": "AQAB", "y": "AQAB"}))]
    #[case::coordinate_too_long(json!({"kty": "EC", "crv": "P-256", "x": "AQ".repeat(22), "y": "AQAB"}))]
    #[case::ec_without_y(json!({"kty": "EC", "crv": "P-384", "x": "AQAB"}))]
    fn a_key_that_cannot_be_written_is_refused(#[case] jwk: Value) {
        assert_eq!(pem(&jwk), None);
    }

    #[rstest]
    #[case::empty(0, vec![0x30, 0x00])]
    #[case::short(0x7f, vec![0x30, 0x7f])]
    #[case::one_byte(0x80, vec![0x30, 0x81, 0x80])]
    #[case::two_bytes(0x1234, vec![0x30, 0x82, 0x12, 0x34])]
    fn lengths_use_the_shortest_der_form(#[case] length: usize, #[case] header: Vec<u8>) {
        let element = tlv(0x30, &vec![0; length]);
        assert_eq!(element[..header.len()], header);
    }
}
