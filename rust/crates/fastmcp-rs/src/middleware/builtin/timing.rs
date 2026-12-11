//! [`TimingMiddleware`] and [`DetailedTimingMiddleware`].

use std::time::Instant;

use tracing::Level;

use super::{emit, loggable};
use crate::{
    Context,
    middleware::{Message, MessageNext, Middleware, Next, Reply, RequestError},
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, ResourceTemplate, Tool,
    },
};

/// What the two timing middleware share.
#[derive(Clone, Copy, Debug)]
struct Stopwatch {
    level: Level,
    error_details: bool,
}

impl Stopwatch {
    /// Runs `operation` and logs `"<label> completed in 1.23ms"`, or
    /// `"<label> failed after 1.23ms: <error>"`.
    async fn time<T>(
        self,
        ctx: Option<&Context>,
        label: &str,
        operation: impl Future<Output = Result<T, RequestError>>,
    ) -> Result<T, RequestError> {
        let began = Instant::now();
        let outcome = operation.await;
        let ms = began.elapsed().as_secs_f64() * 1000.0;
        match &outcome {
            Ok(_) => emit(self.level, &format!("{label} completed in {ms:.2}ms")),
            Err(error) => {
                let text = loggable(ctx, error, self.error_details);
                emit(
                    self.level,
                    &format!("{label} failed after {ms:.2}ms: {text}"),
                );
            }
        }
        outcome
    }
}

macro_rules! timing_options {
    ($name:ident) => {
        impl $name {
            /// A middleware that logs at `INFO`.
            pub fn new() -> Self {
                Self(Stopwatch {
                    level: Level::INFO,
                    error_details: false,
                })
            }

            /// The level of every message.  The default is `INFO`.
            #[must_use]
            pub fn level(mut self, level: Level) -> Self {
                self.0.level = level;
                self
            }

            /// Writes the full text of a failure even when the server masks
            /// error details.
            #[must_use]
            pub fn error_details(mut self, details: bool) -> Self {
                self.0.error_details = details;
                self
            }
        }

        impl Default for $name {
            fn default() -> Self {
                Self::new()
            }
        }
    };
}

/// Logs how long each request takes, as `Request tools/call completed in
/// 1.23ms` or `Request tools/call failed after 1.23ms: ...`.  Notifications
/// are not timed.  It is Python `FastMCP`'s `TimingMiddleware`.
#[derive(Clone, Copy, Debug)]
pub struct TimingMiddleware(Stopwatch);

timing_options!(TimingMiddleware);

impl Middleware for TimingMiddleware {
    async fn on_request(&self, message: Message, next: MessageNext) -> Result<Reply, RequestError> {
        let label = format!("Request {}", message.method());
        let ctx = message.context().cloned();
        self.0.time(ctx.as_ref(), &label, next.run(message)).await
    }
}

/// Logs how long each tool call, resource read, prompt get, and list takes,
/// named for what it ran: `Tool 'add' completed in 1.23ms`, `Resource
/// 'file:///a' failed after 1.23ms: ...`, `List tools completed in 1.23ms`.
/// It is Python `FastMCP`'s `DetailedTimingMiddleware`.
#[derive(Clone, Copy, Debug)]
pub struct DetailedTimingMiddleware(Stopwatch);

timing_options!(DetailedTimingMiddleware);

impl Middleware for DetailedTimingMiddleware {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let label = format!("Tool '{}'", params.name);
        self.0
            .time(Some(&ctx), &label, next.run(params, ctx.clone()))
            .await
    }

    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        let label = format!("Resource '{}'", params.uri);
        self.0
            .time(Some(&ctx), &label, next.run(params, ctx.clone()))
            .await
    }

    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        let label = format!("Prompt '{}'", params.name);
        self.0
            .time(Some(&ctx), &label, next.run(params, ctx.clone()))
            .await
    }

    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        self.0
            .time(Some(&ctx), "List tools", next.run((), ctx.clone()))
            .await
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Result<Vec<Resource>, RequestError> {
        self.0
            .time(Some(&ctx), "List resources", next.run((), ctx.clone()))
            .await
    }

    async fn on_list_resource_templates(
        &self,
        ctx: Context,
        next: Next<(), Vec<ResourceTemplate>>,
    ) -> Result<Vec<ResourceTemplate>, RequestError> {
        self.0
            .time(
                Some(&ctx),
                "List resource templates",
                next.run((), ctx.clone()),
            )
            .await
    }

    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> Result<Vec<Prompt>, RequestError> {
        self.0
            .time(Some(&ctx), "List prompts", next.run((), ctx.clone()))
            .await
    }
}
