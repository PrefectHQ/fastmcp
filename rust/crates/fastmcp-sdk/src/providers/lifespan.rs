//! Providers in the server's lifespan: each starts after the extensions
//! and stops before them.

use std::sync::Arc;

use super::DynProvider;
use crate::{
    ServerHandle,
    extension::{Entry, ServerExtension, StartError},
};

/// What the lifespan starts, in order: the server's extensions, then its
/// providers.  A provider runs in the lifespan as an extension that serves
/// nothing, so it starts, stops, and is cleaned up after a cancelled start
/// exactly as an extension is.
pub(crate) fn lifespan_entries(server: &ServerHandle) -> Vec<Entry> {
    let mut entries = server.extensions().list().to_vec();
    let providers = server.providers();
    entries.extend(providers.list().iter().map(|entry| {
        let lifespan = ProviderLifespan {
            identifier: provider_identifier(entry.name()),
            provider: Arc::clone(&entry.provider),
        };
        Entry::new(Arc::new(lifespan), true)
    }));
    entries
}

/// How a provider is named in a start error: a mount by its server, any
/// other provider by its type.
fn provider_identifier(name: &str) -> String {
    if name.starts_with("mounted server ") {
        name.to_owned()
    } else {
        format!("provider {name}")
    }
}

/// A provider's lifespan, as the lifespan's list of extensions holds it.
struct ProviderLifespan {
    identifier: String,
    provider: Arc<dyn DynProvider>,
}

impl ServerExtension for ProviderLifespan {
    fn identifier(&self) -> &str {
        &self.identifier
    }

    fn start(&self, _: ServerHandle) -> impl Future<Output = Result<(), StartError>> + Send {
        self.provider.start()
    }

    fn stop(&self) -> impl Future<Output = ()> + Send {
        self.provider.stop()
    }
}
