//! A wrapper that encrypts each value of a fastmcp-sdk key-value store with
//! Fernet, in the envelope Python `FastMCP` uses, so either can read values
//! the other wrote.
//!
//! Python `FastMCP`'s OAuth proxy wraps its store in py-key-value's
//! `FernetEncryptionWrapper`, which stores each value as
//!
//! ```json
//! {"__encrypted_data__": "<standard base64 of the Fernet token>",
//!  "__encryption_version__": 1}
//! ```
//!
//! [`EncryptedStore`] reads and writes that envelope.  A stored value
//! without `__encrypted_data__` was written without encryption, and a get
//! returns it as it is, as Python does.  Anyone who can write to the inner
//! store can therefore plant a plain value, and can move an encrypted value
//! from one key to another, because a value is not bound to its key; the
//! same holds in Python.
//!
//! [`key_from_secret`] and [`key_from_passphrase`] derive keys the way
//! Python `FastMCP` derives its token signing key and its storage key.
//!
//! ```rust
//! use fastmcp::store::{MemoryStore, Store, Ttl};
//! use fastmcp_store_encrypted::{EncryptedStore, key_from_secret};
//! use serde_json::{Map, json};
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let signing_key = key_from_secret("upstream-client-secret", "fastmcp-jwt-signing-key");
//!     let storage_key = key_from_secret(&signing_key, "fastmcp-storage-encryption-key");
//!     let store = EncryptedStore::new(MemoryStore::new(), &storage_key)?;
//!
//!     let mut token = Map::new();
//!     token.insert("access_token".into(), json!("secret"));
//!     store.put("tokens", "user", token.clone(), Ttl::Never).await?;
//!     assert_eq!(store.get("tokens", "user").await?, Some(token));
//!     Ok(())
//! }
//! ```

use base64::{
    Engine,
    engine::general_purpose::{STANDARD, URL_SAFE},
};
use fastmcp::store::{Store, StoreError, Ttl};
use fernet::Fernet;
use hkdf::Hkdf;
use serde_json::{Map, Value};
use sha2::Sha256;

const DATA_FIELD: &str = "__encrypted_data__";
const VERSION_FIELD: &str = "__encryption_version__";
/// The envelope version py-key-value's Fernet wrapper writes, and the
/// newest it reads.
const VERSION: i64 = 1;

/// A key that is not a Fernet key: 32 bytes in URL-safe base64 with
/// padding, as Python's `Fernet.generate_key` returns and
/// [`key_from_secret`] derives.
#[derive(Debug, thiserror::Error)]
#[error("the key is not a Fernet key: 32 bytes in URL-safe base64 with padding")]
pub struct InvalidKey;

/// A [`Store`] that encrypts each value with Fernet before it puts it in
/// the store it wraps, and decrypts each value it gets.
pub struct EncryptedStore<S> {
    inner: S,
    /// The current key, which encrypts, and then the previous keys, which
    /// only decrypt.
    keys: Vec<Fernet>,
    unreadable_as_missing: bool,
}

impl<S> std::fmt::Debug for EncryptedStore<S> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("EncryptedStore")
            .field("keys", &self.keys.len())
            .field("unreadable_as_missing", &self.unreadable_as_missing)
            .finish_non_exhaustive()
    }
}

impl<S: Store> EncryptedStore<S> {
    /// A store that encrypts the values it puts in `inner` with `key`.
    ///
    /// # Errors
    ///
    /// Returns [`InvalidKey`] when `key` is not a Fernet key.
    pub fn new(inner: S, key: &str) -> Result<Self, InvalidKey> {
        Ok(Self {
            inner,
            keys: vec![fernet_key(key)?],
            unreadable_as_missing: false,
        })
    }

    /// Adds a key that decrypts values but never encrypts them, so values
    /// written before a key rotation stay readable, as with Python's
    /// `MultiFernet`.  A get tries the current key first, then the previous
    /// keys in the order they were added.
    ///
    /// # Errors
    ///
    /// Returns [`InvalidKey`] when `key` is not a Fernet key.
    pub fn with_previous_key(mut self, key: &str) -> Result<Self, InvalidKey> {
        self.keys.push(fernet_key(key)?);
        Ok(self)
    }

    /// Makes a get report a value it cannot decrypt as missing, instead of
    /// returning [`StoreError::Decrypt`].  Python `FastMCP`'s OAuth proxy
    /// configures its store this way, so after a key change its clients
    /// register again instead of failing.
    #[must_use]
    pub fn unreadable_as_missing(mut self) -> Self {
        self.unreadable_as_missing = true;
        self
    }
}

/// Reads a Fernet key, accepting only the canonical form Python's `Fernet`
/// reads, which is stricter than the `fernet` crate.
fn fernet_key(key: &str) -> Result<Fernet, InvalidKey> {
    match URL_SAFE.decode(key) {
        Ok(bytes) if bytes.len() == 32 => Fernet::new(key).ok_or(InvalidKey),
        _ => Err(InvalidKey),
    }
}

