//! The server object, [`FastMCP`], its live registry, and how it is
//! served.

mod capabilities;
pub(crate) mod changes;
pub(crate) mod discover;
pub(crate) mod dispatch;
mod display;
pub(crate) mod handle;
mod handle_changes;
pub(crate) mod handler;
pub(crate) mod identity;
pub(crate) mod lifespan;
#[cfg(test)]
pub(crate) mod logs;
mod lookup;
pub(crate) mod pagination;
pub(crate) mod span;
pub(crate) mod state;

use std::{num::NonZeroUsize, time::Duration};

use rmcp::{
    RoleServer, ServiceExt,
    service::{RunningService, ServerInitializeError},
    transport::IntoTransport,
};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio_util::sync::CancellationToken;

use self::{changes::Changed as Change, handle::Components, state::StateMap};
pub use self::{
    changes::{Changed, Changes},
    handle::ServerHandle,
    lifespan::Running,
    state::State,
};
use crate::{
    Context, Error,
    completion::{self, CompletionRequest, Fallback, IntoCompletion},
    context::TransportKind,
    protocol,
    tools::Tool,
};

/// How long a sealed `requestState` stays valid unless the server says
/// otherwise.
const REQUEST_STATE_TTL: Duration = Duration::from_mins(10);

/// Logged when an HTTP server seals `requestState` with a random key.
const RANDOM_KEY_WARNING: &str = "no request-state key is set, so each process seals requestState with its own random key; set FASTMCP_REQUEST_STATE_KEY when more than one replica serves this server";

/// Logged when a builder method called on a server that is serving refuses
/// the change, which it cannot return as an error.
const REFUSED_ERROR: &str =
    "the server is serving, so the change was checked as ServerHandle checks it, and refused";

/// An MCP server: a name, its components, and its options.
///
/// Build one with [`FastMCP::new`] and the builder methods, then serve it or
/// connect a [`Client`](crate::client::Client) to it in memory.
///
/// A clone is the same server, as a Python `FastMCP` object is: clones share
/// the components and the options, so a tool registered on one clone is
/// served by every other, and by every transport already serving any of
/// them.  Change a server that is serving through its [`ServerHandle`],
/// whose methods return the errors of their checks.  A builder method
/// called once the server serves runs the same checks, and logs a change
/// they refuse instead of making it.
#[derive(Clone)]
pub struct FastMCP {
    handle: ServerHandle,
}

impl std::fmt::Debug for FastMCP {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("FastMCP")
            .field("components", &*self.handle.read())
            .finish()
    }
}

#[derive(Clone)]
pub(crate) struct Options {
    pub(crate) mask_error_details: bool,
    /// Why `FASTMCP_MASK_ERROR_DETAILS` could not be read, which stops the
    /// server from serving: a security setting must not fail open.  An
    /// explicit [`FastMCP::mask_error_details`] clears it.
    pub(crate) mask_env_error: Option<crate::transport::SettingsError>,
    pub(crate) list_page_size: Option<NonZeroUsize>,
    pub(crate) cache: Option<(Duration, protocol::CacheScope)>,
    pub(crate) request_state_keys: Option<(Vec<u8>, Vec<Vec<u8>>)>,
    pub(crate) request_state_ttl: Duration,
    /// The provider that authenticates HTTP requests, from
    /// [`FastMCP::auth`].
    #[cfg(feature = "http-server")]
    pub(crate) auth: Option<crate::auth::DynAuthProvider>,
    /// The custom routes and the Server Card, from [`FastMCP::route`] and
    /// [`FastMCP::server_card`].
    #[cfg(feature = "http-server")]
    pub(crate) http: crate::transport::HttpOptions,
}

// Written by hand so that the request-state keys never reach a log.
impl std::fmt::Debug for Options {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Options")
            .field("mask_error_details", &self.mask_error_details)
            .field("list_page_size", &self.list_page_size)
            .field("cache", &self.cache)
            .field(
                "request_state_keys",
                &self.request_state_keys.as_ref().map(|_| "<redacted>"),
            )
            .field("request_state_ttl", &self.request_state_ttl)
            .finish_non_exhaustive()
    }
}

impl FastMCP {
    /// A server with this name and no components.
    pub fn new(name: impl Into<String>) -> Self {
        Self::with_env(name, |variable| std::env::var(variable).ok())
    }

