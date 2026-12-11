//! Which hook each request method runs, and how each settles its outcome.

use std::sync::Arc;

use futures::FutureExt;
use serde::{Serialize, Serializer};

use super::{
    Answer, DynMiddleware, Next, RequestError, Subject,
    chain::{Hooked, Rest},
};
use crate::{
    Context, ProtocolError,
    completion::serve::Complete,
    prompts::serve::{GetPrompt, ListPrompts},
    protocol::{
        CallToolResponse, ListPromptsResult, ListResourceTemplatesResult, ListResourcesResult,
        ListToolsResult,
    },
    resources::serve::{ListResourceTemplates, ListResources, ReadResource},
    server::{discover::Discover, dispatch::ExtensionRequest},
    tools::serve::{CallTool, ListTools},
};

/// The `next` of a hook whose request goes on as the same operation.
fn next<O: Hooked>(rest: Rest<O>) -> Next<O::Params, O::Output> {
    Next::new(move |params, ctx| rest.run(params, ctx))
}

impl Hooked for CallTool {
    type Params = crate::protocol::CallToolRequestParams;
    const SUBJECT: Subject = Subject::Tool;

    fn into_params(self) -> Self::Params {
        self.0
    }

    fn from_params(params: Self::Params) -> Self {
        Self(params)
    }

    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        params: Self::Params,
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, CallToolResponse> {
        let middleware = Arc::clone(middleware);
        async move { middleware.on_call_tool(params, ctx, next(rest)).await }.boxed()
    }

    /// A tool's failure is a result with `isError: true`, as the protocol
    /// asks, unless it is a JSON-RPC error.
    fn settle(
        outcome: Result<CallToolResponse, RequestError>,
        mask: bool,
        name: &str,
    ) -> Result<CallToolResponse, ProtocolError> {
        outcome.or_else(|error| error.tool_response(mask, name))
    }
}

impl Hooked for ReadResource {
    type Params = crate::protocol::ReadResourceRequestParams;
    const SUBJECT: Subject = Subject::Resource;

    fn into_params(self) -> Self::Params {
        self.0
    }

    fn from_params(params: Self::Params) -> Self {
        Self(params)
    }

    /// Asks the middleware's access check first, as Python's default
    /// `on_read_resource` does.  A refusal skips the hook and the rest of
    /// the chain.
    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        params: Self::Params,
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, Self::Output> {
        let middleware = Arc::clone(middleware);
        async move {
            middleware.check_resource_access(&params, &ctx).await?;
            middleware.on_read_resource(params, ctx, next(rest)).await
        }
        .boxed()
    }
}

impl Hooked for GetPrompt {
    type Params = crate::protocol::GetPromptRequestParams;
    const SUBJECT: Subject = Subject::Prompt;

    fn into_params(self) -> Self::Params {
        self.0
    }

    fn from_params(params: Self::Params) -> Self {
        Self(params)
    }

    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        params: Self::Params,
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, Self::Output> {
        let middleware = Arc::clone(middleware);
        async move { middleware.on_get_prompt(params, ctx, next(rest)).await }.boxed()
    }
}

impl Hooked for Complete {
    type Params = crate::protocol::CompleteRequestParams;

    fn into_params(self) -> Self::Params {
        self.0
    }

    fn from_params(params: Self::Params) -> Self {
        Self(params)
    }

    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        params: Self::Params,
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, Self::Output> {
        let middleware = Arc::clone(middleware);
        async move { middleware.on_complete(params, ctx, next(rest)).await }.boxed()
    }
}

impl Hooked for Discover {
    type Params = ();

    fn into_params(self) {}

    fn from_params((): ()) -> Self {
        Self
    }

    fn hook(
        middleware: &Arc<dyn DynMiddleware>,
        (): (),
        ctx: Context,
        rest: Rest<Self>,
    ) -> Answer<'static, Self::Output> {
        let middleware = Arc::clone(middleware);
        async move { middleware.on_discover(ctx, next(rest)).await }.boxed()
    }
}

/// Implements [`Hooked`] for a list operation: the hook sees and returns
/// every item, and the cursor is left out, because the server pages the
/// list after the chain.
macro_rules! list {
    ($operation:ident, $result:ident, $items:ident, $hook:ident) => {
        impl Hooked for $operation {
            type Params = ();

            fn into_params(self) {}

            fn from_params((): ()) -> Self {
                Self(None)
            }

            fn hook(
                middleware: &Arc<dyn DynMiddleware>,
                (): (),
                ctx: Context,
                rest: Rest<Self>,
            ) -> Answer<'static, $result> {
                let middleware = Arc::clone(middleware);
                let next = Next::new(move |(), ctx| {
                    let list = rest.run((), ctx);
                    list.map(|list| list.map(|list| list.$items)).boxed()
                });
                let items = async move { middleware.$hook(ctx, next).await };
                items
                    .map(|items| items.map($result::with_all_items))
                    .boxed()
            }
        }
    };
}

list!(ListTools, ListToolsResult, tools, on_list_tools);
list!(
    ListResources,
    ListResourcesResult,
    resources,
    on_list_resources
);
list!(
    ListResourceTemplates,
    ListResourceTemplatesResult,
    resource_templates,
    on_list_resource_templates
);
list!(ListPrompts, ListPromptsResult, prompts, on_list_prompts);

/// An extension's method has no hook of its own; the generic hooks see its
/// parameters.
impl Hooked for ExtensionRequest {
    type Params = Self;

    fn into_params(self) -> Self {
        self
    }

    fn from_params(params: Self) -> Self {
        params
    }
}

impl Serialize for ExtensionRequest {
    fn serialize<S: Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.params.serialize(serializer)
    }
}
