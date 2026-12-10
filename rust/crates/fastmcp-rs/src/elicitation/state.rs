//! Sealing `requestState`.
//!
//! A client echoes `requestState` back verbatim, so the server treats it as
//! untrusted input.  Every value the server sends is sealed with an
//! HMAC-SHA256 tag by rmcp's [`RequestStateCodec`], with associated data that
//! binds it to the server, the method, the component, and the arguments it
//! was sealed for.  A value that fails any check opens as nothing.

use std::{
    collections::BTreeSet,
    time::{SystemTime, UNIX_EPOCH},
};

use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use rmcp::model::{RequestStateCodec, RequestStateError, SealOptions};
use serde::Deserialize;
use serde_json::Value;
use sha2::{Digest, Sha256};

use crate::protocol::InputResponses;

/// The environment variable that holds the request-state key.
const KEY_VARIABLE: &str = "FASTMCP_REQUEST_STATE_KEY";

/// A request-state key that cannot be used, because it is shorter than 32
/// bytes or appears twice in the key ring.
#[derive(Debug, thiserror::Error)]
#[error("the request-state key cannot be used: {0}")]
pub struct RequestStateKeyError(RequestStateError);

/// Seals and opens `requestState` values.
#[derive(Debug)]
pub(crate) struct Codec(RequestStateCodec);

/// What a sealed `requestState` carries from one round of a tool call to
/// the next.
#[derive(Debug, Default, Deserialize, PartialEq)]
pub(crate) struct Envelope {
    /// When the envelope stops opening, in Unix milliseconds.
    pub(crate) expires: u64,
    /// The input-request keys the server sent with this envelope.  Only
    /// responses under these keys are read on the next round.
    pub(crate) asked: BTreeSet<String>,
    /// The verified answers from every earlier round, because a client sends
    /// only the answers to the latest round's requests.
    pub(crate) answers: InputResponses,
    /// The value the handler stored with `Context::set_request_state`.
    pub(crate) state: Option<Value>,
}

/// The key from `FASTMCP_REQUEST_STATE_KEY`, when it is set.
pub(crate) fn key_from_env() -> Option<Vec<u8>> {
    key_from(|name| std::env::var(name).ok())
}

/// The key from the variable `lookup` finds, read as UTF-8 bytes.
fn key_from(lookup: impl Fn(&str) -> Option<String>) -> Option<Vec<u8>> {
    lookup(KEY_VARIABLE).map(String::into_bytes)
}

/// A codec for the current key and the previous keys it still opens.
pub(crate) fn codec(
    (current, previous): (Vec<u8>, Vec<Vec<u8>>),
) -> Result<Codec, RequestStateKeyError> {
    let active = key_id(&current);
    let ring = std::iter::once(current)
        .chain(previous)
        .map(|key| (key_id(&key), key));
    let codec = RequestStateCodec::new_with_keyring(active, ring).map_err(RequestStateKeyError)?;
    Ok(Codec(codec))
}

/// Names a key in sealed values by a prefix of its SHA-256 digest, so that
/// after a rotation a value names the previous key that sealed it.
fn key_id(key: &[u8]) -> String {
    URL_SAFE_NO_PAD.encode(&Sha256::digest(key)[..8])
}

impl Codec {
    /// Seals an envelope, written as a JSON object, for the call `binding`
    /// names.
    pub(crate) fn seal(&self, envelope: &Value, binding: &[u8]) -> String {
        let options = SealOptions::new().associated_data(binding);
        self.0.seal_with(envelope.to_string().as_bytes(), &options)
    }

    /// Opens a value sealed for the call `binding` names, unless it has
    /// expired at `now`.
    pub(crate) fn open(&self, sealed: &str, binding: &[u8], now: u64) -> Option<Envelope> {
        let envelope: Envelope = self.0.open_json_with(sealed, binding).ok()?;
        (now < envelope.expires).then_some(envelope)
    }
}

/// The time now, in Unix milliseconds.
///
/// The codec's own expiry passes a value through for the rest of the
/// millisecond it expires in, so the envelope carries its expiry instead and
/// a value sealed with a zero TTL never opens.
pub(crate) fn now() -> u64 {
    let elapsed = SystemTime::now().duration_since(UNIX_EPOCH);
    u64::try_from(elapsed.unwrap_or_default().as_millis()).unwrap_or(u64::MAX)
}

#[cfg(test)]
mod tests {
    use rstest::rstest;
    use serde_json::json;

    use super::{Codec, Envelope, codec, key_from};

    const KEY: &[u8] = b"a-request-state-key-of-32-bytes!";
    const OLD_KEY: &[u8] = b"an-older-request-state-key-of-32";

    fn sealing(current: &[u8], previous: &[&[u8]]) -> Codec {
        let previous = previous.iter().map(|key| key.to_vec()).collect();
        codec((current.to_vec(), previous)).unwrap()
    }

    fn envelope(expires: u64) -> serde_json::Value {
        json!({ "expires": expires, "asked": ["a"], "answers": {}, "state": 7 })
    }

    #[test]
    fn the_key_comes_from_fastmcp_request_state_key() {
        let lookup = |name: &str| Some(format!("{name}-value"));

        assert_eq!(
            key_from(lookup),
            Some(b"FASTMCP_REQUEST_STATE_KEY-value".to_vec())
        );
    }

    #[test]
    fn a_sealed_envelope_opens_with_the_same_binding() {
        let codec = sealing(KEY, &[]);

        let opened = codec.open(&codec.seal(&envelope(u64::MAX), b"call"), b"call", 0);

        assert_eq!(
            opened,
            Some(Envelope {
                expires: u64::MAX,
                asked: ["a".to_owned()].into(),
                answers: [].into(),
                state: Some(json!(7)),
            })
        );
    }

    #[rstest]
    #[case::another_binding(u64::MAX, b"other call", 0)]
    #[case::expired(10, b"call", 10)]
    fn an_envelope_does_not_open(#[case] expires: u64, #[case] binding: &[u8], #[case] at: u64) {
        let codec = sealing(KEY, &[]);

        assert_eq!(
            codec.open(&codec.seal(&envelope(expires), b"call"), binding, at),
            None
        );
    }

    #[test]
    fn a_rotated_codec_opens_what_the_previous_key_sealed() {
        let sealed = sealing(OLD_KEY, &[]).seal(&envelope(u64::MAX), b"call");

        let opened = sealing(KEY, &[OLD_KEY]).open(&sealed, b"call", 0);

        assert!(opened.is_some());
    }

    #[rstest]
    #[case::short_key(b"short".to_vec(), vec![])]
    #[case::repeated_key(KEY.to_vec(), vec![KEY.to_vec()])]
    fn unusable_keys_are_refused(#[case] current: Vec<u8>, #[case] previous: Vec<Vec<u8>>) {
        let error = codec((current, previous)).unwrap_err();

        assert!(
            error
                .to_string()
                .starts_with("the request-state key cannot be used: ")
        );
    }
}
