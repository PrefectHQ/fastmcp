use schemars::JsonSchema;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};
use std::{
    fmt,
    ops::Deref,
    time::{SystemTime, UNIX_EPOCH},
};
use uuid::Uuid;

use super::{STATE, SessionError, Sessions, principal};
use crate::{
    Context, FromContext,
    middleware::RequestError,
    store::{Store, Ttl},
};

use super::quota::Mutation;

/// Session identifier. Use a tool to create a session, then pass the resulting id here to persist state across calls in the same session.
#[derive(Clone, PartialEq, Eq, Hash, Serialize, Deserialize, JsonSchema)]
#[serde(transparent)]
#[schemars(inline)]
pub struct SessionId(String);

impl SessionId {
    /// The client-facing identifier. Keep this private for anonymous callers.
    #[must_use]
    pub fn as_str(&self) -> &str {
        &self.0
    }

    fn valid(&self) -> bool {
        Uuid::try_parse(&self.0).is_ok_and(|id| id.to_string() == self.0)
    }
}

impl From<&str> for SessionId {
    fn from(id: &str) -> Self {
        Self(id.to_owned())
    }
}

impl fmt::Debug for SessionId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("SessionId([REDACTED])")
    }
}

impl fmt::Display for SessionId {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// A handle bound to the principal that resolved the session. Reads fetch
/// the latest stored state. Concurrent edits replace the whole document.
#[derive(Clone)]
pub struct Session {
    pub(super) settings: Sessions,
    pub(super) owner: String,
    id: Option<SessionId>,
}

impl fmt::Debug for Session {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Session")
            .field("id", &self.id)
            .finish_non_exhaustive()
    }
}

/// An authenticated user's implicit session. Extract this with
/// [`Context::extract`] or call [`Context::user_session`].
#[derive(Clone, Debug)]
pub struct UserSession(Session);

impl Deref for UserSession {
    type Target = Session;
    fn deref(&self) -> &Session {
        &self.0
    }
}

impl FromContext for UserSession {
    fn from_context(ctx: &Context) -> impl Future<Output = Result<Self, RequestError>> + Send {
        std::future::ready(ctx.user_session().map_err(RequestError::from))
    }
}

impl Context {
    /// Resolve the caller's implicit session, which has no expiry.
    ///
    /// # Errors
    /// Returns [`SessionError::SessionAuthError`] without authentication.
    pub fn user_session(&self) -> Result<UserSession, SessionError> {
        self.prevent_caching();
        Ok(UserSession(Session {
            settings: self.server().read().sessions.clone(),
            owner: principal(self).ok_or(SessionError::SessionAuthError)?,
            id: None,
        }))
    }

    fn named_session(&self, id: SessionId) -> Session {
        self.prevent_caching();
        Session {
            settings: self.server().read().sessions.clone(),
            owner: principal(self).unwrap_or_else(|| "anon".into()),
            id: Some(id),
        }
    }

    /// Create a named session. Anonymous callers must keep the id secret.
    ///
    /// # Errors
    /// Returns a quota or storage error if the server cannot create the session.
    pub async fn create_session(&self) -> Result<SessionId, SessionError> {
        let id = SessionId(Uuid::new_v4().to_string());
        let session = self.named_session(id.clone());
        let created = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_secs_f64();
        let raw = session.document(json!({"_created":created,"state":{}}))?;
        session.write_named(&id, Mutation::Create, raw).await?;
        Ok(id)
    }

    /// Resolve a named session for the current principal.
    ///
    /// # Errors
    /// Storage failures propagate. Missing, expired, ended and foreign sessions
    /// all return [`SessionError::InvalidSession`].
    pub async fn get_session(&self, id: &SessionId) -> Result<Session, SessionError> {
        let session = self.named_session(id.clone());
        if !session.exists(id).await? {
            return Err(SessionError::InvalidSession);
        }
        Ok(session)
    }

    /// Delete a named session and all its state.
    ///
    /// # Errors
    /// Returns [`Context::get_session`] errors or a storage error on deletion.
    pub async fn end_session(&self, id: &SessionId) -> Result<(), SessionError> {
        self.get_session(id).await?.end().await
    }
}

