//! Hold the caller's slot until the session's actual expiry, including
//! time spent waiting for the state write.
use super::{STATE, Session, SessionError, SessionId};
use crate::{
    protocol::JsonObject,
    store::{Store, Ttl},
};
use serde_json::json;

const INDEX: &str = "fastmcp_session_index";

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum Mutation {
    Create,
    Update,
}

impl Session {
    pub(super) async fn write_named(
        &self,
        id: &SessionId,
        mutation: Mutation,
        doc: JsonObject,
    ) -> Result<(), SessionError> {
        let _guard = self.settings.admission.lock().await;
        let index = self.reserve(id, mutation).await?;
        let result = self.write_state(mutation, doc).await;
        // This expiry is garbage collection. If cleanup fails or the request
        // is cancelled, the next admission still checks the live records.
        // Returning an error here could strand a committed session without
        // ever giving its caller the ID.
        if let Some(index) = index
            && self.settings.ttl != Ttl::Never
            // Another replica may have reclaimed this slot while the
            // conditional update was pending. Leave its index intact.
            && let Ok(Some(current)) = self.settings.store.get(INDEX, &self.owner).await
            && current == index
        {
            let _ = self
                .settings
                .store
                .put(INDEX, &self.owner, index, self.settings.ttl)
                .await;
        }
        result
    }

    async fn write_state(&self, mutation: Mutation, doc: JsonObject) -> Result<(), SessionError> {
        let store = &self.settings.store;
        let key = self.key();
        let ttl = self.settings.ttl;
        if mutation == Mutation::Create {
            store.put(STATE, &key, doc, ttl).await?;
        } else if !store.put_if_present(STATE, &key, doc, ttl).await? {
            // Ending or expiring the session between load and save wins.
            return Err(SessionError::InvalidSession);
        }
        Ok(())
    }

    async fn reserve(
        &self,
        id: &SessionId,
        mutation: Mutation,
    ) -> Result<Option<JsonObject>, SessionError> {
        let limit = self.settings.max_count;
        if limit == 0 {
            return Ok(None);
        }
        let store = &self.settings.store;
        let mut ids: Vec<SessionId> = match store.get(INDEX, &self.owner).await? {
            Some(mut index) => {
                serde_json::from_value(index.remove("ids").ok_or(SessionError::Storage)?)?
            }
            None => Vec::new(),
        };
        if !ids.contains(id) {
            // Another request may have ended this handle and reused its
            // slot. Only adopt a live session created outside this index.
            if mutation == Mutation::Update && !self.exists(id).await? {
                return Err(SessionError::InvalidSession);
            }
            if ids.len() >= limit {
                let mut live = Vec::new();
                for existing in ids {
                    if self.exists(&existing).await? {
                        live.push(existing);
                    }
                }
                if live.len() >= limit {
                    return Err(SessionError::TooManySessions);
                }
                ids = live;
            }
            ids.push(id.clone());
        }
        let index = JsonObject::from_iter([("ids".into(), json!(ids))]);
        store
            .put(INDEX, &self.owner, index.clone(), Ttl::Never)
            .await?;
        Ok(Some(index))
    }
}
