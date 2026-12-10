//! Sealing `requestState`.

#![expect(
    clippy::unnecessary_wraps,
    clippy::needless_pass_by_value,
    reason = "a placeholder with the final signatures, which a later piece fills in"
)]

/// A request-state key that cannot be used.
#[derive(Debug, thiserror::Error)]
#[error("{0}")]
pub struct RequestStateKeyError(String);

/// Seals and opens `requestState` values.
#[derive(Debug)]
pub(crate) struct Codec;

/// The key from `FASTMCP_REQUEST_STATE_KEY`, when it is set.
pub(crate) fn key_from_env() -> Option<Vec<u8>> {
    None
}

/// A codec for the current key and the previous keys it still opens.
pub(crate) fn codec(keys: (Vec<u8>, Vec<Vec<u8>>)) -> Result<Codec, RequestStateKeyError> {
    let _ = keys;
    Ok(Codec)
}