impl Session {
    /// The identifier of a named session, or `None` for a user session.
    #[must_use]
    pub fn id(&self) -> Option<&SessionId> {
        crate::middleware::prevent_caching();
        self.id.as_ref()
    }

    pub(super) fn key(&self) -> String {
        crate::middleware::prevent_caching();
        format!(
            "session:{}:{}",
            self.owner,
            self.id.as_ref().map_or("_user", SessionId::as_str)
        )
    }

    pub(super) async fn exists(&self, id: &SessionId) -> Result<bool, SessionError> {
        if !id.valid() {
            return Ok(false);
        }
        let key = format!("session:{}:{id}", self.owner);
        let raw = self.settings.store.get(STATE, &key).await?;
        Ok(raw.is_some_and(|doc| doc.get("value").and_then(|v| v.get("_created")).is_some()))
    }

    async fn load(&self) -> Result<Map<String, Value>, SessionError> {
        let doc = self.settings.store.get(STATE, &self.key()).await?;
        let value = doc.and_then(|mut doc| doc.remove("value"));
        if let Some(Value::Object(object)) = value {
            return Ok(object);
        }
        Ok(Map::new())
    }

    fn document(&self, value: Value) -> Result<Map<String, Value>, SessionError> {
        let doc = Map::from_iter([("value".into(), value)]);
        let limit = self.settings.max_size;
        if limit > 0 && serde_json::to_vec(&doc)?.len() > limit {
            return Err(SessionError::TooLarge);
        }
        Ok(doc)
    }

    /// Read a state value, preserving the distinction between JSON null and absence.
    ///
    /// # Errors
    /// Returns a storage error if the read fails.
    pub async fn get(&self, key: &str) -> Result<Option<Value>, SessionError> {
        let mut doc = self.load().await?;
        Ok(doc
            .get_mut("state")
            .and_then(Value::as_object_mut)
            .and_then(|state| state.remove(key)))
    }

    /// Set a state value, extending the lifetime of a named session.
    ///
    /// # Errors
    /// Returns a quota, storage or invalid session error if the write fails.
    pub async fn set(&self, key: &str, value: Value) -> Result<(), SessionError> {
        self.edit(|state| {
            state.insert(key.into(), value);
            true
        })
        .await
    }

    /// Delete one state value if present.
    ///
    /// # Errors
    /// Returns a quota, storage or invalid session error if the edit fails.
    pub async fn delete(&self, key: &str) -> Result<(), SessionError> {
        self.edit(|state| state.remove(key).is_some()).await
    }

    /// Remove all state without ending the session.
    ///
    /// # Errors
    /// Returns a quota, storage or invalid session error if the edit fails.
    pub async fn clear(&self) -> Result<(), SessionError> {
        self.edit(|state| {
            state.clear();
            true
        })
        .await
    }

    async fn edit(
        &self,
        change: impl FnOnce(&mut Map<String, Value>) -> bool,
    ) -> Result<(), SessionError> {
        let mut value = self.load().await?;
        if self.id.is_some() && !value.contains_key("_created") {
            return Err(SessionError::InvalidSession);
        }
        let mut state = match value.remove("state") {
            Some(Value::Object(state)) => state,
            _ => Map::new(),
        };
        if !change(&mut state) {
            return Ok(());
        }
        value.insert("state".into(), Value::Object(state));
        self.save(value).await
    }

    async fn save(&self, value: Map<String, Value>) -> Result<(), SessionError> {
        let doc = self.document(Value::Object(value))?;
        if let Some(id) = &self.id {
            self.write_named(id, Mutation::Update, doc).await?;
        } else {
            self.settings
                .store
                .put(STATE, &self.key(), doc, Ttl::Never)
                .await?;
        }
        Ok(())
    }

    /// End a named session, or forget the implicit user's state.
    ///
    /// # Errors
    /// Returns a storage error if deletion fails.
    pub async fn end(&self) -> Result<(), SessionError> {
        self.settings.store.delete(STATE, &self.key()).await?;
        Ok(())
    }
}
