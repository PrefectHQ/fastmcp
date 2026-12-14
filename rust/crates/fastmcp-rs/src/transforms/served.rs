//! [`Served`]: a component as a transform finds it, with the handler that
//! answers a request for it.

use std::{borrow::Cow, sync::Arc};

use futures::{FutureExt, future::BoxFuture};

use super::chain::{DynTransform, Found, Items, Next};
use crate::{
    Context,
    auth::{AuthChecks, Component},
    middleware::RequestError,
    protocol::{
        self, CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse,
        ReadResourceRequestParams, ReadResourceResponse,
    },
};

mod sealed {
    pub trait Sealed {}
}

/// A kind of component that a [`Transform`](super::Transform) changes:
/// [`ToolKind`], [`ResourceKind`], [`TemplateKind`], or [`PromptKind`].
/// It names the component's definition, the parameters of the request that
/// reaches it, and the response.  This crate implements it for those four
/// types only.
pub trait Kind: sealed::Sealed + Send + Sync + Sized + 'static {
    /// The component as clients list it, such as [`protocol::Tool`].
    type Definition: Clone + serde::Serialize + Send + Sync + 'static;
    /// The parameters of a request for the component, such as
    /// [`CallToolRequestParams`].
    type Params: Send + 'static;
    /// The response to that request, such as [`CallToolResponse`].
    type Response: Send + 'static;

    /// The word that starts the component's key, such as `tool`.
    const PREFIX: &'static str;

    /// The definition's name, URI, or URI template, which names it in a
    /// list.
    fn identity(definition: &Self::Definition) -> &str;

    /// Makes `params` ask for the component named or at `target`.
    #[doc(hidden)]
    fn retarget(params: &mut Self::Params, target: &str);

    /// The definition as auth checks see it.
    #[doc(hidden)]
    fn component(definition: &Self::Definition) -> Component<'_>;

    /// `transform`'s list of this kind.
    #[doc(hidden)]
    fn list<'a>(
        transform: &'a dyn DynTransform,
        items: Vec<Served<Self>>,
        ctx: &'a Context,
    ) -> Items<'a, Self>;

    /// `transform`'s lookup of this kind.
    #[doc(hidden)]
    fn get<'a>(
        transform: &'a dyn DynTransform,
        target: &'a str,
        ctx: &'a Context,
        next: Next<'a, Self>,
    ) -> Found<'a, Self>;
}

macro_rules! dispatched {
    ($list:ident, $get:ident) => {
        fn list<'a>(
            transform: &'a dyn DynTransform,
            items: Vec<Served<Self>>,
            ctx: &'a Context,
        ) -> Items<'a, Self> {
            transform.$list(items, ctx)
        }

        fn get<'a>(
            transform: &'a dyn DynTransform,
            target: &'a str,
            ctx: &'a Context,
            next: Next<'a, Self>,
        ) -> Found<'a, Self> {
            transform.$get(target, ctx, next)
        }
    };
}

/// Tools: a [`protocol::Tool`], called with [`CallToolRequestParams`].
#[derive(Debug)]
pub enum ToolKind {}

/// Fixed resources: a [`protocol::Resource`], read with
/// [`ReadResourceRequestParams`].
#[derive(Debug)]
pub enum ResourceKind {}

/// Resource templates: a [`protocol::ResourceTemplate`], read with
/// [`ReadResourceRequestParams`] at a URI the template matches.
#[derive(Debug)]
pub enum TemplateKind {}

/// Prompts: a [`protocol::Prompt`], rendered with
/// [`GetPromptRequestParams`].
#[derive(Debug)]
pub enum PromptKind {}

impl sealed::Sealed for ToolKind {}
impl sealed::Sealed for ResourceKind {}
impl sealed::Sealed for TemplateKind {}
impl sealed::Sealed for PromptKind {}

impl Kind for ToolKind {
    dispatched!(list_tools, get_tool);

    type Definition = protocol::Tool;
    type Params = CallToolRequestParams;
    type Response = CallToolResponse;
    const PREFIX: &'static str = "tool";

    fn identity(definition: &protocol::Tool) -> &str {
        &definition.name
    }

    fn retarget(params: &mut CallToolRequestParams, target: &str) {
        if params.name != target {
            params.name = Cow::Owned(target.to_owned());
        }
    }

    fn component(definition: &protocol::Tool) -> Component<'_> {
        Component::Tool(definition)
    }
}

impl Kind for ResourceKind {
    dispatched!(list_resources, get_resource);

    type Definition = protocol::Resource;
    type Params = ReadResourceRequestParams;
    type Response = ReadResourceResponse;
    const PREFIX: &'static str = "resource";

