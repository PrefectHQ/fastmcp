//! Mounting: serving another server's components through a provider, with
//! that server's middleware running on each request that reaches it.

use std::{
    borrow::Cow,
    collections::HashMap,
    sync::{Arc, Mutex, PoisonError},
};

use super::{Provider, mount_loop, namespace, renamed};
use crate::{
    Context, Error, FastMCP, ProtocolError, ServerHandle,
    auth::{Access, Listing, Touched},
    context::Incoming,
    extension::StartError,
    manifest::mark_mounted,
    middleware::{self, ErrorKind, Hooked, RequestError, Subject},
    prompts::serve::{GetPrompt, ListPrompts},
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    providers::Namespace,
    resources::serve::{ListResourceTemplates, ListResources, Listed, ReadResource},
    server::{Running, changes::Through},
    tools::{
        TaskConfig,
        serve::{CallTool, ListTools},
    },
};

/// Held from a mount's loop check until the mount is recorded, so that two
/// servers mounted on each other at the same time cannot both pass the
/// check.  One lock for every server, because the check reads every server
/// below the one mounted on.
static COMPOSING: Mutex<()> = Mutex::new(());

impl ServerHandle {
    /// Mounts `child` on this server, after its other providers: clients of
    /// this server list, call, read, and get `child`'s components, with
    /// `child`'s middleware running inside this server's on each request
    /// that reaches one.  With a `namespace`, `child`'s tools and prompts
    /// are named `{namespace}_{name}` and its resources are at
    /// `scheme://{namespace}/rest`, as [`Namespace`](super::Namespace)
    /// describes.
    ///
    /// The mount is live: a component added to `child` later is served
    /// too, and a change to `child`'s lists reaches the clients of this
    /// server that listen for changes.  `child`'s lifespan runs while this
    /// server's does, as one of its holders, so a `child` also served on
    /// its own keeps running when this server stops.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MountLoop`] when `child` is this server or serves
    /// its components through its own mounts.  When this server already
    /// serves, returns the error `child` would refuse to serve with alone,
    /// such as [`Error::MissingState`]; a server that does not serve yet
    /// checks its mounted servers when it starts serving.
    pub fn mount(&self, child: &FastMCP, namespace: Option<&str>) -> Result<(), Error> {
        self.mount_renaming(child, namespace, HashMap::new())
    }

    /// Mounts `child` as [`mount`](Self::mount) does, with each of
    /// `child`'s tools that `tool_names` maps from served under its new
    /// name, as Python's `mount(..., tool_names=...)` serves it.  The new
    /// name takes the namespace, so with `("get", "fetch")` and the
    /// namespace `api` the client calls `api_fetch`, and `api_get` is not
    /// served.
    ///
    /// # Errors
    ///
    /// Returns the errors of [`mount`](Self::mount).
    pub fn mount_with_tool_names<K: Into<String>, V: Into<String>>(
        &self,
        child: &FastMCP,
        namespace: Option<&str>,
        tool_names: impl IntoIterator<Item = (K, V)>,
    ) -> Result<(), Error> {
        let names = tool_names.into_iter();
        let names = names.map(|(old, new)| (old.into(), new.into()));
        self.mount_renaming(child, namespace, names.collect())
    }

    fn mount_renaming(
        &self,
        child: &FastMCP,
        namespace: Option<&str>,
        tool_names: HashMap<String, String>,
    ) -> Result<(), Error> {
        let child_handle = child.handle();
        if self.serving() {
            child_handle.check_serving()?;
        }
        let _composing = COMPOSING.lock().unwrap_or_else(PoisonError::into_inner);
        if serves(&child_handle, self) {
            return Err(mount_loop(self, &child_handle));
        }
        let name = format!("mounted server {}", child_handle.name());
        let mounted = Mounted {
            child: child.clone(),
            namespace: namespace.filter(|ns| !ns.is_empty()).map(Namespace::new),
            tool_names: Arc::new(tool_names.clone()),
            running: tokio::sync::Mutex::default(),
        };
        let through = relay_through(&child_handle, namespace, tool_names.clone());
        let provider = renamed::wrap(Arc::new(mounted), tool_names);
        let provider = namespace::wrap(provider, namespace);
        self.add_entry(&name, provider, Some(child_handle.clone()));
        if !child_handle.read().skills.is_empty() {
            let namespace = namespace.filter(|namespace| !namespace.is_empty());
            self.add_skill_source(super::skills::MountedSkills {
                child: child.clone(),
                namespace: namespace.map(str::to_owned),
            });
        }
        let parent = Arc::downgrade(&self.shared.changes);
        child_handle.shared.changes.relay(parent, through);
        Ok(())
    }
}

