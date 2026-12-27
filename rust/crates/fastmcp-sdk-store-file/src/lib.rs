//! A key-value store for fastmcp-sdk that keeps entries as files in a
//! directory tree, in the layout Python `FastMCP`'s file store uses, so
//! either can read a tree the other wrote.
//!
//! A [`FileStore`] keeps each collection in a directory under its root and
//! each key in a JSON file in that directory:
//!
//! ```text
//! <root>/<collection>/<key>.json
//! ```
//!
//! Collection and key names are sanitized as py-key-value's
//! `FileTreeV1CollectionSanitizationStrategy` and
//! `FileTreeV1KeySanitizationStrategy` do: a name of ASCII letters, digits,
//! and underscores is used as it is, and any other name gets an `S_` prefix,
//! underscores in place of the other characters, and a hash of the name.
//! Each file holds the document that [`Entry`] reads and writes.
//!
//! The sanitizing rules map some different names to one file, as they do in
//! Python: a name longer than the limit that needs no character replaced is
//! cut short with no hash, and a key that already starts with `S_` is used
//! as it is.  On a file system that ignores case, the default on macOS and
//! Windows, keys of letters, digits, and underscores that differ only in
//! case share a file.  Keys that a server makes, such as random tokens and
//! hashes, are safe.
//!
//! Python writes a `<collection>-info.json` file in the root for each
//! collection.  This crate neither reads nor writes those files; Python
//! writes its own when it first uses a collection.
//!
//! Expired entries read as missing, but their files stay until
//! [`FileStore::cull`] or a delete removes them.
//!
//! The store opens its root directory once and opens every collection
//! directory and file relative to it, refusing any path that a symbolic
//! link or a Windows junction leads out of the root, with
//! [`std::io::ErrorKind::PermissionDenied`].  A link inside the root is
//! followed.  Because nothing is checked first and opened again later,
//! another process cannot redirect an operation by swapping a directory for
//! a link while it runs.  Moving or replacing the root directory does not
//! move the store, which keeps using the directory it opened; on Windows,
//! the open root cannot be renamed or removed while the store exists.
//!
//! Each operation runs to the end on tokio's blocking thread pool, even
//! when its caller stops waiting for it, so a cancelled put still writes
//! its entry and a cancelled delete still removes its file, with no
//! temporary file left behind.  The caller of a cancelled delete does not
//! learn whether it removed a live entry.
//!
//! ```rust
//! use fastmcp::store::{Store, Ttl};
//! use fastmcp_store_file::FileStore;
//! use serde_json::Map;
//!
//! #[tokio::main]
//! async fn main() -> Result<(), Box<dyn std::error::Error>> {
//!     let dir = tempfile::tempdir()?;
//!     let store = FileStore::new(dir.path())?;
//!     store.put("clients", "app", Map::new(), Ttl::Never).await?;
//!     assert!(dir.path().join("clients/app.json").exists());
//!     Ok(())
//! }
//! ```

mod sanitize;
mod tree;

use std::{io, path::Path, sync::Arc};

use cap_std::{ambient_authority, fs::Dir};
use fastmcp::store::{Clock, Entry, Store, StoreError, SystemClock, Ttl};
use serde_json::{Map, Value};

use sanitize::{MAX_COLLECTION_LENGTH, max_key_length, sanitize};
use tree::ConditionalPut;

/// A [`Store`] that keeps entries in files under one directory.  Several
/// processes can share a directory: a put replaces a file in one rename,
/// and a delete takes the file away from its key in one rename, so of
/// several callers deleting a key at once at most one gets `true`, and only
/// for an entry that had not expired.  A `put_if_absent` links its file to
/// the key's name, which fails when a file is there, under a root-wide
/// filesystem lock that also serializes ordinary puts and culling of an
/// expired entry across processes.
#[derive(Debug)]
pub struct FileStore {
    /// The root directory, held open for the life of the store.
    root: Arc<Dir>,
    key_max: usize,
    clock: Arc<dyn Clock>,
}

impl FileStore {
    /// A store rooted at `dir`, which it creates, with permission 0700 on
    /// Unix, if it does not exist.
    ///
    /// # Errors
    ///
    /// Returns the error from creating or opening the directory.
    pub fn new(dir: impl AsRef<Path>) -> Result<Self, StoreError> {
        let dir = dir.as_ref();
        let mut builder = std::fs::DirBuilder::new();
        builder.recursive(true);
        #[cfg(unix)]
        std::os::unix::fs::DirBuilderExt::mode(&mut builder, 0o700);
        builder.create(dir)?;
        Ok(Self {
            root: Arc::new(Dir::open_ambient_dir(dir, ambient_authority())?),
            key_max: max_key_length(dir),
            clock: Arc::new(SystemClock),
        })
    }

    /// Reads the time from `clock` instead of the system clock.
    #[must_use]
    pub fn with_clock(mut self, clock: impl Clock) -> Self {
        self.clock = Arc::new(clock);
        self
    }

