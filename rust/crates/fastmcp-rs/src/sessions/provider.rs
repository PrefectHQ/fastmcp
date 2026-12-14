use super::SessionId;
use crate::{
    Context,
    middleware::RequestError,
    protocol::{self, CallToolRequestParams, CallToolResponse, JsonObject},
    providers::Provider,
    tools::{Tool, ToolError, serve},
};
use schemars::JsonSchema;
use serde::Deserialize;

/// Opt in to `create_session` and `end_session` with [`FastMCP::add_provider`](crate::FastMCP::add_provider).
#[derive(Clone, Copy, Debug)]
pub struct SessionProvider;

#[derive(Deserialize, JsonSchema)]
struct EndSession {
    session_id: SessionId,
}

const CREATE: &str = "Create a new session and return its identifier. Pass this id as session_id on later calls to persist state across calls. On an unauthenticated connection, keep the id secret.";
const END: &str = "End a session and delete all of its state. Reject unknown or foreign ids.";

static TOOLS: std::sync::LazyLock<[Tool; 2]> = std::sync::LazyLock::new(|| {
    [
        Tool::new("create_session", |ctx: Context, _: JsonObject| async move {
            Ok::<_, ToolError>(ctx.create_session().await?.to_string())
        })
        .description(CREATE),
        Tool::new("end_session", |ctx: Context, args: EndSession| async move {
            ctx.end_session(&args.session_id).await?;
            Ok::<_, ToolError>("session ended")
        })
        .description(END),
    ]
});

impl Provider for SessionProvider {
    fn list_tools(
        &self,
        _: &Context,
    ) -> impl Future<Output = Result<Vec<protocol::Tool>, RequestError>> + Send {
        std::future::ready(Ok(TOOLS
            .iter()
            .map(|tool| tool.definition().clone())
            .collect()))
    }
    async fn call_tool(
        &self,
        params: CallToolRequestParams,
        ctx: Context,
    ) -> Result<Option<CallToolResponse>, RequestError> {
        let Some(tool) = TOOLS.iter().find(|t| t.definition().name == params.name) else {
            return Ok(None);
        };
        serve::run(tool.clone(), params, ctx).await.map(Some)
    }
}
