//! Answering `completion/complete`.

use crate::{
    Context, ProtocolError,
    context::Incoming,
    middleware::RequestError,
    protocol::{CompleteRequestParams, CompleteResult, Reference},
    server::{dispatch::Operation, handle::Components},
};

use super::{Completer, Completion, CompletionRequest};

/// A `completion/complete` request.
pub(crate) struct Complete(pub(crate) CompleteRequestParams);

impl Operation for Complete {
    type Output = CompleteResult;

    fn incoming(&self) -> Incoming<'_> {
        Incoming::method("completion/complete")
    }

    /// Asks the argument's completer, else the server's, and answers with
    /// no values when neither exists.  A server that has never completed
    /// anything answers that it does not know the method, as rmcp's own
    /// handler does for a server without the `completions` capability.  A
    /// middleware's `on_complete` hook runs before either, and can answer
    /// whether or not the server declares the capability.
    async fn answer(self, ctx: Context) -> Result<CompleteResult, RequestError> {
        let CompleteRequestParams {
            r#ref: reference,
            argument,
            context,
            ..
        } = self.0;
        let completer = route(&ctx, &reference, &argument.name)?;
        let request = CompletionRequest {
            reference,
            argument: argument.name,
            value: argument.value,
            arguments: context.and_then(|c| c.arguments).unwrap_or_default(),
        };
        let completion = match completer {
            Some(completer) => completer(ctx, request).await?,
            None => Completion::default(),
        };
        Ok(CompleteResult::new(completion.into_protocol()))
    }
}

/// The completer that answers for `argument` of what `reference` names.
///
/// A reference that names no prompt or template the server has is an
/// error, as the specification asks, and the server's completer never
/// runs for it, so that a completer cannot be used to find out what
/// exists.  Python `FastMCP` answers such a request with no values.
fn route(
    ctx: &Context,
    reference: &Reference,
    argument: &str,
) -> Result<Option<Completer>, ProtocolError> {
    let components = ctx.server().read();
    if !components.completes() {
        return Err(ProtocolError::method_not_found("completion/complete"));
    }
    let own = match reference.as_prompt_name() {
        Some(name) => prompt_completer(&components, name, argument),
        None => template_completer(&components, reference, argument),
    }?;
    Ok(own.or_else(|| components.completion.get()))
}

fn unknown(kind: &str, name: &str) -> ProtocolError {
    ProtocolError::invalid_params(format!("unknown {kind}: {name}"))
}

fn prompt_completer(
    components: &Components,
    name: &str,
    argument: &str,
) -> Result<Option<Completer>, ProtocolError> {
    let prompt = components.prompts.find(name);
    Ok(prompt
        .ok_or_else(|| unknown("prompt", name))?
        .completer(argument))
}

fn template_completer(
    components: &Components,
    reference: &Reference,
    argument: &str,
) -> Result<Option<Completer>, ProtocolError> {
    let uri = reference.as_resource_uri().unwrap_or_default();
    let template = components.resources.find_template(uri);
    let template = template.ok_or_else(|| unknown("resource template", uri))?;
    Ok(template.completer(argument))
}
