//! Calls on the server's own components, made from inside a request.

use crate::{
    Context,
    middleware::{self, Hooked, RequestError},
    prompts::serve::{GetPrompt, ListPrompts},
    protocol::{
        self, GetPromptRequestParams, GetPromptResponse, JsonObject, ReadResourceRequestParams,
        ReadResourceResponse,
    },
    resources::serve::{ListResourceTemplates, ListResources, ReadResource},
    tools::serve::ListTools,
};

/// How many in-process calls may nest, such as a resource that reads
/// another that reads another.  A resource that reads itself fails at this
/// depth with an error, where it would otherwise grow the stack until the
/// process aborts.
pub(super) const MAX_DEPTH: usize = 32;

impl Context {
    /// Every tool the server lists, as a client's `tools/list` would see
    /// them: the server's own, after every middleware has had its say, in
    /// one list with no paging.  It is Python `FastMCP`'s `list_tools`
    /// for a handler or middleware that has to know what the server
    /// offers.  [`ServerHandle::get_tool`](crate::ServerHandle::get_tool)
    /// answers one name without running middleware.
    ///
    /// The call runs through the middleware like a request from a client,
    /// so a middleware that calls it from `on_list_tools` calls itself
    /// until the nesting limit, 32 calls deep, ends it with an error.
    ///
    /// # Errors
    ///
    /// Returns what a middleware returned, and an error once the server
    /// has shut down or the calls nest too deeply.
    pub async fn list_tools(&self) -> Result<Vec<protocol::Tool>, RequestError> {
        let called = self.call_masked(ListTools(None), || "Error listing tools".to_owned());
        Ok(called.await?.tools)
    }

    /// Every fixed resource the server lists, as [`Context::list_tools`]
    /// lists tools.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::list_tools`].
    pub async fn list_resources(&self) -> Result<Vec<protocol::Resource>, RequestError> {
        let called = self.call_masked(ListResources(None), || "Error listing resources".to_owned());
        Ok(called.await?.resources)
    }

    /// Every resource template the server lists, as [`Context::list_tools`]
    /// lists tools.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::list_tools`].
    pub async fn list_resource_templates(
        &self,
    ) -> Result<Vec<protocol::ResourceTemplate>, RequestError> {
        let called = self.call_masked(ListResourceTemplates(None), || {
            "Error listing resource templates".to_owned()
        });
        Ok(called.await?.resource_templates)
    }

    /// Every prompt the server lists, as [`Context::list_tools`] lists
    /// tools.
    ///
    /// # Errors
    ///
    /// The errors of [`Context::list_tools`].
    pub async fn list_prompts(&self) -> Result<Vec<protocol::Prompt>, RequestError> {
        let called = self.call_masked(ListPrompts(None), || "Error listing prompts".to_owned());
        Ok(called.await?.prompts)
    }

    /// Reads the resource at `uri` from this server, as a client's
    /// `resources/read` would: through the middleware, to the server's
    /// resources, templates, and skills.  It is Python `FastMCP`'s
    /// `ctx.read_resource`; use it to build one resource from another.
    ///
    /// The call keeps this request's caller, so a resource that answers by
    /// token sees the same token.  Calls nest at most 32 deep.
    ///
    /// # Errors
    ///
    /// Returns the error of an unknown URI, of the resource, or of a
    /// middleware.  When the server hides the text of unexpected errors
    /// ([`FastMCP::mask_error_details`](crate::FastMCP::mask_error_details)),
    /// an unexpected error comes back as `Error reading resource '<uri>'`,
    /// as Python `FastMCP` raises it, and is logged; a protocol error or an
    /// error built with a message passes as it is.  Returns an error for
    /// a resource that asks the client for input, because there is no client
    /// to ask on this call, and once the server has shut down, even from a
    /// [detached](Context::detached) context.
    pub async fn read_resource(
        &self,
        uri: impl Into<String>,
    ) -> Result<protocol::ReadResourceResult, RequestError> {
        let uri = uri.into();
        let params = ReadResourceRequestParams::new(uri.clone());
        let masked = || format!("Error reading resource '{uri}'");
        match self.call_masked(ReadResource(params), masked).await? {
            ReadResourceResponse::Complete(result) => Ok(result),
            _ => Err(needs_input("resources/read", &uri)),
        }
    }

    /// Renders the prompt `name` with `arguments` from this server, as a
    /// client's `prompts/get` would, through the middleware.  It is Python
    /// `FastMCP`'s `ctx.get_prompt`, and returns the errors of
    /// [`Context::read_resource`].
    ///
    /// # Errors
    ///
    /// See [`Context::read_resource`].
    pub async fn get_prompt(
        &self,
        name: impl Into<String>,
        arguments: Option<JsonObject>,
    ) -> Result<protocol::GetPromptResult, RequestError> {
        let name = name.into();
        let mut params = GetPromptRequestParams::new(name.clone());
        params.arguments = arguments;
        let masked = || format!("Error rendering prompt '{name}'");
        match self.call_masked(GetPrompt(params), masked).await? {
            GetPromptResponse::Complete(result) => Ok(result),
            _ => Err(needs_input("prompts/get", &name)),
        }
    }

    /// [`Context::call`], with an unexpected error replaced by `masked`
    /// when the server hides the text of unexpected errors, as Python
    /// `FastMCP` does for `read_resource` and `render_prompt`.  An error
    /// that carries its own message, or a protocol error, passes as it is.
    async fn call_masked<O: Hooked>(
        &self,
        operation: O,
        masked: impl FnOnce() -> String,
    ) -> Result<O::Output, RequestError> {
        let error = match self.call(operation).await {
            Err(error) if error.cause().is_some() && self.mask_error_details() => error,
            outcome => return outcome,
        };
        tracing::warn!(%error, "an in-process call failed with an unexpected error");
        Err(RequestError::new(masked()))
    }

    /// Runs `operation` through this server's middleware as a nested
    /// request of this one.
    pub(crate) async fn call<O: Hooked>(&self, operation: O) -> Result<O::Output, RequestError> {
        let inner = &self.inner;
        if inner.shutdown.is_cancelled() {
            return Err(RequestError::new("the server has shut down"));
        }
        if inner.depth >= MAX_DEPTH {
            return Err(RequestError::new(format!(
                "in-process calls nest too deeply (more than {MAX_DEPTH}), so a component probably calls itself"
            )));
        }
        let nested = self.for_nested_call(operation.incoming(), inner.depth + 1);
        inner
            .server
            .in_process(async {
                let scope = crate::sessions::Scope::nested(&inner.server, &nested).await?;
                // Boxing a future keeps its state off the stack, but each poll still
                // walks the whole chain of nested handlers. Leave room for another
                // dispatch on each poll, preserving task-local scopes and cancellation.
                let mut request =
                    std::pin::pin!(scope.run(middleware::run(&inner.server, operation, nested)));
                std::future::poll_fn(|cx| {
                    stacker::maybe_grow(256 * 1024, 2 * 1024 * 1024, || request.as_mut().poll(cx))
                })
                .await
            })
            .await
    }
}

/// The error for a component that asks the client for input when the
/// caller is the server itself.
fn needs_input(method: &str, name: &str) -> RequestError {
    RequestError::new(format!(
        "{method} '{name}' asks the client for input, which an in-process call cannot answer"
    ))
}
