//! A store of any type behind one type.

use std::{fmt, sync::Arc};

use futures::{FutureExt, future::BoxFuture};
use serde_json::{Map, Value};

use super::{Store, StoreError, Ttl};

/// Any [`Store`], behind one type that clones cheaply, so that a server
/// can take a store of the application's choosing and share it.  Every
/// clone uses the same store.
#[derive(Clone)]
pub struct AnyStore(Arc<dyn DynStore>);

impl AnyStore {
    /// Wraps `store`.
    pub fn new(store: impl Store) -> Self {
        Self(Arc::new(store))
    }
}

impl fmt::Debug for AnyStore {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("AnyStore")
    }
}

impl Store for AnyStore {
    async fn get(
        &self,
        collection: &str,
        key: &str,
    ) -> Result<Option<Map<String, Value>>, StoreError> {
        self.0.get(collection, key).await
    }

    async fn put(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        self.0.put(collection, key, value, ttl).await
    }

    async fn delete(&self, collection: &str, key: &str) -> Result<bool, StoreError> {
        self.0.delete(collection, key).await
    }

    async fn put_if_absent(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.0.put_if_absent(collection, key, value, ttl).await
    }

    async fn put_if_present(
        &self,
        collection: &str,
        key: &str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.0.put_if_present(collection, key, value, ttl).await
    }
}

/// The object-safe form of [`Store`] that an [`AnyStore`] holds.
trait DynStore: Send + Sync {
    fn get<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
    ) -> BoxFuture<'a, Result<Option<Map<String, Value>>, StoreError>>;

    fn put<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<(), StoreError>>;

    fn delete<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
    ) -> BoxFuture<'a, Result<bool, StoreError>>;

    fn put_if_absent<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<bool, StoreError>>;

    fn put_if_present<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<bool, StoreError>>;
}

impl<S: Store> DynStore for S {
    fn get<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
    ) -> BoxFuture<'a, Result<Option<Map<String, Value>>, StoreError>> {
        Store::get(self, collection, key).boxed()
    }

    fn put<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<(), StoreError>> {
        Store::put(self, collection, key, value, ttl).boxed()
    }

    fn delete<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
    ) -> BoxFuture<'a, Result<bool, StoreError>> {
        Store::delete(self, collection, key).boxed()
    }

    fn put_if_absent<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<bool, StoreError>> {
        Store::put_if_absent(self, collection, key, value, ttl).boxed()
    }

    fn put_if_present<'a>(
        &'a self,
        collection: &'a str,
        key: &'a str,
        value: Map<String, Value>,
        ttl: Ttl,
    ) -> BoxFuture<'a, Result<bool, StoreError>> {
        Store::put_if_present(self, collection, key, value, ttl).boxed()
    }
}
