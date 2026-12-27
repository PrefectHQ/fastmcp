//! Bounded writes and request-bound responses.

use super::{CacheMethod, Dynamic, ResponseCachingMiddleware};
use crate::{
    Context,
    store::{StoreError, Ttl},
};
use base64::{Engine as _, engine::general_purpose::URL_SAFE_NO_PAD};
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use sha2::{Digest, Sha256};
use std::{
    collections::VecDeque,
    sync::{Arc, atomic::Ordering},
};
use tokio::sync::Mutex;

pub(super) type Index = Mutex<VecDeque<String>>;

#[derive(Serialize, Deserialize, schemars::JsonSchema)]
pub(super) struct Record {
    key: String,
    result: String,
}

#[derive(Copy, Clone, PartialEq, Serialize)]
pub(super) struct Revision {
    server: ([u8; 16], u64),
    registry: u64,
}

impl ResponseCachingMiddleware {
    /// A hit skips everything inside this middleware. Keep access controls
    /// outside it, and avoid dynamic sources that can change independently
    /// of this server's change bus.
    pub(super) fn revision(&self, ctx: &Context) -> Option<Revision> {
        if ctx.get::<crate::context::InsertedData>().is_some()
            || ctx.get::<Dynamic>()?.0.load(Ordering::Relaxed)
        {
            return None;
        }
        let server = ctx.server();
        let registry = server.read();
        let stack = &registry.middleware.list;
        let last = stack.last()?;
        if !std::ptr::addr_eq(Arc::as_ptr(&last.middleware), self)
            || stack.iter().any(|entry| entry.injector.is_some())
            || !registry.providers.is_empty()
            || !registry.skills.is_empty()
            || !registry.transforms.is_empty()
            || !registry.extensions.list().is_empty()
            || ctx.task_leg
            || ctx.mounted
            || ctx.task_version.is_some()
            || crate::sessions::active(server)
        {
            return None;
        }
        Some(Revision {
            server: server.shared.changes.revision(),
            registry: registry.generation,
        })
    }

    pub(super) fn key(
        &self,
        revision: Revision,
        method: CacheMethod,
        ctx: &Context,
        params: &impl Serialize,
    ) -> Option<String> {
        // rmcp assigns a progress token to every call. It identifies the
        // notification stream, even when the request is otherwise identical.
        let mut meta = ctx.meta().clone();
        meta.remove("progressToken");
        let mut request = serde_json::to_value((
            revision,
            method,
            ctx.transport(),
            ctx.access_token(),
            meta,
            ctx.requested_version(),
            params,
            (self.partition)(ctx),
        ))
        .ok()?;
        request.sort_all_objects();
        Some(URL_SAFE_NO_PAD.encode(Sha256::digest(request.to_string())))
    }

    pub(super) async fn get<T: DeserializeOwned>(&self, key: &str) -> Option<T> {
        let entry = self.entries.get(key).await.ok()??;
        if entry.key != key || entry.result.len() > self.max_size {
            return None;
        }
        serde_json::from_str(&entry.result).ok()
    }

    pub(super) async fn put(
        &self,
        key: String,
        result: String,
        ttl: Ttl,
    ) -> Result<(), StoreError> {
        let entries = &self.entries;
        let mut index = self.index.lock().await;
        if let Some(position) = index.iter().position(|old| old == &key) {
            index.remove(position);
        }
        while index.len() >= self.max_entries {
            entries.delete(&index[0]).await?;
            index.pop_front();
        }
        // Reserve before awaiting the write. A cancelled write may have
        // reached a remote store and still needs to count towards the cap.
        index.push_back(key.clone());
        entries
            .put(
                &key,
                &Record {
                    key: key.clone(),
                    result,
                },
                ttl,
            )
            .await
    }
}
