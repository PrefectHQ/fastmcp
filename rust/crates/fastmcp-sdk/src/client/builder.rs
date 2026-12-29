//! Building a [`Client`]: callbacks for what the server sends, timeouts,
//! and, for a URL target, the HTTP settings.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates logging and sampling, which fastmcp still offers"
)]

use std::{process::Stdio, sync::Arc, time::Duration};

use futures::FutureExt;
use rmcp::{
    ErrorData,
    model::{
        CreateMessageRequestParams, CreateMessageResult, ElicitRequestParams, ElicitResult,
        LoggingMessageNotificationParam, ProgressNotificationParam,
        ResourceUpdatedNotificationParam,
    },
};

use super::{
    Client, ClientError, ConnectOptions, ConnectTarget, connect_within,
    extension::ClientExtension,
    handlers::{Handlers, Sampling},
};
use crate::ProtocolError;

/// Builds a [`Client`] with callbacks for what the server sends it, and
/// with its timeouts.
///
/// rmcp runs the callbacks of a connection concurrently: a server that sends
/// several input requests in one result, or calls that run in parallel,
/// make the client call a handler from several tasks at once.  A handler
/// that asks a single user must serialize itself.
#[derive(Debug, Default)]
pub struct ClientBuilder {
    pub(crate) handlers: Handlers,
    pub(super) stderr: Option<Stdio>,
    pub(super) timeout: Option<Duration>,
    pub(super) init_timeout: Option<Duration>,
    #[cfg(feature = "http-client")]
    pub(crate) http: super::http::HttpOptions,
}

