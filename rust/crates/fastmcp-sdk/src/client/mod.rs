//! A client for MCP servers, which also tests a server in memory.
//!
//! [`Client::connect`] takes a target: a [`FastMCP`] server to connect to
//! in memory, a `tokio::process::Command` or `std::process::Command` to run
//! over stdio, or, with the `http-client` feature, an `http(s)://` URL.

mod answer;
mod builder;
mod complete;
mod extension;
mod handlers;
#[cfg(feature = "http-client")]
mod http;
mod listen;
mod mrtr;
#[cfg(feature = "client-auth")]
pub mod oauth;
#[cfg(test)]
pub(crate) mod probe;
mod result;
mod roots;
pub(crate) mod skills;
mod stdio;

use rmcp::{
    ClientServiceExt,
    model::{
        CallToolRequestParams, ErrorCode, GetPromptRequestParams, ProtocolVersion,
        ReadResourceRequestParams, RequestMetaObject,
    },
    service::{ClientInitializeError, ClientLifecycleMode, RunningService, ServiceError},
    transport::IntoTransport,
};
use std::{process::Stdio, time::Duration};

use futures::future::BoxFuture;
use serde_json::Value;
use tokio::task::JoinHandle;
use tracing::Instrument;

pub(crate) use self::handlers::Handlers;
use self::listen::Listeners;
pub use self::{
    builder::ClientBuilder,
    extension::ClientExtension,
    result::{ToolCallError, ToolCallResult},
};
use crate::{
    Error, FastMCP, ProtocolError, protocol,
    telemetry::{ClientSpan, client_span},
};

