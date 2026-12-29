//! The live registry that every copy of a server shares, and
//! [`ServerHandle`], which changes it while the server runs.

use std::sync::{
    Arc, PoisonError, RwLock, RwLockReadGuard, RwLockWriteGuard,
    atomic::{AtomicBool, Ordering},
};

use rmcp::model::ServerConfig;

use super::{
    Options,
    changes::{ChangeBus, Changed, Changes},
    lifespan::Lifespan,
    state::{StateMap, StateRequirement},
};
use crate::{
    Error,
    auth::Touched,
    elicitation::state::{Codec, codec, key_from_env},
    extension::{Entry, Extensions},
    prompts::Prompt,
    resources::Resource,
    tools::Tool,
};

/// Everything a server serves and how it serves it.  One lock guards it,
/// and every handle, copy of [`FastMCP`](crate::FastMCP), and handler of
/// the server reads and writes the same one.
#[derive(Debug)]
pub(crate) struct Components {
    pub(crate) name: String,
    pub(crate) instructions: Option<String>,
    pub(crate) version: Option<String>,
    pub(crate) display: super::display::Display,
    pub(crate) version_filters: Vec<crate::versions::VersionFilter>,
    pub(crate) tools: crate::tools::Registry,
    pub(crate) resources: crate::resources::Registry,
    pub(crate) prompts: crate::prompts::Registry,
    pub(crate) skills: crate::skills::Registry,
    /// The completer from [`FastMCP::completion`](crate::FastMCP::completion).
    pub(crate) completion: crate::completion::Fallback,
    /// Whether the server has declared the `completions` capability, which
    /// it does once anything can complete and keeps declaring, so that a
    /// client that read it is not later answered with method-not-found.
    pub(crate) completion_declared: bool,
    pub(crate) providers: crate::providers::Providers,
    /// The transforms of [`FastMCP::add_transform`](crate::FastMCP::add_transform).
    pub(crate) transforms: crate::transforms::Transforms,
    pub(crate) sessions: crate::sessions::Sessions,
    pub(crate) visibility: crate::visibility::Rules,
    pub(crate) state: StateMap,
    pub(crate) options: Options,
    pub(crate) extensions: Extensions,
    pub(crate) middleware: crate::middleware::Stack,
    pub(crate) telemetry: crate::telemetry::Hooks,
    /// How many changes the components have had.  A value computed from
    /// them is cached with the generation it was computed from, and is
    /// used only while the generation is the same.
    pub(crate) generation: u64,
}

impl Components {
    /// Whether the server declares `completions`, and so answers
    /// `completion/complete`.
    pub(crate) fn completes(&self) -> bool {
        self.completion_declared
    }

    /// Records that a component or the server completes an argument, which
    /// makes the server declare `completions` from now on.
    fn note_completion(&mut self) {
        self.completion_declared |=
            self.completion.is_set() || self.prompts.completes() || self.resources.completes();
    }

    /// The first component that needs a `State<T>` the server does not
    /// have.
    pub(crate) fn missing_state(&self) -> Result<(), Error> {
        let requirements = (self.tools.required_state().into_iter())
            .chain(self.resources.required_state())
            .chain(self.prompts.required_state());
        self.check_state(requirements)
    }

    fn check_state(
        &self,
        requirements: impl IntoIterator<Item = StateRequirement>,
    ) -> Result<(), Error> {
        let mut requirements = requirements.into_iter();
        let missing = requirements.find(|requirement| !self.state.contains(requirement.type_id));
        missing.map_or(Ok(()), |requirement| {
            Err(Error::MissingState {
                component: requirement.component,
                type_name: requirement.type_name,
            })
        })
    }
}

/// A value computed from the components, with the generation of the
/// components it was computed from.
#[derive(Debug)]
struct Cached<T>(RwLock<Option<(u64, Arc<T>)>>);

impl<T> Default for Cached<T> {
    fn default() -> Self {
        Self(RwLock::default())
    }
}

impl<T> Cached<T> {
    /// The value, when it was computed from components of `generation`.
    fn get(&self, generation: u64) -> Option<Arc<T>> {
        let slot = self.0.read().unwrap_or_else(PoisonError::into_inner);
        let current = slot.as_ref().filter(|(cached, _)| *cached == generation);
        current.map(|(_, value)| Arc::clone(value))
    }

    /// Caches `value`, computed from components of `generation`, and
    /// returns it.
    fn store(&self, generation: u64, value: T) -> Arc<T> {
        let value = Arc::new(value);
        let mut slot = self.0.write().unwrap_or_else(PoisonError::into_inner);
        *slot = Some((generation, Arc::clone(&value)));
        value
    }
}