    fn identity(definition: &protocol::Resource) -> &str {
        &definition.uri
    }

    fn retarget(params: &mut ReadResourceRequestParams, target: &str) {
        target.clone_into(&mut params.uri);
    }

    fn component(definition: &protocol::Resource) -> Component<'_> {
        Component::Resource(definition)
    }
}

impl Kind for TemplateKind {
    dispatched!(list_resource_templates, get_resource_template);

    type Definition = protocol::ResourceTemplate;
    type Params = ReadResourceRequestParams;
    type Response = ReadResourceResponse;
    const PREFIX: &'static str = "template";

    fn identity(definition: &protocol::ResourceTemplate) -> &str {
        &definition.uri_template
    }

    fn retarget(params: &mut ReadResourceRequestParams, target: &str) {
        target.clone_into(&mut params.uri);
    }

    fn component(definition: &protocol::ResourceTemplate) -> Component<'_> {
        Component::ResourceTemplate(definition)
    }
}

impl Kind for PromptKind {
    dispatched!(list_prompts, get_prompt);

    type Definition = protocol::Prompt;
    type Params = GetPromptRequestParams;
    type Response = GetPromptResponse;
    const PREFIX: &'static str = "prompt";

    fn identity(definition: &protocol::Prompt) -> &str {
        &definition.name
    }

    fn retarget(params: &mut GetPromptRequestParams, target: &str) {
        target.clone_into(&mut params.name);
    }

    fn component(definition: &protocol::Prompt) -> Component<'_> {
        Component::Prompt(definition)
    }
}

/// The handler of a [`Served`] component.
pub(crate) type Handler<K> = Arc<
    dyn Fn(
            <K as Kind>::Params,
            Context,
        ) -> BoxFuture<'static, Result<<K as Kind>::Response, RequestError>>
        + Send
        + Sync,
>;

/// Where a served component comes from, below every transform.
#[derive(Clone, Debug)]
pub(crate) enum Origin {
    /// The server's own registry, or a provider, which serves it as
    /// `below`, the name or URI it has below the server's transforms.
    Below(String),
    /// A transform made it, such as a search transform's `search_tools`.
    Transform(crate::tools::TaskConfig),
}

/// A component as a [`Transform`](super::Transform) finds it: its
/// definition, which a list shows, and the handler that answers a request
/// for it.  It is Python `FastMCP`'s `Tool`, `Resource`,
/// `ResourceTemplate`, or `Prompt` object.
///
/// The handler gets the request as the client sent it, with the name or URI
/// the component was found by: a transform that renames a component
/// changes its definition, and the request reaches the component under its
/// own name.  A component keeps its server's [auth checks](crate::auth)
/// through every transform, and they run again on the definition the
/// transforms leave, so a transform that gives a tool a restricted tag
/// hides it from callers who lack the scope.
pub struct Served<K: Kind> {
    definition: K::Definition,
    handler: Handler<K>,
    pub(super) auth: AuthChecks,
    pub(super) origin: Origin,
}

/// A tool as a transform finds it.
pub type ServedTool = Served<ToolKind>;
/// A fixed resource as a transform finds it.
pub type ServedResource = Served<ResourceKind>;
/// A resource template as a transform finds it.
pub type ServedTemplate = Served<TemplateKind>;
/// A prompt as a transform finds it.
pub type ServedPrompt = Served<PromptKind>;

impl<K: Kind> Clone for Served<K> {
    fn clone(&self) -> Self {
        Self {
            definition: self.definition.clone(),
            handler: Arc::clone(&self.handler),
            auth: self.auth.clone(),
            origin: self.origin.clone(),
        }
    }
}

impl<K: Kind> std::fmt::Debug for Served<K> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Served")
            .field("key", &self.key())
            .field("origin", &self.origin)
            .finish_non_exhaustive()
    }
}

fn unknown(component: Component<'_>, target: &str) -> crate::ProtocolError {
    match component {
        Component::Tool(_) => crate::tools::registry::unknown(target),
        Component::Prompt(_) => crate::prompts::registry::unknown(target),
        _ => crate::resources::registry::unknown(target),
    }
}

impl<K: Kind> Served<K> {
    /// A component of the transform's own, such as a search tool, that
    /// `handler` answers.  It has no auth checks.
    pub fn new<F, Fut>(definition: K::Definition, handler: F) -> Self
    where
        F: Fn(K::Params, Context) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<K::Response, RequestError>> + Send + 'static,
    {
        Self {
            definition,
            handler: Arc::new(move |params, ctx| handler(params, ctx).boxed()),
            auth: AuthChecks::default(),
            origin: Origin::Transform(crate::tools::TaskConfig::forbidden()),
        }
    }

