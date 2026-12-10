//! The server object, [`FastMCP`], and how it is frozen and served.

pub(crate) mod handler;
pub(crate) mod identity;
#[cfg(test)]
pub(crate) mod logs;
pub(crate) mod pagination;
pub(crate) mod state;

use std::{num::NonZeroUsize, sync::Arc, time::Duration};

use rmcp::{
    RoleServer, ServiceExt,
    service::{RunningService, ServerInitializeError},
    transport::IntoTransport,
};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio_util::sync::CancellationToken;

pub use self::state::State;
use self::state::StateMap;
use crate::{
    Error,
    elicitation::state::{Codec, codec, key_from_env},
    protocol,
    tools::Tool,
};

/// How long a sealed `requestState` stays valid unless the server says
/// otherwise.
const REQUEST_STATE_TTL: Duration = Duration::from_secs(10 * 60);

/// Logged when an HTTP server seals `requestState` with a random key.
const RANDOM_KEY_WARNING: &str = "no request-state key is set, so each process seals requestState with its own random key; set FASTMCP_REQUEST_STATE_KEY when more than one replica serves this server";

/// An MCP server: a name, its components, and its options.
///
/// Build one with [`FastMCP::new`] and the builder methods, then serve it or
/// connect a [`Client`](crate::client::Client) to it in memory.
#[derive(Clone, Debug)]
pub struct FastMCP {
    pub(crate) inner: ServerInner,
}

#[derive(Clone, Debug)]
pub(crate) struct ServerInner {
    pub(crate) name: String,
    pub(crate) instructions: Option<String>,
    pub(crate) version: Option<String>,
    pub(crate) tools: crate::tools::Registry,
    pub(crate) resources: crate::resources::Registry,
    pub(crate) prompts: crate::prompts::Registry,
    pub(crate) skills: crate::skills::Registry,
    pub(crate) state: StateMap,
    pub(crate) options: Options,
}

#[derive(Clone)]
pub(crate) struct Options {
    pub(crate) mask_error_details: bool,
    pub(crate) list_page_size: Option<NonZeroUsize>,
    pub(crate) cache: Option<(Duration, protocol::CacheScope)>,
    pub(crate) request_state_keys: Option<(Vec<u8>, Vec<Vec<u8>>)>,
    pub(crate) request_state_ttl: Duration,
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
            .finish()
    }
}

impl FastMCP {
    /// A server with this name and no components.
    pub fn new(name: impl Into<String>) -> Self {
        Self {
            inner: ServerInner {
                name: name.into(),
                instructions: None,
                version: None,
                tools: crate::tools::Registry::default(),
                resources: crate::resources::Registry::default(),
                prompts: crate::prompts::Registry::default(),
                skills: crate::skills::Registry::default(),
                state: StateMap::default(),
                options: Options {
                    mask_error_details: false,
                    list_page_size: None,
                    cache: None,
                    request_state_keys: None,
                    request_state_ttl: REQUEST_STATE_TTL,
                },
            },
        }
    }

    /// Text that tells a client how to use this server.
    #[must_use]
    pub fn instructions(mut self, text: impl Into<String>) -> Self {
        self.inner.instructions = Some(text.into());
        self
    }

    /// The server's version, sent to clients.  It defaults to this crate's
    /// version.
    #[must_use]
    pub fn version(mut self, version: impl Into<String>) -> Self {
        self.inner.version = Some(version.into());
        self
    }

