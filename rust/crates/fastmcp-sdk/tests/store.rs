//! The memory store and the typed collection, through the public API.  The
//! golden file `tests/testdata/python-collection.json` holds what Python's
//! `PydanticAdapter` stores; `interop/store_python.py` writes it.

#![cfg(feature = "testing")]
#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use std::{collections::BTreeMap, time::Duration};

use fastmcp::store::{
    AnyStore, Collection, MemoryStore, Store, StoreError, Ttl, testing::check_store,
};
use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

#[tokio::test(flavor = "multi_thread")]
async fn the_memory_store_passes_the_store_checks() {
    check_store(|clock| MemoryStore::new().with_clock(clock)).await;
}

#[tokio::test(flavor = "multi_thread")]
async fn any_store_passes_the_store_checks() {
    check_store(|clock| AnyStore::new(MemoryStore::new().with_clock(clock))).await;
}

#[test]
fn any_store_debug_names_the_type() {
    assert_eq!(
        format!("{:?}", AnyStore::new(MemoryStore::default())),
        "AnyStore"
    );
}

#[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
struct Client {
    client_id: String,
    redirect_uris: Vec<String>,
}

fn golden() -> Map<String, Value> {
    let text = include_str!("testdata/python-collection.json");
    serde_json::from_str(text).unwrap()
}

/// Puts `value` through a collection of `T`, and returns what the store
/// holds and what the collection reads back.
async fn round_trip<T>(value: &T) -> (Value, Option<T>)
where
    T: Serialize + serde::de::DeserializeOwned + JsonSchema,
{
    let store = AnyStore::new(MemoryStore::new());
    let collection = Collection::<T>::new(store.clone(), "c");
    collection.put("k", value, Ttl::Never).await.unwrap();
    let stored = store.get("c", "k").await.unwrap().unwrap();
    (Value::Object(stored), collection.get("k").await.unwrap())
}

#[tokio::test]
async fn collections_store_what_pydantic_adapter_stores() {
    let golden = golden();
    let tools = vec![
        json!({"name": "add", "description": "Adds."}),
        json!({"name": "sub"}),
    ];
    let client = Client {
        client_id: "app".into(),
        redirect_uris: vec!["http://127.0.0.1:8080/callback".into()],
    };
    let scores = BTreeMap::from([("a".to_owned(), 1)]);

    assert_eq!(
        round_trip(&tools).await,
        (golden["tools"].clone(), Some(tools))
    );
    let names = vec!["a".to_owned(), "b".to_owned()];
    assert_eq!(
        round_trip(&names).await,
        (golden["names"].clone(), Some(names))
    );
    let text = "hello".to_owned();
    assert_eq!(
        round_trip(&text).await,
        (golden["text"].clone(), Some(text))
    );
    assert_eq!(round_trip(&3).await, (golden["count"].clone(), Some(3)));
    assert_eq!(
        round_trip(&scores).await,
        (golden["scores"].clone(), Some(scores))
    );
    assert_eq!(
        round_trip(&client).await,
        (golden["client"].clone(), Some(client))
    );
}

/// A newtype over a struct, whose schema is a reference to the struct's.
#[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
struct Registered(Client);

/// A newtype over a list, whose schema is the list's.
#[derive(Debug, PartialEq, Serialize, Deserialize, JsonSchema)]
struct Names(Vec<String>);

#[tokio::test]
async fn a_newtype_is_stored_as_what_it_wraps() {
    let client = Client {
        client_id: "app".into(),
        redirect_uris: vec!["http://127.0.0.1:8080/callback".into()],
    };
    let registered = Registered(client);
    assert_eq!(
        round_trip(&registered).await,
        (golden()["client"].clone(), Some(registered))
    );
    let names = Names(vec!["a".to_owned(), "b".to_owned()]);
    assert_eq!(
        round_trip(&names).await,
        (golden()["names"].clone(), Some(names))
    );
}