    /// A component the layers below every transform serve as `below`.
    pub(crate) fn below(
        definition: K::Definition,
        auth: AuthChecks,
        below: &str,
        handler: Handler<K>,
    ) -> Self {
        let source = K::component(&definition).listing();
        Self {
            definition,
            handler: Arc::new(move |params, mut ctx| {
                ctx.dispatch.source = Some(source.clone());
                handler(params, ctx)
            }),
            auth,
            origin: Origin::Below(below.to_owned()),
        }
    }

    /// The outermost handler can answer without forwarding. Recheck its
    /// visibility on every invocation, then keep its name for dispatch.
    pub(super) fn checked(self, target: &str) -> Self {
        let served = K::component(&self.definition).listing();
        let target = Arc::<str>::from(target);
        let handler = self.handler;
        Self {
            handler: Arc::new(move |params, mut ctx| {
                let component = served.component();
                if !ctx.server().visibility().allows(component) {
                    let error = unknown(component, &target);
                    return std::future::ready(Err(error.into())).boxed();
                }
                ctx.dispatch.served = Some((served.clone(), target.clone()));
                handler(params, ctx)
            }),
            ..self
        }
    }

    /// The component as a list shows it.
    pub fn definition(&self) -> &K::Definition {
        &self.definition
    }

    /// The definition, to change it in place.  The handler, the checks, and
    /// where the component comes from stay.
    pub fn definition_mut(&mut self) -> &mut K::Definition {
        &mut self.definition
    }

    /// The component with `definition` in place of its own.
    #[must_use]
    pub fn with_definition(mut self, definition: K::Definition) -> Self {
        self.definition = definition;
        self
    }

    /// The component with `handler` answering its requests in place of its
    /// own handler, which `handler` gets as its third argument to call.
    /// The definition, the checks, and where the component comes from
    /// stay.
    #[must_use]
    pub fn wrap<F, Fut>(self, handler: F) -> Self
    where
        F: Fn(K::Params, Context, Self) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<K::Response, RequestError>> + Send + 'static,
    {
        let inner = self.clone();
        Self {
            handler: Arc::new(move |params, ctx| handler(params, ctx, inner.clone()).boxed()),
            ..self
        }
    }

    /// Answers `params` with the component's handler.
    ///
    /// # Errors
    ///
    /// Returns what the handler returns.
    pub fn call(
        &self,
        params: K::Params,
        ctx: Context,
    ) -> impl Future<Output = Result<K::Response, RequestError>> + Send + 'static {
        (self.handler)(params, ctx)
    }

    /// The component's key as the transforms leave it, in Python's form
    /// `{kind}:{name or URI}@{version}`, such as `tool:search@` or
    /// `resource:data://info@2.0`, with the version from
    /// `_meta.fastmcp.version`: what visibility rules judge it by.
    pub fn key(&self) -> String {
        K::component(&self.definition).key()
    }

    /// The name or URI the component has below the server's transforms,
    /// where the server's own registry or a provider serves it, or `None`
    /// for a component a transform made, such as `search_tools`.  An
    /// extension that keys its settings by name finds the setting of a
    /// renamed component by this name.
    pub fn name_before_transforms(&self) -> Option<&str> {
        match &self.origin {
            Origin::Below(below) => Some(below),
            Origin::Transform(_) => None,
        }
    }

    /// The component's handler with each request it gets retargeted at
    /// `target`, the name or URI the layer below found it by.
    pub(crate) fn called_as(self, target: &str) -> Self {
        let handler = self.handler;
        let target = target.to_owned();
        Self {
            handler: Arc::new(move |mut params, ctx| {
                K::retarget(&mut params, &target);
                handler(params, ctx)
            }),
            ..self
        }
    }

    /// Whether the component's own checks let `access`'s caller use it, as
    /// the transforms leave it.
    pub(crate) fn allowed(&self, access: &crate::auth::Access) -> bool {
        access.allows(&self.auth, K::component(&self.definition))
    }
}

impl From<crate::tools::Tool> for ServedTool {
    /// A tool of the transform's own, built with [`Tool::new`] or a
    /// `#[tool]` function, with its auth checks.
    ///
    /// [`Tool::new`]: crate::tools::Tool::new
    fn from(tool: crate::tools::Tool) -> Self {
        let definition = tool.definition().clone();
        let task = tool.task_config();
        let auth = tool.auth.clone();
        let handler: Handler<ToolKind> = Arc::new(move |params, ctx| {
            crate::tools::serve::run(tool.clone(), params, ctx).boxed()
        });
        Self {
            definition,
            handler,
            auth,
            origin: Origin::Transform(task),
        }
    }
}
