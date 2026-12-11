//! Answering `tools/list` and `tools/call`.

use std::borrow::Cow;

use crate::{
    Context, ProtocolError, ServerHandle,
    context::Incoming,
    elicitation::drive,
    extension::ToolCallNext,
    middleware::{InjectedCall, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse, ListToolsResult, PaginatedRequestParams},
    server::{
        Options,
        dispatch::Operation,
        pagination::{page, paged},
    },
};

/// A `tools/list` request.
pub(crate) struct ListTools(pub(crate) Option<PaginatedRequestParams>);

impl Operation for ListTools {
    type Output = ListToolsResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("tools/list")
    }

    fn cursor(&self) -> Option<String> {
        self.0.as_ref().and_then(|request| request.cursor.clone())
    }

    fn page(
        output: ListToolsResult,
        cursor: Option<&str>,
        options: &Options,
    ) -> Result<ListToolsResult, ProtocolError> {
        paged!(
            ListToolsResult,
            page(output.tools, |tool| &tool.name, cursor, options)
        )
    }

    fn answer(
        self,
        ctx: Context,
    ) -> impl Future<Output = Result<ListToolsResult, RequestError>> + Send {
        let tools = ctx.server().read().tools.list();
        std::future::ready(Ok(ListToolsResult::with_all_items(tools)))
    }
}

/// A `tools/call` request.
pub(crate) struct CallTool(pub(crate) CallToolRequestParams);

impl Operation for CallTool {
    type Output = CallToolResponse;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("tools/call").on(&self.0.name, self.0.arguments.as_ref())
    }

    /// Runs the extensions' interceptors, the first registered outermost,
    /// and then the tool.
    async fn answer(self, ctx: Context) -> Result<CallToolResponse, RequestError> {
        let next = ToolCallNext::first(&ctx.server().extensions());
        next.run(self.0, ctx).await
    }
}

impl ServerHandle {
    /// Runs a tool the way a `tools/call` ends: looks `params.name` up in
    /// the live registry and runs the tool's handler with `params`'s
    /// arguments, ending the round with an input-required result when the
    /// handler asks for input.  No middleware or interceptor runs.
    ///
    /// `ctx` becomes the context of this call, with its arguments and input
    /// answers from `params`.  A background task runs each round of a tool
    /// through here with a [detached](Context::detached) context.
    ///
    /// # Errors
    ///
    /// Returns the tool's failure as the tool returned it, before the
    /// server turns it into a result with `isError: true`; an
    /// invalid-params error (-32602) for a tool the server does not have;
    /// and the call's own protocol errors, such as a `requestState` that
    /// does not open.
    pub async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<CallToolResponse, RequestError> {
        let injected = ctx
            .get::<InjectedCall>()
            .filter(|call| call.0.name() == params.name);
        let tool = match injected {
            Some(call) => Some(call.0),
            None => self.read().tools.get(&params.name).cloned(),
        };
        let tool = tool.ok_or_else(|| unknown(&params.name))?;
        let arguments = params.arguments.unwrap_or_default();
        let request = Incoming::method(Cow::Borrowed("tools/call"))
            .on(&params.name, Some(&arguments))
            .answering(params.input_responses, params.request_state);
        let ctx = ctx.for_call(request);
        drive(&ctx, |ctx| tool.call(&ctx, arguments.clone())).await
    }
}

fn unknown(name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown tool: {name}"))
}
