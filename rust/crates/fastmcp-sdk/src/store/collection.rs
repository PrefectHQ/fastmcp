//! Values of one Rust type in one collection of a store.

use std::{fmt, marker::PhantomData};

use schemars::JsonSchema;
use serde::{Serialize, de::DeserializeOwned, ser::Error as _};
use serde_json::{Map, Value};

use super::{AnyStore, Store, StoreError, Ttl};

/// Reads and writes values of type `T`, as JSON, in one collection of a
/// store, in the layout Python `FastMCP`'s `PydanticAdapter` uses.  A type
/// whose JSON schema is an object, such as a struct, a map, or a newtype
/// over either, is stored as the object it encodes to.  Any other type, such as a `Vec`, a `String`,
/// or an `Option`, is stored wrapped in an object as `{"items": value}`, as
/// `PydanticAdapter` stores a type whose schema is not an object.
///
/// ```rust
/// use std::time::Duration;
///
/// use fastmcp::store::{AnyStore, Collection, MemoryStore, Ttl};
/// use schemars::JsonSchema;
/// use serde::{Deserialize, Serialize};
///
/// #[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
/// struct Client {
///     client_id: String,
/// }
///
/// #[tokio::main]
/// async fn main() -> Result<(), Box<dyn std::error::Error>> {
///     let store = AnyStore::new(MemoryStore::new());
///     let clients = Collection::<Client>::new(store.clone(), "clients");
///     let client = Client { client_id: "app".into() };
///     clients.put("app", &client, Ttl::Never).await?;
///     assert_eq!(clients.get("app").await?, Some(client));
///
///     // A list is stored as {"items": [...]}.
///     let names = Collection::<Vec<String>>::new(store, "names");
///     names.put("all", &vec!["a".into()], Ttl::After(Duration::from_secs(60))).await?;
///     Ok(())
/// }
/// ```
pub struct Collection<T> {
    inner: Inner,
    value_type: PhantomData<fn() -> T>,
}

/// The part of a [`Collection`] that does not depend on its type.
#[derive(Clone, Debug)]
struct Inner {
    store: AnyStore,
    name: String,
    /// Whether values are stored as `{"items": value}`.
    wrapped: bool,
}

impl<T> Clone for Collection<T> {
    fn clone(&self) -> Self {
        Self {
            inner: self.inner.clone(),
            value_type: PhantomData,
        }
    }
}

impl<T> fmt::Debug for Collection<T> {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Collection")
            .field("name", &self.inner.name)
            .field("wrapped", &self.inner.wrapped)
            .finish_non_exhaustive()
    }
}

impl<T: Serialize + DeserializeOwned + JsonSchema> Collection<T> {
    /// The collection called `name` in `store`.
    pub fn new(store: AnyStore, name: impl Into<String>) -> Self {
        let schema = schemars::schema_for!(T);
        Self {
            inner: Inner {
                store,
                name: name.into(),
                wrapped: !is_object(schema.as_value()),
            },
            value_type: PhantomData,
        }
    }

    /// Returns the value under `key`, or `None` when there is none or it
    /// has expired.
    ///
    /// # Errors
    ///
    /// Returns [`StoreError::Unreadable`] when the stored value does not
    /// decode as a `T`, or, for a `T` that is stored wrapped, has no
    /// `items` member, and the store's errors.  Python's adapter raises for
    /// the same when it is asked to, as `FastMCP`'s OAuth proxy asks.
    pub async fn get(&self, key: &str) -> Result<Option<T>, StoreError> {
        let Some(value) = self.inner.get(key).await? else {
            return Ok(None);
        };
        match serde_json::from_value(value) {
            Ok(value) => Ok(Some(value)),
            Err(error) => Err(self.inner.unreadable(key, error.to_string())),
        }
    }

    /// Stores `value` under `key`, replacing any value already there.
    ///
    /// # Errors
    ///
    /// Returns [`StoreError::Encode`] when `value` does not encode as JSON,
    /// or a type whose schema is an object encodes as something else, and
    /// the store's errors.
    pub async fn put(&self, key: &str, value: &T, ttl: Ttl) -> Result<(), StoreError> {
        self.inner.put(key, serde_json::to_value(value), ttl).await
    }

    /// Stores `value` under `key` unless a value that has not expired is
    /// there, and returns whether it stored it.  Of several callers at
    /// once, at most one gets `true`.
    ///
    /// # Errors
    ///
    /// Returns the errors [`put`](Self::put) returns.
    pub async fn put_if_absent(&self, key: &str, value: &T, ttl: Ttl) -> Result<bool, StoreError> {
        let object = self.inner.encode(key, serde_json::to_value(value))?;
        self.inner
            .store
            .put_if_absent(&self.inner.name, key, object, ttl)
            .await
    }