/// What a mount's relay makes of the components a change to `child`
/// touched: they keep the checks of `child`'s `AuthMiddleware` layers,
/// which decide on them as `child` lists them, and take the names and URIs
/// the parent lists them by.  It holds `child` weakly, since `child`'s bus
/// holds it.
fn relay_through(
    child: &ServerHandle,
    namespace: Option<&str>,
    tool_names: HashMap<String, String>,
) -> Through {
    let child = Arc::downgrade(&child.shared);
    let namespace = namespace.filter(|ns| !ns.is_empty()).map(Namespace::new);
    let rename = move |listing: &mut Listing| listing.mounted(namespace.as_ref(), &tool_names);
    Arc::new(move |touched: &Touched| {
        let child = child.upgrade().map(|shared| ServerHandle { shared });
        let layers = child.map(|child| child.read().middleware.auth_checks());
        touched.through(&layers.unwrap_or_default(), &rename)
    })
}

impl FastMCP {
    /// Mounts `child` on this server, as [`ServerHandle::mount`] does.  A
    /// mount that would loop, because `child` is this server or serves its
    /// components through its own mounts, or that `child` could not serve
    /// on its own, is logged at error level and left out, since a builder
    /// cannot return the error.
    #[must_use]
    pub fn mount(self, child: &FastMCP, namespace: Option<&str>) -> Self {
        self.mount_with_tool_names(child, namespace, None::<(String, String)>)
    }

    /// Mounts `child` with some of its tools renamed, as
    /// [`ServerHandle::mount_with_tool_names`] does, and logs a refused
    /// mount as [`mount`](Self::mount) does.
    #[must_use]
    pub fn mount_with_tool_names<K: Into<String>, V: Into<String>>(
        self,
        child: &FastMCP,
        namespace: Option<&str>,
        tool_names: impl IntoIterator<Item = (K, V)>,
    ) -> Self {
        let mounted = self
            .handle()
            .mount_with_tool_names(child, namespace, tool_names);
        if let Err(error) = mounted {
            tracing::error!(%error, "the mount was refused");
        }
        self
    }
}

/// Whether `server`, or a server mounted below it, is `target`.
fn serves(server: &ServerHandle, target: &ServerHandle) -> bool {
    let mut pending = vec![server.clone()];
    while let Some(server) = pending.pop() {
        if Arc::ptr_eq(&server.shared, &target.shared) {
            return true;
        }
        pending.extend(server.providers().served().cloned());
    }
    false
}

/// A mounted server, as a provider of its parent.
struct Mounted {
    child: FastMCP,
    namespace: Option<Namespace>,
    tool_names: Arc<HashMap<String, String>>,
    /// The hold on the child's lifespan, while the parent's runs.
    running: tokio::sync::Mutex<Option<Running>>,
}

impl Mounted {
    fn context(
        &self,
        ctx: &Context,
        child: &ServerHandle,
        request: Incoming<'_>,
    ) -> Result<Context, Error> {
        let rules = if request.method.ends_with("/list") {
            ctx.listing_visibility()
        } else {
            ctx.server().visibility()
        };
        let mut nested = ctx.for_server(child, request)?;
        nested.version_mount =
            crate::versions::Mount::through(ctx, self.namespace.clone(), &self.tool_names, rules);
        Ok(nested)
    }

    /// Runs `operation` through the child's middleware with the child's
    /// context for `request`, in the span `telemetry::delegate` records.  An unexpected error leaves the child
    /// masked as the child masks it.
    async fn run<O: Hooked>(
        &self,
        operation: O,
        ctx: &Context,
        request: Incoming<'_>,
        subject: Subject,
    ) -> Result<O::Output, RequestError> {
        let child = self.child.handle();
        let (method, component) = (request.method.clone(), request.component);
        let child_ctx = self.context(ctx, &child, request)?;
        let mask = child_ctx.mask_error_details();
        let name = child_ctx.component().to_owned();
        let outcome = middleware::run(&child, operation, child_ctx);
        let masked = |error| masked_for_parent(error, mask, subject, &name);
        let traced = crate::telemetry::Delegation::new(&method, component, subject);
        traced.run(ctx, outcome, masked).await
    }