    /// A server whose environment settings come from `lookup`.
    pub(crate) fn with_env(
        name: impl Into<String>,
        lookup: impl Fn(&str) -> Option<String>,
    ) -> Self {
        let mask = crate::transport::mask_error_details_setting(lookup);
        Self {
            handle: ServerHandle::new(Components {
                name: name.into(),
                instructions: None,
                version: None,
                display: display::Display::default(),
                version_filters: Vec::new(),
                tools: crate::tools::Registry::default(),
                resources: crate::resources::Registry::default(),
                prompts: crate::prompts::Registry::default(),
                skills: crate::skills::Registry::default(),
                completion: Fallback::default(),
                completion_declared: false,
                providers: crate::providers::Providers::default(),
                transforms: crate::transforms::Transforms::default(),
                sessions: crate::sessions::Sessions::default(),
                visibility: crate::visibility::Rules::default(),
                state: StateMap::default(),
                options: Options {
                    mask_error_details: *mask.as_ref().unwrap_or(&false),
                    mask_env_error: mask.err(),
                    list_page_size: None,
                    cache: None,
                    request_state_keys: None,
                    request_state_ttl: REQUEST_STATE_TTL,
                    #[cfg(feature = "http-server")]
                    auth: None,
                    #[cfg(feature = "http-server")]
                    http: crate::transport::HttpOptions::default(),
                },
                extensions: crate::extension::Extensions::default(),
                middleware: crate::middleware::Stack::default(),
                telemetry: crate::telemetry::Hooks::default(),
                generation: 0,
            }),
        }
    }

    /// A handle to this server's live registry, which every clone of the
    /// server shares.
    pub fn handle(&self) -> ServerHandle {
        self.handle.clone()
    }

    /// Changes the server's options, which changes no list.
    pub(crate) fn configure(self, change: impl FnOnce(&mut Components)) -> Self {
        self.handle.update(Change::NONE, change);
        self
    }

    /// Makes a builder's change.  Before the server first serves, `add`
    /// makes it unchecked, because components and the state they need can
    /// be registered in any order, and serving checks them all.  Once the
    /// server serves, `checked` makes it with the checks that serving runs,
    /// as [`ServerHandle`]'s methods do, and a change it refuses is logged
    /// and dropped.
    pub(crate) fn register<T>(
        self,
        item: T,
        add: impl FnOnce(&ServerHandle, T),
        checked: impl FnOnce(&ServerHandle, T) -> Result<(), Error>,
    ) -> Self {
        if !self.handle.serving() {
            add(&self.handle, item);
        } else if let Err(error) = checked(&self.handle, item) {
            tracing::error!(%error, "{REFUSED_ERROR}");
        }
        self
    }

    /// Sets the completer that answers every `completion/complete` request
    /// that no component's completer answers, as Python `FastMCP`'s
    /// `@mcp.completion` does, and makes the server declare the
    /// `completions` capability, which it keeps declaring.  It receives the prompt or template the
    /// request names in [`CompletionRequest::reference`], as the client sent
    /// it, and runs only for one the server has.  A second call replaces the first.
    ///
    /// [`CompletionRequest::reference`]: crate::completion::CompletionRequest::reference
    #[must_use]
    pub fn completion<F, Fut, R>(self, completer: F) -> Self
    where
        F: Fn(Context, CompletionRequest) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = R> + Send + 'static,
        R: IntoCompletion,
    {
        let fallback = Fallback::new(completion::completer(completer));
        self.configure(|c| c.completion = fallback)
    }

    /// Text that tells a client how to use this server.
    #[must_use]
    pub fn instructions(self, text: impl Into<String>) -> Self {
        let text = text.into();
        self.configure(|c| c.instructions = Some(text))
    }

    /// The server's version, sent to clients.  It defaults to this crate's
    /// version.
    #[must_use]
    pub fn version(self, version: impl Into<String>) -> Self {
        let version = version.into();
        self.configure(|c| c.version = Some(version))
    }