/// The parts of a server that outlive any one request or connection.
#[derive(Debug)]
pub(crate) struct Shared {
    pub(super) components: RwLock<Components>,
    /// What `server/discover` reports, computed from the components the
    /// first time a request asks after a change.
    info: Cached<ServerConfig>,
    /// The codec for the request-state key the options name, computed the
    /// first time a request asks after a change.
    codec: Cached<Codec>,
    pub(crate) changes: Arc<ChangeBus>,
    /// The resource URIs that `notify_resource_updated` announced.
    pub(crate) updates: crate::subscriptions::Updates,
    pub(crate) lifespan: Lifespan,
    /// Set the first time the server is served or its lifespan starts.
    /// From then on a builder checks a change before it makes it, and the
    /// extensions are fixed.
    serving: AtomicBool,
    /// The request-state key the server uses when none is configured.  It
    /// is made once per server, so every copy of the server seals and opens
    /// with the same key.
    random_keys: (Vec<u8>, Vec<Vec<u8>>),
}

/// A handle to a running server's live registry.
///
/// Every copy of a [`FastMCP`](crate::FastMCP) and every handle to it share
/// one registry, so a component added through a handle is listed and
/// callable by every client of every transport that serves the server,
/// including requests already in flight that list after the change.  Get
/// one with [`FastMCP::handle`](crate::FastMCP::handle), or from a request's
/// [`Context::server`](crate::Context::server).
#[derive(Clone, Debug)]
pub struct ServerHandle {
    pub(crate) shared: Arc<Shared>,
}

/// Two handles are equal when they are handles to the same server.
impl PartialEq for ServerHandle {
    fn eq(&self, other: &Self) -> bool {
        Arc::ptr_eq(&self.shared, &other.shared)
    }
}

impl Eq for ServerHandle {}

impl ServerHandle {
    pub(crate) fn new(components: Components) -> Self {
        Self {
            shared: Arc::new(Shared {
                components: RwLock::new(components),
                info: Cached::default(),
                codec: Cached::default(),
                changes: Arc::default(),
                updates: crate::subscriptions::Updates::default(),
                lifespan: Lifespan::default(),
                serving: AtomicBool::new(false),
                random_keys: (rand::random::<[u8; 32]>().to_vec(), Vec::new()),
            }),
        }
    }

    /// The server's name.
    pub fn name(&self) -> String {
        self.read().name.clone()
    }

    /// Registers a tool on the running server.  A tool with the name of one
    /// registered earlier replaces it, unless the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says otherwise.
    /// Clients see it on their next list.
    ///
    /// # Errors
    ///
    /// Returns [`Error::InvalidVersion`] for an empty version or one containing
    /// `@`, or when mixing versioned and unversioned registrations.
    /// Returns [`Error::InvalidTool`] when the tool's `x-mcp-header`
    /// annotations are not valid, its output schema does not describe an
    /// object, or its app page is not a `ui://` URI;
    /// [`Error::MissingState`] when it needs a `State<T>` the server does
    /// not have; and [`Error::DuplicateComponent`] when the name is taken
    /// and the server refuses duplicates.  The server is unchanged then.
    pub fn add_tool(&self, tool: Tool) -> Result<(), Error> {
        tool.check_header()?;
        self.read().check_state(tool.required_state())?;
        self.add_unless_duplicate(Changed::TOOLS, |components| {
            let added = tool.guarded();
            let touched = Touched::new([components.tools.guarded(&tool), Some(added)]);
            components.tools.try_add(tool)?;
            Ok(touched)
        })
    }

    /// Registers a resource or resource template on the running server.  One
    /// with the URI of one registered earlier replaces it, unless the
    /// server's [`OnDuplicate`](crate::providers::OnDuplicate) says
    /// otherwise.
    ///
    /// # Errors
    ///
    /// Returns [`Error::InvalidVersion`] for an empty version or one containing
    /// `@`, or when mixing versioned and unversioned registrations.
    /// Returns [`Error::MissingState`] when the resource needs a `State<T>`
    /// the server does not have, and [`Error::DuplicateComponent`] when the
    /// URI is taken and the server refuses duplicates.  The server is
    /// unchanged then.
    pub fn add_resource(&self, resource: Resource) -> Result<(), Error> {
        self.read().check_state(resource.required_state())?;
        self.add_unless_duplicate(Changed::RESOURCES, |components| {
            let added = resource.guarded();
            let replaced = components.resources.guarded(&resource);
            let touched = Touched::new([replaced, Some(added)]);
            components.resources.try_add(resource)?;
            Ok(touched)
        })
    }

