//! Providers return protocol definitions. Group versions within a provider
//! before the normal merge decides which provider owns a name.

use super::{Entry, registry::select};
use crate::{
    Context,
    auth::{Access, AuthChecks, Component, Guarded, Listing},
    protocol::{self, MetaObject},
    resources::serve::Listed,
    transforms::Transforms,
    visibility::Rules,
};

macro_rules! definition {
    ($kind:ident, $address:ident, $listing:expr) => {
        impl Entry for protocol::$kind {
            fn address(&self) -> &str {
                &self.$address
            }

            fn version_id(&self) -> Option<&str> {
                Component::$kind(self).version()
            }

            fn guarded_entry(&self) -> Guarded {
                Guarded::new($listing(self.clone()), AuthChecks::default())
            }

            fn set_versions(&mut self, versions: Vec<String>) {
                // A mounted registry may have selected a version already.
                // Its metadata includes all versions the child can serve.
                let meta = self.meta.get_or_insert_with(MetaObject::default);
                let fastmcp = &mut meta.0["fastmcp"];
                if versions.len() > 1 || fastmcp.get("versions").is_none() {
                    fastmcp["versions"] = serde_json::json!(versions);
                }
            }
        }
    };
}

definition!(Tool, name, Listing::Tool);
definition!(Prompt, name, Listing::Prompt);
definition!(Resource, uri, |r| Listing::Resource(Listed::Resource(r)));
definition!(ResourceTemplate, uri_template, |t| Listing::Resource(
    Listed::Template(t)
));

/// Resolve the provider's default lookup under the caller's name, even
/// when a namespace or transform has mapped it back to a source name.
pub(crate) fn provided<T: Entry>(ctx: &Context, entries: Vec<T>) -> Vec<T> {
    let mut access = Access::of(ctx);
    let target = ctx.dispatch.name(ctx.component());
    if access.version_target.is_none() && !target.is_empty() {
        access.version_target = Some(target.into());
    }
    let layers = ctx.server().read().middleware.auth_checks();
    select(
        entries,
        Some(&access),
        &[],
        &ctx.server().visibility(),
        &Transforms::default(),
        &layers,
    )
}

pub(crate) fn provider_list<T: Entry>(ctx: &Context, entries: Vec<T>) -> Vec<T> {
    let access = Access::listing(ctx);
    let layers = ctx.server().read().middleware.auth_checks();
    select(
        entries,
        Some(&access),
        &[],
        &ctx.listing_visibility(),
        &ctx.server().transforms(),
        &layers,
    )
}

/// The server has applied the transforms and visibility rules. Only now
/// can two aliases of a registration choose different versions.
pub(crate) fn advertised<T: Entry>(entries: Vec<T>) -> Vec<T> {
    select(
        entries,
        None,
        &[],
        &Rules::default(),
        &Transforms::default(),
        &[],
    )
}