    /// Registers a value that handlers read with a `State<T>` parameter.  A
    /// second value of the same type replaces the first.
    #[must_use]
    pub fn state<T: Clone + Send + Sync + 'static>(self, value: T) -> Self {
        self.configure(|c| c.state.insert(value))
    }

    /// Replaces the text of unexpected tool errors with a generic message,
    /// so that internal details do not reach the client.  Errors made with
    /// [`ToolError::new`](crate::tools::ToolError::new) keep their text.
    /// A new server starts with the setting of the
    /// `FASTMCP_MASK_ERROR_DETAILS` environment variable, which is off when
    /// the variable is not set.  A value that is not a boolean makes every
    /// way of serving fail with [`Error::Settings`] until this is called, as
    /// Python refuses to start with one.
    #[must_use]
    pub fn mask_error_details(self, mask: bool) -> Self {
        self.configure(|c| {
            c.options.mask_error_details = mask;
            c.options.mask_env_error = None;
        })
    }

    /// Splits list results into pages of this many items.  A size of 0
    /// turns paging off, so that every list is one page.
    #[must_use]
    pub fn list_page_size(self, size: usize) -> Self {
        self.configure(|c| c.options.list_page_size = NonZeroUsize::new(size))
    }

    /// Lets clients cache list and read results for `ttl`, within `scope`.
    /// Without this, results carry a TTL of zero and a private scope.
    #[must_use]
    pub fn cache(self, ttl: Duration, scope: protocol::CacheScope) -> Self {
        self.configure(|c| c.options.cache = Some((ttl, scope)))
    }

    /// The key that seals `requestState`.  It must be at least 32 bytes.
    #[must_use]
    pub fn request_state_key(self, key: impl Into<Vec<u8>>) -> Self {
        self.request_state_keys(key, [])
    }

    /// The key that seals `requestState`, and previous keys that still open
    /// state sealed before a rotation.
    #[must_use]
    pub fn request_state_keys(
        self,
        current: impl Into<Vec<u8>>,
        previous: impl IntoIterator<Item = Vec<u8>>,
    ) -> Self {
        let keys = (current.into(), previous.into_iter().collect());
        let set = |handle: &ServerHandle, keys| {
            handle.update(Change::NONE, |c| c.options.request_state_keys = Some(keys));
        };
        self.register(keys, set, |handle, keys| {
            crate::elicitation::state::codec(keys.clone())?;
            set(handle, keys);
            Ok(())
        })
    }

    /// How long a sealed `requestState` stays valid.  The default is ten
    /// minutes.
    #[must_use]
    pub fn request_state_ttl(self, ttl: Duration) -> Self {
        self.configure(|c| c.options.request_state_ttl = ttl)
    }

    /// Registers a tool.  A tool with the name of one registered earlier
    /// replaces it, unless [`on_duplicate`](Self::on_duplicate) says
    /// otherwise.
    #[must_use]
    pub fn tool(self, tool: Tool) -> Self {
        let add = |handle: &ServerHandle, tool| {
            handle.update(Change::TOOLS, |components| components.tools.add(tool));
        };
        self.register(tool, add, ServerHandle::add_tool)
    }

    /// Registers tools, usually from [`tools!`](crate::tools!).
    #[must_use]
    pub fn tools(self, tools: impl IntoIterator<Item = Tool>) -> Self {
        tools.into_iter().fold(self, Self::tool)
    }

    /// Checks that the server can serve: every component's state is
    /// registered, every tool can be registered, the extensions fit
    /// together, a tool that runs as a background task has a tasks
    /// extension to run it, and the request-state key can be used.
    pub(crate) fn freeze(&self, over_http: bool) -> Result<Frozen, Error> {
        self.handle.check_serving()?;
        self.handle.check_tasks()?;
        capabilities::warn_shadowed(&self.handle.read());
        if over_http && self.handle.configured_keys().is_none() {
            tracing::warn!("{RANDOM_KEY_WARNING}");
        }
        let frozen = Frozen {
            server: self.handle.clone(),
            shutdown: CancellationToken::new(),
            abort: CancellationToken::new(),
            transport: over_http.then_some(TransportKind::StreamableHttp),
        };
        self.handle.mark_serving();
        Ok(frozen)
    }

    /// Serves this server over a byte stream, such as a pipe, until the
    /// client closes it.  The server's lifespan runs around it.  The peer
    /// has no token, so an [auth check](crate::auth) that needs one denies,
    /// as over HTTP without a provider: only
    /// [`run_stdio`](Self::run_stdio) trusts its peer to pass every check.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, [`Error::ExtensionStart`] when an extension fails
    /// to start, and [`Error::Serve`] when the connection fails.
    pub async fn serve_io<R, W>(&self, reader: R, writer: W) -> Result<(), Error>
    where
        R: AsyncRead + Send + Unpin + 'static,
        W: AsyncWrite + Send + Unpin + 'static,
    {
        self.serve_as(None, reader, writer).await
    }

    /// Serves one connection of a client that connects over `transport`,
    /// which the context of its requests reports.
    pub(crate) async fn serve_as<R, W>(
        &self,
        transport: Option<TransportKind>,
        reader: R,
        writer: W,
    ) -> Result<(), Error>
    where
        R: AsyncRead + Send + Unpin + 'static,
        W: AsyncWrite + Send + Unpin + 'static,
    {
        let mut frozen = self.freeze(false)?;
        frozen.transport = transport;
        // Keep the connection and lifespan futures out of the caller's
        // layout. Their combined nesting exceeds the MSRV compiler limit.
        Box::pin(frozen.serve((reader, writer))).await
    }
}