    /// Registers a prompt on the running server.  A prompt with the name of
    /// one registered earlier replaces it, unless the server's
    /// [`OnDuplicate`](crate::providers::OnDuplicate) says otherwise.
    ///
    /// # Errors
    ///
    /// Returns [`Error::InvalidVersion`] for an empty version or one containing
    /// `@`, or when mixing versioned and unversioned registrations.
    /// Returns [`Error::MissingState`] when the prompt needs a `State<T>`
    /// the server does not have, and [`Error::DuplicateComponent`] when the
    /// name is taken and the server refuses duplicates.  The server is
    /// unchanged then.
    pub fn add_prompt(&self, prompt: Prompt) -> Result<(), Error> {
        self.read().check_state(prompt.required_state())?;
        self.add_unless_duplicate(Changed::PROMPTS, |components| {
            let added = prompt.guarded();
            let replaced = components.prompts.guarded(&prompt);
            let touched = Touched::new([replaced, Some(added)]);
            components.prompts.try_add(prompt)?;
            Ok(touched)
        })
    }

    /// Makes `add`'s change, unless it refuses a duplicate, and tells the
    /// subscribers that may see a component it touched.  The check and the
    /// change share one write lock, so two concurrent adds of one name
    /// cannot both pass the check.
    fn add_unless_duplicate(
        &self,
        changed: Changed,
        add: impl FnOnce(&mut Components) -> Result<Touched, Error>,
    ) -> Result<(), Error> {
        let mut refused = None;
        self.update_touching(|components| match add(components) {
            Ok(touched) => Some((changed, touched)),
            Err(error) => {
                refused = Some(error);
                None
            }
        });
        refused.map_or(Ok(()), Err)
    }

    /// Whether the server has been served or started.
    pub(crate) fn serving(&self) -> bool {
        self.shared.serving.load(Ordering::Acquire)
    }

    pub(crate) fn mark_serving(&self) {
        self.shared.serving.store(true, Ordering::Release);
        self.clear_stopped();
    }

    /// Checks that the server can serve: its environment's masking setting
    /// parses, every component's state is registered, every tool's headers
    /// are valid, no builder duplicate was refused, the extensions fit
    /// together, and the request-state key can be used.  Every server
    /// mounted below it is checked too, since it serves through this one
    /// and would refuse to serve alone.
    pub(crate) fn check_serving(&self) -> Result<(), Error> {
        {
            let components = self.read();
            if let Some(error) = components.options.mask_env_error.clone() {
                return Err(error.into());
            }
            components.missing_state()?;
            components.tools.check_headers()?;
            crate::providers::refused_duplicates(&components)?;
        }
        self.extensions().check()?;
        self.codec()?;
        self.providers().served().try_for_each(Self::check_serving)
    }

    /// An error when a tool the server serves, as its own or through a
    /// mounted server, runs as a background task and the server has no
    /// `io.modelcontextprotocol/tasks` extension to run it, which would
    /// run the tool at once without a word.  Python `FastMCP` refuses to
    /// serve then too.  A mounted server's tools run on the tasks
    /// extension of the server the client called, so a mounted server
    /// needs none of its own.
    pub(crate) fn check_tasks(&self) -> Result<(), Error> {
        let extensions = self.extensions();
        let mut identifiers = extensions.list().iter().map(Entry::identifier);
        if identifiers.any(|identifier| identifier == crate::protocol::TASKS_EXTENSION_ID) {
            return Ok(());
        }
        let mut pending = vec![self.clone()];
        while let Some(server) = pending.pop() {
            let components = server.read();
            let mut tools = components.tools.iter();
            if let Some(tool) = tools.find(|tool| tool.task_config().supports_tasks()) {
                return Err(Error::InvalidTool {
                    tool: tool.name().to_owned(),
                    reason: format!(
                        "it runs as a background task, which needs the {} extension from the fastmcp-sdk-tasks crate, and the server has none",
                        crate::protocol::TASKS_EXTENSION_ID
                    ),
                });
            }
            drop(components);
            pending.extend(server.providers().served().cloned());
        }
        Ok(())
    }

    /// The server's extensions, cloned out of the registry, so that the
    /// caller calls them without holding its lock.
    pub(crate) fn extensions(&self) -> Extensions {
        self.read().extensions.clone()
    }