impl<S: Store> Store for EncryptedStore<S> {
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        let value = self.inner.get(collection, key).await?;
        self.open(collection, key, value)
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let envelope = seal(&self.keys[0], &value);
        self.inner.put(collection, key, envelope, ttl).await
    }

    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        self.inner.delete(collection, key).await
    }

    /// Encrypts `value` and puts the envelope in the inner store unless a
    /// value that has not expired is there.  The inner store decides what
    /// is there, so a value this store cannot decrypt, which a get reports
    /// as missing or as an error, still counts as present.
    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        let envelope = seal(&self.keys[0], &value);
        self.inner
            .put_if_absent(collection, key, envelope, ttl)
            .await
    }

    async fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        let envelope = seal(&self.keys[0], &value);
        self.inner
            .put_if_present(collection, key, envelope, ttl)
            .await
    }
}

impl<S> EncryptedStore<S> {
    /// The plain value of what the inner store holds.
    fn open(
        &self,
        collection: &str,
        key: &str,
        value: Option<Map<String, Value>>,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        match value {
            Some(value) if value.contains_key(DATA_FIELD) => match decrypt(&self.keys, &value) {
                Ok(plain) => Ok(Some(plain)),
                Err(_) if self.unreadable_as_missing => Ok(None),
                Err(reason) => Err(StoreError::Decrypt {
                    collection: collection.to_owned(),
                    key: key.to_owned(),
                    reason,
                }),
            },
            value => Ok(value),
        }
    }
}

/// The envelope for `value`, encrypted with `key`.
fn seal(key: &Fernet, value: &Map<String, Value>) -> Map<String, Value> {
    let token = key.encrypt(Value::Object(value.clone()).to_string().as_bytes());
    Map::from_iter([
        (DATA_FIELD.to_owned(), STANDARD.encode(token).into()),
        (VERSION_FIELD.to_owned(), VERSION.into()),
    ])
}

/// Opens an envelope the way py-key-value's `BaseEncryptionWrapper` does:
/// the version must be an integer no newer than this crate writes, and the
/// data a string of standard base64 holding a Fernet token that one of
/// `keys` verifies.
fn decrypt(keys: &[Fernet], envelope: &Map<String, Value>) -> Result<Map<String, Value>, String> {
    let (Some(version), Some(Value::String(data))) = (
        envelope.get(VERSION_FIELD).and_then(Value::as_i64),
        envelope.get(DATA_FIELD),
    ) else {
        return Err("the envelope is malformed".into());
    };
    if version > VERSION {
        return Err(format!(
            "envelope version {version} is newer than {VERSION}"
        ));
    }
    let token = STANDARD.decode(data).map_err(|e| e.to_string())?;
    let token = String::from_utf8_lossy(&token);
    // Python decrypts with no TTL, which skips both the token's age check
    // and its check that the token was not made in the future.  The fernet
    // crate always makes the second check against the time it is given, so
    // this gives it a time no token's timestamp reaches; the store's own
    // expiry applies instead.
    let plain = keys
        .iter()
        .find_map(|key| key.decrypt_at_time(&token, None, u64::MAX / 2).ok())
        .ok_or("no key verifies the token")?;
    match serde_json::from_slice(&plain) {
        Ok(Value::Object(plain)) => Ok(plain),
        _ => Err("the decrypted value is not a JSON object".into()),
    }
}

/// Derives a Fernet key from high-entropy material, such as an OAuth client
/// secret, with HKDF-SHA256, the salt, and the info `Fernet`.  It is Python
/// `FastMCP`'s `derive_jwt_key` with `high_entropy_material`.  Python
/// `FastMCP`'s OAuth proxy derives its token signing key from the upstream
/// client secret with the salt `fastmcp-jwt-signing-key`, and its storage
/// key from the signing key with the salt `fastmcp-storage-encryption-key`.
/// The key it returns is URL-safe base64 text, and that text, not the bytes
/// it encodes, is the input for the next derivation and the HS256 key for
/// the tokens the proxy issues.
pub fn key_from_secret(secret: &str, salt: &str) -> String {
    let mut key = [0; 32];
    // HKDF-SHA256 fails only for output longer than 8160 bytes.
    Hkdf::<Sha256>::new(Some(salt.as_bytes()), secret.as_bytes())
        .expand(b"Fernet", &mut key)
        .unwrap_or_default();
    URL_SAFE.encode(key)
}

/// Derives a Fernet key from low-entropy material, such as a passphrase a
/// person chose, with PBKDF2-HMAC-SHA256 at 1,000,000 iterations and the
/// salt.  It is Python `FastMCP`'s `derive_jwt_key` with
/// `low_entropy_material`, which its OAuth proxy runs on a
/// `jwt_signing_key` given as a string, with the salt
/// `fastmcp-jwt-signing-key`.  It takes about a second.
pub fn key_from_passphrase(passphrase: &str, salt: &str) -> String {
    let key =
        pbkdf2::pbkdf2_hmac_array::<Sha256, 32>(passphrase.as_bytes(), salt.as_bytes(), 1_000_000);
    URL_SAFE.encode(key)
}
