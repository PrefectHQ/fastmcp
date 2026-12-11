//! Which list changes and resource updates a `subscriptions/listen` stream
//! hears: only those about components its caller may see, so that a
//! listener cannot learn when a component hidden from it is added,
//! replaced or removed, or when a resource it may not read changes.

use rmcp::{RoleServer, service::RequestContext};

use super::{Access, AuthChecks, Component};
use crate::{
    protocol,
    resources::serve::{self as resources, Listed},
    server::{ServerHandle, changes::Event},
};

/// What a client lists of one component.
#[derive(Debug)]
pub(crate) enum Listing {
    Tool(protocol::Tool),
    Resource(Listed),
    Prompt(protocol::Prompt),
}

/// A component as clients list it, with its checks.
#[derive(Debug)]
pub(crate) struct Guarded {
    listing: Listing,
    auth: AuthChecks,
}

impl Guarded {
    pub(crate) fn new(listing: Listing, auth: AuthChecks) -> Self {
        Self { listing, auth }
    }

    /// The name or URI the component is registered under.
    pub(crate) fn key(&self) -> &str {
        match &self.listing {
            Listing::Tool(tool) => &tool.name,
            Listing::Resource(Listed::Resource(resource)) => &resource.uri,
            Listing::Resource(Listed::Template(template)) => &template.uri_template,
            Listing::Prompt(prompt) => &prompt.name,
        }
    }

    fn component(&self) -> Component<'_> {
        match &self.listing {
            Listing::Tool(tool) => Component::Tool(tool),
            Listing::Resource(listed) => listed.component(),
            Listing::Prompt(prompt) => Component::Prompt(prompt),
        }
    }
}

/// The components that one change added, replaced or removed: for a
/// replacement, both the one replaced and the one that replaced it.
#[derive(Debug)]
pub(crate) struct Touched(Vec<Guarded>);

impl Touched {
    pub(crate) fn new(components: impl IntoIterator<Item = Option<Guarded>>) -> Self {
        Self(components.into_iter().flatten().collect())
    }
}

/// The caller of one `subscriptions/listen` stream.
pub(crate) struct Listener {
    server: ServerHandle,
    access: Access,
}

impl Listener {
    pub(crate) fn new(
        server: ServerHandle,
        request: &RequestContext<RoleServer>,
        stdio: bool,
    ) -> Self {
        let token = crate::context::live_token(&request.extensions);
        Self {
            server,
            access: Access::new(token, stdio),
        }
    }

    /// Whether the listener hears of `event`.  A change to registered
    /// components it hears of when it may see one of them, before or after
    /// the change, since only then does a list it gets change.  A change to
    /// anything else, such as an announcement or a skill, every listener
    /// hears.
    pub(crate) fn hears(&self, event: &Event) -> bool {
        let Some(touched) = event.touched.as_deref() else {
            return true;
        };
        let layers = self.layers();
        touched
            .0
            .iter()
            .any(|guarded| self.may_see(&layers, &guarded.auth, guarded.component()))
    }

    /// Whether the listener hears that the resource at `uri` changed: when
    /// it may read it, as a read through its checks would decide.  A file
    /// of one of the server's own skills has no checks of its own, so it is
    /// heard when every `AuthMiddleware` allows it.  Any other URI that no
    /// registered resource or template answers is heard unless an
    /// `AuthMiddleware` is on the server: a source's skills load only for a
    /// request, so the listener cannot tell what such a URI is.
    pub(crate) fn hears_update(&self, uri: &str) -> bool {
        if !self.access.checked() {
            return true;
        }
        let layers = self.layers();
        match resources::answering(&self.server, &self.access, uri) {
            Some(listed) => self.may_see(&layers, &AuthChecks::default(), listed.component()),
            None => match crate::skills::serve::own_file(&self.server, uri) {
                Some(file) => {
                    self.may_see(&layers, &AuthChecks::default(), Component::Resource(&file))
                }
                None => layers.is_empty() && !resources::registered(&self.server, uri),
            },
        }
    }

    /// The checks of every `AuthMiddleware` on the server, which hide from
    /// lists what they deny.  They run user code, so they are copied out
    /// of the registry's lock before they run.
    fn layers(&self) -> Vec<AuthChecks> {
        self.server.read().middleware.auth_checks()
    }

    fn may_see(&self, layers: &[AuthChecks], own: &AuthChecks, component: Component<'_>) -> bool {
        self.access.allows(own, component)
            && layers
                .iter()
                .all(|checks| self.access.allows(checks, component))
    }
}

#[cfg(test)]
mod tests;
