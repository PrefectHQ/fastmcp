//! Answering `completion/complete`.

use crate::{
    Context, ProtocolError,
    auth::{Access, Component},
    context::Incoming,
    middleware::RequestError,
    prompts::Prompt,
    protocol::{CompleteRequestParams, CompleteResult, Reference},
    resources::Resource,
    server::{ServerHandle, dispatch::Operation},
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
/// A reference that names no prompt or template the caller may see is an
/// error, as the specification asks, and the server's completer never
/// runs for it, so that a completer cannot be used to find out what
/// exists.  A component hidden by its own checks answers as one the
/// server does not have.  Python `FastMCP` answers both with no values.
fn route(
    ctx: &Context,
    reference: &Reference,
    argument: &str,
) -> Result<Option<Completer>, ProtocolError> {
    let server = ctx.server();
    let declared = server.read().completes();
    let named = declared.then(|| named(server, &Access::of(ctx), reference));
    let named = named
        .flatten()
        .ok_or_else(|| refusal(declared, reference))?;
    let own = match named {
        Named::Prompt(prompt) => prompt.completer(argument),
        Named::Template(template) => template.completer(argument),
    };
    Ok(own.or_else(|| server.read().completion.get()))
}

/// Refuses a completion whose reference names a component that `allows`
/// rejects, with the error for a reference that names nothing, so that a
/// caller cannot tell the two apart.  A reference that names nothing the
/// caller may see passes, and [`route`] refuses it.
pub(crate) fn permit(
    server: &ServerHandle,
    access: &Access,
    reference: &Reference,
    allows: impl FnOnce(Component<'_>) -> bool,
) -> Result<(), ProtocolError> {
    let allowed = match named(server, access, reference) {
        None => true,
        Some(Named::Prompt(prompt)) => allows(Component::Prompt(prompt.definition())),
        Some(Named::Template(template)) => allows(template.listed().component()),
    };
    let declared = server.read().completes();
    allowed
        .then_some(())
        .ok_or_else(|| refusal(declared, reference))
}

/// The prompt or template a completion reference names.
enum Named {
    Prompt(Prompt),
    Template(Resource),
}

/// What `reference` names, of the components the caller of `access` may
/// see: a prompt by its name, or a template by its URI template, else the
/// first that serves the URI.  The components are copied out of the
/// registry before their checks run, since a check may read the server.
fn named(server: &ServerHandle, access: &Access, reference: &Reference) -> Option<Named> {
    if let Some(name) = reference.as_prompt_name() {
        let prompt = server.read().prompts.get(name);
        return prompt.filter(|p| p.visible_to(access)).map(Named::Prompt);
    }
    let uri = reference.as_resource_uri().unwrap_or_default();
    let templates = server.read().resources.completion_candidates(uri);
    let template = templates.into_iter().find(|t| t.visible_to(access));
    template.map(Named::Template)
}

/// The error for a completion that names nothing: a server that has never
/// completed anything does not know the method, and any other does not
/// know the reference.
fn refusal(declared: bool, reference: &Reference) -> ProtocolError {
    if !declared {
        return ProtocolError::method_not_found("completion/complete");
    }
    let (kind, name) = match reference.as_prompt_name() {
        Some(name) => ("prompt", name),
        None => (
            "resource template",
            reference.as_resource_uri().unwrap_or_default(),
        ),
    };
    ProtocolError::invalid_params(format!("unknown {kind}: {name}"))
}

#[cfg(test)]
mod tests;