/// An error from connecting to a server or from a request to it.
#[derive(Debug, thiserror::Error)]
#[non_exhaustive]
pub enum ClientError {
    /// The tool ran and returned a result with `isError: true`.
    #[error("{0}")]
    Tool(ToolCallError),
    /// The server answered with a JSON-RPC error.
    #[error("{0}")]
    Protocol(ProtocolError),
    /// The target is a string that is not an `http(s)://` URL.
    #[error("cannot connect to {0}: not an http(s) URL")]
    UnsupportedTarget(String),
    /// The server process could not be started.
    #[error(transparent)]
    Spawn(#[from] std::io::Error),
    /// The connection could not be opened, or it failed.
    #[error("the connection failed: {0}")]
    Connect(String),
    /// The server does not speak MCP 2026-07-28.
    #[error("the server does not speak MCP 2026-07-28: {0}")]
    UnsupportedProtocol(String),
    /// A value could not be decoded, or the arguments are not a JSON object.
    #[error(transparent)]
    Decode(#[from] serde_json::Error),
    /// A skill read from the server is not valid.
    #[error(transparent)]
    Skill(#[from] crate::skills::SkillError),
    /// The server did not answer within the time
    /// [`ClientBuilder::timeout`] or [`ClientBuilder::init_timeout`] set.
    #[error("the server did not answer within {0:?}")]
    Timeout(Duration),
    /// The client's settings are not valid, such as a header name that the
    /// protocol reserves.
    #[error("invalid client settings: {0}")]
    Config(String),
    /// The client cannot subscribe to a resource.
    #[error("cannot subscribe: {0}")]
    Subscribe(String),
}

/// The prefix of the `_meta` keys that belong to the protocol and the client,
/// which an extension cannot set.
const RESERVED_META_PREFIX: &str = "io.modelcontextprotocol/";

/// What a target needs to open a connection.
#[derive(Debug, Default)]
pub struct ConnectOptions {
    handlers: Handlers,
    stderr: Option<Stdio>,
    timeout: Option<Duration>,
    #[cfg(feature = "http-client")]
    http: http::HttpOptions,
}

/// Waits for `call`, for at most `limit` when there is one.
async fn within<T>(
    limit: Option<Duration>,
    call: impl Future<Output = Result<T, ClientError>>,
) -> Result<T, ClientError> {
    match limit {
        Some(limit) => tokio::time::timeout(limit, call)
            .await
            .map_err(|_| ClientError::Timeout(limit))?,
        None => call.await,
    }
}

/// Connects with `connecting`, for at most `limit` when there is one.  It
/// takes a boxed future so that one function serves every target type.
pub(crate) async fn connect_within(
    limit: Option<Duration>,
    connecting: BoxFuture<'_, Result<Connection, ClientError>>,
) -> Result<Connection, ClientError> {
    within(limit, connecting).await
}

/// Something a [`Client`] can connect to.
pub trait ConnectTarget {
    /// Opens a connection to the target.
    fn connect(
        self,
        options: ConnectOptions,
    ) -> impl Future<Output = Result<Connection, ClientError>> + Send;
}

/// An open connection to a server.
#[derive(Debug)]
#[expect(
    deprecated,
    reason = "2026-07-28 deprecates logging, which fastmcp still offers"
)]
pub struct Connection {
    service: RunningService<rmcp::RoleClient, Handlers>,
    server: Option<JoinHandle<Result<(), Error>>>,
    info: protocol::ServerPeerInfo,
    log_level: Option<protocol::LoggingLevel>,
    timeout: Option<Duration>,
    pub(crate) handlers: Handlers,
    listeners: Listeners,
}

impl Connection {
    /// Runs the `server/discover` lifecycle over any rmcp transport, and
    /// returns [`ClientError::UnsupportedProtocol`] unless the negotiated
    /// version is 2026-07-28.
    #[expect(
        deprecated,
        reason = "2026-07-28 deprecates logging, which fastmcp still offers"
    )]
    pub(crate) async fn over<T, E, A>(
        transport: T,
        options: ConnectOptions,
    ) -> Result<Connection, ClientError>
    where
        T: IntoTransport<rmcp::RoleClient, E, A>,
        E: std::error::Error + Send + Sync + 'static,
    {
        if let Some(message) = options.handlers.roots().invalid() {
            return Err(ClientError::Config(message.to_owned()));
        }
        let log_level = options
            .handlers
            .wants_logs()
            .then_some(protocol::LoggingLevel::Debug);
        let lifecycle = ClientLifecycleMode::Discover {
            preferred_versions: vec![ProtocolVersion::V_2026_07_28],
        };
        let handlers = options.handlers.clone();
        let service = options
            .handlers
            .serve_with_lifecycle(transport, lifecycle)
            .await;
        let service = service.map_err(initialize_error)?;
        let info = negotiated(service.peer_info().as_deref())?;
        Ok(Connection {
            service,
            server: None,
            info,
            log_level,
            timeout: options.timeout,
            handlers,
            listeners: Listeners::default(),
        })
    }

    pub(crate) fn roots(&self) -> &roots::Roots {
        self.handlers.roots()
    }

    pub(crate) fn service(&self) -> &RunningService<rmcp::RoleClient, Handlers> {
        &self.service
    }

    /// Waits for the answer to a request, for at most the client's timeout.
    /// rmcp's request futures are large, so the wait is boxed.
    pub(crate) fn request<'a, T: 'a>(
        &'a self,
        call: impl Future<Output = Result<T, ServiceError>> + Send + 'a,
    ) -> BoxFuture<'a, Result<T, ClientError>> {
        Box::pin(within(self.timeout, async move {
            call.await.map_err(service_error)
        }))
    }

    /// The span of a request with `method` for the tool, prompt, or
    /// resource `key`.
    pub(crate) fn span(&self, method: &str, key: &str) -> ClientSpan<'_> {
        client_span(&self.handlers.telemetry, method, key)
    }

    /// [`request_meta`](Self::request_meta) with the trace context of
    /// `span`, the request's client span, that the telemetry hooks add.
    pub(crate) fn traced_meta(
        &self,
        method: &str,
        span: &ClientSpan<'_>,
    ) -> Option<RequestMetaObject> {
        let mut meta = self.request_meta(method).unwrap_or_default();
        span.inject(method, &mut meta);
        (!meta.is_empty()).then_some(meta)
    }

    /// The `_meta` for a request with this `method`: the log level the
    /// client asks for, and what each extension adds.
    pub(crate) fn request_meta(&self, method: &str) -> Option<RequestMetaObject> {
        let mut meta = RequestMetaObject::new();
        if let Some(level) = self.log_level {
            meta.set_log_level(level);
        }
        for extension in self.handlers.extensions() {
            for (key, value) in extension.request_meta(method) {
                if !key.starts_with(RESERVED_META_PREFIX) {
                    meta.insert(key, value);
                }
            }
        }
        (!meta.is_empty()).then_some(meta)
    }

    async fn close(mut self) -> Result<(), ClientError> {
        self.listeners.stop().await;
        let closed = self.service.close().await;
        closed.map_err(connect_error)?;
        // An in-memory server stops when the client closes its end of the
        // stream.  Its errors are the server's, not this client's.
        if let Some(server) = self.server {
            let _ = server.await;
        }
        Ok(())
    }
}