    /// Lists through the child's middleware, as a client of the child
    /// would see the list.
    async fn list<O: Hooked>(
        &self,
        operation: O,
        ctx: &Context,
        method: &'static str,
    ) -> Result<O::Output, RequestError> {
        let child = self.child.handle();
        let child_ctx = self.context(ctx, &child, Incoming::method(method))?;
        middleware::run(&child, operation, child_ctx).await
    }
}

impl Mounted {
    /// What the child serves at `uri` for the caller: its own fixed
    /// resource, else its own template, of those its own checks let the
    /// caller see, else its providers', with no middleware at any depth.
    async fn serving(&self, uri: &str, ctx: &Context) -> Result<Option<Listed>, RequestError> {
        let child = self.child.handle();
        let child_ctx = self.context(ctx, &child, Incoming::method("resources/read"))?;
        Ok(crate::resources::serve::served(&child_ctx, &Access::of(&child_ctx), uri).await)
    }
}

impl Provider for Mounted {
    async fn list_tools(&self, ctx: &Context) -> Result<Vec<Tool>, RequestError> {
        let mut listed = self.list(ListTools(None), ctx, "tools/list").await?;
        for tool in &mut listed.tools {
            mark_mounted(ctx, &mut tool.meta);
        }
        Ok(listed.tools)
    }

