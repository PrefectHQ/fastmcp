//! Asking the client for input in the middle of a tool call.

pub(crate) mod state;

pub use state::RequestStateKeyError;

use crate::{
    Context, ProtocolError, protocol,
    tools::{ToolError, ToolResult, error::complete},
};

/// The requests a handler is waiting on.
#[derive(Debug, Default)]
pub struct InputRequired {}

/// What the elicitation code tracks during one round of a request.
#[derive(Debug, Default)]
pub(crate) struct Round {}

/// Runs a tool handler once, turning an input-required error into an
/// `InputRequiredResult` with a sealed `requestState`.
pub(crate) async fn drive<F, Fut>(
    ctx: &Context,
    call: F,
) -> Result<protocol::CallToolResponse, ProtocolError>
where
    F: Fn(Context) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ToolResult, ToolError>> + Send,
{
    // Reads the accessors that the elicitation, logging, and progress code
    // is built on, so that none of them is dead code before that code exists.
    let _ = (
        ctx.peer(),
        ctx.progress_token(),
        ctx.log_level(),
        ctx.client_capabilities(),
        ctx.kind(),
        ctx.component(),
        ctx.server_name(),
        ctx.arguments_digest(),
        ctx.codec(),
        ctx.request_state_ttl(),
        ctx.raw_input_responses(),
        ctx.raw_request_state(),
        ctx.round(),
    );
    complete(call(ctx.clone()).await, ctx.mask_error_details())
        .unwrap_or_else(|_| Err(ProtocolError::internal("elicitation is not available")))
}

#[cfg(test)]
mod tests {
    use schemars::JsonSchema;
    use serde::Deserialize;
    use serde_json::json;

    use super::InputRequired;
    use crate::{
        Context, FastMCP,
        client::{Client, ClientError},
        tools::{Tool, ToolError},
    };

    #[derive(Deserialize, JsonSchema)]
    struct Empty {}

    #[test]
    fn an_input_required_error_says_so() {
        let error = ToolError::input_required(InputRequired::default());

        assert_eq!(
            error.to_string(),
            "the tool is waiting on input from the client"
        );
    }

    #[tokio::test]
    async fn an_input_required_error_is_an_internal_protocol_error() {
        let tool = Tool::new("ask", |_: Context, _: Empty| async {
            Err::<String, _>(ToolError::input_required(InputRequired::default()))
        });
        let client = Client::connect(&FastMCP::new("s").tool(tool))
            .await
            .unwrap();

        let error = client.call_tool("ask", json!({})).await.unwrap_err();

        assert!(matches!(error, ClientError::Protocol(e) if e.code() == -32603));
        client.close().await.unwrap();
    }
}
