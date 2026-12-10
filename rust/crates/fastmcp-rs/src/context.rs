//! The per-request [`Context`] that handlers receive.

#[cfg(feature = "http-server")]
mod headers;
mod logging;
mod progress;

pub use logging::LogLevel;

use std::{
    any::{Any, TypeId},
    collections::HashMap,
    fmt::Write,
    sync::{Arc, Mutex, PoisonError},
    time::Duration,
};

use rmcp::{RoleServer, service::RequestContext};
use serde_json::Value;
use sha2::{Digest, Sha256};
use tokio_util::sync::CancellationToken;

use crate::{
    elicitation::{Round, state::Codec},
    protocol,
    server::{Frozen, state::StateMap},
};

/// What a handler knows about the request it is serving, and how it talks
/// back to the client.
///
/// A tool, resource, or prompt handler receives one by taking a `Context`
/// parameter.  Clones share the same request.
#[derive(Clone)]
pub struct Context {
    inner: Arc<Inner>,
}

struct Inner {
    request: RequestContext<RoleServer>,
    shutdown: CancellationToken,
    kind: RequestKind,
    component: String,
    server_name: String,
    arguments_digest: String,
    codec: Arc<Codec>,
    request_state_ttl: Duration,
    mask_error_details: bool,
    input_responses: Option<protocol::InputResponses>,
    request_state: Option<String>,
    state: StateMap,
    values: Mutex<HashMap<TypeId, Box<dyn Any + Send + Sync>>>,
    round: Mutex<Round>,
    /// The request's HTTP headers without credentials, filtered on the
    /// first call to [`Context::http_headers`].
    #[cfg(feature = "http-server")]
    http_headers: std::sync::OnceLock<Option<http::HeaderMap>>,
}

/// The kind of component a request calls.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum RequestKind {
    Tool,
    Resource,
    Prompt,
}

/// The parts of a request that a [`Context`] keeps.
pub(crate) struct Incoming<'a> {
    pub(crate) kind: RequestKind,
    pub(crate) component: &'a str,
    pub(crate) arguments: Option<&'a protocol::JsonObject>,
    pub(crate) input_responses: Option<protocol::InputResponses>,
    pub(crate) request_state: Option<String>,
}

impl Context {
    pub(crate) fn new(
        context: RequestContext<RoleServer>,
        frozen: &Frozen,
        request: Incoming<'_>,
    ) -> Self {
        let server = &frozen.inner;
        Self {
            inner: Arc::new(Inner {
                request: context,
                shutdown: frozen.shutdown.clone(),
                kind: request.kind,
                component: request.component.to_owned(),
                server_name: server.name.clone(),
                arguments_digest: arguments_digest(request.arguments),
                codec: Arc::clone(&frozen.codec),
                request_state_ttl: server.options.request_state_ttl,
                mask_error_details: server.options.mask_error_details,
                input_responses: request.input_responses,
                request_state: request.request_state,
                state: server.state.clone(),
                values: Mutex::default(),
                round: Mutex::default(),
                #[cfg(feature = "http-server")]
                http_headers: std::sync::OnceLock::new(),
            }),
        }
    }

    /// The JSON-RPC id of the request.
    pub fn request_id(&self) -> protocol::RequestId {
        self.inner.request.id.clone()
    }

    /// The protocol version the request was made with.
    pub fn protocol_version(&self) -> protocol::ProtocolVersion {
        (self.inner.request.protocol_version()).unwrap_or(protocol::ProtocolVersion::V_2026_07_28)
    }

