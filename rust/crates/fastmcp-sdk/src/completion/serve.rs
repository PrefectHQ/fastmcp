//! Answering `completion/complete`.

use futures::future::OptionFuture;

use crate::{
    Context, ProtocolError,
    auth::{Access, Component, Listing},
    context::Incoming,
    middleware::RequestError,
    prompts::Prompt,
    protocol::{CompleteRequestParams, CompleteResult, Reference},
    providers::{found_prompt, found_resource},
    resources::{Resource, serve::Listed},
    server::{ServerHandle, dispatch::Operation},
    transforms::server as transforms,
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
        let completer = route(&ctx, &reference, &argument.name).await?;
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
///
/// A prompt or template that a provider serves, such as a mounted server's,
/// is completed by this server's completer, as Python's parent completes
/// it with its own handler: the provider's completers do not run.
async fn route(
    ctx: &Context,
    reference: &Reference,
    argument: &str,
) -> Result<Option<Completer>, ProtocolError> {
    let server = ctx.server();
    let declared = server.read().completes();
    if declared && transforms::transformed(server) {
        let resolved = resolved(ctx, &Access::of(ctx), reference).await;
        let resolved = resolved.ok_or_else(|| refusal(declared, reference))?;
        let own = match resolved.own {
            Some(Named::Prompt(prompt)) => prompt.completer(argument),
            Some(Named::Template(template)) => template.completer(argument),
            None => None,
        };
        return Ok(own.or_else(|| server.read().completion.get()));
    }
    let named = declared.then(|| named(server, &Access::of(ctx), reference));
    let own = match named.flatten() {
        Some(Named::Prompt(prompt)) => prompt.completer(argument),
        Some(Named::Template(template)) => template.completer(argument),
        None => {
            let provided = declared.then(|| provided(ctx, reference));
            let provided = OptionFuture::from(provided).await.flatten();
            provided.ok_or_else(|| refusal(declared, reference))?;
            None
        }
    };
    Ok(own.or_else(|| server.read().completion.get()))
}

/// Refuses a completion whose reference names a component that `allows`
/// rejects, with the error for a reference that names nothing, so that a
/// caller cannot tell the two apart.  A reference that names nothing the
/// caller may see of the server's own is decided on what the server's
/// providers serve, and one that names nothing passes, and [`route`]
/// refuses it.
pub(crate) async fn permit(
    ctx: &Context,
    access: &Access,
    reference: &Reference,
    allows: impl FnOnce(Component<'_>) -> bool,
) -> Result<(), ProtocolError> {
    let server = ctx.server();
    if transforms::transformed(server) {
        let resolved = resolved(ctx, access, reference).await;
        let allowed = resolved.is_none_or(|resolved| allows(resolved.listing.component()));
        let declared = server.read().completes();
        return allowed
            .then_some(())
            .ok_or_else(|| refusal(declared, reference));
    }
    let allowed = match named(server, access, reference) {
        None => {
            let provided = provided(ctx, reference).await;
            provided.as_ref().map(Listing::component).is_none_or(allows)
        }
        Some(Named::Prompt(prompt)) => allows(Component::Prompt(prompt.definition())),
        Some(Named::Template(template)) => allows(template.listed().component()),
    };
    let declared = server.read().completes();
    allowed
        .then_some(())
        .ok_or_else(|| refusal(declared, reference))
}

/// What the first of the server's providers that serves what `reference`
/// names serves.
async fn provided(ctx: &Context, reference: &Reference) -> Option<Listing> {
    let server = ctx.server();
    if let Some(name) = reference.as_prompt_name() {
        return found_prompt(server, name, ctx).await.map(Listing::Prompt);
    }
    let uri = reference.as_resource_uri().unwrap_or_default();
    found_resource(server, uri, ctx)
        .await
        .map(Listing::Resource)
}

/// What a completion reference names through the server's transforms.
struct Resolved {
    /// The prompt or template as the transforms serve it.
    listing: Listing,
    /// The server's own prompt or template below the transforms, whose
    /// completers answer, or `None` for a provider's or a transform's.
    own: Option<Named>,
}

/// What `reference` names through the server's transforms, for the caller
/// of `access`: a prompt by the name the transforms give it, or a template
/// by its URI template or a URI it matches.  A transform that fails
/// decides nothing, so it names nothing.
async fn resolved(ctx: &Context, access: &Access, reference: &Reference) -> Option<Resolved> {
    let server = ctx.server();
    if let Some(name) = reference.as_prompt_name() {
        let prompt = transforms::prompt(ctx, name, access).await.ok().flatten()?;
        let below = prompt.name_before_transforms().map(str::to_owned);
        let own = below.and_then(|below| server.selected_prompt(&below, Some(access)));
        let own = own.filter(|own| own.visible_to(access)).map(Named::Prompt);
        let listing = Listing::Prompt(prompt.definition().clone());
        return Some(Resolved { listing, own });
    }
    let uri = reference.as_resource_uri().unwrap_or_default();
    let template = transforms::template(ctx, uri, access, true)
        .await
        .ok()
        .flatten()?;
    let below = template.name_before_transforms().unwrap_or_default();
    let candidates = server
        .selected_resources(Some(below), Some(access))
        .completion_candidates(below);
    let own = candidates.into_iter().find(|own| own.visible_to(access));
    let listing = Listing::Resource(Listed::Template(template.definition().clone()));
    Some(Resolved {
        listing,
        own: own.map(Named::Template),
    })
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
        let prompt = server.selected_prompt(name, Some(access));
        return prompt.filter(|p| p.visible_to(access)).map(Named::Prompt);
    }
    let uri = reference.as_resource_uri().unwrap_or_default();
    let templates = server
        .selected_resources(Some(uri), Some(access))
        .completion_candidates(uri);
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
