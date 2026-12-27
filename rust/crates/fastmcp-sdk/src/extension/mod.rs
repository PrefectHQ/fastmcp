//! Server extensions: opt-in bundles of protocol behavior, the port of
//! Python `FastMCP`'s `ServerExtension` (SEP-2133).
//!
//! An extension has an identifier, such as `io.modelcontextprotocol/tasks`,
//! and contributes any of four things:
//!
//! - settings, which the server advertises under
//!   `capabilities.extensions[identifier]`;
//! - request methods, by name, such as `events/list` (see [`Method`]);
//! - a `tools/call` interceptor, which runs after the middleware and before
//!   the tool, and can answer the call itself;
//! - a lifespan: [`ServerExtension::start`] runs before the server takes
//!   requests and [`ServerExtension::stop`] after it stops.
//!
//! Register one with [`FastMCP::extension`](crate::FastMCP::extension)
//! before serving.

mod method;
#[cfg(test)]
mod tests;

use std::{fmt, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

pub use self::method::Method;
use crate::{
    Context, Error, FastMCP, ServerHandle,
    middleware::RequestError,
    protocol::{CallToolRequestParams, CallToolResponse, JsonObject},
    server::changes::Changed,
};

/// The error an extension's [`start`](ServerExtension::start) returns.
pub type StartError = Box<dyn std::error::Error + Send + Sync>;

/// An opt-in bundle of protocol behavior that a server advertises under
/// `capabilities.extensions`.
///
/// Every method but [`identifier`](Self::identifier) has a default, so an
/// extension implements only what it contributes.  Methods that return a
/// future are written as `async fn` in an implementation.
pub trait ServerExtension: Send + Sync + 'static {
    /// The extension's identifier, `{vendor-prefix}/{extension-name}`, such
    /// as `io.modelcontextprotocol/tasks`.
    fn identifier(&self) -> &str;

    /// The settings the server advertises at
    /// `capabilities.extensions[identifier]`.  The default is none, which
    /// still advertises the extension.
    fn settings(&self) -> JsonObject {
        JsonObject::new()
    }

    /// The request methods the extension serves.  A method rmcp parses into
    /// a typed request, such as `tasks/get` or `skills/list`, reaches the
    /// extension that names it too.  The server calls this once, when the
    /// extension is registered.
    fn methods(&self) -> Vec<Method> {
        Vec::new()
    }

    /// Wraps each `tools/call`, after the middleware and before the tool.
    /// The default passes the call on.  An extension can answer the call
    /// itself, for example with a task, or call `next` with changed
    /// parameters or another context.  The first extension registered is
    /// the outermost.  A tool's failure reaches it as an error, as it
    /// reaches the middleware.
    fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> impl Future<Output = Result<CallToolResponse, RequestError>> + Send {
        next.run(params, ctx)
    }

    /// Starts what the extension runs beside the server, such as a worker.
    /// The server calls it once before it takes requests, in registration
    /// order; when one fails, the server stops those already started and
    /// does not serve.
    ///
    /// # Errors
    ///
    /// Returns the error that keeps the extension from starting.
    fn start(&self, server: ServerHandle) -> impl Future<Output = Result<(), StartError>> + Send {
        let _ = server;
        std::future::ready(Ok(()))
    }

    /// Stops what [`start`](Self::start) started.  The server calls it once
    /// after it stops taking requests, in reverse registration order, and
    /// waits at most 30 seconds for it before it moves on.
    fn stop(&self) -> impl Future<Output = ()> + Send {
        std::future::ready(())
    }
}

/// The object-safe form of [`ServerExtension`] that the server stores.
pub(crate) trait DynExtension: Send + Sync {
    fn identifier(&self) -> &str;
    fn settings(&self) -> JsonObject;
    fn methods(&self) -> Vec<Method>;
    fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> BoxFuture<'_, Result<CallToolResponse, RequestError>>;
    fn start(&self, server: ServerHandle) -> BoxFuture<'_, Result<(), StartError>>;
    fn stop(&self) -> BoxFuture<'_, ()>;
}