/// The server's information, when it negotiated 2026-07-28.
fn negotiated(
    info: Option<&protocol::ServerPeerInfo>,
) -> Result<protocol::ServerPeerInfo, ClientError> {
    match info {
        Some(info) if info.protocol_version == ProtocolVersion::V_2026_07_28 => Ok(info.clone()),
        Some(info) => Err(ClientError::UnsupportedProtocol(format!(
            "it negotiated {}",
            info.protocol_version
        ))),
        None => Err(ClientError::UnsupportedProtocol(
            "it sent no server information".to_owned(),
        )),
    }
}

fn connect_error(error: impl std::fmt::Display) -> ClientError {
    ClientError::Connect(error.to_string())
}

fn initialize_error(error: ClientInitializeError) -> ClientError {
    match error {
        ClientInitializeError::NoCompatibleProtocolVersion { .. } => {
            ClientError::UnsupportedProtocol(error.to_string())
        }
        ClientInitializeError::JsonRpcError(ref data)
            if data.code == ErrorCode::UNSUPPORTED_PROTOCOL_VERSION =>
        {
            ClientError::UnsupportedProtocol(error.to_string())
        }
        other => ClientError::Connect(other.to_string()),
    }
}

fn service_error(error: ServiceError) -> ClientError {
    match error {
        ServiceError::McpError(data) => ClientError::Protocol(data.into()),
        other => ClientError::Connect(other.to_string()),
    }
}

/// A connection to an MCP server.
#[derive(Debug)]
pub struct Client {
    pub(crate) connection: Connection,
}

impl Client {
    /// Connects to `target` with no callbacks.
    ///
    /// # Errors
    ///
    /// Returns the target's connection error, or
    /// [`ClientError::UnsupportedProtocol`] when the server does not speak
    /// MCP 2026-07-28.
    pub async fn connect(target: impl ConnectTarget) -> Result<Client, ClientError> {
        Self::builder().connect(target).await
    }

    /// A builder for a client with callbacks for what the server sends.
    pub fn builder() -> ClientBuilder {
        ClientBuilder::default()
    }

    pub(crate) fn connection(&self) -> &Connection {
        &self.connection
    }

    /// The protocol version the client and server agreed on.
    pub fn protocol_version(&self) -> &ProtocolVersion {
        &self.connection.info.protocol_version
    }

    /// The server's name and version, when it sent them.
    pub fn server_info(&self) -> Option<&protocol::Implementation> {
        self.connection.info.server_info.as_ref()
    }

    /// The server's instructions, when it has them.
    pub fn instructions(&self) -> Option<&str> {
        self.connection.info.instructions.as_deref()
    }

    /// The capabilities the server declared, such as whether it has tools
    /// and which extensions it serves.
    pub fn server_capabilities(&self) -> &protocol::ServerCapabilities {
        &self.connection.info.capabilities
    }

