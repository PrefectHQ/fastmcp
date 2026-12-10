//! Errors from stores.

/// An error from a [`Store`](super::Store) or a
/// [`Collection`](super::Collection).
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum StoreError {
    /// A [`Ttl::After`](super::Ttl::After) of zero, or one that ends after
    /// the year 9999.
    #[error("the time to live is zero, or ends after the year 9999")]
    InvalidTtl,
    /// The store cannot hold a collection by this name.
    #[error("the collection name {collection:?} cannot be used: {reason}")]
    InvalidCollection {
        /// The collection name.
        collection: String,
        /// Why the store cannot use it.
        reason: &'static str,
    },
    /// What is stored under a key is not something this store wrote: not an
    /// entry document, or a value that does not decode as the collection's
    /// type.
    #[error("the value of {key:?} in collection {collection:?} cannot be read: {reason}")]
    Unreadable {
        /// The collection.
        collection: String,
        /// The key.
        key: String,
        /// What is wrong with it.
        reason: String,
    },
    /// An encrypted value cannot be decrypted: its envelope is malformed, a
    /// key that the store does not have encrypted it, or it was changed.
    #[error("the value of {key:?} in collection {collection:?} cannot be decrypted: {reason}")]
    Decrypt {
        /// The collection.
        collection: String,
        /// The key.
        key: String,
        /// What is wrong with it.
        reason: String,
    },
    /// A value does not encode as JSON, such as a map with keys that are
    /// not strings.
    #[error("the value of {key:?} in collection {collection:?} cannot be encoded: {source}")]
    Encode {
        /// The collection.
        collection: String,
        /// The key.
        key: String,
        /// The encoder's error.
        source: serde_json::Error,
    },
    /// An I/O operation failed.
    #[error(transparent)]
    Io(#[from] std::io::Error),
    /// The store's backend, such as a Redis server, failed.
    #[error(transparent)]
    Backend(Box<dyn std::error::Error + Send + Sync>),
}