    /// The directory name for `collection` and the file name for `key` in
    /// it.  A collection name must not be empty, which would put its keys
    /// in the root, and must not start with `S_` or `H_`, which Python
    /// reserves for names it has sanitized.
    fn names(&self, collection: &str, key: &str) -> Result<(String, String), StoreError> {
        if collection.is_empty() || collection.starts_with("S_") || collection.starts_with("H_") {
            return Err(StoreError::InvalidCollection {
                collection: collection.to_owned(),
                reason: "a file store's collection name must not be empty or start with S_ or H_",
            });
        }
        let dir = sanitize(collection, MAX_COLLECTION_LENGTH);
        Ok((dir, sanitize(key, self.key_max) + ".json"))
    }

    /// Removes the files of expired entries, in every collection directory
    /// under the root, including collections this store has not used.  Like
    /// Python's cull, it skips files it cannot read or parse, and it skips
    /// symbolic links, to collection directories as well as to files.  It
    /// leaves a file alone when a put replaced it after this read it.
    ///
    /// # Errors
    ///
    /// Returns an error only when it cannot list the root.
    pub async fn cull(&self) -> Result<(), StoreError> {
        let (root, now) = (self.root.clone(), self.clock.now());
        blocking(move || tree::cull(&root, now)).await
    }
}

/// Runs `f` on tokio's blocking thread pool.  The work runs to the end even
/// when the caller stops waiting for it.
async fn blocking<T: Send + 'static>(
    f: impl FnOnce() -> io::Result<T> + Send + 'static,
) -> Result<T, StoreError> {
    Ok(tokio::task::spawn_blocking(f)
        .await
        .map_err(io::Error::from)??)
}

impl Store for FileStore {
    /// Returns the value in the file for `collection` and `key`.  A file
    /// that does not hold an entry document is
    /// [`StoreError::Unreadable`], as it is an error in Python.
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        let (dir, file) = self.names(collection, key)?;
        let root = self.root.clone();
        let read = blocking(move || tree::read(&root, &dir, &file));
        let Some(data) = read.await? else {
            return Ok(None);
        };
        let entry = Entry::from_document(&data).map_err(|reason| StoreError::Unreadable {
            collection: collection.to_owned(),
            key: key.to_owned(),
            reason,
        })?;
        Ok((!entry.is_expired(self.clock.now())).then_some(entry.value))
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let (dir, file) = self.names(collection, key)?;
        let data = Entry::new(value, ttl, self.clock.now())?.to_document();
        let root = self.root.clone();
        let write = move || tree::write(&root, &dir, &file, data.as_bytes());
        blocking(write).await
    }

    /// Removes the file for `collection` and `key`.  It first renames the
    /// file to a name of its own, so of several callers deleting at once
    /// only one gets the file, and a put that lands after the rename stays.
    /// Only then does it read the file and remove it, so the entry cannot
    /// expire or be replaced between the check and the removal.
    ///
    /// Python's file store returns true for any file it unlinks, including
    /// an expired entry that no cull has removed yet; this store returns
    /// false for it, as the memory and Redis stores do.  A file that does
    /// not hold an entry document is removed and counts as expired.
    /// Something under the key that cannot be read, such as a directory, is
    /// renamed back and is an error.
    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        let (dir, file) = self.names(collection, key)?;
        let root = self.root.clone();
        let take = blocking(move || tree::take(&root, &dir, &file));
        let Some(data) = take.await? else {
            return Ok(false);
        };
        let now = self.clock.now();
        Ok(Entry::from_document(&data).is_ok_and(|entry| !entry.is_expired(now)))
    }

    /// Writes the entry to a temporary file and hard-links it to the key's
    /// name, which fails when a file is there, so of several callers at
    /// once only one links its file.  An expired entry in the way is taken
    /// away, as a delete takes it, and the link tried again.  A file that
    /// does not hold an entry document is [`StoreError::Unreadable`], as it
    /// is for a get.
    ///
    /// A filesystem lock spanning the expired-entry replacement and link
    /// lets only one create-only call store a live entry, including when
    /// separate processes share this file tree.
    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        let (dir, file) = self.names(collection, key)?;
        let now = self.clock.now();
        let data = Entry::new(value, ttl, now)?.to_document();
        let root = self.root.clone();
        let link = move || tree::put_if_absent(&root, &dir, &file, data.as_bytes(), now);
        blocking(link).await?.stored(collection, key)
    }

    async fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        let (dir, file) = self.names(collection, key)?;
        let data = Entry::new(value, ttl, self.clock.now())?.to_document();
        let root = self.root.clone();
        let clock = self.clock.clone();
        let replace =
            move || tree::put_if_present(&root, &dir, &file, data.as_bytes(), clock.as_ref());
        blocking(replace).await?.stored(collection, key)
    }
}

impl ConditionalPut {
    fn stored(self, collection: &str, key: &str) -> Result<bool, StoreError> {
        match self {
            ConditionalPut::Stored => Ok(true),
            ConditionalPut::Skipped => Ok(false),
            ConditionalPut::Unreadable(reason) => Err(StoreError::Unreadable {
                collection: collection.to_owned(),
                key: key.to_owned(),
                reason,
            }),
        }
    }
}