    /// The connection's rmcp peer, for anything this client does not wrap:
    /// a request this crate has no method for, or a custom request of an
    /// extension.  What it sends bypasses the client's `timeout` and the
    /// `_meta` of its extensions.
    pub fn peer(&self) -> &rmcp::service::Peer<rmcp::RoleClient> {
        self.connection.service().peer()
    }

    /// Every tool the server lists, following cursors to the end.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, or a connection error.
    pub async fn list_tools(&self) -> Result<Vec<protocol::Tool>, ClientError> {
        let service = self.connection().service();
        let list = self.connection.request(service.list_all_tools());
        self.traced("tools/list", "", list).await
    }

    /// Calls a tool with a JSON object of arguments, and returns its result.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Tool`] when the result has `isError: true`,
    /// [`ClientError::Decode`] when `arguments` is not an object, and the
    /// server's protocol error otherwise.
    pub async fn call_tool(
        &self,
        name: &str,
        arguments: Value,
    ) -> Result<ToolCallResult, ClientError> {
        let result = self.call_tool_raw(name, arguments).await?;
        match result.is_error {
            Some(true) => Err(ClientError::Tool(ToolCallError::new(name, result))),
            _ => Ok(ToolCallResult::new(result)),
        }
    }

    /// Calls a tool and returns its result as the protocol defines it, with
    /// no check of `isError`.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Decode`] when `arguments` is not an object, and
    /// the server's protocol error otherwise.
    pub async fn call_tool_raw(
        &self,
        name: &str,
        arguments: Value,
    ) -> Result<protocol::CallToolResult, ClientError> {
        let span = self.connection.span("tools/call", name);
        let call = async {
            let mut params = CallToolRequestParams::new(name.to_owned())
                .with_arguments(serde_json::from_value(arguments)?);
            params.meta = self.connection.traced_meta("tools/call", &span);
            self.connection.drive(params).await
        };
        let result = span.finish(call.instrument(span.span()).await)?;
        span.tool_result(&result);
        Ok(result)
    }

    /// Every resource the server lists, following cursors to the end.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, or a connection error.
    pub async fn list_resources(&self) -> Result<Vec<protocol::Resource>, ClientError> {
        let service = self.connection().service();
        let list = self.connection.request(service.list_all_resources());
        self.traced("resources/list", "", list).await
    }

    /// Every resource template the server lists, following cursors to the
    /// end.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, or a connection error.
    pub async fn list_resource_templates(
        &self,
    ) -> Result<Vec<protocol::ResourceTemplate>, ClientError> {
        let service = self.connection().service();
        let list = self
            .connection
            .request(service.list_all_resource_templates());
        self.traced("resources/templates/list", "", list).await
    }

    /// Reads a resource.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, or a connection error.
    pub async fn read_resource(
        &self,
        uri: &str,
    ) -> Result<protocol::ReadResourceResult, ClientError> {
        let span = self.connection.span("resources/read", uri);
        let mut params = ReadResourceRequestParams::new(uri);
        params.meta = self.connection.traced_meta("resources/read", &span);
        let read = self.connection.drive(params).instrument(span.span());
        span.finish(read.await)
    }

    /// Every prompt the server lists, following cursors to the end.
    ///
    /// # Errors
    ///
    /// Returns the server's protocol error, or a connection error.
    pub async fn list_prompts(&self) -> Result<Vec<protocol::Prompt>, ClientError> {
        let service = self.connection().service();
        let list = self.connection.request(service.list_all_prompts());
        self.traced("prompts/list", "", list).await
    }

    /// Gets a prompt with a JSON object of arguments.
    ///
    /// # Errors
    ///
    /// Returns [`ClientError::Decode`] when `arguments` is not an object, and
    /// the server's protocol error otherwise.
    pub async fn get_prompt(
        &self,
        name: &str,
        arguments: Value,
    ) -> Result<protocol::GetPromptResult, ClientError> {
        let span = self.connection.span("prompts/get", name);
        let get = async {
            let mut params = GetPromptRequestParams::new(name)
                .with_arguments(serde_json::from_value(arguments)?);
            params.meta = self.connection.traced_meta("prompts/get", &span);
            self.connection.drive(params).await
        };
        span.finish(get.instrument(span.span()).await)
    }

