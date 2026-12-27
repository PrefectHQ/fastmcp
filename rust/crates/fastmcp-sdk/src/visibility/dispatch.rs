//! A transform may retain a handler, or run user code before forwarding.
//! Authorize the name the caller saw again, and ensure the replacement at
//! the source still has the metadata from which that name was derived.

use crate::{
    ServerHandle,
    auth::{Component, Listing},
    resources::serve::Listed,
};
use std::sync::Arc;

#[derive(Clone, Default)]
pub(crate) struct Dispatch {
    pub(crate) served: Option<(Arc<Listing>, Arc<str>)>,
    pub(crate) source: Option<Arc<Listing>>,
}

impl Component<'_> {
    pub(crate) fn listing(self) -> Arc<Listing> {
        Arc::new(match self {
            Self::Tool(t) => Listing::Tool(t.clone()),
            Self::Prompt(p) => Listing::Prompt(p.clone()),
            Self::Resource(r) => Listing::Resource(Listed::Resource(r.clone())),
            Self::ResourceTemplate(t) => Listing::Resource(Listed::Template(t.clone())),
        })
    }
}

impl Dispatch {
    pub(crate) fn name<'a>(&'a self, fallback: &'a str) -> &'a str {
        self.served.as_ref().map_or(fallback, |(_, name)| name)
    }
}

impl ServerHandle {
    pub(crate) fn permits_dispatch(&self, dispatch: &Dispatch, component: Component<'_>) -> bool {
        let rules = self.visibility();
        let (Some((served, _)), Some(source)) = (&dispatch.served, &dispatch.source) else {
            return rules.allows(component);
        };
        let source = source.component();
        source.version() == component.version()
            && (!rules.active()
                || (rules.allows(served.component())
                    && rules.allows_source(component)
                    && source.identity() == component.identity()
                    && source.tags() == component.tags()))
    }
}