/// A server checked and ready to serve.  Its components still change
/// through its [`ServerHandle`].
#[derive(Clone, Debug)]
pub(crate) struct Frozen {
    pub(crate) server: ServerHandle,
    /// Cancelled when the server shuts down, which handlers see through
    /// [`Context::cancelled`](crate::Context::cancelled).
    pub(crate) shutdown: CancellationToken,
    /// Cancelled when the HTTP server gives up on requests still running,
    /// which drops their handlers.
    pub(crate) abort: CancellationToken,
    /// How the clients of this server connect, when the server knows.
    pub(crate) transport: Option<TransportKind>,
}

impl Frozen {
    /// Whether the server serves stdio, as [`run_stdio`](FastMCP::run_stdio)
    /// does, where every auth check passes.  A stream that
    /// [`serve_io`](FastMCP::serve_io) serves is not stdio.
    pub(crate) fn over_stdio(&self) -> bool {
        self.transport == Some(TransportKind::Stdio)
    }

    /// A handler for one connection or request.  Every transport but an
    /// embedded HTTP service starts the lifespan before it makes one, so
    /// only there can the first handler find that it never started.
    pub(crate) fn handler(&self) -> handler::Handler {
        self.server.warn_unless_started();
        handler::Handler::new(self.clone())
    }

    /// Serves one connection until the client closes it, inside the
    /// server's lifespan.
    pub(crate) async fn serve<T, E, A>(&self, transport: T) -> Result<(), Error>
    where
        T: IntoTransport<RoleServer, E, A>,
        E: std::error::Error + Send + Sync + 'static,
    {
        let running = self.server.start().await?;
        let served = serve_until_closed(self.handler().serve(transport).await).await;
        running.stop().await;
        served
    }
}

/// Waits for a started connection to close.  A client that closes the
/// connection before sending any valid request, as a host that starts the
/// server and stops it does, has ended the connection normally.
async fn serve_until_closed(
    started: Result<RunningService<RoleServer, handler::Handler>, ServerInitializeError>,
) -> Result<(), Error> {
    let service = match started {
        Ok(service) => service,
        Err(ServerInitializeError::ConnectionClosed(_)) => return Ok(()),
        Err(error) => return Err(serve_error(error)),
    };
    service.waiting().await.map_err(serve_error)?;
    Ok(())
}

fn serve_error(error: impl std::error::Error) -> Error {
    Error::Serve(error.to_string())
}

#[cfg(test)]
mod tests {
    use std::{sync::Arc, time::Duration};

    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::{
        io::{AsyncReadExt, AsyncWriteExt, duplex},
        sync::{Notify, mpsc},
    };

