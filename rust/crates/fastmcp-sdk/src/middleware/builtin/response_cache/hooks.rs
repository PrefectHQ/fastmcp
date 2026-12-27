//! Only completed, successful responses have a cache representation.

use super::{CacheMethod, ResponseCachingMiddleware};
use crate::{
    Context,
    middleware::{Middleware, Next, RequestError},
    protocol::{
        CallToolRequestParams, CallToolResponse, GetPromptRequestParams, GetPromptResponse, Prompt,
        ReadResourceRequestParams, ReadResourceResponse, Resource, Tool,
    },
};
use serde::{Serialize, de::DeserializeOwned};
use std::sync::atomic::Ordering;

impl ResponseCachingMiddleware {
    async fn through<P, R, T>(
        &self,
        method: CacheMethod,
        params: P,
        ctx: Context,
        next: Next<P, R>,
        complete: fn(&R) -> Option<&T>,
    ) -> Result<R, RequestError>
    where
        P: Serialize + Send + 'static,
        T: Serialize + DeserializeOwned,
        R: From<T> + Send + 'static,
    {
        let ttl = self.ttl[method as usize];
        if ttl.is_zero() || self.max_entries == 0 {
            return next.run(params, ctx).await;
        }
        let revision = self.revision(&ctx);
        let Some(key) = revision.and_then(|rev| self.key(rev, method, &ctx, &params)) else {
            return next.run(params, ctx).await;
        };
        let counts = &self.counters[method as usize];
        if let Some(hit) = self.get::<T>(&key).await
            && self.revision(&ctx) == revision
        {
            counts.hits.fetch_add(1, Ordering::Relaxed);
            return Ok(hit.into());
        }
        counts.misses.fetch_add(1, Ordering::Relaxed);
        let result = next.run(params, ctx.clone()).await?;
        if self.revision(&ctx) == revision
            && let Some(value) = complete(&result)
            && let Ok(json) = serde_json::to_string(value)
            && json.len() <= self.max_size
            && self.put(key, json, ttl.into()).await.is_ok()
        {
            counts.puts.fetch_add(1, Ordering::Relaxed);
        }
        Ok(result)
    }
}

impl Middleware for ResponseCachingMiddleware {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let name = params.name.as_ref();
        if params.input_responses.is_some()
            || params.request_state.is_some()
            || self.excluded.contains(name)
            || self
                .included
                .as_ref()
                .is_some_and(|names| !names.contains(name))
        {
            return next.run(params, ctx).await;
        }
        self.through(
            CacheMethod::CallTool,
            params,
            ctx,
            next,
            |answer| match answer {
                CallToolResponse::Complete(result) if result.is_error != Some(true) => Some(result),
                _ => None,
            },
        )
        .await
    }

    async fn on_read_resource(
        &self,
        params: ReadResourceRequestParams,
        ctx: Context,
        next: Next<ReadResourceRequestParams, ReadResourceResponse>,
    ) -> Result<ReadResourceResponse, RequestError> {
        if params.input_responses.is_some()
            || params.request_state.is_some()
            || (self.live)(&params.uri)
        {
            return next.run(params, ctx).await;
        }
        self.through(
            CacheMethod::ReadResource,
            params,
            ctx,
            next,
            |answer| match answer {
                ReadResourceResponse::Complete(result) => Some(result),
                _ => None,
            },
        )
        .await
    }

    async fn on_get_prompt(
        &self,
        params: GetPromptRequestParams,
        ctx: Context,
        next: Next<GetPromptRequestParams, GetPromptResponse>,
    ) -> Result<GetPromptResponse, RequestError> {
        if params.input_responses.is_some() || params.request_state.is_some() {
            return next.run(params, ctx).await;
        }
        self.through(
            CacheMethod::GetPrompt,
            params,
            ctx,
            next,
            |answer| match answer {
                GetPromptResponse::Complete(result) => Some(result),
                _ => None,
            },
        )
        .await
    }

    async fn on_list_tools(
        &self,
        ctx: Context,
        next: Next<(), Vec<Tool>>,
    ) -> Result<Vec<Tool>, RequestError> {
        self.through(CacheMethod::ListTools, (), ctx, next, |items| Some(items))
            .await
    }

    async fn on_list_resources(
        &self,
        ctx: Context,
        next: Next<(), Vec<Resource>>,
    ) -> Result<Vec<Resource>, RequestError> {
        self.through(CacheMethod::ListResources, (), ctx, next, |items| {
            Some(items)
        })
        .await
    }

    async fn on_list_prompts(
        &self,
        ctx: Context,
        next: Next<(), Vec<Prompt>>,
    ) -> Result<Vec<Prompt>, RequestError> {
        self.through(CacheMethod::ListPrompts, (), ctx, next, |items| Some(items))
            .await
    }
}
