//! Which list changes and resource updates a `subscriptions/listen` stream
//! hears: only those about components its caller may see, so that a
//! listener cannot learn when a component hidden from it is added,
//! replaced or removed, or when a resource it may not read changes.

use std::collections::HashMap;

use super::{Access, AuthChecks, Component};
use crate::{
    protocol,
    providers::Namespace,
    resources::serve::{self as resources, Listed},
    server::{Changed, ServerHandle, changes::Event},
};

/// What a client lists of one component.
#[derive(Clone, Debug)]
pub(crate) enum Listing {
    Tool(protocol::Tool),
    Resource(Listed),
    Prompt(protocol::Prompt),
}

/// A component as clients list it, with its checks.
#[derive(Clone, Debug)]
pub(crate) struct Guarded {
    /// The component as the server whose listener hears of it lists it.
    pub(crate) listing: Listing,
    /// The component's own checks, which decide on it as the server it is
    /// registered on lists it.
    pub(crate) auth: AuthChecks,
    /// The component as each server it passed through on its way up from a
    /// mounted server lists it, from the one it is registered on, with the
    /// checks of that server's `AuthMiddleware` layers.
    below: Vec<Level>,
}

/// A component as one server lists it, with the checks of that server's
/// `AuthMiddleware` layers.
#[derive(Clone, Debug)]
struct Level {
    listing: Listing,
    layers: Vec<AuthChecks>,
}

impl Guarded {
    pub(crate) fn new(listing: Listing, auth: AuthChecks) -> Self {
        Self {
            listing,
            auth,
            below: Vec::new(),
        }
    }

    /// The component as it reaches a server that mounts the one that lists
    /// it now, whose `AuthMiddleware` layers are `layers`, after `rename`
    /// gives it the name or URI the mounting server lists it by.
    fn through(&self, layers: &[AuthChecks], rename: &Rename) -> Self {
        let mut below = self.below.clone();
        below.push(Level {
            listing: self.listing.clone(),
            layers: layers.to_vec(),
        });
        let mut listing = self.listing.clone();
        rename(&mut listing);
        Self {
            listing,
            auth: self.auth.clone(),
            below,
        }
    }

    /// The component as the server it is registered on lists it.
    fn origin(&self) -> &Listing {
        self.below
            .first()
            .map_or(&self.listing, |level| &level.listing)
    }

    pub(crate) fn allowed_version(&self, access: &Access, layers: &[AuthChecks]) -> bool {
        let component = self.component();
        access.allows(&self.auth, component)
            && layers.iter().all(|checks| access.allows(checks, component))
    }

    fn component(&self) -> Component<'_> {
        self.listing.component()
    }
}

impl Listing {
    pub(crate) fn component(&self) -> Component<'_> {
        match self {
            Self::Tool(tool) => Component::Tool(tool),
            Self::Resource(listed) => listed.component(),
            Self::Prompt(prompt) => Component::Prompt(prompt),
        }
    }

    /// The listing as a server that mounts this one in `namespace`, with the
    /// tools `tool_names` maps from renamed, lists it.
    pub(crate) fn mounted(
        &mut self,
        namespace: Option<&Namespace>,
        tool_names: &HashMap<String, String>,
    ) {
        let name = |name: &str| namespace.map_or_else(|| name.to_owned(), |ns| ns.name(name));
        let uri = |uri: &str| namespace.map_or_else(|| uri.to_owned(), |ns| ns.uri(uri));
        match self {
            Self::Tool(tool) => {
                let renamed = tool_names
                    .get(&*tool.name)
                    .map_or(&*tool.name, String::as_str);
                tool.name = name(renamed).into();
            }
            Self::Prompt(prompt) => prompt.name = name(&prompt.name),
            Self::Resource(Listed::Resource(resource)) => resource.uri = uri(&resource.uri),
            Self::Resource(Listed::Template(template)) => {
                template.uri_template = uri(&template.uri_template);
            }
        }
    }
}

/// How a mount renames a component's listing on its way up to the server
/// that mounts the one it is registered on.
pub(crate) type Rename = dyn Fn(&mut Listing) + Send + Sync;

/// The components that one change added, replaced or removed: for a
/// replacement, both the one replaced and the one that replaced it.
#[derive(Debug)]
pub(crate) struct Touched(pub(crate) Vec<Guarded>);

impl Touched {
    pub(crate) fn new(components: impl IntoIterator<Item = Option<Guarded>>) -> Self {
        Self(components.into_iter().flatten().collect())
    }

    /// Version filters belong to the originating registry. A parent
    /// applies its own visibility rules to mounted names, not its filters.
    pub(crate) fn filtered(mut self, filters: &[crate::versions::VersionFilter]) -> Self {
        self.0.retain(|guarded| {
            filters
                .iter()
                .all(|filter| filter.allows(guarded.component().version()))
        });
        self
    }