    /// Waits for `request`, a request with `method` for `key`, in a client
    /// span.
    async fn traced<T>(
        &self,
        method: &str,
        key: &str,
        request: impl Future<Output = Result<T, ClientError>>,
    ) -> Result<T, ClientError> {
        let span = self.connection.span(method, key);
        span.finish(request.instrument(span.span()).await)
    }

    /// Closes the connection.  For a server in memory or a child process,
    /// this also waits for the server to stop.
    ///
    /// # Errors
    ///
    /// Returns a connection error when the connection did not close cleanly.
    pub async fn close(self) -> Result<(), ClientError> {
        self.connection.close().await
    }
}

impl ConnectTarget for &FastMCP {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        let mut frozen = self.freeze(false).map_err(connect_error)?;
        frozen.transport = Some(crate::context::TransportKind::Memory);
        let (client, server) = tokio::io::duplex(64 * 1024);
        let server = tokio::spawn(async move { frozen.serve(server).await });
        let mut connection = Connection::over(client, options).await?;
        connection.server = Some(server);
        Ok(connection)
    }
}

#[cfg(test)]
#[expect(
    deprecated,
    reason = "the tests send and read log messages, which 2026-07-28 deprecates"
)]
mod tests {
    use std::borrow::Cow;

    use rmcp::{
        ErrorData, RoleServer, ServerHandler, ServiceExt,
        model::{
            CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, ElicitRequest,
            ElicitRequestParams, ElicitResult, ElicitationAction, ErrorCode, InputRequest,
            InputRequiredResult, LoggingLevel, LoggingMessageNotificationParam,
            ProgressNotificationParam, ProtocolVersion, ServerCapabilities, ServerConfig,
            ServerPeerInfo,
        },
        service::{ClientInitializeError, RequestContext, ServiceError},
    };
    use rstest::rstest;
    use serde_json::json;
    use tokio::sync::mpsc;

    use std::time::Duration;

    use super::{
        Client, ClientBuilder, ClientError, ConnectOptions, ConnectTarget, Connection,
        initialize_error, negotiated, service_error,
    };

    /// A server written against rmcp directly, to drive the client through
    /// what a fastmcp server does not send yet.
    #[derive(Clone)]
    struct Raw {
        versions: &'static [ProtocolVersion],
    }

    const MODERN: Raw = Raw {
        versions: &[ProtocolVersion::V_2026_07_28],
    };

    fn ask() -> InputRequest {
        let schema = json!({ "type": "object", "properties": { "name": { "type": "string" } } });
        InputRequest::Elicitation(ElicitRequest::new(
            ElicitRequestParams::FormElicitationParams {
                meta: None,
                message: "name?".to_owned(),
                requested_schema: serde_json::from_value(schema).unwrap(),
            },
        ))
    }

    impl ServerHandler for Raw {
        fn get_info(&self) -> ServerConfig {
            ServerConfig::new(ServerCapabilities::builder().enable_tools().build())
        }

        fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
            Cow::Borrowed(self.versions)
        }