impl ClientBuilder {
    /// Answers the server's form elicitation requests with `handler`, which
    /// asks a person for the fields of the request's schema.  A client with
    /// this handler declares `elicitation.form`.  A form request that
    /// arrives at a client without this handler is declined.
    #[must_use]
    pub fn on_elicitation<F, Fut>(mut self, handler: F) -> Self
    where
        F: Fn(ElicitRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = ElicitResult> + Send + 'static,
    {
        self.handlers.elicitation = Some(Arc::new(move |request| handler(request).boxed()));
        self
    }

    /// Answers the server's URL elicitation requests with `handler`, which
    /// opens the URL of the request, an
    /// [`ElicitRequestParams::UrlElicitationParams`], for a person and
    /// returns whether they agreed.  A client with this handler declares
    /// `elicitation.url`; a server that sends URL requests only to clients
    /// that declared it sends none to one without.  A URL request that
    /// arrives at a client without this handler is declined.
    #[must_use]
    pub fn on_url_elicitation<F, Fut>(mut self, handler: F) -> Self
    where
        F: Fn(ElicitRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = ElicitResult> + Send + 'static,
    {
        self.handlers.url_elicitation = Some(Arc::new(move |request| handler(request).boxed()));
        self
    }

    /// Answers the server's sampling requests, including those in the input
    /// requests of a tool call, with `handler`, which asks a model for a
    /// completion.  Only a client with this handler or
    /// [`on_sampling_with_tools`](Self::on_sampling_with_tools) declares the
    /// sampling capability, and the last one given is used.  A handler that
    /// returns a [`ProtocolError`] fails the call that needed the sampling
    /// with that error.  The server is not told: it sent its request as
    /// part of a result, and the client has no reply to put it in.
    ///
    /// The client declares no support for tools in sampling requests, so
    /// the requests this handler gets have none.
    #[must_use]
    pub fn on_sampling<F, Fut>(self, handler: F) -> Self
    where
        F: Fn(CreateMessageRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<CreateMessageResult, ProtocolError>> + Send + 'static,
    {
        self.sampling(handler, false)
    }

    /// [`on_sampling`](Self::on_sampling) for a handler that supports the
    /// tools and tool choice of a sampling request.  The client declares
    /// the sampling tools capability.
    #[must_use]
    pub fn on_sampling_with_tools<F, Fut>(self, handler: F) -> Self
    where
        F: Fn(CreateMessageRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<CreateMessageResult, ProtocolError>> + Send + 'static,
    {
        self.sampling(handler, true)
    }

    fn sampling<F, Fut>(mut self, handler: F, tools: bool) -> Self
    where
        F: Fn(CreateMessageRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = Result<CreateMessageResult, ProtocolError>> + Send + 'static,
    {
        let handler = Arc::new(move |request| {
            let answer = handler(request);
            async move { answer.await.map_err(ErrorData::from) }.boxed()
        });
        self.handlers.sampling = Some(Sampling { handler, tools });
        self
    }

    /// Calls `handler` with each progress notification.
    #[must_use]
    pub fn on_progress(
        mut self,
        handler: impl Fn(ProgressNotificationParam) + Send + Sync + 'static,
    ) -> Self {
        self.handlers.progress = Some(Arc::new(handler));
        self
    }

    /// Calls `handler` with each log message.  Only a client with this
    /// handler asks the server for log messages.
    #[must_use]
    pub fn on_log(
        mut self,
        handler: impl Fn(LoggingMessageNotificationParam) + Send + Sync + 'static,
    ) -> Self {
        self.handlers.log = Some(Arc::new(handler));
        self
    }

    /// Calls `handler` when the server's list of tools changes.  When the
    /// server declares tools with `listChanged`, [`connect`](Self::connect)
    /// opens a `subscriptions/listen` stream for the notification, and
    /// fails if the server refuses it.  The stream is not reopened when it
    /// ends.
    #[must_use]
    pub fn on_tool_list_changed(mut self, handler: impl Fn() + Send + Sync + 'static) -> Self {
        self.handlers.tools_changed = Some(Arc::new(handler));
        self
    }

    /// Calls `handler` when the server's list of prompts changes, as
    /// [`on_tool_list_changed`](Self::on_tool_list_changed) does for tools.
    #[must_use]
    pub fn on_prompt_list_changed(mut self, handler: impl Fn() + Send + Sync + 'static) -> Self {
        self.handlers.prompts_changed = Some(Arc::new(handler));
        self
    }

    /// Calls `handler` when the server's list of resources or resource
    /// templates changes, as
    /// [`on_tool_list_changed`](Self::on_tool_list_changed) does for tools.
    #[must_use]
    pub fn on_resource_list_changed(mut self, handler: impl Fn() + Send + Sync + 'static) -> Self {
        self.handlers.resources_changed = Some(Arc::new(handler));
        self
    }

    /// Calls `handler` when a resource that [`Client::subscribe`]
    /// subscribed to changes.
    #[must_use]
    pub fn on_resource_updated(
        mut self,
        handler: impl Fn(ResourceUpdatedNotificationParam) + Send + Sync + 'static,
    ) -> Self {
        self.handlers.resource_updated = Some(Arc::new(handler));
        self
    }

    /// Declares `extension` in the client's capabilities, and adds its
    /// `_meta` to the requests that take it.  See [`ClientExtension`].
    #[must_use]
    pub fn extension(mut self, extension: impl ClientExtension) -> Self {
        self.handlers.extensions.push(Arc::new(extension));
        self
    }

    /// Calls `telemetry`'s hooks with the span of each list, call, read, and
    /// get the client sends, so a telemetry bridge can send the span's
    /// trace context in the request's `_meta`.  See
    /// [`fastmcp::telemetry`](crate::telemetry).
    #[must_use]
    pub fn telemetry(mut self, telemetry: impl crate::telemetry::Telemetry) -> Self {
        self.handlers.telemetry.push(Arc::new(telemetry));
        self
    }

    /// Fails each request that gets no answer within `limit` with
    /// [`ClientError::Timeout`].  Without this, a request waits as long as
    /// the server takes.
    ///
    /// The limit applies to one round trip to the server.  A call the server
    /// answers with input requests makes several round trips, and the time
    /// the elicitation, sampling, and roots handlers take between them does
    /// not count, so a handler that waits for a person never trips it.
    #[must_use]
    pub fn timeout(mut self, limit: Duration) -> Self {
        self.timeout = Some(limit);
        self
    }

    /// Fails [`connect`](Self::connect) with [`ClientError::Timeout`] when
    /// the connection is not open within `limit`, which includes starting a
    /// child process and the server's first answer.  Without this, it waits
    /// as long as the server takes.
    #[must_use]
    pub fn init_timeout(mut self, limit: Duration) -> Self {
        self.init_timeout = Some(limit);
        self
    }

    /// Where the standard error of a server started from a `Command` goes,
    /// such as `Stdio::null()` or a file.  It is inherited by default.
    #[must_use]
    pub fn stderr(mut self, stderr: impl Into<Stdio>) -> Self {
        self.stderr = Some(stderr.into());
        self
    }

    /// Connects to `target` with these callbacks and timeouts.
    ///
    /// # Errors
    ///
    /// Returns the target's connection error,
    /// [`ClientError::UnsupportedProtocol`] when the server does not speak
    /// MCP 2026-07-28, [`ClientError::Config`] when an HTTP setting is not
    /// valid, [`ClientError::Connect`] when the server refuses the
    /// list-changed stream, and [`ClientError::Timeout`] when the connection
    /// is not open within the [`init_timeout`](Self::init_timeout).
    pub async fn connect(self, target: impl ConnectTarget) -> Result<Client, ClientError> {
        let options = ConnectOptions {
            handlers: self.handlers,
            stderr: self.stderr,
            timeout: self.timeout,
            #[cfg(feature = "http-client")]
            http: self.http,
        };
        let opening = target.connect(options);
        let connecting = Box::pin(async move { opening.await?.start_listening().await });
        let connection = connect_within(self.init_timeout, connecting).await?;
        Ok(Client { connection })
    }
}

#[cfg(test)]
mod tests {
    use super::ClientBuilder;

    #[test]
    fn debug_shows_which_handlers_are_set() {
        let builder = ClientBuilder::default().on_log(drop);

        assert!(format!("{builder:?}").contains("log: true"), "{builder:?}");
    }
}