    /// Registers a value that handlers read with a `State<T>` parameter.  A
    /// second value of the same type replaces the first.
    #[must_use]
    pub fn state<T: Clone + Send + Sync + 'static>(mut self, value: T) -> Self {
        self.inner.state.insert(value);
        self
    }

    /// Replaces the text of unexpected tool errors with a generic message,
    /// so that internal details do not reach the client.  Errors made with
    /// [`ToolError::new`](crate::tools::ToolError::new) keep their text.
    #[must_use]
    pub fn mask_error_details(mut self, mask: bool) -> Self {
        self.inner.options.mask_error_details = mask;
        self
    }

    /// Splits list results into pages of this many items.  A size of 0
    /// turns paging off, so that every list is one page.
    #[must_use]
    pub fn list_page_size(mut self, size: usize) -> Self {
        self.inner.options.list_page_size = NonZeroUsize::new(size);
        self
    }

    /// Lets clients cache list and read results for `ttl`, within `scope`.
    /// Without this, results carry a TTL of zero and a private scope.
    #[must_use]
    pub fn cache(mut self, ttl: Duration, scope: protocol::CacheScope) -> Self {
        self.inner.options.cache = Some((ttl, scope));
        self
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
        mut self,
        current: impl Into<Vec<u8>>,
        previous: impl IntoIterator<Item = Vec<u8>>,
    ) -> Self {
        self.inner.options.request_state_keys =
            Some((current.into(), previous.into_iter().collect()));
        self
    }

    /// How long a sealed `requestState` stays valid.  The default is ten
    /// minutes.
    #[must_use]
    pub fn request_state_ttl(mut self, ttl: Duration) -> Self {
        self.inner.options.request_state_ttl = ttl;
        self
    }

    /// Registers a tool.  A tool with the same name replaces the earlier one.
    #[must_use]
    pub fn tool(mut self, tool: Tool) -> Self {
        self.inner.tools.add(tool);
        self
    }

    /// Registers tools, usually from [`tools!`](crate::tools!).
    #[must_use]
    pub fn tools(self, tools: impl IntoIterator<Item = Tool>) -> Self {
        tools.into_iter().fold(self, Self::tool)
    }

    /// Validates state requirements and resolves the request-state codec.
    pub(crate) fn freeze(&self, over_http: bool) -> Result<Frozen, Error> {
        self.check_state()?;
        self.check_headers()?;
        let configured = self.inner.options.request_state_keys.clone();
        let configured = configured.or_else(env_keys);
        if over_http && configured.is_none() {
            tracing::warn!("{RANDOM_KEY_WARNING}");
        }
        let keys = configured.unwrap_or_else(random_keys);
        handler::warn_shadowed(&self.inner);
        Ok(Frozen {
            inner: Arc::new(self.inner.clone()),
            codec: Arc::new(codec(keys)?),
            info: Arc::new(handler::server_config(&self.inner)),
            shutdown: CancellationToken::new(),
        })
    }

    fn check_headers(&self) -> Result<(), Error> {
        let invalid = self.inner.tools.invalid_header();
        invalid.map_or(Ok(()), |(tool, reason)| {
            Err(Error::InvalidTool { tool, reason })
        })
    }

    fn check_state(&self) -> Result<(), Error> {
        let inner = &self.inner;
        let missing = (inner.tools.required_state().into_iter())
            .chain(inner.resources.required_state())
            .chain(inner.prompts.required_state())
            .find(|requirement| !inner.state.contains(requirement.type_id));
        missing.map_or(Ok(()), |requirement| {
            Err(Error::MissingState {
                component: requirement.component,
                type_name: requirement.type_name,
            })
        })
    }

    /// Serves this server over a byte stream, such as a pipe, until the
    /// client closes it.
    ///
    /// # Errors
    ///
    /// Returns [`Error::MissingState`] when a component needs state that was
    /// never registered, and [`Error::Serve`] when the connection fails.
    pub async fn serve_io<R, W>(&self, reader: R, writer: W) -> Result<(), Error>
    where
        R: AsyncRead + Send + Unpin + 'static,
        W: AsyncWrite + Send + Unpin + 'static,
    {
        self.freeze(false)?.serve((reader, writer)).await
    }
}

fn env_keys() -> Option<(Vec<u8>, Vec<Vec<u8>>)> {
    Some((key_from_env()?, Vec::new()))
}

fn random_keys() -> (Vec<u8>, Vec<Vec<u8>>) {
    (rand::random::<[u8; 32]>().to_vec(), Vec::new())
}

/// A server whose components can no longer change, ready to serve.
#[derive(Clone, Debug)]
pub(crate) struct Frozen {
    pub(crate) inner: Arc<ServerInner>,
    pub(crate) codec: Arc<Codec>,
    pub(crate) info: Arc<rmcp::model::ServerConfig>,
    /// Cancelled when the server shuts down, which handlers see through
    /// [`Context::cancelled`](crate::Context::cancelled).
    pub(crate) shutdown: CancellationToken,
}

impl Frozen {
    /// A handler for one connection or request.
    pub(crate) fn handler(&self) -> handler::Handler {
        handler::Handler::new(self.clone())
    }

    /// Serves one connection until the client closes it.
    pub(crate) async fn serve<T, E, A>(&self, transport: T) -> Result<(), Error>
    where
        T: IntoTransport<RoleServer, E, A>,
        E: std::error::Error + Send + Sync + 'static,
    {
        serve_until_closed(self.handler().serve(transport).await).await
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

    use super::{FastMCP, RANDOM_KEY_WARNING, logs::Logs, random_keys};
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

    #[test]
    fn the_request_state_ttl_can_be_set() {
        let mcp = FastMCP::new("s").request_state_ttl(Duration::ZERO);

        assert_eq!(mcp.inner.options.request_state_ttl, Duration::ZERO);
    }

    #[test]
    fn random_keys_are_32_bytes_with_no_previous_keys() {
        let (current, previous) = random_keys();

        assert_eq!((current.len(), previous.len()), (32, 0));
    }
}
