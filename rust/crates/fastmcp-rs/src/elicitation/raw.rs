//! Contexts that no fastmcp tool call builds, for tests: one for a
//! resource, one for a request whose `_meta` is empty, and one whose
//! connection has closed.

use std::{borrow::Cow, sync::Arc};

use futures::{FutureExt, future::BoxFuture};
use rmcp::{
    ErrorData, RoleServer, ServerHandler, ServiceExt,
    model::{
        CallToolRequestParams, CallToolResponse, CallToolResult, ContentBlock, ProtocolVersion,
        ServerCapabilities, ServerConfig,
    },
    service::RequestContext,
};
use schemars::JsonSchema;
use serde::Deserialize;
use tokio::sync::mpsc;

use crate::{
    Context, FastMCP,
    client::{ClientBuilder, ClientError, ConnectOptions, ConnectTarget, Connection},
    context::Incoming,
    tools::Tool,
};

type Body = Arc<dyn Fn(Context) -> BoxFuture<'static, String> + Send + Sync>;

/// Answers every `tools/call` by running a body with a resource's
/// [`Context`] whose request has an empty `_meta`, and returns the body's
/// text.
#[derive(Clone)]
pub(crate) struct Raw {
    method: &'static str,
    body: Body,
}

impl Raw {
    pub(crate) fn new<F, Fut>(body: F) -> Self
    where
        F: Fn(Context) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = String> + Send + 'static,
    {
        Self::on("resources/read", body)
    }

    /// Like [`Raw::new`], for a context whose request is for `method`.
    pub(crate) fn on<F, Fut>(method: &'static str, body: F) -> Self
    where
        F: Fn(Context) -> Fut + Send + Sync + 'static,
        Fut: Future<Output = String> + Send + 'static,
    {
        Self {
            method,
            body: Arc::new(move |ctx| body(ctx).boxed()),
        }
    }
}

impl ServerHandler for Raw {
    fn get_info(&self) -> ServerConfig {
        ServerConfig::new(ServerCapabilities::builder().enable_tools().build())
    }

    fn supported_protocol_versions(&self) -> Cow<'static, [ProtocolVersion]> {
        Cow::Borrowed(&[ProtocolVersion::V_2026_07_28])
    }

    async fn call_tool(
        &self,
        _: CallToolRequestParams,
        context: RequestContext<RoleServer>,
    ) -> Result<CallToolResponse, ErrorData> {
        let bare = RequestContext::new(context.id.clone(), context.peer.clone());
        let frozen = FastMCP::new("raw").freeze(false).unwrap();
        let incoming = Incoming::method(self.method).on("raw://resource", None);
        let text = (self.body)(Context::new(bare, &frozen, incoming).unwrap()).await;
        Ok(CallToolResult::success(vec![ContentBlock::text(text)]).into())
    }
}

impl ConnectTarget for Raw {
    async fn connect(self, options: ConnectOptions) -> Result<Connection, ClientError> {
        let (server_io, client_io) = tokio::io::duplex(4096);
        tokio::spawn(async move { self.serve(server_io).await.unwrap().waiting().await });
        Connection::over(client_io, options).await
    }
}

#[derive(Deserialize, JsonSchema)]
struct Empty {}

/// The context of a tool call made by a client from `builder`, after the
/// client has closed the connection.
pub(crate) async fn escaped(builder: ClientBuilder) -> Context {
    let (tx, mut rx) = mpsc::unbounded_channel();
    let tool = Tool::new("keep", move |ctx: Context, _: Empty| {
        tx.send(ctx).unwrap();
        async {}
    });
    let client = builder
        .connect(&FastMCP::new("s").tool(tool))
        .await
        .unwrap();
    client
        .call_tool("keep", serde_json::json!({}))
        .await
        .unwrap();
    client.close().await.unwrap();
    rx.recv().await.unwrap()
}