    /// Stores a value for the rest of this request, where any clone of this
    /// context can read it with [`Context::get`].  A second value of the
    /// same type replaces the first.
    pub fn insert<T: Send + Sync + 'static>(&self, value: T) {
        let mut values = self
            .inner
            .values
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        values.insert(TypeId::of::<T>(), Box::new(value));
    }

    /// A clone of the value of type `T` stored with [`Context::insert`].
    pub fn get<T: Clone + 'static>(&self) -> Option<T> {
        let values = self
            .inner
            .values
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        values.get(&TypeId::of::<T>())?.downcast_ref::<T>().cloned()
    }

    /// A clone of the server's state value of type `T`, registered with
    /// [`FastMCP::state`](crate::FastMCP::state).
    pub fn state<T: Clone + 'static>(&self) -> Option<T> {
        self.inner.state.get()
    }

    /// Whether the client has cancelled this request, or the server is
    /// shutting down.
    pub fn is_cancelled(&self) -> bool {
        self.inner.request.ct.is_cancelled() || self.inner.shutdown.is_cancelled()
    }

    /// Waits until the client cancels this request, the connection closes,
    /// or the server starts to shut down.
    pub async fn cancelled(&self) {
        tokio::select! {
            () = self.inner.request.ct.cancelled() => {}
            () = self.inner.shutdown.cancelled() => {}
        }
    }

    /// The HTTP headers of the request, when it came over HTTP, and `None`
    /// over stdio and in memory.
    ///
    /// The map leaves out `authorization`, `cookie`, `proxy-authorization`,
    /// and the other headers that the Python library's `get_http_headers`
    /// strips, so that a handler that forwards headers to another service
    /// does not pass on the caller's credentials.  [`Context::all_http_headers`]
    /// returns every header.
    #[cfg(feature = "http-server")]
    pub fn http_headers(&self) -> Option<&http::HeaderMap> {
        let headers = self.inner.http_headers.get_or_init(|| {
            let parts = self.inner.request.extensions.get::<http::request::Parts>();
            parts.map(|parts| headers::forwardable(&parts.headers))
        });
        headers.as_ref()
    }

    /// Every HTTP header of the request, credentials included, when it came
    /// over HTTP, and `None` over stdio and in memory.  Use it when the
    /// handler needs the caller's own credentials, such as to pass them to
    /// an upstream server that trusts the same identity provider.
    #[cfg(feature = "http-server")]
    pub fn all_http_headers(&self) -> Option<&http::HeaderMap> {
        let parts = self.inner.request.extensions.get::<http::request::Parts>();
        parts.map(|parts| &parts.headers)
    }

    pub(crate) fn peer(&self) -> &rmcp::Peer<RoleServer> {
        &self.inner.request.peer
    }

    pub(crate) fn progress_token(&self) -> Option<protocol::ProgressToken> {
        self.inner.request.meta.get_progress_token()
    }

    /// The level the request's `_meta` asked for.
    #[expect(
        deprecated,
        reason = "2026-07-28 deprecates logging, which fastmcp still offers"
    )]
    pub(crate) fn log_level(&self) -> Option<protocol::LoggingLevel> {
        self.inner.request.meta.log_level()
    }

    /// The capabilities the client declared with this request, or none when
    /// it declared none.  A handler reads them to ask only for input the
    /// client can give, such as sampling when `sampling` is set.
    pub fn client_capabilities(&self) -> protocol::ClientCapabilities {
        self.inner.request.client_capabilities().unwrap_or_default()
    }

    pub(crate) fn kind(&self) -> RequestKind {
        self.inner.kind
    }

    /// The tool name, resource URI, or prompt name the request calls.
    pub(crate) fn component(&self) -> &str {
        &self.inner.component
    }

    pub(crate) fn server_name(&self) -> &str {
        &self.inner.server_name
    }

    /// SHA-256, in hex, of the call's arguments serialized with sorted keys.
    pub(crate) fn arguments_digest(&self) -> &str {
        &self.inner.arguments_digest
    }

    pub(crate) fn codec(&self) -> &Codec {
        &self.inner.codec
    }

    pub(crate) fn request_state_ttl(&self) -> Duration {
        self.inner.request_state_ttl
    }

    pub(crate) fn mask_error_details(&self) -> bool {
        self.inner.mask_error_details
    }

    pub(crate) fn raw_input_responses(&self) -> Option<&protocol::InputResponses> {
        self.inner.input_responses.as_ref()
    }

    pub(crate) fn raw_request_state(&self) -> Option<&str> {
        self.inner.request_state.as_deref()
    }

    /// A slot shared by all clones, for what the elicitation module tracks in
    /// a round.
    pub(crate) fn round(&self) -> &Mutex<Round> {
        &self.inner.round
    }
}

impl std::fmt::Debug for Context {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Context")
            .field("request_id", &self.inner.request.id)
            .field("kind", &self.inner.kind)
            .field("component", &self.inner.component)
            .finish_non_exhaustive()
    }
}

fn arguments_digest(arguments: Option<&protocol::JsonObject>) -> String {
    let arguments = Value::Object(arguments.cloned().unwrap_or_default());
    let digest = Sha256::digest(sorted(arguments).to_string());
    digest.iter().fold(String::new(), |mut hex, byte| {
        let _ = write!(hex, "{byte:02x}");
        hex
    })
}

/// The value with every object's keys in sorted order, so that equal
/// arguments serialize to the same bytes whatever order the client sent.
fn sorted(value: Value) -> Value {
    match value {
        Value::Object(object) => {
            let mut entries: Vec<_> = object.into_iter().collect();
            entries.sort_by(|a, b| a.0.cmp(&b.0));
            Value::Object(entries.into_iter().map(|(k, v)| (k, sorted(v))).collect())
        }
        Value::Array(items) => Value::Array(items.into_iter().map(sorted).collect()),
        other => other,
    }
}

#[cfg(test)]
mod tests {
    use rmcp::{
        model::{CallToolRequest, CallToolRequestParams, ClientRequest},
        service::PeerRequestOptions,
    };
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;
    use tokio::sync::mpsc;

    use super::{Context, arguments_digest, sorted};
    use crate::{FastMCP, client::Client, protocol::JsonObject, tools::Tool};

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    #[tokio::test]
    async fn cancelled_returns_when_the_client_cancels_the_request() {
        let (tx, mut rx) = mpsc::unbounded_channel();
        let tool = Tool::new("wait", move |ctx: Context, _: Empty| {
            let tx = tx.clone();
            async move {
                tx.send("started").unwrap();
                ctx.cancelled().await;
                tx.send("cancelled").unwrap();
            }
        });
        let client = Client::connect(&FastMCP::new("s").tool(tool))
            .await
            .unwrap();
        let params = CallToolRequestParams::new("wait").with_arguments(JsonObject::new());
        let request = ClientRequest::CallToolRequest(CallToolRequest::new(params));
        let peer = client.connection().service().peer();
        let handle = peer
            .send_cancellable_request(request, PeerRequestOptions::no_options())
            .await
            .unwrap();

        let started = rx.recv().await;
        handle.cancel(None).await.unwrap();

        assert_eq!(
            (started, rx.recv().await),
            (Some("started"), Some("cancelled"))
        );
        client.close().await.unwrap();
    }

    #[test]
    fn sorted_orders_keys_at_every_depth() {
        let value = sorted(json!({ "b": [{ "d": 1, "c": 2 }], "a": 3 }));

        assert_eq!(value.to_string(), r#"{"a":3,"b":[{"c":2,"d":1}]}"#);
    }

    #[test]
    fn missing_arguments_digest_as_an_empty_object() {
        assert_eq!(
            arguments_digest(None),
            "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
        );
    }
}