#[tokio::test]
async fn a_collection_reads_python_values() {
    let store = AnyStore::new(MemoryStore::new());
    for (key, value) in golden() {
        let Value::Object(object) = value else {
            unreachable!()
        };
        store.put("c", &key, object, Ttl::Never).await.unwrap();
    }
    let names = Collection::<Vec<String>>::new(store.clone(), "c");
    let client = Collection::<Client>::new(store, "c");
    assert_eq!(
        names.get("names").await.unwrap(),
        Some(vec!["a".to_owned(), "b".to_owned()])
    );
    assert_eq!(
        client.get("client").await.unwrap().unwrap().client_id,
        "app"
    );
}

#[tokio::test]
async fn a_collection_gets_puts_and_deletes() {
    let store = AnyStore::new(MemoryStore::new());
    let clients = Collection::<Client>::new(store.clone(), "clients");
    let client = Client {
        client_id: "app".into(),
        redirect_uris: vec![],
    };
    assert_eq!(clients.get("app").await.unwrap(), None);
    clients
        .put("app", &client, Duration::from_secs(60).into())
        .await
        .unwrap();
    assert_eq!(clients.get("app").await.unwrap(), Some(client));
    assert!(clients.clone().delete("app").await.unwrap());
    assert!(!clients.delete("app").await.unwrap());
    assert_eq!(
        format!("{clients:?}"),
        r#"Collection { name: "clients", wrapped: false, .. }"#
    );
}

#[tokio::test]
async fn a_collection_puts_only_when_absent() {
    let store = AnyStore::new(MemoryStore::new());
    let names = Collection::<Vec<String>>::new(store.clone(), "names");
    let ttl = Duration::from_secs(60).into();
    let first = names.put_if_absent("k", &vec!["a".into()], ttl).await;
    let second = names.put_if_absent("k", &vec!["b".into()], ttl).await;
    assert_eq!((first.unwrap(), second.unwrap()), (true, false));
    assert_eq!(
        store.get("names", "k").await.unwrap(),
        Some(wrapped_items(json!(["a"])))
    );
}

#[tokio::test]
async fn a_collection_replaces_only_live_values() {
    let names = Collection::<Vec<String>>::new(AnyStore::new(MemoryStore::new()), "names");
    let value = vec!["updated".to_owned()];
    assert!(!names.put_if_present("k", &value, Ttl::Never).await.unwrap());
    names.put("k", &Vec::new(), Ttl::Never).await.unwrap();
    assert!(names.put_if_present("k", &value, Ttl::Never).await.unwrap());
    assert_eq!(names.get("k").await.unwrap(), Some(value));
}

fn wrapped_items(items: Value) -> Map<String, Value> {
    Map::from_iter([("items".to_owned(), items)])
}

#[tokio::test]
async fn a_collection_reports_a_value_of_another_type() {
    let store = AnyStore::new(MemoryStore::new());
    store.put("c", "k", Map::new(), Ttl::Never).await.unwrap();
    let err = Collection::<Client>::new(store.clone(), "c")
        .get("k")
        .await
        .unwrap_err();
    assert_eq!(
        err.to_string(),
        r#"the value of "k" in collection "c" cannot be read: missing field `client_id`"#
    );
    let err = Collection::<Vec<String>>::new(store, "c")
        .get("k")
        .await
        .unwrap_err();
    assert_eq!(
        err.to_string(),
        r#"the value of "k" in collection "c" cannot be read: it has no "items" member"#
    );
}

/// Encodes as an object only when it holds string keys, as a map with
/// numeric-looking keys of another type does not.
#[derive(Debug, Serialize, Deserialize, JsonSchema)]
struct Grid {
    cells: BTreeMap<(u8, u8), u8>,
}

#[tokio::test]
async fn a_collection_reports_a_value_that_does_not_encode() {
    let store = AnyStore::new(MemoryStore::new());
    let grid = Grid {
        cells: BTreeMap::from([((1, 2), 3)]),
    };
    let grids = Collection::<Grid>::new(store, "c");
    let err = grids.put("k", &grid, Ttl::Never).await.unwrap_err();
    assert!(matches!(err, StoreError::Encode { .. }), "{err}");
    let err = grids
        .put_if_absent("k", &grid, Ttl::Never)
        .await
        .unwrap_err();
    assert!(matches!(err, StoreError::Encode { .. }), "{err}");
}