impl<E: ServerExtension> DynExtension for E {
    fn identifier(&self) -> &str {
        ServerExtension::identifier(self)
    }

    fn settings(&self) -> JsonObject {
        ServerExtension::settings(self)
    }

    fn methods(&self) -> Vec<Method> {
        ServerExtension::methods(self)
    }

    fn intercept_tool_call(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: ToolCallNext,
    ) -> BoxFuture<'_, Result<CallToolResponse, RequestError>> {
        ServerExtension::intercept_tool_call(self, params, ctx, next).boxed()
    }

    fn start(&self, server: ServerHandle) -> BoxFuture<'_, Result<(), StartError>> {
        ServerExtension::start(self, server).boxed()
    }

    fn stop(&self) -> BoxFuture<'_, ()> {
        ServerExtension::stop(self).boxed()
    }
}

/// A registered extension, with the identifier and the methods it gave
/// when it was registered.  Reading them never calls the extension, and
/// the methods served are the methods that serving checked.
#[derive(Clone)]
pub(crate) struct Entry {
    identifier: Arc<str>,
    methods: Arc<[Method]>,
    /// Whether the extension is an application's, whose `start` and `stop`
    /// can do work.  The server's own extensions have no lifespan.
    lifespan: bool,
    pub(crate) extension: Arc<dyn DynExtension>,
}

impl Entry {
    pub(crate) fn new(extension: Arc<dyn DynExtension>, lifespan: bool) -> Self {
        Self {
            identifier: extension.identifier().into(),
            methods: extension.methods().into(),
            lifespan,
            extension,
        }
    }

    pub(crate) fn identifier(&self) -> &str {
        &self.identifier
    }
}

/// The rest of a `tools/call` after an interceptor: the interceptors
/// registered after it, then the tool.
///
/// It is `'static` and cheap to clone, so an extension can keep it and run
/// the call later or more than once, such as once per round of input, with
/// a [detached](crate::Context::detached) context.
#[derive(Clone)]
pub struct ToolCallNext {
    extensions: Arc<[Entry]>,
    position: usize,
}

impl ToolCallNext {
    /// The whole chain of interceptors that `extensions` registered.
    pub(crate) fn first(extensions: &Extensions) -> Self {
        Self {
            extensions: Arc::clone(&extensions.list),
            position: 0,
        }
    }

    /// Runs the rest of the call with `params` and `ctx`.
    ///
    /// # Errors
    ///
    /// Returns the error of the interceptor or the tool that failed, such
    /// as an unknown tool's, before the server turns a tool's failure into
    /// a result with `isError: true`.
    pub async fn run(
        self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<CallToolResponse, RequestError> {
        let Some(entry) = self.extensions.get(self.position).cloned() else {
            return ctx
                .server()
                .run_tool(
                    params,
                    ctx.clone(),
                    Some(|name| {
                        crate::telemetry::local_component("tool", name);
                    }),
                )
                .await;
        };
        let next = Self {
            position: self.position + 1,
            ..self
        };
        entry.extension.intercept_tool_call(params, ctx, next).await
    }
}

impl fmt::Debug for ToolCallNext {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let rest = self.extensions.iter().skip(self.position);
        f.debug_struct("ToolCallNext")
            .field(
                "interceptors",
                &rest.map(Entry::identifier).collect::<Vec<_>>(),
            )
            .finish()
    }
}

/// The extensions of a server, in registration order.  It is cheap to
/// clone, so code that calls an extension clones it out of the registry
/// first: an extension that reads or changes the server while the
/// registry's lock is held would deadlock.
#[derive(Clone)]
pub(crate) struct Extensions {
    list: Arc<[Entry]>,
}

impl Default for Extensions {
    fn default() -> Self {
        Self { list: Arc::new([]) }
    }
}