    /// A receiver for the server's changes from now on: which of its lists
    /// changed each time a component is added or replaced.
    pub fn subscribe(&self) -> Changes {
        self.shared.changes.subscribe()
    }

    pub(crate) fn read(&self) -> RwLockReadGuard<'_, Components> {
        self.shared
            .components
            .read()
            .unwrap_or_else(PoisonError::into_inner)
    }

    fn write(&self) -> RwLockWriteGuard<'_, Components> {
        self.shared
            .components
            .write()
            .unwrap_or_else(PoisonError::into_inner)
    }

    /// Changes the components, then tells subscribers which lists changed.
    /// The capabilities are computed again on the next request.
    pub(crate) fn update<R>(
        &self,
        changed: Changed,
        change: impl FnOnce(&mut Components) -> R,
    ) -> R {
        let result = {
            let mut components = self.write();
            components.generation += 1;
            let result = change(&mut components);
            components.note_completion();
            result
        };
        self.shared.changes.publish(changed);
        result
    }

    /// Changes the components when `change` returns the lists that changed
    /// and the components it added, replaced or removed, and tells the
    /// subscribers that may see one of those.  A `change` that returns
    /// `None` changed nothing.
    pub(crate) fn update_touching(
        &self,
        change: impl FnOnce(&mut Components) -> Option<(Changed, Touched)>,
    ) -> bool {
        let changed = {
            let mut components = self.write();
            let changed = change(&mut components);
            components.note_completion();
            components.generation += u64::from(changed.is_some());
            changed.map(|(changed, touched)| {
                let rules = &components.visibility;
                let touched = touched.filtered(&components.version_filters);
                // A caller can re-enable an entry hidden by a server rule.
                // Defer that decision until we know which listener is asking.
                // A mounted component may be renamed or hidden along any
                // path to a listener. Replay its registration through all
                // those paths using the listener's scope.
                if components.transforms.is_empty()
                    && !components.sessions.may_have_rules()
                    && !self.shared.changes.has_parents()
                {
                    (changed, touched.visible(rules), None)
                } else {
                    let change = crate::visibility::Change::registration(self, rules, touched);
                    (changed, None, Some(change))
                }
            })
        };
        let updated = changed.is_some();
        match changed {
            Some((kind, Some(touched), _)) => self.shared.changes.publish_touched(kind, touched),
            Some((kind, _, Some(change))) => self.shared.changes.visibility_changed(kind, change),
            _ => {}
        }
        updated
    }

    /// Tells subscribers that `changed` lists changed, though no component
    /// did.  The capabilities do not depend on it, so they are not computed
    /// again.
    pub(crate) fn announce(&self, changed: Changed) {
        self.shared.changes.publish(changed);
    }

    /// What the server tells clients about itself, computed from the
    /// components as they are now.
    ///
    /// The extensions' settings are user code, so they are read without the
    /// registry's lock, and the components can change meanwhile.  The
    /// result is cached under the generation read before the settings, so
    /// a result that a change overtook is never used again.
    pub(crate) fn info(&self) -> Arc<ServerConfig> {
        let (generation, extensions) = {
            let components = self.read();
            (components.generation, components.extensions.clone())
        };
        if let Some(info) = self.shared.info.get(generation) {
            return info;
        }
        let settings = extensions.settings();
        let info = super::capabilities::server_config(&self.read(), settings);
        self.shared.info.store(generation, info)
    }

    /// The configured request-state keys, from the server or from
    /// `FASTMCP_REQUEST_STATE_KEY`, or `None` when neither sets one.
    pub(crate) fn configured_keys(&self) -> Option<(Vec<u8>, Vec<Vec<u8>>)> {
        let configured = self.read().options.request_state_keys.clone();
        configured.or_else(|| Some((key_from_env()?, Vec::new())))
    }

    /// The codec that seals and opens `requestState` with the server's key.
    /// Live and detached requests both use it, so a key set while the
    /// server serves applies to both.
    pub(crate) fn codec(&self) -> Result<Arc<Codec>, Error> {
        let (generation, configured) = {
            let components = self.read();
            let keys = components.options.request_state_keys.clone();
            (components.generation, keys)
        };
        if let Some(codec) = self.shared.codec.get(generation) {
            return Ok(codec);
        }
        let keys = configured.or_else(|| Some((key_from_env()?, Vec::new())));
        let codec = codec(keys.unwrap_or_else(|| self.shared.random_keys.clone()))?;
        Ok(self.shared.codec.store(generation, codec))
    }
}

#[cfg(test)]
mod tests;
