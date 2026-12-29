//! The random values the server issues, made as Python's `secrets` and
//! `uuid` modules make them, from the operating system's generator.

use std::fmt::Write as _;

use rand::RngExt as _;

/// `bytes` in lower-case hex.
pub(crate) fn hex(bytes: &[u8]) -> String {
    bytes
        .iter()
        .fold(String::with_capacity(bytes.len() * 2), |mut out, b| {
            // Writing to a String cannot fail.
            let _ = write!(out, "{b:02x}");
            out
        })
}

/// `N` random bytes in hex, as Python's `secrets.token_hex(N)`.
pub(crate) fn token_hex<const N: usize>() -> String {
    let bytes: [u8; N] = rand::rng().random();
    hex(&bytes)
}

/// A random RFC 9562 version 4 UUID, as Python's `uuid4`.
pub(crate) fn uuid4() -> String {
    let mut b: [u8; 16] = rand::rng().random();
    b[6] = (b[6] & 0x0f) | 0x40;
    b[8] = (b[8] & 0x3f) | 0x80;
    let hex = hex(&b);
    format!(
        "{}-{}-{}-{}-{}",
        &hex[..8],
        &hex[8..12],
        &hex[12..16],
        &hex[16..20],
        &hex[20..]
    )
}

#[cfg(test)]
mod tests {
    use super::{token_hex, uuid4};

    #[test]
    fn a_uuid_is_version_4_with_the_rfc_variant() {
        let uuid = uuid4();
        let groups: Vec<usize> = uuid.split('-').map(str::len).collect();
        assert_eq!(
            (
                groups,
                &uuid[14..15],
                uuid[19..20].chars().all(|c| "89ab".contains(c))
            ),
            (vec![8, 4, 4, 4, 12], "4", true)
        );
    }

    #[test]
    fn token_hex_has_two_digits_per_byte_and_differs_each_time() {
        let (a, b) = (token_hex::<32>(), token_hex::<32>());
        assert_eq!((a.len(), a == b), (64, false));
    }
}