    use super::{FastMCP, RANDOM_KEY_WARNING, logs::Logs};
    use crate::{Context, tools::Tool};

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    #[tokio::test]
    async fn a_request_followed_by_the_end_of_input_still_gets_its_reply() {
        let (started, mut waiting) = mpsc::unbounded_channel();
        let release = Arc::new(Notify::new());
        let held = Arc::clone(&release);
        let wait = Tool::new("wait", move |_: Context, _: Empty| {
            let (started, held) = (started.clone(), Arc::clone(&held));
            async move {
                started.send(()).unwrap();
                held.notified().await;
                "done"
            }
        });
        let (mut input, server_input) = duplex(4096);
        let (server_output, mut output) = duplex(4096);
        let serving = tokio::spawn(async move {
            FastMCP::new("s")
                .tool(wait)
                .serve_io(server_input, server_output)
                .await
        });
        let meta = json!({
            "io.modelcontextprotocol/protocolVersion": "2026-07-28",
            "io.modelcontextprotocol/clientInfo": {"name": "test", "version": "1"},
            "io.modelcontextprotocol/clientCapabilities": {},
        });
        let request = json!({
            "jsonrpc": "2.0",
            "id": 7,
            "method": "tools/call",
            "params": {"name": "wait", "arguments": {}, "_meta": meta},
        });

        input
            .write_all(format!("{request}\n").as_bytes())
            .await
            .unwrap();
        waiting.recv().await.unwrap();
        drop(input);
        release.notify_one();
        let mut written = String::new();
        output.read_to_string(&mut written).await.unwrap();

        assert!(serving.await.unwrap().is_ok());
        assert!(written.contains(r#""id":7"#), "{written}");
        assert!(written.contains("done"), "{written}");
    }

    const DISCOVER_WITHOUT_META: &str =
        r#"{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}"#;
    const INITIALIZE: &str = r#"{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}"#;

    #[rstest::rstest]
    #[case::no_request("", true)]
    #[case::only_a_malformed_request(DISCOVER_WITHOUT_META, true)]
    #[case::an_initialize_request(INITIALIZE, false)]
    #[tokio::test]
    async fn the_end_of_input_before_any_valid_request_is_a_clean_exit(
        #[case] input: &str,
        #[case] clean: bool,
    ) {
        let input = std::io::Cursor::new(format!("{input}\n").into_bytes());

        let served = FastMCP::new("s").serve_io(input, tokio::io::sink()).await;

        assert_eq!(served.is_ok(), clean, "{served:?}");
    }

    #[rstest::rstest]
    #[case::zero_is_one_page(0, 3)]
    #[case::paged(2, 3)]
    #[tokio::test]
    async fn every_page_size_lists_every_tool(#[case] size: usize, #[case] expected: usize) {
        let tool = |name: &str| Tool::new(name, |_: Context, _: Empty| async {});
        let mcp = FastMCP::new("s")
            .tools([tool("a"), tool("b"), tool("c")])
            .list_page_size(size);
        let client = crate::client::Client::connect(&mcp).await.unwrap();

        let listed = client.list_tools().await;
        let called = client.call_tool("a", json!({})).await;
        client.close().await.unwrap();

        assert_eq!((listed.unwrap().len(), called.is_ok()), (expected, true));
    }

    #[test]
    fn freezing_for_http_with_a_random_key_warns() {
        let (logs, _guard) = Logs::capture();

        let frozen = FastMCP::new("s").freeze(true);

        assert_eq!(
            (frozen.is_ok(), logs.messages()),
            (true, vec![RANDOM_KEY_WARNING.to_owned()])
        );
    }

    #[test]
    fn debug_output_leaves_out_the_request_state_key() {
        let mcp = FastMCP::new("s").request_state_key("a-secret-key-of-at-least-32-bytes");

        assert!(!format!("{mcp:?}").contains("a-secret-key"));
    }

    #[rstest::rstest]
    #[case::stdio("stdio")]
    #[case::memory("memory")]
    #[tokio::test]
    async fn an_unreadable_mask_variable_stops_the_server_from_serving(#[case] how: &str) {
        let mcp = FastMCP::with_env("s", |_| Some("enabled".to_owned()));

        let error = match how {
            "stdio" => mcp
                .serve_io(tokio::io::empty(), tokio::io::sink())
                .await
                .unwrap_err(),
            _ => mcp.freeze(false).unwrap_err(),
        };

        assert!(matches!(error, crate::Error::Settings(_)), "{error}");
    }

    #[test]
    fn the_builder_overrides_an_unreadable_mask_variable() {
        let mcp = FastMCP::with_env("s", |_| Some("enabled".to_owned())).mask_error_details(true);

        assert!(mcp.freeze(false).is_ok());
    }

    #[test]
    fn a_readable_mask_variable_sets_the_option() {
        let mcp = FastMCP::with_env("s", |_| Some("yes".to_owned()));

        assert!(mcp.handle().read().options.mask_error_details);
    }

    #[test]
    fn the_request_state_ttl_can_be_set() {
        let mcp = FastMCP::new("s").request_state_ttl(Duration::ZERO);

        assert_eq!(
            mcp.handle().read().options.request_state_ttl,
            Duration::ZERO
        );
    }
}