    /// The child's own tool, when its own checks let the caller see it,
    /// else its providers', with no middleware at any depth, so the lookup
    /// shows no server a list the client never asked for.  The child's
    /// `AuthMiddleware` normally refuses the call itself, with its own
    /// text. A parent transform or header check needs that decision at
    /// lookup because the call may never reach the child.
    async fn get_tool(&self, name: &str, ctx: &Context) -> Result<Option<Tool>, RequestError> {
        let child = self.child.handle();
        let child_ctx = self.context(ctx, &child, Incoming::method("tools/call"))?;
        // A parent transform can replace a handler without ever calling
        // the child. Its lookup must enforce the child's middleware now.
        let check_layers = crate::transforms::checks::collecting();
        #[cfg(feature = "http-server")]
        let check_layers = check_layers || ctx.get::<super::headers::HeaderLookup>().is_some();
        if check_layers {
            let tool = child.served_tool(name, &child_ctx).await?;
            return Ok(tool.map(|tool| tool.definition().clone()));
        }
        Ok(crate::tools::serve::served(&child_ctx, &Access::of(&child_ctx), name).await)
    }

    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let unknown = crate::tools::registry::unknown(&params.name);
        let name = params.name.clone();
        let arguments = params.arguments.clone();
        let request = Incoming::method(Cow::Borrowed("tools/call"))
            .on(&name, arguments.as_ref())
            .answering(params.input_responses.clone(), params.request_state.clone());
        let called = self.run(CallTool(params), &ctx, request, Subject::Tool);
        served(called.await, &unknown)
    }

    /// The task configuration of the tool the child would run for a call
    /// of `name`, found as the child routes the call, so that the child's
    /// tool decides whether the call runs as a task, as in Python, where
    /// the server the client called runs it.
    async fn tool_task_config(&self, name: &str, ctx: &Context) -> Option<TaskConfig> {
        let child = self.child.handle();
        let child_ctx = self
            .context(ctx, &child, Incoming::method("tools/call"))
            .ok()?;
        child
            .find_tool(name, &child_ctx)
            .await
            .map(|tool| tool.task)
    }

    async fn list_resources(&self, ctx: &Context) -> Result<Vec<Resource>, RequestError> {
        let mut listed = self
            .list(ListResources(None), ctx, "resources/list")
            .await?;
        for resource in &mut listed.resources {
            mark_mounted(ctx, &mut resource.meta);
        }
        Ok(listed.resources)
    }

    async fn list_resource_templates(
        &self,
        ctx: &Context,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        let method = "resources/templates/list";
        let mut listed = self.list(ListResourceTemplates(None), ctx, method).await?;
        for template in &mut listed.resource_templates {
            mark_mounted(ctx, &mut template.meta);
        }
        Ok(listed.resource_templates)
    }

    /// The child's fixed resource at `uri`, when that is what the child
    /// serves there for the caller (see [`Mounted::serving`]).
    async fn get_resource(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<Resource>, RequestError> {
        Ok(self.serving(uri, ctx).await?.and_then(Listed::resource))
    }

    /// The child's template that serves `uri`, when that is what the child
    /// serves there for the caller (see [`Mounted::serving`]).
    async fn get_resource_template(
        &self,
        uri: &str,
        ctx: &Context,
    ) -> Result<Option<ResourceTemplate>, RequestError> {
        Ok(self.serving(uri, ctx).await?.and_then(Listed::template))
    }

    /// Reads through the child's middleware.  The server asks only after a
    /// lookup found what serves the URI.
    async fn read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
    ) -> Result<Option<ReadResourceResponse>, RequestError> {
        let unknown = crate::resources::registry::unknown(&params.uri);
        let uri = params.uri.clone();
        let request = Incoming::method("resources/read")
            .on(&uri, None)
            .answering(params.input_responses.clone(), params.request_state.clone());
        let read = self.run(ReadResource(params), &ctx, request, Subject::Resource);
        served(read.await, &unknown)
    }

    async fn list_prompts(&self, ctx: &Context) -> Result<Vec<Prompt>, RequestError> {
        let mut listed = self.list(ListPrompts(None), ctx, "prompts/list").await?;
        for prompt in &mut listed.prompts {
            mark_mounted(ctx, &mut prompt.meta);
        }
        Ok(listed.prompts)
    }

    /// The child's own prompt, when its own checks let the caller see it,
    /// else its providers', with no middleware at any depth, as for a tool.
    async fn get_prompt(&self, name: &str, ctx: &Context) -> Result<Option<Prompt>, RequestError> {
        let child = self.child.handle();
        let child_ctx = self.context(ctx, &child, Incoming::method("prompts/get"))?;
        Ok(crate::prompts::serve::served(&child_ctx, &Access::of(&child_ctx), name).await)
    }

    /// Renders through the child's middleware.  The server asks only after
    /// a lookup found the prompt.
    async fn render_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
    ) -> Result<Option<GetPromptResponse>, RequestError> {
        let unknown = crate::prompts::registry::unknown(&params.name);
        let (name, arguments) = (params.name.clone(), params.arguments.clone());
        let request = Incoming::method("prompts/get")
            .on(&name, arguments.as_ref())
            .answering(params.input_responses.clone(), params.request_state.clone());
        let rendered = self.run(GetPrompt(params), &ctx, request, Subject::Prompt);
        served(rendered.await, &unknown)
    }

    /// Joins the child's lifespan, which starts it unless it already runs.
    async fn start(&self) -> Result<(), StartError> {
        let running = self.child.start().await?;
        *self.running.lock().await = Some(running);
        Ok(())
    }

    /// Leaves the child's lifespan, which stops it unless another holder,
    /// such as the child's own transport, still holds it.
    async fn stop(&self) {
        let running = self.running.lock().await.take();
        futures::future::OptionFuture::from(running.map(Running::stop)).await;
    }
}

/// The child's outcome as a provider's: `None` when the child answered with
/// its own error for a name or URI it does not serve, so the parent asks
/// its next provider.
fn served<T>(
    outcome: Result<T, RequestError>,
    unknown: &ProtocolError,
) -> Result<Option<T>, RequestError> {
    match outcome {
        Ok(output) => Ok(Some(output)),
        Err(error) if error.as_protocol() == Some(unknown) => Ok(None),
        Err(error) => Err(error),
    }
}

/// `error` as it leaves a child that masks error details when `mask` is
/// set: an unexpected error becomes the masked text, which names the
/// component `name` as the child knows it, as Python's does, and is logged
/// here, so that no parent shows what the child hides.  A child that does
/// not mask leaves masking to the parent, which keeps the error's cause for
/// the parent's middleware.
pub(super) fn masked_for_parent(
    error: RequestError,
    mask: bool,
    subject: Subject,
    name: &str,
) -> RequestError {
    if !mask {
        return error;
    }
    match error.into_kind() {
        ErrorKind::Unexpected(_) => {
            tracing::warn!(
                component = name,
                "a mounted server's component failed with an unexpected error"
            );
            RequestError::new(subject.masked(name))
        }
        ErrorKind::Message(message) => RequestError::new(message),
        ErrorKind::Protocol(error) => RequestError::protocol(error),
    }
}
