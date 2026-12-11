//! Tests of the middleware chain through the in-memory client.  They are
//! unit tests, not integration tests, because every request runs through
//! the chain, and coverage counts a function's unit tests on their own.

mod errors;
mod handlers;
mod hooks;
mod lists;
mod lookups;
mod messages;
mod notifications;
mod order;

use std::sync::{Arc, Mutex, PoisonError};

use serde_json::json;

use super::{Message, MessageNext, Middleware, Next, Reply, RequestError};
use crate::{
    Context, FastMCP,
    protocol::{
        CallToolRequestParams, CallToolResponse, CompleteRequestParams, CompleteResult,
        DiscoverResult, GetPromptRequestParams, GetPromptResponse, JsonObject, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
    tools,
};

/// What the hooks of every [`Recorder`] saw, in order.
#[derive(Clone, Default)]
struct Seen(Arc<Mutex<Vec<String>>>);

impl Seen {
    fn push(&self, entry: String) {
        let mut seen = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        seen.push(entry);
    }

    fn take(&self) -> Vec<String> {
        let mut seen = self.0.lock().unwrap_or_else(PoisonError::into_inner);
        std::mem::take(&mut *seen)
    }
}

/// A middleware that implements every hook, records `{name} {hook}` when
/// each runs, and passes the request on.
struct Recorder {
    name: &'static str,
    seen: Seen,
}

impl Recorder {
    fn new(name: &'static str, seen: &Seen) -> Self {
        Self {
            name,
            seen: seen.clone(),
        }
    }

    fn record(&self, hook: &str) {
        self.seen.push(format!("{} {hook}", self.name));
    }
}

impl Middleware for Recorder {
    async fn on_message(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        self.record("message");
        let reply = next.run(message).await;
        self.record("message out");
        reply
    }

    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        self.record("request");
        next.run(message).await
    }

    async fn on_notification(
        &self,
        message: Message,
        next: MessageNext,
    ) -> Result<Reply, RequestError> {
        self.record(&format!("notification {}", message.method()));
        next.run(message).await
    }

    async fn on_discover(
        &self,
        ctx: Context,
        next: Next<(), DiscoverResult>,
    ) -> Result<DiscoverResult, RequestError> {
        self.record("discover");
        next.run((), ctx).await
    }

    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        self.record("call_tool");
        next.run(params, ctx).await
    }

    fn check_resource_access(
        &self,
        _: &ReadResourceRequestParams,
        _: &Context,
    ) -> impl Future<Output = Result<(), RequestError>> + Send {
        self.record("check_resource_access");
        std::future::ready(Ok(()))
    }

    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        self.record("read_resource");
        next.run(params, ctx).await
    }

    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        self.record("get_prompt");
        next.run(params, ctx).await
    }

    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        self.record("list_tools");
        next.run((), ctx).await
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Result<Vec<Resource>, RequestError> {
        self.record("list_resources");
        next.run((), ctx).await
    }

    async fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        self.record("list_resource_templates");
        next.run((), ctx).await
    }

    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> Result<Vec<Prompt>, RequestError> {
        self.record("list_prompts");
        next.run((), ctx).await
    }

    async fn on_complete(
        &self,
        params: CompleteRequestParams,
        ctx: Context,
        next: Next<CompleteRequestParams, CompleteResult>,
    ) -> Result<CompleteResult, RequestError> {
        self.record("complete");
        next.run(params, ctx).await
    }
}

/// Hides every tool from lists.
struct HidesAll;

impl Middleware for HidesAll {
    fn on_list_tools(
        &self,
        _: Context,
        _: Next<(), Vec<Tool>>,
    ) -> impl Future<Output = Result<Vec<Tool>, RequestError>> + Send {
        std::future::ready(Ok(Vec::new()))
    }
}

/// A middleware that implements no hook, so every hook is the trait's
/// default.
struct Defaults;

impl Middleware for Defaults {}

/// A tool that returns its arguments as structured content.
fn echo() -> tools::Tool {
    tools::Tool::new("echo", |_: Context, arguments: JsonObject| async move {
        tools::Json(arguments)
    })
}

/// A server with the echo tool and `middleware`.
fn server(middleware: impl Middleware) -> FastMCP {
    FastMCP::new("s").tool(echo()).middleware(middleware)
}

/// The arguments of a call, as the echo tool returns them.
fn echoed(response: &crate::protocol::CallToolResult) -> serde_json::Value {
    response.structured_content.clone().unwrap_or(json!(null))
}
