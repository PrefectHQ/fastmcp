//! The keys an authorization server that issues its own tokens derives
//! from its configuration, as Python `FastMCP`'s OAuth proxy derives them,
//! so the two sign tokens and encrypt storage with the same keys from the
//! same settings.
//!
//! The signing key comes from one of three sources: the upstream client
//! secret, through HKDF-SHA256 with the salt `fastmcp-jwt-signing-key` and
//! the info `Fernet`; a `jwt_signing_key` string, through PBKDF2-HMAC-SHA256
//! with 1,000,000 iterations; or `jwt_signing_key` bytes, used as they
//! are.  The storage encryption key is HKDF of the signing key's text with
//! the salt `fastmcp-storage-encryption-key`, and the storage directory is
//! named for the first 12 hex digits of its SHA-256.
//!
//! ```
//! use fastmcp_oauth::keys::{KeySource, ServerKeys};
//!
//! let keys = ServerKeys::derive(KeySource::UpstreamClientSecret("upstream-client-secret"))?;
//! assert_eq!(keys.signing_key(), "mDusPzt0pgHJnNoduqor68Llleimv_qHiRQVGK1SM5c=");
//! assert_eq!(keys.storage_dir(), "a98b077275f7");
//! # Ok::<(), fastmcp_oauth::ConfigError>(())
//! ```

use fastmcp_store_encrypted::{key_from_passphrase, key_from_secret};
use sha2::{Digest as _, Sha256};

use crate::ConfigError;

/// The salt of the signing key.
pub const SIGNING_KEY_SALT: &str = "fastmcp-jwt-signing-key";
/// The salt of the storage encryption key.
pub const STORAGE_KEY_SALT: &str = "fastmcp-storage-encryption-key";

/// Where the signing key comes from.
#[derive(Clone, Copy)]
#[non_exhaustive]
pub enum KeySource<'a> {
    /// The client secret the server holds at its upstream identity
    /// provider, which has high entropy.
    UpstreamClientSecret(&'a str),
    /// A `jwt_signing_key` string, which may be a passphrase a person chose.
    Passphrase(&'a str),
    /// `jwt_signing_key` bytes, which are the key.  They must be UTF-8,
    /// since the storage key is derived from their text.
    Bytes(&'a [u8]),
}

// Written by hand so that the key material never reaches a log.
impl std::fmt::Debug for KeySource<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let kind = match self {
            Self::UpstreamClientSecret(_) => "UpstreamClientSecret",
            Self::Passphrase(_) => "Passphrase",
            Self::Bytes(_) => "Bytes",
        };
        f.debug_tuple(kind).field(&"<redacted>").finish()
    }
}

/// The keys derived from a [`KeySource`].
#[derive(Clone, PartialEq, Eq)]
pub struct ServerKeys {
    signing_key: String,
    storage_key: String,
    storage_dir: String,
}

// Written by hand so that the keys never reach a log.
impl std::fmt::Debug for ServerKeys {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("ServerKeys")
            .field("signing_key", &"<redacted>")
            .field("storage_key", &"<redacted>")
            .field("storage_dir", &self.storage_dir)
            .finish()
    }
}

impl ServerKeys {
    /// The keys from `source`.  A passphrase takes about a second.
    ///
    /// # Errors
    ///
    /// [`ConfigError`] for key bytes that are not UTF-8, or an empty
    /// source.
    pub fn derive(source: KeySource<'_>) -> Result<Self, ConfigError> {
        let signing_key = match source {
            KeySource::UpstreamClientSecret(secret) if !secret.is_empty() => {
                key_from_secret(secret, SIGNING_KEY_SALT)
            }
            KeySource::Passphrase(passphrase) if !passphrase.is_empty() => {
                key_from_passphrase(passphrase, SIGNING_KEY_SALT)
            }
            KeySource::Bytes(bytes) if !bytes.is_empty() => String::from_utf8(bytes.to_vec())
                .map_err(|_| ConfigError::new("jwt_signing_key bytes must be UTF-8"))?,
            _ => return Err(ConfigError::new("the key source is empty")),
        };
        let storage_key = key_from_secret(&signing_key, STORAGE_KEY_SALT);
        let digest = Sha256::digest(storage_key.as_bytes());
        let storage_dir = crate::random::hex(digest.get(..6).unwrap_or_default());
        Ok(Self {
            signing_key,
            storage_key,
            storage_dir,
        })
    }

    /// The signing key as URL-safe base64 text.  Its UTF-8 bytes are the
    /// HS256 key, as Python's `JWTIssuer` uses them.
    pub fn signing_key(&self) -> &str {
        &self.signing_key
    }

    /// The storage encryption key, a Fernet key.
    pub fn storage_key(&self) -> &str {
        &self.storage_key
    }

    /// The name of the directory the server keeps its storage in, so that
    /// servers with different keys do not share it.
    pub fn storage_dir(&self) -> &str {
        &self.storage_dir
    }
}
