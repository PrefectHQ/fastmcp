//! How the client answers the server: elicitation requests, progress, and
//! log messages.

#![expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, which fastmcp still offers"
)]

use std::{process::Stdio, sync::Arc, time::Duration};

use futures::{FutureExt, future::BoxFuture};
use rmcp::{
    ClientHandler, ErrorData, RoleClient,
    model::{
        ClientCapabilities, ClientConfig, ElicitRequestParams, ElicitResult, ElicitationAction,
        Implementation, LoggingMessageNotificationParam, ProgressNotificationParam,
    },
    service::{NotificationContext, RequestContext},
};

use crate::client::{Client, ClientError, ConnectOptions, ConnectTarget, connect_within};

type Elicit = Arc<dyn Fn(ElicitRequestParams) -> BoxFuture<'static, ElicitResult> + Send + Sync>;
type Notify<P> = Arc<dyn Fn(P) + Send + Sync>;

/// The client's callbacks, which rmcp calls when the server asks for input
/// or sends a notification.
#[derive(Clone, Default)]
pub(crate) struct Handlers {
    elicitation: Option<Elicit>,
    progress: Option<Notify<ProgressNotificationParam>>,
    log: Option<Notify<LoggingMessageNotificationParam>>,
}

impl Handlers {
    /// Whether the client asks the server for log messages.
    pub(crate) fn wants_logs(&self) -> bool {
        self.log.is_some()
    }
}

impl std::fmt::Debug for Handlers {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Handlers")
            .field("elicitation", &self.elicitation.is_some())
            .field("progress", &self.progress.is_some())
            .field("log", &self.log.is_some())
            .finish()
    }
}

impl ClientHandler for Handlers {
    fn get_info(&self) -> ClientConfig {
        let builder = ClientCapabilities::builder();
        let capabilities = match self.elicitation {
            Some(_) => builder.enable_elicitation().build(),
            None => builder.build(),
        };
        ClientConfig::new(
            capabilities,
            Implementation::new("fastmcp-rs", crate::version()),
        )
    }

    async fn create_elicitation(
        &self,
        request: ElicitRequestParams,
        _: RequestContext<RoleClient>,
    ) -> Result<ElicitResult, ErrorData> {
        let elicit = self
            .elicitation
            .clone()
            .unwrap_or_else(|| Arc::new(decline));
        Ok(elicit(request).await)
    }

    fn on_progress(
        &self,
        params: ProgressNotificationParam,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        if let Some(progress) = &self.progress {
            progress(params);
        }
        std::future::ready(())
    }

    fn on_logging_message(
        &self,
        params: LoggingMessageNotificationParam,
        _: NotificationContext<RoleClient>,
    ) -> impl Future<Output = ()> + Send + '_ {
        if let Some(log) = &self.log {
            log(params);
        }
        std::future::ready(())
    }
}

/// What a client without an elicitation handler answers, should a server
/// ask anyway.
fn decline(_: ElicitRequestParams) -> BoxFuture<'static, ElicitResult> {
    std::future::ready(ElicitResult::new(ElicitationAction::Decline)).boxed()
}

/// Builds a [`Client`] with callbacks for what the server sends it, and
/// with its timeouts.
#[derive(Debug, Default)]
pub struct ClientBuilder {
    pub(crate) handlers: Handlers,
    stderr: Option<Stdio>,
    timeout: Option<Duration>,
    init_timeout: Option<Duration>,
}

impl ClientBuilder {
    /// Answers the server's elicitation requests with `handler`.  Only a
    /// client with this handler declares the elicitation capability.
    #[must_use]
    pub fn on_elicitation<F, Fut>(mut self, handler: F) -> Self
    where
        F: Fn(ElicitRequestParams) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = ElicitResult> + Send + 'static,
    {
        self.handlers.elicitation = Some(Arc::new(move |request| handler(request).boxed()));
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

    /// Fails each request that gets no answer within `limit` with
    /// [`ClientError::Timeout`].  Without this, a request waits as long as
    /// the server takes.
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
    /// MCP 2026-07-28, and [`ClientError::Timeout`] when the connection is
    /// not open within the [`init_timeout`](Self::init_timeout).
    pub async fn connect(self, target: impl ConnectTarget) -> Result<Client, ClientError> {
        let options = ConnectOptions {
            handlers: self.handlers,
            stderr: self.stderr,
            timeout: self.timeout,
        };
        let connecting = Box::pin(target.connect(options));
        let connection = connect_within(self.init_timeout, connecting).await?;
        Ok(Client { connection })
    }
}

#[cfg(test)]
mod tests {
    use rmcp::{
        ClientHandler,
        model::{ElicitRequestParams, ElicitationAction},
    };

    use super::{ClientBuilder, Handlers, decline};

    #[test]
    fn only_a_client_with_an_elicitation_handler_declares_the_capability() {
        let with = ClientBuilder::default().on_elicitation(decline).handlers;

        let declared = (
            with.get_info().capabilities.elicitation.is_some(),
            Handlers::default()
                .get_info()
                .capabilities
                .elicitation
                .is_some(),
        );

        assert_eq!(declared, (true, false));
    }

    #[tokio::test]
    async fn the_default_answer_is_decline() {
        let params = ElicitRequestParams::FormElicitationParams {
            meta: None,
            message: "?".to_owned(),
            requested_schema: serde_json::from_value(
                serde_json::json!({ "type": "object", "properties": {} }),
            )
            .unwrap(),
        };

        assert_eq!(decline(params).await.action, ElicitationAction::Decline);
    }

    #[test]
    fn debug_shows_which_handlers_are_set() {
        let builder = ClientBuilder::default().on_log(drop);

        assert_eq!(
            format!("{builder:?}"),
            "ClientBuilder { handlers: Handlers { elicitation: false, progress: false, log: true }, stderr: None, timeout: None, init_timeout: None }"
        );
    }
}
