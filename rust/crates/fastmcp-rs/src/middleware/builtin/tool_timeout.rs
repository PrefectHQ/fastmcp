//! [`ToolTimeoutMiddleware`] and the code it shares with
//! [`Tool::timeout`](crate::tools::Tool::timeout).

use std::{collections::HashMap, time::Duration};

use tracing::Level;

use super::{emit, seconds};
use crate::{
    Context,
    middleware::{Middleware, Next, RequestError},
    protocol::{CallToolRequestParams, CallToolResponse},
};

/// The message of a call that ran past its limit, in Python's words.
pub(crate) fn timed_out_message(tool: &str, limit: Duration) -> String {
    format!(
        "Tool '{tool}' execution timed out after {}s",
        seconds(limit)
    )
}

/// Runs `call`, and gives up with `on_timeout()` at `limit`.  Dropping the
/// future at the deadline cancels it at its next `.await`.
pub(crate) async fn within<T, E>(
    limit: Duration,
    call: impl Future<Output = Result<T, E>>,
    on_timeout: impl FnOnce() -> E,
) -> Result<T, E> {
    match tokio::time::timeout(limit, call).await {
        Ok(outcome) => outcome,
        Err(_) => Err(on_timeout()),
    }
}

/// Ends a tool call that runs past its limit, with a default for every tool
/// and an override for named ones.  The registered tool's own
/// [`Tool::timeout`](crate::tools::Tool::timeout) does the same for one
/// tool, with the same message and the same tool error.
///
/// The call's future is dropped at the deadline, so an async tool stops at
/// its next `.await`, and the client receives a tool error such as "Tool 'x'
/// execution timed out after 5.0s".  Python answers with a JSON-RPC error
/// (-32000) instead; here the answer is a tool error, which
/// [`RetryMiddleware`](super::RetryMiddleware) does not retry by default.
///
/// A `#[tool(blocking)]` function is not stopped: it keeps running on its
/// thread after the answer.  [`Context::is_cancelled`] becomes true at the
/// deadline, so a function that holds its `Context` and checks it between
/// steps can stop itself.  [`RetryMiddleware`](super::RetryMiddleware)
/// never starts another attempt while an earlier one's blocking function
/// is still running.  A call that starts a background task returns at once,
/// so the limit covers only the call, not the task.
#[derive(Debug, Default)]
pub struct ToolTimeoutMiddleware {
    default: Option<Duration>,
    tools: HashMap<String, Option<Duration>>,
}

impl ToolTimeoutMiddleware {
    /// A middleware that limits no tool until given a limit.
    pub fn new() -> Self {
        Self::default()
    }

    /// The limit of every tool not named by [`tool`](Self::tool).
    #[must_use]
    pub fn default_limit(mut self, limit: Duration) -> Self {
        self.default = Some(limit);
        self
    }

    /// The limit of one tool, which replaces the default.
    #[must_use]
    pub fn tool(mut self, name: impl Into<String>, limit: Duration) -> Self {
        self.tools.insert(name.into(), Some(limit));
        self
    }

    /// Lifts the limit of one tool, whatever the default is.
    #[must_use]
    pub fn unlimited(mut self, name: impl Into<String>) -> Self {
        self.tools.insert(name.into(), None);
        self
    }

    fn limit(&self, tool: &str) -> Option<Duration> {
        self.tools.get(tool).copied().unwrap_or(self.default)
    }
}

impl Middleware for ToolTimeoutMiddleware {
    async fn on_call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
        next: Next<CallToolRequestParams, CallToolResponse>,
    ) -> Result<CallToolResponse, RequestError> {
        let name = params.name.to_string();
        let Some(limit) = self.limit(&name) else {
            return next.run(params, ctx).await;
        };
        let (limited, expired) = ctx.with_limit();
        if let Ok(outcome) = tokio::time::timeout(limit, next.run(params, limited)).await {
            return outcome;
        }
        expired.cancel();
        let seconds = seconds(limit);
        emit(
            Level::WARN,
            &format!("Tool '{name}' timed out after {seconds}s"),
        );
        Err(RequestError::new(timed_out_message(&name, limit)))
    }
}
