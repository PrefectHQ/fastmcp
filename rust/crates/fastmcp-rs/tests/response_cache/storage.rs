//! A real memory store that can return a misplaced record or announce a change when it reads.
use super::{
    Client, FastMCP, JsonObject, MemoryStore, ResponseCachingMiddleware, count, counting_tool, json,
};
use fastmcp::{
    ServerHandle,
    store::{Store, StoreError, Ttl},
};

struct ChangingStore {
    memory: MemoryStore,
    notify: std::sync::Mutex<Option<ServerHandle>>,
}

impl Store for ChangingStore {
    async fn get(&self, c: &str, k: &str) -> Result<Option<JsonObject>, StoreError> {
        let Some(mut doc) = self.memory.get(c, k).await? else {
            return Ok(None);
        };
        if let Some(server) = self.notify.lock().unwrap().take() {
            server.notify_tools_changed();
        } else {
            doc.insert("key".to_owned(), json!("a different request"));
        }
        Ok(Some(doc))
    }
    async fn delete(&self, c: &str, k: &str) -> Result<bool, StoreError> {
        self.memory.delete(c, k).await
    }
    async fn put(&self, c: &str, k: &str, v: JsonObject, ttl: Ttl) -> Result<(), StoreError> {
        self.memory.put(c, k, v, ttl).await
    }
    async fn put_if_present(
        &self,
        c: &str,
        k: &str,
        v: JsonObject,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.memory.put_if_present(c, k, v, ttl).await
    }
    async fn put_if_absent(
        &self,
        c: &str,
        k: &str,
        v: JsonObject,
        ttl: Ttl,
    ) -> Result<bool, StoreError> {
        self.memory.put_if_absent(c, k, v, ttl).await
    }
}

#[tokio::test]
async fn a_change_during_the_read_discards_the_old_response() {
    let server = FastMCP::new("s").tool(counting_tool());
    let store = ChangingStore {
        memory: MemoryStore::new(),
        notify: Some(server.handle()).into(),
    };
    let server = server.middleware(ResponseCachingMiddleware::new().store(store));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}

#[tokio::test]
async fn a_response_stored_under_the_wrong_key_is_a_miss() {
    let store = ChangingStore {
        memory: MemoryStore::new(),
        notify: None.into(),
    };
    let server = FastMCP::new("s")
        .tool(counting_tool())
        .middleware(ResponseCachingMiddleware::new().store(store));
    let client = Client::connect(&server).await.unwrap();
    assert_eq!(count(&client, 1).await, "0");
    assert_eq!(count(&client, 1).await, "1");
    client.close().await.unwrap();
}
