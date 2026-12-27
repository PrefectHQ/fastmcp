//! Synchronous registry lookups need the same view of a caller as async
//! dispatch. Load the rules once, including each mounted registry, before
//! screening any component. Nested requests get a fresh view.
use std::sync::{Arc, PoisonError, RwLock, Weak};

use super::{SessionError, rules::selectors};
use crate::{
    Context, ProtocolError, ServerHandle,
    server::handle::Shared,
    visibility::{Match, Rules},
};

#[derive(Clone)]
struct Entry {
    owner: Weak<Shared>,
    additions: Arc<[(Match, bool)]>,
}

impl Entry {
    fn matches(&self, server: &ServerHandle) -> bool {
        self.owner.ptr_eq(&Arc::downgrade(&server.shared))
    }
}

#[derive(Clone, Default)]
pub(crate) struct Scope {
    key: Option<String>,
    entries: Arc<RwLock<Vec<Entry>>>,
    history: bool,
}

tokio::task_local! {
    static CURRENT: Scope;
}

impl Scope {
    async fn load(server: &ServerHandle, key: String) -> Result<Self, SessionError> {
        let mut pending = vec![server.clone()];
        let mut entries = Vec::<Entry>::new();
        while let Some(next) = pending.pop() {
            if entries.iter().any(|entry| entry.matches(&next)) {
                continue;
            }
            pending.extend(next.providers().served().cloned());
            let settings = next.read().sessions.clone();
            entries.push(Entry {
                owner: Arc::downgrade(&next.shared),
                additions: selectors(settings.load_rules(&key).await?),
            });
        }
        Ok(Self {
            key: Some(key),
            entries: Arc::new(RwLock::new(entries)),
            history: false,
        })
    }

    /// A lookup within a request (including a task lookup in a mount)
    /// consults its snapshot. A detached lookup starts one of its own.
    pub(crate) async fn lookup(
        server: &ServerHandle,
        ctx: &Context,
    ) -> Result<Self, ProtocolError> {
        if let Ok(scope) = CURRENT.try_with(Clone::clone)
            && scope.key == ctx.rules_key()
            && scope
                .entries
                .read()
                .unwrap_or_else(PoisonError::into_inner)
                .iter()
                .any(|entry| entry.matches(server))
        {
            return Ok(scope);
        }
        Self::nested(server, ctx).await
    }

    pub(crate) async fn request(ctx: &Context) -> Result<Self, ProtocolError> {
        #[cfg(feature = "http-server")]
        if let Some(scope) = ctx.http_scope() {
            return Ok(scope);
        }
        if matches!(
            ctx.method().split('/').next(),
            Some("tools" | "resources" | "prompts" | "completion")
        ) {
            return Self::nested(ctx.server(), ctx).await;
        }
        Ok(Self::default())
    }

    #[cfg(feature = "http-server")]
    pub(crate) async fn headers(
        server: &ServerHandle,
        parts: &mut http::request::Parts,
        body: &[u8],
    ) -> Result<Self, SessionError> {
        let Some(token) = parts.extensions.get::<crate::AccessToken>() else {
            return Ok(Self::default());
        };
        if crate::providers::called(parts, body).is_none() {
            return Ok(Self::default());
        }
        let scope = Self::load(
            server,
            format!("user:{}:_visibility_rules", super::hash(token)),
        )
        .await?;
        parts.extensions.insert(scope.clone());
        Ok(scope)
    }

    pub(crate) async fn nested(
        server: &ServerHandle,
        ctx: &Context,
    ) -> Result<Self, ProtocolError> {
        ctx.prevent_caching();
        let mut scope = match ctx.rules_key() {
            None => Self::default(),
            Some(key) => Self::load(server, key)
                .await
                .map_err(|_| ProtocolError::internal("Session storage unavailable."))?,
        };
        scope.history = ctx.comparing_visibility();
        Ok(scope)
    }

    pub(crate) fn run<F: Future>(self, request: F) -> impl Future<Output = F::Output> {
        CURRENT.scope(self, request)
    }

    pub(super) fn replace(server: &ServerHandle, key: &str, rules: Arc<[(Match, bool)]>) {
        let _ = CURRENT.try_with(|scope| {
            if scope.key.as_deref() == Some(key) {
                let mut entries = scope
                    .entries
                    .write()
                    .unwrap_or_else(PoisonError::into_inner);
                if let Some(entry) = entries.iter_mut().find(|entry| entry.matches(server)) {
                    entry.additions = rules;
                }
            }
        });
    }
}

pub(crate) fn active(server: &ServerHandle) -> bool {
    CURRENT
        .try_with(|scope| {
            scope.history
                || scope
                    .entries
                    .read()
                    .unwrap_or_else(PoisonError::into_inner)
                    .iter()
                    .any(|entry| entry.matches(server) && !entry.additions.is_empty())
        })
        .unwrap_or_default()
}

pub(crate) fn overlay(server: &ServerHandle, base: Rules) -> Rules {
    CURRENT
        .try_with(|scope| {
            let entries = scope.entries.read().unwrap_or_else(PoisonError::into_inner);
            entries
                .iter()
                .find(|entry| entry.matches(server))
                .map(|entry| base.clone().overlay(entry.additions.clone()))
        })
        .ok()
        .flatten()
        .unwrap_or(base)
}
