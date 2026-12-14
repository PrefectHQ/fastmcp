use super::Result;
use crate::{
    Context,
    client::{Client, ClientError},
    elicitation::{self, InputRequired},
    middleware::RequestError,
    protocol as p,
};
use rmcp::service::{PeerRequestOptions, ServiceError};

pub(super) fn failed() -> RequestError {
    std::io::Error::other("Backend request failed").into()
}

// Protocol metadata identifies a single hop. The backend peer stamps its own
// identity and progress token. Only advertise input the caller can answer.
fn strip(meta: &mut p::JsonObject) {
    for key in [
        "io.modelcontextprotocol/protocolVersion",
        "io.modelcontextprotocol/clientInfo",
        "io.modelcontextprotocol/serverInfo",
        "io.modelcontextprotocol/clientCapabilities",
        "progressToken",
    ] {
        meta.remove(key);
    }
}

pub(super) fn clean(meta: &mut Option<p::MetaObject>) {
    if let Some(data) = meta {
        strip(data);
        if data.is_empty() {
            *meta = None;
        }
    }
}

pub(super) fn metadata(ctx: &Context) -> p::RequestMetaObject {
    let mut meta = ctx.meta().clone();
    strip(&mut meta);
    let mut caps = ctx.client_capabilities();
    caps.extensions = None;
    caps.experimental = None;
    caps.extra.clear();
    meta.set_client_capabilities(caps);
    meta
}

pub(super) async fn send(
    client: &Client,
    ctx: &Context,
    request: p::ClientRequest,
) -> Result<p::ServerResult> {
    let tool = matches!(request, p::ClientRequest::CallToolRequest(_));
    let options = PeerRequestOptions::no_options().with_meta(metadata(ctx));
    let mut events = client.connection().handlers.relay.listen();
    let response = client.connection().request(async {
        let mut handle = client
            .peer()
            .send_cancellable_request(request, options)
            .await?;
        tokio::select! {
            biased;
            () = ctx.cancelled() => {
                let grace = std::time::Duration::from_millis(100);
                let _ = tokio::time::timeout(grace, handle.cancel(None)).await;
                Err(ServiceError::TransportClosed)
            }
            () = events.relay(ctx, &handle.progress_token) => handle.await_response().await,
            result = &mut handle.rx => result.map_err(|_|ServiceError::TransportClosed)?,
        }
    });
    response.await.map_err(|error| match error {
        ClientError::Protocol(error) if tool && error.code() != -32021 => {
            let message = format!(
                "Error calling tool '{}': {}",
                ctx.component(),
                error.message()
            );
            std::io::Error::other(message).into()
        }
        ClientError::Protocol(error) if !ctx.mask_error_details() || error.code() == -32021 => {
            RequestError::protocol(error)
        }
        _ => failed(),
    })
}

// The backend owns its opaque state. Wrapping it in the front's sealed
// envelope binds it to the public name, principal and arguments.
pub(super) fn open(ctx: &Context) -> Result<Option<String>> {
    elicitation::begin_round(ctx)?;
    Ok(ctx.request_state::<String>())
}

fn seal(ctx: &Context, mut input: p::InputRequiredResult) -> Result<p::InputRequiredResult> {
    elicitation::set_backend_state(ctx, input.request_state);
    let mut wrapped = elicitation::end_round(
        ctx,
        InputRequired::new(input.input_requests.unwrap_or_default()),
    )?;
    clean(&mut input.meta);
    wrapped.meta = input.meta;
    Ok(wrapped)
}

pub(super) fn call(ctx: &Context, response: p::ServerResult) -> Result<p::CallToolResponse> {
    match response {
        p::ServerResult::CallToolResult(mut result) => {
            if result.is_error == Some(true) && ctx.mask_error_details() {
                return Err(failed());
            }
            clean(&mut result.meta);
            Ok(p::CallToolResponse::Complete(result))
        }
        p::ServerResult::InputRequiredResult(input) => {
            Ok(p::CallToolResponse::InputRequired(seal(ctx, input)?))
        }
        _ => Err(failed()),
    }
}

pub(super) fn read(ctx: &Context, response: p::ServerResult) -> Result<p::ReadResourceResponse> {
    match response {
        p::ServerResult::ReadResourceResult(mut result) => {
            clean(&mut result.meta);
            Ok(p::ReadResourceResponse::Complete(result))
        }
        p::ServerResult::InputRequiredResult(input) => {
            Ok(p::ReadResourceResponse::InputRequired(seal(ctx, input)?))
        }
        _ => Err(failed()),
    }
}

pub(super) fn render(ctx: &Context, response: p::ServerResult) -> Result<p::GetPromptResponse> {
    match response {
        p::ServerResult::GetPromptResult(mut result) => {
            clean(&mut result.meta);
            Ok(p::GetPromptResponse::Complete(result))
        }
        p::ServerResult::InputRequiredResult(input) => {
            Ok(p::GetPromptResponse::InputRequired(seal(ctx, input)?))
        }
        _ => Err(failed()),
    }
}