    /// Atomically replaces a live entry and its TTL. Returns `false`
    /// when the key is missing or expired, so a late writer cannot
    /// recreate a deleted entry.
    ///
    /// # Errors
    ///
    /// Returns the errors [`put`](Self::put) returns.
    pub async fn put_if_present(&self, key: &str, value: &T, ttl: Ttl) -> Result<bool, StoreError> {
        let object = self.inner.encode(key, serde_json::to_value(value))?;
        self.inner
            .store
            .put_if_present(&self.inner.name, key, object, ttl)
            .await
    }

    /// Removes the value under `key`, and returns whether this call removed
    /// a value that had not expired.
    ///
    /// # Errors
    ///
    /// Returns the store's errors.
    pub async fn delete(&self, key: &str) -> Result<bool, StoreError> {
        self.inner.store.delete(&self.inner.name, key).await
    }
}

impl Inner {
    /// The encoded value under `key`, unwrapped.
    async fn get(&self, key: &str) -> Result<Option<Value>, StoreError> {
        let Some(object) = self.store.get(&self.name, key).await? else {
            return Ok(None);
        };
        match unwrap(self.wrapped, object) {
            Ok(value) => Ok(Some(value)),
            Err(reason) => Err(self.unreadable(key, reason)),
        }
    }

    async fn put(
        &self,
        key: &str,
        encoded: Result<Value, serde_json::Error>,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let object = self.encode(key, encoded)?;
        self.store.put(&self.name, key, object, ttl).await
    }

    /// The object to store for an encoded value.
    fn encode(
        &self,
        key: &str,
        encoded: Result<Value, serde_json::Error>,
    ) -> Result<Map<String, Value>, StoreError> {
        encoded
            .and_then(|value| wrap(self.wrapped, value))
            .map_err(|source| StoreError::Encode {
                collection: self.name.clone(),
                key: key.to_owned(),
                source,
            })
    }

    fn unreadable(&self, key: &str, reason: String) -> StoreError {
        StoreError::Unreadable {
            collection: self.name.clone(),
            key: key.to_owned(),
            reason,
        }
    }
}

/// The object to store for an encoded value.
/// Whether `schema` describes an object, following the `$ref` that schemars
/// writes at the root for a newtype, so that a newtype over a struct is
/// stored as the struct is.  Pydantic's schema for a model is the object
/// itself, so Python stores it unwrapped.
fn is_object(schema: &Value) -> bool {
    let object = |node: &Value| node.get("type") == Some(&Value::from("object"));
    let referenced = schema
        .get("$ref")
        .and_then(Value::as_str)
        .and_then(|r| r.strip_prefix("#/$defs/"))
        .and_then(|name| schema.get("$defs")?.get(name));
    object(schema) || referenced.is_some_and(object)
}

fn wrap(wrapped: bool, value: Value) -> Result<Map<String, Value>, serde_json::Error> {
    match value {
        value if wrapped => Ok(Map::from_iter([("items".to_owned(), value)])),
        Value::Object(object) => Ok(object),
        _ => Err(serde_json::Error::custom(
            "the type's schema is an object, but the value does not encode as one",
        )),
    }
}

/// The encoded value in a stored object.
fn unwrap(wrapped: bool, mut object: Map<String, Value>) -> Result<Value, String> {
    if !wrapped {
        return Ok(Value::Object(object));
    }
    object
        .remove("items")
        .ok_or_else(|| "it has no \"items\" member".to_owned())
}

#[cfg(test)]
mod tests {
    use serde_json::{Map, Value, json};

    use super::{unwrap, wrap};

    #[test]
    fn wraps_only_when_the_schema_is_not_an_object() {
        let object = Map::from_iter([("a".to_owned(), json!(1))]);
        assert_eq!(
            wrap(true, json!([1])).unwrap(),
            Map::from_iter([("items".to_owned(), json!([1]))])
        );
        assert_eq!(wrap(false, Value::Object(object.clone())).unwrap(), object);
        assert!(
            wrap(false, json!("text"))
                .unwrap_err()
                .to_string()
                .contains("does not encode as one")
        );
    }

    #[test]
    fn unwraps_only_when_wrapped() {
        let object = Map::from_iter([("items".to_owned(), json!(1))]);
        assert_eq!(unwrap(true, object.clone()), Ok(json!(1)));
        assert_eq!(unwrap(false, object.clone()), Ok(Value::Object(object)));
        assert_eq!(
            unwrap(true, Map::new()),
            Err("it has no \"items\" member".to_owned())
        );
    }
}