        async fn call_tool(
            &self,
            request: CallToolRequestParams,
            context: RequestContext<RoleServer>,
        ) -> Result<CallToolResponse, ErrorData> {
            let token = context.meta.get_progress_token().unwrap();
            let progress = ProgressNotificationParam::new(token, 1.0);
            context.peer.notify_progress(progress).await.unwrap();
            let log = LoggingMessageNotificationParam::new(
                LoggingLevel::Info,
                json!(format!("{:?}", context.meta.log_level())),
            );
            context.peer.notify_logging_message(log).await.unwrap();
            Ok(
                match request.input_responses.and_then(|r| r.get("name").cloned()) {
                    Some(answer) => {
                        CallToolResult::success(vec![ContentBlock::text(answer.to_string())]).into()
                    }
                    None => InputRequiredResult::from_input_requests(
                        [("name".to_owned(), ask())].into(),
                    )
                    .into(),
                },
            )
        }
    }

    /// A client connected to `raw`, and the server's task, which ends once
    /// the client closes.
    async fn connect_raw(
        raw: Raw,
        builder: ClientBuilder,
    ) -> (Result<Client, ClientError>, tokio::task::JoinHandle<()>) {
        let (server_io, client_io) = tokio::io::duplex(4096);
        let server = tokio::spawn(async move {
            if let Ok(service) = raw.serve(server_io).await {
                let _ = service.waiting().await;
            }
        });
        let options = ConnectOptions {
            handlers: builder.handlers,
            ..ConnectOptions::default()
        };
        let client = Connection::over(client_io, options)
            .await
            .map(|connection| Client { connection });
        (client, server)
    }

    #[tokio::test]
    async fn a_server_that_supports_only_2025_11_25_is_unsupported() {
        let legacy = Raw {
            versions: &[ProtocolVersion::V_2025_11_25],
        };

        let (client, server) = connect_raw(legacy, ClientBuilder::default()).await;
        let error = client.unwrap_err();
        server.await.unwrap();

        assert!(
            matches!(error, ClientError::UnsupportedProtocol(_)),
            "{error:?}"
        );
    }

    #[tokio::test]
    async fn handlers_receive_progress_logs_and_elicitation_requests() {
        let (progress_tx, mut progress_rx) = mpsc::unbounded_channel();
        let (log_tx, mut log_rx) = mpsc::unbounded_channel();
        let builder = Client::builder()
            .on_progress(move |p| progress_tx.send(p.progress).unwrap())
            .on_log(move |m| log_tx.send(m.data).unwrap())
            .on_elicitation(|_| async {
                ElicitResult::new(ElicitationAction::Accept)
                    .with_content(json!({ "name": "Ferris" }))
            });
        let (client, server) = connect_raw(MODERN, builder).await;
        let client = client.unwrap();

        let result = client.call_tool("t", json!({})).await.unwrap();

        assert_eq!(
            (result.text(), progress_rx.recv().await, log_rx.recv().await),
            (
                Some(r#"{"action":"accept","content":{"name":"Ferris"}}"#),
                Some(1.0),
                Some(json!("Some(Debug)"))
            )
        );
        client.close().await.unwrap();
        server.await.unwrap();
    }

    #[tokio::test]
    async fn without_handlers_elicitation_is_declined() {
        let (client, server) = connect_raw(MODERN, ClientBuilder::default()).await;
        let client = client.unwrap();

        let result = client.call_tool("t", json!({})).await.unwrap();

        assert_eq!(result.text(), Some(r#"{"action":"decline"}"#));
        client.close().await.unwrap();
        server.await.unwrap();
    }

    fn peer_info(version: ProtocolVersion) -> ServerPeerInfo {
        ServerPeerInfo::new(version, ServerCapabilities::default())
    }

    #[rstest]
    #[case::no_information(
        None,
        "the server does not speak MCP 2026-07-28: it sent no server information"
    )]
    #[case::another_version(
        Some(peer_info(ProtocolVersion::V_2025_11_25)),
        "the server does not speak MCP 2026-07-28: it negotiated 2025-11-25"
    )]
    fn only_2026_07_28_is_accepted(#[case] info: Option<ServerPeerInfo>, #[case] message: &str) {
        assert_eq!(negotiated(info.as_ref()).unwrap_err().to_string(), message);
    }

    #[test]
    fn the_negotiated_version_is_accepted() {
        assert!(negotiated(Some(&peer_info(ProtocolVersion::V_2026_07_28))).is_ok());
    }

    fn json_rpc(code: ErrorCode) -> ClientInitializeError {
        ClientInitializeError::JsonRpcError(ErrorData::new(code, "no", None))
    }

    #[rstest]
    #[case::unsupported_version(json_rpc(ErrorCode::UNSUPPORTED_PROTOCOL_VERSION), true)]
    #[case::no_compatible_version(
        ClientInitializeError::NoCompatibleProtocolVersion { client_supported: vec![], server_supported: vec![] },
        true
    )]
    #[case::other_json_rpc_error(json_rpc(ErrorCode::INTERNAL_ERROR), false)]
    #[case::closed(ClientInitializeError::ConnectionClosed("eof".to_owned()), false)]
    fn initialize_errors_name_unsupported_versions(
        #[case] error: ClientInitializeError,
        #[case] unsupported: bool,
    ) {
        assert_eq!(
            matches!(initialize_error(error), ClientError::UnsupportedProtocol(_)),
            unsupported
        );
    }

    fn waiting_server() -> crate::FastMCP {
        let wait = crate::tools::Tool::new(
            "wait",
            |ctx: crate::Context, _: serde_json::Map<String, serde_json::Value>| async move {
                ctx.cancelled().await;
            },
        );
        let quick = crate::tools::Tool::new(
            "quick",
            |_: crate::Context, _: serde_json::Map<String, serde_json::Value>| async { 1 },
        );
        crate::FastMCP::new("s").tool(wait).tool(quick)
    }

    #[rstest]
    #[case::unanswered_within_the_timeout(
        Some(Duration::from_millis(50)),
        "wait",
        "the server did not answer within 50ms"
    )]
    #[case::answered_within_the_timeout(Some(Duration::from_secs(600)), "quick", "1")]
    #[case::no_timeout(None, "quick", "1")]
    #[tokio::test]
    async fn requests_fail_after_the_timeout(
        #[case] limit: Option<Duration>,
        #[case] tool: &str,
        #[case] expected: &str,
    ) {
        let builder = limit.map_or_else(Client::builder, |limit| Client::builder().timeout(limit));
        let client = builder.connect(&waiting_server()).await.unwrap();

        let result = client.call_tool_raw(tool, json!({})).await;
        client.close().await.unwrap();

        let outcome = result.map_or_else(
            |error| error.to_string(),
            |r| r.content[0].as_text().unwrap().text.clone(),
        );
        assert_eq!(outcome, expected);
    }

    /// A target whose server never answers.
    struct Silent;

    impl ConnectTarget for Silent {
        fn connect(
            self,
            _: ConnectOptions,
        ) -> impl Future<Output = Result<Connection, ClientError>> + Send {
            std::future::pending()
        }
    }

    #[tokio::test]
    async fn the_peer_sends_requests_the_client_has_no_method_for() {
        let client = Client::connect(&waiting_server()).await.unwrap();

        let tools = client.peer().list_all_tools().await.unwrap();

        assert_eq!(tools.len(), 2);
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn connecting_fails_after_the_init_timeout() {
        let builder = Client::builder().init_timeout(Duration::from_millis(50));

        let error = builder.connect(Silent).await.unwrap_err();

        assert_eq!(error.to_string(), "the server did not answer within 50ms");
    }

    #[tokio::test]
    async fn connecting_within_the_init_timeout_succeeds() {
        let builder = Client::builder().init_timeout(Duration::from_secs(600));

        let client = builder.connect(&waiting_server()).await.unwrap();

        assert!(client.server_capabilities().tools.is_some());
        client.close().await.unwrap();
    }

    #[tokio::test]
    async fn a_command_that_cannot_start_is_a_spawn_error() {
        let command = std::process::Command::new("/nonexistent/fastmcp-sdk-server");

        let error = Client::builder()
            .stderr(std::process::Stdio::null())
            .connect(command)
            .await
            .unwrap_err();

        assert!(matches!(error, ClientError::Spawn(_)), "{error:?}");
    }

    #[test]
    fn a_transport_failure_is_a_connection_error() {
        assert_eq!(
            service_error(ServiceError::TransportClosed).to_string(),
            "the connection failed: Transport closed"
        );
    }
}