    /// Drop hidden entries before the change is sent or relayed. A
    /// replacement may hide just one side, in which case it still changes
    /// the list for callers who can see the other side.
    pub(crate) fn visible(mut self, rules: &crate::visibility::Rules) -> Option<Self> {
        self.0.retain(|guarded| rules.allows(guarded.component()));
        (!self.0.is_empty()).then_some(self)
    }

    /// The components as they reach a server that mounts the one that lists
    /// them now, as [`Guarded::through`] makes each.
    pub(crate) fn through(&self, layers: &[AuthChecks], rename: &Rename) -> Self {
        let passed = self.0.iter().map(|guarded| guarded.through(layers, rename));
        Self(passed.collect())
    }

    /// Every component of each of `touched`, for a change that reaches a
    /// server by several mounts of one server.
    pub(crate) fn joined(touched: impl IntoIterator<Item = Self>) -> Self {
        Self(touched.into_iter().flat_map(|touched| touched.0).collect())
    }
}

/// The caller of one `subscriptions/listen` stream.
pub(crate) struct Listener {
    server: ServerHandle,
    access: Access,
    context: crate::Context,
}

impl Listener {
    pub(crate) fn new(context: crate::Context) -> Self {
        Self {
            server: context.server().clone(),
            access: Access::of(&context),
            context,
        }
    }

    async fn visibility_changed(&self, change: &crate::visibility::Change) -> Changed {
        super::with_caller(self.access.clone(), change.changed(&self.context)).await
    }

    /// Whether the listener hears of `event`.  A change to registered
    /// components it hears of when it may see one of them, before or after
    /// the change, since only then does a list it gets change.  A change to
    /// anything else, such as an announcement or a skill, every listener
    /// hears.  A component of a mounted server it may see when the checks
    /// of every server the change passed through allow it, each under the
    /// name or URI that server lists it by.
    pub(crate) async fn changes(&self, event: &Event) -> Changed {
        let Ok(scope) = crate::sessions::Scope::nested(&self.server, &self.context).await else {
            return Changed::NONE;
        };
        scope.run(self.scoped_changes(event)).await
    }

    async fn scoped_changes(&self, event: &Event) -> Changed {
        if let Some(change) = &event.visibility {
            return self.visibility_changed(change).await;
        }
        let Some(touched) = event.touched.as_deref() else {
            return event.changed;
        };
        let layers = self.layers();
        let mut visible = touched
            .0
            .iter()
            .filter(|guarded| self.sees(&layers, guarded));
        let rules = self.server.visibility();
        if self.server.transforms().is_empty() {
            return if visible.any(|guarded| rules.allows(guarded.component())) {
                event.changed
            } else {
                Changed::NONE
            };
        }
        // A mounted child may have no transforms itself. Its relay knows
        // the mounted name, but only the parent knows the final alias.
        let passed = Touched(visible.cloned().collect());
        let change = crate::visibility::Change::registration(&self.server, &rules, passed);
        self.visibility_changed(&change).await
    }

    fn sees(&self, layers: &[AuthChecks], guarded: &Guarded) -> bool {
        let own = self
            .access
            .allows(&guarded.auth, guarded.origin().component());
        let mut below = guarded.below.iter();
        let below = below.all(|level| self.passes(&level.layers, level.listing.component()));
        own && below && self.passes(layers, guarded.component())
    }

    fn passes(&self, layers: &[AuthChecks], component: Component<'_>) -> bool {
        layers
            .iter()
            .all(|checks| self.access.allows(checks, component))
    }

    /// Whether the listener hears that the resource at `uri` changed: when
    /// it may read it, as a read through its checks would decide.  A file
    /// of one of the server's own skills has no checks of its own, so it is
    /// heard when every `AuthMiddleware` allows it.  Any other URI that no
    /// registered resource or template answers is heard unless an
    /// `AuthMiddleware` is on the server: a source's skills load only for a
    /// request, so the listener cannot tell what such a URI is.
    pub(crate) async fn hears_update(&self, uri: &str) -> bool {
        let Ok(scope) = crate::sessions::Scope::nested(&self.server, &self.context).await else {
            return false;
        };
        scope.run(self.scoped_update(uri)).await
    }

    async fn scoped_update(&self, uri: &str) -> bool {
        // A mounted server can hide a resource that looks unregistered to
        // this server. Resolve its URI as a read would before telling the
        // subscriber it changed.
        let composed = {
            let components = self.server.read();
            !components.providers.is_empty() || !components.transforms.is_empty()
        };
        if composed {
            let lookup = resources::served(&self.context, &self.access, uri);
            let listed = super::with_caller(self.access.clone(), lookup).await;
            return listed.is_some_and(|item| self.passes(&self.layers(), item.component()));
        }
        if !self.access.checked() && !self.server.visibility().active() {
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
        self.server.visibility().allows(component)
            && self.access.allows(own, component)
            && self.passes(layers, component)
    }
}

#[cfg(test)]
mod tests;
