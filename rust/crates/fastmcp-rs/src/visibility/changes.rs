//! Visibility changes are evaluated through the listener's own middleware,
//! transforms and mounts. A change can affect a different name on a parent
//! and a different set of lists for each caller.

use std::sync::{Arc, Weak};

use super::Rules;
use crate::{
    Context, ServerHandle,
    auth::{Guarded, Listing, Touched},
    context::Incoming,
    resources::serve::Listed,
    server::{Changed, handle::Shared},
};

/// A listener can process a change after a later rule has already been
/// added. Keep both versions without holding the originating server alive.
#[derive(Debug)]
pub(crate) struct Change {
    caller: Option<String>,
    origin: Weak<Shared>,
    before: Rules,
    after: Rules,
    touched: Option<Vec<Arc<Guarded>>>,
}

impl Change {
    pub(super) fn new(server: &ServerHandle, before: Rules, after: Rules) -> Self {
        Self {
            caller: None,
            origin: Arc::downgrade(&server.shared),
            before,
            after,
            touched: None,
        }
    }

    pub(crate) fn caller(server: &ServerHandle, key: String, before: Rules, after: Rules) -> Self {
        Self {
            caller: Some(key),
            ..Self::new(server, before, after)
        }
    }

    pub(crate) fn registration(server: &ServerHandle, rules: &Rules, touched: Touched) -> Self {
        Self {
            touched: Some(touched.0.into_iter().map(Arc::new).collect()),
            ..Self::new(server, rules.clone(), rules.clone())
        }
    }

    /// Only list operations in these nested requests see the historical
    /// rules. A call still checks the current ones before running code.
    fn listing(
        &self,
        ctx: &Context,
        rules: &Rules,
        registration: Option<(Arc<Guarded>, bool)>,
    ) -> Context {
        let nested = ctx.for_nested_call(Incoming::method("subscriptions/listen"), 0);
        nested.insert(Snapshot {
            origin: self.origin.clone(),
            rules: rules.clone(),
            caller: self.caller.is_some(),
            registration,
        });
        nested
    }

    pub(crate) async fn changed(&self, ctx: &Context) -> Changed {
        if self.caller.is_some() && self.caller != ctx.rules_key() {
            return Changed::NONE;
        }
        let Some(touched) = &self.touched else {
            return self.compare(ctx, None).await;
        };
        // A replacement can hide either side. Replay each registration
        // with and without that copy, even if it has since been removed.
        let mut changed = Changed::NONE;
        for item in touched {
            let visible = self.compare(ctx, Some(item)).await;
            changed.tools |= visible.tools;
            changed.prompts |= visible.prompts;
            changed.resources |= visible.resources;
        }
        changed
    }

    async fn compare(&self, ctx: &Context, item: Option<&Arc<Guarded>>) -> Changed {
        let before = self.listing(ctx, &self.before, item.map(|item| (item.clone(), false)));
        let after = self.listing(ctx, &self.after, item.map(|item| (item.clone(), true)));
        // A registration changes only its own list. Consulting unrelated
        // live providers can make their independent updates look like part
        // of this change. A rule change can still affect every list.
        let listing = item.map(|entry| &entry.listing);
        Changed {
            tools: matches!(listing, None | Some(Listing::Tool(_)))
                && before.list_tools().await.ok() != after.list_tools().await.ok(),
            prompts: matches!(listing, None | Some(Listing::Prompt(_)))
                && before.list_prompts().await.ok() != after.list_prompts().await.ok(),
            resources: (matches!(listing, None | Some(Listing::Resource(Listed::Resource(_))))
                && before.list_resources().await.ok() != after.list_resources().await.ok())
                || (matches!(listing, None | Some(Listing::Resource(Listed::Template(_))))
                    && before.list_resource_templates().await.ok()
                        != after.list_resource_templates().await.ok()),
        }
    }
}

#[derive(Clone)]
struct Snapshot {
    caller: bool,
    origin: Weak<Shared>,
    rules: Rules,
    registration: Option<(Arc<Guarded>, bool)>,
}

impl Context {
    pub(crate) fn comparing_visibility(&self) -> bool {
        self.get::<Snapshot>().is_some()
    }

    pub(crate) fn listing_registration(&self) -> Option<(Arc<Guarded>, bool)> {
        self.get::<Snapshot>()
            .filter(|snapshot| {
                snapshot
                    .origin
                    .ptr_eq(&Arc::downgrade(&self.server().shared))
            })
            .and_then(|snapshot| snapshot.registration)
    }

    pub(crate) fn listing_visibility(&self) -> Rules {
        let server = self.server();
        self.get::<Snapshot>()
            .filter(|snapshot| snapshot.origin.ptr_eq(&Arc::downgrade(&server.shared)))
            .map_or_else(
                || server.visibility(),
                |snapshot| {
                    if snapshot.caller {
                        snapshot.rules
                    } else {
                        crate::sessions::overlay(server, snapshot.rules)
                    }
                },
            )
    }
}