impl fmt::Debug for Extensions {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_list()
            .entries(self.list.iter().map(Entry::identifier))
            .finish()
    }
}

impl Extensions {
    fn add(&mut self, entry: Entry) {
        self.list = self.list.iter().cloned().chain([entry]).collect();
    }

    /// Whether an application registered an extension, whose lifespan
    /// has to run before it serves.
    pub(crate) fn have_lifespans(&self) -> bool {
        self.list.iter().any(|e| e.lifespan)
    }

    pub(crate) fn list(&self) -> &[Entry] {
        &self.list
    }

    /// Each extension's identifier and settings, for the capabilities.
    pub(crate) fn settings(&self) -> Vec<(String, JsonObject)> {
        let entries = self.list.iter();
        entries
            .map(|e| (e.identifier().to_owned(), e.extension.settings()))
            .collect()
    }

    /// The method that an extension serves under `name`.
    pub(crate) fn method(&self, name: &str) -> Option<Method> {
        let mut methods = self.list.iter().flat_map(|e| e.methods.iter());
        methods.find(|method| method.name() == name).cloned()
    }

    /// An error when an identifier is malformed or repeated, or when two
    /// extensions serve one method or one serves a method of the protocol
    /// that never reaches an extension.
    pub(crate) fn check(&self) -> Result<(), Error> {
        let mut seen: Vec<&str> = Vec::new();
        let mut served: Vec<String> = Vec::new();
        for entry in self.list.iter() {
            let identifier = entry.identifier();
            let reason = identifier_problem(identifier, &seen).or_else(|| {
                let methods = entry.methods.iter().map(|m| m.name().to_owned());
                method::problem(methods, &mut served)
            });
            if let Some(reason) = reason {
                return Err(Error::InvalidExtension {
                    identifier: identifier.to_owned(),
                    reason,
                });
            }
            seen.push(identifier);
        }
        Ok(())
    }
}

/// What is wrong with `identifier`, when it is not `{prefix}/{name}` or an
/// extension already uses it.
fn identifier_problem(identifier: &str, seen: &[&str]) -> Option<String> {
    let well_formed = identifier
        .split_once('/')
        .is_some_and(|(prefix, name)| !prefix.is_empty() && !name.is_empty());
    if !well_formed {
        return Some("the identifier is not {vendor-prefix}/{extension-name}".to_owned());
    }
    seen.contains(&identifier)
        .then(|| "another extension has the same identifier".to_owned())
}

/// Logged when an extension is registered on a server that serves.
const LATE_EXTENSION_ERROR: &str =
    "the server is serving, so its extensions are fixed, and this one was refused";

impl FastMCP {
    /// Registers a server extension.  The extensions are fixed once the
    /// server serves or [starts](Self::start): an extension registered after
    /// that is refused and logged, because its lifespan would never run.
    ///
    /// Serving fails with [`Error::InvalidExtension`] when two extensions
    /// have one identifier or serve one method.
    #[must_use]
    pub fn extension(self, extension: impl ServerExtension) -> Self {
        let extension: Arc<dyn DynExtension> = Arc::new(extension);
        if self.handle().serving() {
            let identifier = extension.identifier();
            tracing::error!(extension = identifier, "{LATE_EXTENSION_ERROR}");
        } else {
            self.add_extension(extension, true);
        }
        self
    }

    /// Registers `extension`, reading its identifier and methods before
    /// taking the registry's lock.  `lifespan` says whether it is an
    /// application's extension.
    pub(crate) fn add_extension(&self, extension: Arc<dyn DynExtension>, lifespan: bool) {
        self.handle().add_extension(extension, lifespan);
    }
}

impl ServerHandle {
    /// Registers `extension`, as [`FastMCP::add_extension`] does.
    pub(crate) fn add_extension(&self, extension: Arc<dyn DynExtension>, lifespan: bool) {
        let entry = Entry::new(extension, lifespan);
        self.update(Changed::NONE, |components| {
            components.extensions.add(entry);
        });
    }
}
